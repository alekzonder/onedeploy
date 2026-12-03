package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
