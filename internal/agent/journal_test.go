package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
)

func entry(i int) JournalEntry {
	return JournalEntry{
		Time: time.Date(2026, 12, 3, 10, 0, i, 0, time.UTC), Product: "crafter", Environment: "testing", Service: "web",
		Action: "release", From: &Version{Version: fmt.Sprint(i - 1)}, To: &Version{Version: fmt.Sprint(i), Revision: "abc"},
		OK: true, Deployment: int64(i),
	}
}

func TestJournalNewestFirst(t *testing.T) {
	dir := t.TempDir()
	for i := 1; i <= 3; i++ {
		if err := appendJournal(dir, entry(i)); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ReadJournal(dir, 0)
	if err != nil || len(got) != 3 || got[0].Deployment != 3 || got[2].Deployment != 1 {
		t.Fatalf("journal: %+v %v", got, err)
	}
	if got[0].To.Revision != "abc" || got[0].From.Version != "2" {
		t.Errorf("entry: %+v", got[0])
	}
	got, err = ReadJournal(dir, 2)
	if err != nil || len(got) != 2 || got[1].Deployment != 2 {
		t.Errorf("limit 2: %+v %v", got, err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "journal.log"))
	if err != nil {
		t.Fatal(err)
	}
	line := strings.SplitN(string(data), "\n", 2)[0]
	for _, key := range []string{`"time":"2026-12-03T10:00:01Z"`, `"product":"crafter"`, `"environment":"testing"`, `"service":"web"`,
		`"action":"release"`, `"from":{"version":"0"`, `"to":{"version":"1","revision":"abc"}`, `"ok":true`, `"deployment":1`} {
		if !strings.Contains(line, key) {
			t.Errorf("line %s lacks %s", line, key)
		}
	}
}

func TestJournalMissingIsEmpty(t *testing.T) {
	got, err := ReadJournal(t.TempDir(), 0)
	if err != nil || len(got) != 0 {
		t.Errorf("%+v %v", got, err)
	}
}

func TestJournalRotates(t *testing.T) {
	old := journalMax
	journalMax = 300
	t.Cleanup(func() { journalMax = old })
	dir := t.TempDir()
	for i := 1; i <= 8; i++ {
		if err := appendJournal(dir, entry(i)); err != nil {
			t.Fatal(err)
		}
	}
	fi, err := os.Stat(filepath.Join(dir, "journal.log"))
	if err != nil || fi.Size() > journalMax+400 {
		t.Fatalf("journal.log: %v %v", fi, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "journal.log.1")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "journal.log.2")); !os.IsNotExist(err) {
		t.Errorf("a second generation: %v", err)
	}
	got, err := ReadJournal(dir, 0)
	if err != nil || len(got) < 2 || got[0].Deployment != 8 || got[1].Deployment != 7 {
		t.Errorf("journal across the rotation: %+v %v", got, err)
	}
}

func TestJournalBadLine(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "journal.log"), []byte("not json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := ReadJournal(dir, 0)
	if err == nil || !strings.Contains(err.Error(), "journal.log:1") {
		t.Errorf("err = %v", err)
	}
}

// A release the agent finds interrupted when it starts is journaled as
// failed, so that `agent history` shows it; a check is not journaled.
func TestRecoverJournalsAnInterruptedRelease(t *testing.T) {
	for _, kind := range []string{"release", "digest-release"} {
		t.Run(kind, func(t *testing.T) { checkInterruptedRelease(t, kind) })
	}
}

func checkInterruptedRelease(t *testing.T, kind string) {
	dir := t.TempDir()
	l := local{root: dir}
	if err := l.init(); err != nil {
		t.Fatal(err)
	}
	pair := api.Pair{Product: "crafter", Environment: "testing"}
	if err := l.writeService(pair, "web", "", &serviceFile{Module: "fake", Released: spec("1", nil)}); err != nil {
		t.Fatal(err)
	}
	rel := releaseTask("2", nil)
	rel.ID, rel.DeploymentID, rel.Kind = 7, 3, kind
	if kind == "digest-release" {
		rel.Spec.Artifact.Digest = "sha256:" + strings.Repeat("a", 64)
	}
	chk := api.Task{ID: 8, Kind: "check", Product: "crafter", Environment: "testing", Service: "web", Spec: spec("2", nil)}
	for _, task := range []api.Task{rel, chk} {
		if err := l.markRunning(task); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.recoverTasks(); err != nil {
		t.Fatal(err)
	}
	got, err := ReadJournal(dir, 0)
	if err != nil || len(got) != 1 {
		t.Fatalf("journal %+v %v", got, err)
	}
	e := got[0]
	if e.OK || e.Error != "interrupted: the agent restarted during the task" || e.Action != "release" || e.Deployment != 3 ||
		e.Service != "web" || e.From == nil || e.From.Version != "1" || e.To == nil || e.To.Version != "2" {
		t.Errorf("entry %+v", e)
	}
	for _, id := range []int64{7, 8} {
		if r, err := l.readResult(id); err != nil || r.OK || r.Error != "the agent restarted during the task" {
			t.Errorf("result of %d: %+v %v", id, r, err)
		}
	}
}

func TestJournalRecordsModified(t *testing.T) {
	dir := t.TempDir()
	e := entry(1)
	e.To = &Version{Version: "16", Revision: "abc", Modified: true}
	if err := appendJournal(dir, e); err != nil {
		t.Fatal(err)
	}
	if err := appendJournal(dir, entry(2)); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "journal.log"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if !strings.Contains(lines[0], `"to":{"version":"16","revision":"abc","modified":true}`) || strings.Contains(lines[1], "modified") {
		t.Errorf("journal:\n%s", data)
	}
	got, err := ReadJournal(dir, 0)
	if err != nil || !got[1].To.Modified || got[0].To.Modified {
		t.Errorf("read: %+v %v", got, err)
	}
}
