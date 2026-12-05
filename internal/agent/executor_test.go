package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alekzonder/onedeploy/pkg/module"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/params"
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
