package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alekzonder/onedeploy/pkg/module"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/params"
	"github.com/alekzonder/onedeploy/internal/testmods"
)

func removeTask() api.Task {
	return api.Task{Kind: "remove", Product: "crafter", Environment: "testing", Service: "web", TimeoutMS: 5000, DeploymentID: 1}
}

func TestAgentModuleMissing(t *testing.T) {
	m := newMaster(t)
	ta := startAgent(t, m, testConfig(t, t.TempDir()))
	m.online()
	task := releaseTask("1", nil)
	task.Spec.Module = "nope"
	r := m.run(task, nil)
	if r.OK || r.Error != `module "nope" is not installed` {
		t.Errorf("result: %+v", r)
	}
	if _, err := os.Stat(ta.serviceDir() + ".json"); !os.IsNotExist(err) {
		t.Errorf("a service file for a module that is not there: %v", err)
	}
	entries, err := ReadJournal(ta.cfg.Paths.State, 0)
	if err != nil || len(entries) != 1 || entries[0].OK || entries[0].Error != r.Error {
		t.Errorf("journal: %+v %v", entries, err)
	}
}

func TestFailedReleaseCarriesServes(t *testing.T) {
	m := newMaster(t)
	ta := startAgent(t, m, testConfig(t, t.TempDir()))
	m.online()
	if r := m.run(releaseTask("1", nil), nil); !r.OK {
		t.Fatalf("first release: %+v", r)
	}
	r := m.run(releaseTask("2", params.Map{"fail": "release"}), nil)
	if r.OK || !r.Changed || r.Serves != "previous" || r.Error != "release failed as scripted" || r.ConfigHash != "" {
		t.Errorf("result: %+v", r)
	}
	f := ta.serviceFile(t)
	if f.Released == nil || f.Released.Artifact.Version != "1" {
		t.Errorf("a failed release changed the service file: %+v", f)
	}
	entries, err := ReadJournal(ta.cfg.Paths.State, 0)
	if err != nil || len(entries) != 2 {
		t.Fatalf("journal: %+v %v", entries, err)
	}
	if e := entries[0]; e.OK || e.From == nil || e.From.Version != "1" || e.To.Version != "2" {
		t.Errorf("newest entry: %+v", e)
	}
}

func TestAgentRemove(t *testing.T) {
	m := newMaster(t)
	ta := startAgent(t, m, testConfig(t, t.TempDir()))
	m.online()
	if r := m.run(releaseTask("1", nil), nil); !r.OK {
		t.Fatalf("release: %+v", r)
	}
	r := m.run(removeTask(), nil)
	if !r.OK || !r.Changed {
		t.Fatalf("remove: %+v", r)
	}
	if _, err := os.Stat(ta.serviceDir()); !os.IsNotExist(err) {
		t.Errorf("the service directory is still there: %v", err)
	}
	if _, err := os.Stat(ta.serviceDir() + ".json"); !os.IsNotExist(err) {
		t.Errorf("the service file is still there: %v", err)
	}
	entries, err := ReadJournal(ta.cfg.Paths.State, 0)
	if err != nil || len(entries) != 2 || entries[0].Action != "remove" || !entries[0].OK ||
		entries[0].From == nil || entries[0].From.Version != "1" || entries[0].To != nil || entries[0].Deployment != 1 {
		t.Errorf("journal: %+v %v", entries, err)
	}
	waitFor(t, "a report without web", func() bool {
		svcs, err := m.st.AgentServices("crafter", "testing")
		return err == nil && len(svcs["web1"]) == 0
	})
}

func TestAgentRemoveFailsKeepsTheService(t *testing.T) {
	m := newMaster(t)
	ta := startAgent(t, m, testConfig(t, t.TempDir()))
	m.online()
	if r := m.run(releaseTask("1", params.Map{"fail": "remove"}), nil); !r.OK {
		t.Fatalf("release: %+v", r)
	}
	r := m.run(removeTask(), nil)
	if r.OK || r.Error != "remove failed as scripted" {
		t.Fatalf("remove: %+v", r)
	}
	if _, err := os.Stat(ta.serviceDir() + ".json"); err != nil {
		t.Errorf("the service file is gone after a failed remove: %v", err)
	}
}

func TestAgentRemoveWithoutServiceFile(t *testing.T) {
	m := newMaster(t)
	ta := startAgent(t, m, testConfig(t, t.TempDir()))
	m.online()
	if err := os.MkdirAll(ta.serviceDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ta.serviceDir(), "leftover"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := m.run(removeTask(), nil)
	if !r.OK || !r.Changed {
		t.Fatalf("remove: %+v", r)
	}
	if _, err := os.Stat(ta.serviceDir()); !os.IsNotExist(err) {
		t.Errorf("the service directory is still there: %v", err)
	}
	if r := m.run(removeTask(), nil); !r.OK || r.Changed {
		t.Errorf("remove of nothing: %+v", r)
	}
}

func TestAgentRefusesAnotherModule(t *testing.T) {
	m := newMaster(t)
	ta := startAgent(t, m, testConfig(t, t.TempDir()))
	m.online()
	if r := m.run(releaseTask("1", nil), nil); !r.OK {
		t.Fatalf("release: %+v", r)
	}
	data, _ := json.Marshal(serviceFile{Module: "docker", Released: spec("1", nil)})
	if err := os.WriteFile(ta.serviceDir()+".json", data, 0o600); err != nil {
		t.Fatal(err)
	}
	task := releaseTask("2", nil)
	task.Kind = "prepare"
	r := m.run(task, nil)
	if r.OK || r.Error != `service web was set up with module "docker"; remove it before using module "fake"` {
		t.Errorf("result: %+v", r)
	}
}

func TestAgentCheckTask(t *testing.T) {
	m := newMaster(t)
	startAgent(t, m, testConfig(t, t.TempDir()))
	m.online()
	task := releaseTask("3", params.Map{"downtime": true, "release_timeout_ms": json.Number("90000")})
	task.Kind = "check"
	r := m.run(task, nil)
	// The fake answers the revision of the request's artifact.
	if !r.OK || r.Check == nil || r.Check.Artifact == nil || r.Check.Artifact.Revision != "r3" ||
		!r.Check.Downtime || r.Check.ReleaseTimeoutMS != 90000 {
		t.Errorf("check: %+v %+v", r, r.Check)
	}
	task.Spec.Params = params.Map{"fail": "check"}
	r = m.run(task, nil)
	if r.OK || r.Error != "check failed as scripted" || r.Check == nil {
		t.Errorf("failed check: %+v", r)
	}
}

func TestExecuteRefusesAPairItDoesNotServe(t *testing.T) {
	cfg := testConfig(t, t.TempDir())
	cfg.Serves = []api.Pair{{Product: "other", Environment: "testing"}}
	a := New(cfg, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	r := a.execute(context.Background(), releaseTask("1", nil), io.Discard)
	if r.OK || r.Error != "this agent does not serve crafter/testing" {
		t.Errorf("result: %+v", r)
	}
	task := releaseTask("1", nil)
	task.Service = "../x"
	cfg.Serves = []api.Pair{{Product: "crafter", Environment: "testing"}}
	if r := a.execute(context.Background(), task, io.Discard); r.OK || !strings.Contains(r.Error, `service name "../x"`) {
		t.Errorf("result: %+v", r)
	}
	task = releaseTask("1", nil)
	task.Kind = "restart"
	if r := a.execute(context.Background(), task, io.Discard); r.OK || r.Error != `unknown task kind "restart"` {
		t.Errorf("result: %+v", r)
	}
	task.Kind = "release"
	task.Spec = nil
	if r := a.execute(context.Background(), task, io.Discard); r.OK || r.Error != "a release task needs a spec" {
		t.Errorf("result: %+v", r)
	}
}

func TestLogBufferCutsLongLines(t *testing.T) {
	b := newLogBuffer()
	long := strings.Repeat("x", maxLine+100)
	if _, err := b.Write([]byte("first\n" + long[:5000])); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Write([]byte(long[5000:] + "\nlast")); err != nil {
		t.Fatal(err)
	}
	b.end()
	batch, _, putBack := b.take(50)
	if len(batch) != 3 || batch[0].Text != "first" || len(batch[1].Text) != maxLine || batch[2].Text != "last" || batch[0].Time.IsZero() {
		t.Fatalf("batch: %d lines", len(batch))
	}
	if again, _, _ := b.take(50); len(again) != 0 {
		t.Errorf("taken twice: %+v", again)
	}
	putBack()
	if again, _, _ := b.take(50); len(again) != 3 || again[0].Text != "first" {
		t.Errorf("after putBack: %+v", again)
	}
}

func TestLogBufferKeepsTheNewestLines(t *testing.T) {
	b := newLogBuffer()
	for i := range maxPending + 10 {
		fmt.Fprintf(b, "line %d\n", i)
	}
	batch, _, putBack := b.take(50)
	if len(batch) != 50 || !strings.HasPrefix(batch[0].Text, "10 earlier lines of the log were dropped") || batch[1].Text != "line 10" {
		t.Fatalf("batch: %+v", batch[:2])
	}
	// The master could not be reached: more lines come meanwhile.
	fmt.Fprintf(b, "line %d\n", maxPending+10)
	putBack()
	batch, _, _ = b.take(50)
	if !strings.HasPrefix(batch[0].Text, "11 earlier lines") || batch[1].Text != "line 11" {
		t.Errorf("after putBack: %+v", batch[:2])
	}
	batch, _, _ = b.take(50)
	if batch[0].Text != "line 60" {
		t.Errorf("third batch starts with %q", batch[0].Text)
	}
}

// TestLogBufferNumbersTheLines: a batch says the number of its first line
// within the task; the line that says how many were dropped takes the
// number of the last dropped one.
func TestLogBufferNumbersTheLines(t *testing.T) {
	b := newLogBuffer()
	for i := 1; i <= 3; i++ {
		fmt.Fprintf(b, "line %d\n", i)
	}
	batch, first, putBack := b.take(2)
	if first != 1 || len(batch) != 2 || batch[0].Text != "line 1" {
		t.Fatalf("first batch %d %+v", first, batch)
	}
	putBack()
	if batch, first, _ = b.take(2); first != 1 || batch[1].Text != "line 2" {
		t.Fatalf("after putBack %d %+v", first, batch)
	}
	if batch, first, _ = b.take(50); first != 3 || len(batch) != 1 || batch[0].Text != "line 3" {
		t.Fatalf("third %d %+v", first, batch)
	}
	for i := 4; i <= maxPending+13; i++ { // 10 more than fit: lines 4 to 13 are dropped
		fmt.Fprintf(b, "line %d\n", i)
	}
	batch, first, putBack = b.take(50)
	if first != 13 || !strings.HasPrefix(batch[0].Text, "10 earlier lines") || batch[1].Text != "line 14" {
		t.Fatalf("after the drop %d %+v", first, batch[:2])
	}
	// More lines come and push out some while the batch is away: the batch
	// is dropped too, and the count says so.
	for i := maxPending + 14; i <= maxPending+73; i++ { // 60 lines: 11 more than fit
		fmt.Fprintf(b, "line %d\n", i)
	}
	putBack()
	batch, first, _ = b.take(50)
	if first != 73 || !strings.HasPrefix(batch[0].Text, "70 earlier lines") || batch[1].Text != "line 74" {
		t.Fatalf("after a putBack that came too late %d %+v", first, batch[:2])
	}
}

func TestLongErrorsAreCut(t *testing.T) {
	long := strings.Repeat("é", maxErrorText) // two bytes each
	got := cutError(long)
	if len(got) > maxErrorText+100 || !strings.HasPrefix(got, long[:maxErrorText]) ||
		!strings.HasSuffix(got, fmt.Sprintf("[cut: %d more bytes]", len(long)-maxErrorText)) {
		t.Errorf("cut: %d bytes, ends %q", len(got), got[len(got)-30:])
	}
	if cutError("short") != "short" {
		t.Error("a short error changed")
	}
}

func TestLargeResultsAreReplaced(t *testing.T) {
	big := api.TaskResult{OK: true, Check: &module.CheckResponse{Warnings: []string{strings.Repeat("w", maxResultJSON)}}}
	got := boundResult(big)
	if got.OK || got.Check != nil || !strings.HasPrefix(got.Error, "the module's answer is too large (") {
		t.Errorf("result: %+v", got.Error)
	}
	small := api.TaskResult{OK: true, Check: &module.CheckResponse{Warnings: []string{"w"}}}
	if got := boundResult(small); !got.OK || got.Check == nil {
		t.Errorf("a small result changed: %+v", got)
	}
}

func TestModuleRequestCarriesNoModifiedKey(t *testing.T) {
	m := newMaster(t)
	ta := startAgent(t, m, testConfig(t, t.TempDir()))
	m.online()
	task := releaseTask("16", nil)
	task.Spec.Artifact.Modified = true
	if r := m.run(task, nil); !r.OK {
		t.Fatalf("result: %+v", r)
	}
	released, err := os.ReadFile(filepath.Join(ta.serviceDir(), "released"))
	if err != nil || !strings.Contains(string(released), `"version":"16"`) || strings.Contains(string(released), "modified") {
		t.Errorf("the module got: %s %v", released, err)
	}
	if f := ta.serviceFile(t); f.Released == nil || !f.Released.Artifact.Modified {
		t.Errorf("the agent forgot the mark: %+v", f.Released)
	}
	entries, err := ReadJournal(ta.cfg.Paths.State, 1)
	if err != nil || len(entries) != 1 || entries[0].To == nil || !entries[0].To.Modified {
		t.Errorf("journal: %+v %v", entries, err)
	}
}

func slotTask(kind, slot, version string) api.Task {
	t := releaseTask(version, nil)
	t.Kind, t.Slot = kind, slot
	if kind == "remove" {
		t.Spec = nil
	}
	return t
}

func TestAgentRunsASlotBesideThePlainService(t *testing.T) {
	m := newMaster(t)
	ta := startAgent(t, m, testConfig(t, t.TempDir()))
	m.online()
	if r := m.run(releaseTask("1", nil), nil); !r.OK {
		t.Fatalf("plain: %+v", r)
	}
	if r := m.run(slotTask("release", "7", "7"), nil); !r.OK {
		t.Fatalf("slot: %+v", r)
	}
	base := filepath.Join(ta.cfg.Paths.State, "services", "crafter", "testing")
	for _, p := range []string{"web/released", "web.json", "web@7/released", "web@7.json"} {
		if _, err := os.Stat(filepath.Join(base, p)); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	calls, err := os.ReadFile(filepath.Join(base, "web@7", "calls"))
	if err != nil || strings.TrimSpace(string(calls)) != "release web@7 7" {
		t.Errorf("calls of the slot: %q %v", calls, err)
	}
	waitFor(t, "both units are reported", func() bool {
		got, _ := m.st.AgentServices("crafter", "testing")
		rows := got["web1"]
		return len(rows) == 2 && rows[0].Service == "web" && rows[0].Slot == "" && rows[0].Released.Artifact.Version == "1" &&
			rows[1].Service == "web" && rows[1].Slot == "7" && rows[1].Released.Artifact.Version == "7"
	})
	entries, err := ReadJournal(ta.cfg.Paths.State, 0)
	if err != nil || len(entries) != 2 || entries[0].Slot != "7" || entries[1].Slot != "" {
		t.Errorf("journal: %+v %v", entries, err)
	}
}

func TestAgentRemovesTheThreePathsOfASlot(t *testing.T) {
	m := newMaster(t)
	ta := startAgent(t, m, testConfig(t, t.TempDir()))
	m.online()
	if r := m.run(releaseTask("1", nil), nil); !r.OK {
		t.Fatalf("plain: %+v", r)
	}
	if r := m.run(slotTask("release", "7", "7"), nil); !r.OK {
		t.Fatalf("slot: %+v", r)
	}
	base := filepath.Join(ta.cfg.Paths.State, "services", "crafter", "testing")
	if err := os.MkdirAll(filepath.Join(base, "web@7.secrets", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "web@7.secrets", "x", "1"), []byte("v"), 0o444); err != nil {
		t.Fatal(err)
	}
	if r := m.run(slotTask("remove", "7", ""), nil); !r.OK {
		t.Fatalf("remove: %+v", r)
	}
	for _, p := range []string{"web@7", "web@7.json", "web@7.secrets"} {
		if _, err := os.Stat(filepath.Join(base, p)); !os.IsNotExist(err) {
			t.Errorf("%s is still there: %v", p, err)
		}
	}
	for _, p := range []string{"web", "web.json"} {
		if _, err := os.Stat(filepath.Join(base, p)); err != nil {
			t.Errorf("the plain %s: %v", p, err)
		}
	}
	entries, err := ReadJournal(ta.cfg.Paths.State, 1)
	if err != nil || len(entries) != 1 || entries[0].Action != "remove" || entries[0].Service != "web" ||
		entries[0].Slot != "7" || !entries[0].OK {
		t.Errorf("journal: %+v %v", entries, err)
	}
}

func TestUnitsSkipsFilesWithBadNames(t *testing.T) {
	l := local{root: t.TempDir()}
	pair := api.Pair{Product: "crafter", Environment: "testing"}
	dir := l.pairDir(pair)
	if err := os.MkdirAll(filepath.Join(dir, "dir@7.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"web.json", "web@7.json", "x@Bad.json", "Bad.json", "x@.json", "@7.json", "web@7", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := l.units(pair)
	if want := []unit{{"web", ""}, {"web", "7"}}; err != nil || !slices.Equal(got, want) {
		t.Errorf("units %+v %v, want %+v", got, err, want)
	}
}

func TestTaskWithSlotIsRefusedWhenTheModuleHasNoSlots(t *testing.T) {
	m := newMaster(t)
	cfg := testConfig(t, t.TempDir())
	dir, err := testmods.BuildFakeNoSlots()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Paths.Modules = dir
	startAgent(t, m, cfg)
	m.online()
	const want = "service web: module fake does not run several versions of a service (keep_versions)"
	for _, kind := range []string{"release", "check", "prepare", "status"} {
		r := m.run(slotTask(kind, "7", "7"), nil)
		if r.OK || r.Error != want {
			t.Errorf("%s: %+v", kind, r)
		}
	}
	base := filepath.Join(cfg.Paths.State, "services", "crafter", "testing")
	for _, p := range []string{"web@7", "web@7.json", "web", "web.json"} {
		if _, err := os.Stat(filepath.Join(base, p)); !os.IsNotExist(err) {
			t.Errorf("%s exists: %v", p, err)
		}
	}
}

func TestAgentRefusesABadSlotName(t *testing.T) {
	m := newMaster(t)
	ta := startAgent(t, m, testConfig(t, t.TempDir()))
	m.online()
	for _, slot := range []string{"../x", strings.Repeat("a", 41), "Seven"} {
		for _, kind := range []string{"release", "remove"} {
			r := m.run(slotTask(kind, slot, "7"), nil)
			if r.OK || !strings.Contains(r.Error, fmt.Sprintf("slot name %q", slot)) {
				t.Errorf("%s %q: %+v", kind, slot, r)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(ta.cfg.Paths.State, "services", "crafter", "x")); !os.IsNotExist(err) {
		t.Errorf("something was created outside the pair: %v", err)
	}
}

func TestRemoveOfASlotIsRefusedWhenTheModuleHasNoSlots(t *testing.T) {
	m := newMaster(t)
	cfg := testConfig(t, t.TempDir())
	dir, err := testmods.BuildFakeNoSlots()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Paths.Modules = dir
	base := filepath.Join(cfg.Paths.State, "services", "crafter", "testing")
	if err := os.MkdirAll(filepath.Join(base, "web@7"), 0o700); err != nil {
		t.Fatal(err)
	}
	rec := []byte(`{"module":"fake","released":null}`)
	if err := os.WriteFile(filepath.Join(base, "web@7.json"), rec, 0o600); err != nil {
		t.Fatal(err)
	}
	startAgent(t, m, cfg)
	m.online()
	r := m.run(slotTask("remove", "7", ""), nil)
	const want = "service web: module fake does not run several versions of a service (keep_versions)"
	if r.OK || r.Error != want {
		t.Errorf("result: %+v", r)
	}
	for _, p := range []string{"web@7", "web@7.json"} {
		if _, err := os.Stat(filepath.Join(base, p)); err != nil {
			t.Errorf("%s was deleted: %v", p, err)
		}
	}
	if _, err := os.Stat(filepath.Join(base, "web@7", "calls")); !os.IsNotExist(err) {
		t.Errorf("the module was called: %v", err)
	}
}

func TestDigestTaskRequiresCapability(t *testing.T) {
	m := newMaster(t)
	ta := startAgent(t, m, testConfig(t, t.TempDir()))
	m.online()
	task := releaseTask("1", nil)
	task.Spec.Artifact.Digest = "sha256:" + strings.Repeat("a", 64)
	if r := m.run(task, nil); r.OK || !strings.Contains(r.Error, "does not support image digests") {
		t.Fatalf("unsupported module: %+v", r)
	}
	if _, err := os.Stat(ta.serviceDir() + ".json"); !os.IsNotExist(err) {
		t.Fatalf("service file changed: %v", err)
	}
}
