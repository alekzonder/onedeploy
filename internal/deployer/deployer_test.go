package deployer

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/state"
	"github.com/alekzonder/onedeploy/internal/store"
)

var t0 = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

const stepTimeout = 10 * time.Minute

// key names a task: kind, agent, service and slot.
type key struct{ kind, agent, service, slot string }

func (k key) String() string { return k.kind + " " + k.agent + "/" + state.UnitName(k.service, k.slot) }

type added struct {
	id    int64
	agent string
	task  api.Task
}

// fakeRunner is a scripted Runner. Add queues the task in the store (so
// that ids are real) and records the call; Wait answers by the script of
// the task's key (OK when there is none), after the key's block channel is
// closed, and honours ctx. A result it answers is stored, like the queue
// does.
type fakeRunner struct {
	st      *store.Store
	mu      sync.Mutex
	adds    []added
	answers map[key]api.TaskResult
	errs    map[key]error
	errOnce map[key]bool // the error of errs is answered once
	addErr  map[string]error
	blocks  map[key]chan struct{}
	waiting chan key // a Wait began
}

func newFakeRunner(st *store.Store) *fakeRunner {
	return &fakeRunner{st: st, answers: map[key]api.TaskResult{}, errs: map[key]error{}, errOnce: map[key]bool{}, addErr: map[string]error{},
		blocks: map[key]chan struct{}{}, waiting: make(chan key, 100)}
}

func (f *fakeRunner) Add(agent string, t api.Task) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.addErr[agent]; err != nil {
		return 0, err
	}
	id, err := f.st.AddTask(agent, t)
	if err != nil {
		return 0, err
	}
	f.adds = append(f.adds, added{id: id, agent: agent, task: t})
	return id, nil
}

func (f *fakeRunner) Wait(ctx context.Context, id int64, _ func([]api.LogLine)) (api.TaskResult, error) {
	row, err := f.st.Task(id)
	if err != nil {
		return api.TaskResult{}, err
	}
	if res, _, err := f.st.TaskResult(id); err != nil || res != nil {
		return *res, err
	}
	k := key{row.Task.Kind, row.Agent, row.Task.Service, row.Task.Slot}
	f.mu.Lock()
	res, scripted := f.answers[k]
	failure := f.errs[k]
	if f.errOnce[k] {
		delete(f.errs, k)
	}
	blk := f.blocks[k]
	f.mu.Unlock()
	select {
	case f.waiting <- k:
	default:
	}
	if blk != nil {
		select {
		case <-blk:
		case <-ctx.Done():
			return api.TaskResult{}, fmt.Errorf("task %d: %w", id, ctx.Err())
		}
	}
	if failure != nil {
		return api.TaskResult{}, failure
	}
	if !scripted {
		res = api.TaskResult{OK: true, Changed: true}
	}
	if _, err := f.st.FinishTask(id, res); err != nil {
		return api.TaskResult{}, err
	}
	return res, nil
}

func (f *fakeRunner) answer(k key, r api.TaskResult) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers[k] = r
}

// block makes the Wait of the key wait until unblock (or its ctx ends).
func (f *fakeRunner) block(k key) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.blocks[k] = make(chan struct{})
}

func (f *fakeRunner) unblock(k key) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if ch := f.blocks[k]; ch != nil {
		close(ch)
		delete(f.blocks, k)
	}
}

func (f *fakeRunner) added() []added {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.adds)
}

func (f *fakeRunner) keys() []string {
	var out []string
	for _, a := range f.added() {
		out = append(out, key{a.task.Kind, a.agent, a.task.Service, a.task.Slot}.String())
	}
	return out
}

// awaitWaiting waits until a Wait of the key began.
func (f *fakeRunner) awaitWaiting(t *testing.T, k key) {
	t.Helper()
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	for {
		select {
		case got := <-f.waiting:
			if got == k {
				return
			}
		case <-timer.C:
			t.Fatalf("no Wait of %s", k)
		}
	}
}

type fixture struct {
	t      *testing.T
	st     *store.Store
	flaky  *flakyStore // the store as the deployer sees it
	run    *fakeRunner
	d      *Deployer
	cancel context.CancelFunc
}

// errFlaky is the error of a call the flakyStore fails.
var errFlaky = errors.New("database is locked (5) (SQLITE_BUSY)")

// flakyStore is the store with calls that fail: failOn makes the given
// calls (counted from 1) of a method fail with errFlaky.
type flakyStore struct {
	*store.Store
	mu    sync.Mutex
	calls map[string]int
	fails map[string]map[int]bool
	down  map[string]bool // every call of the method fails
	// writes scripts the calls that write, of any method, one character
	// each: 'x' fails, any other passes; once it is used up, they pass.
	writes string
}

// writeMethods are the methods of the store the deployer writes with.
var writeMethods = []string{"SetStep", "AppendLog", "AddRevision", "StalePlans", "UpdateDeployment", "FinishDeployment"}

// scriptWrites sets the script of the following writes (see writes).
func (f *flakyStore) scriptWrites(script string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes = script
}

func newFlakyStore(st *store.Store) *flakyStore {
	return &flakyStore{Store: st, calls: map[string]int{}, fails: map[string]map[int]bool{}, down: map[string]bool{}}
}

func (f *flakyStore) failOn(method string, calls ...int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fails[method] == nil {
		f.fails[method] = map[int]bool{}
	}
	for _, n := range calls {
		f.fails[method][f.calls[method]+n] = true
	}
}

func (f *flakyStore) setDown(method string, down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.down[method] = down
}

func (f *flakyStore) call(method string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[method]++
	if f.down[method] || f.fails[method][f.calls[method]] {
		return errFlaky
	}
	if slices.Contains(writeMethods, method) && f.writes != "" {
		fail := f.writes[0] == 'x'
		f.writes = f.writes[1:]
		if fail {
			return errFlaky
		}
	}
	return nil
}

func (f *flakyStore) StalePlans(product, environment string, except int64, revision int) error {
	if err := f.call("StalePlans"); err != nil {
		return err
	}
	return f.Store.StalePlans(product, environment, except, revision)
}

func (f *flakyStore) count(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[method]
}

func (f *flakyStore) SetStep(id int64, st api.Step, taskID int64) error {
	if err := f.call("SetStep"); err != nil {
		return err
	}
	return f.Store.SetStep(id, st, taskID)
}

func (f *flakyStore) AppendLog(id int64, agent, service, slot string, lines []api.LogLine) error {
	if err := f.call("AppendLog"); err != nil {
		return err
	}
	return f.Store.AppendLog(id, agent, service, slot, lines)
}

func (f *flakyStore) NoteReleased(agent, product, environment, service, slot string, released *state.Service) error {
	if err := f.call("NoteReleased"); err != nil {
		return err
	}
	return f.Store.NoteReleased(agent, product, environment, service, slot, released)
}

func (f *flakyStore) AddRevision(s *state.State, source, by string, id int64) (store.RevisionRow, error) {
	if err := f.call("AddRevision"); err != nil {
		return store.RevisionRow{}, err
	}
	return f.Store.AddRevision(s, source, by, id)
}

func (f *flakyStore) UpdateDeployment(d *api.Deployment) error {
	if err := f.call("UpdateDeployment"); err != nil {
		return err
	}
	return f.Store.UpdateDeployment(d)
}

func (f *flakyStore) FinishDeployment(d *api.Deployment, planStatus string) error {
	if err := f.call("FinishDeployment"); err != nil {
		return err
	}
	return f.Store.FinishDeployment(d, planStatus)
}

func (f *flakyStore) Deployment(id int64) (*api.Deployment, error) {
	if err := f.call("Deployment"); err != nil {
		return nil, err
	}
	return f.Store.Deployment(id)
}

func (f *flakyStore) Plan(id int64) (*api.Plan, error) {
	if err := f.call("Plan"); err != nil {
		return nil, err
	}
	return f.Store.Plan(id)
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "onedeploy.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	f := &fixture{t: t, st: st, flaky: newFlakyStore(st), run: newFakeRunner(st)}
	f.d = f.deployer()
	return f
}

// deployer makes a new Deployer over the fixture's store, as a restarted
// master does; f.cancel ends its lifetime.
func (f *fixture) deployer() *Deployer {
	ctx, cancel := context.WithCancel(context.Background())
	d := New(ctx, f.flaky, f.run, stepTimeout, func() time.Time { return t0 }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	d.retryMin, d.retryMax = time.Millisecond, 5*time.Millisecond
	f.t.Cleanup(func() { cancel(); d.Wait() })
	f.cancel = cancel
	return d
}

func spec(service, version string) *state.Service {
	return &state.Service{Module: "docker", Artifact: state.Artifact{Ref: "registry.example/crafter/" + service, Version: version},
		Where: map[string]string{"role": "web"}}
}

func create(agent, service, version string) api.Action {
	return api.Action{Agent: agent, Service: service, Action: state.Create, To: spec(service, version)}
}

func update(agent, service, from, to string) api.Action {
	return api.Action{Agent: agent, Service: service, Action: state.Update, From: spec(service, from), To: spec(service, to),
		Fields: []string{"version"}}
}

func remove(agent, service, from string) api.Action {
	return api.Action{Agent: agent, Service: service, Action: state.Remove, From: spec(service, from)}
}

func none(agent, service, version string) api.Action {
	return api.Action{Agent: agent, Service: service, Action: state.None, From: spec(service, version), To: spec(service, version)}
}

func target(actions []api.Action) *state.State {
	s := &state.State{Format: 1, Product: "crafter", Environment: "testing", Services: map[string]state.Service{}}
	for _, a := range actions {
		if a.To != nil {
			s.Services[a.Service] = *a.To
		}
	}
	return s
}

// plan stores a ready plan of crafter/testing made against the revision
// base.
func (f *fixture) plan(base int, actions ...api.Action) int64 {
	f.t.Helper()
	p := &api.Plan{Product: "crafter", Environment: "testing", Source: "release 7", Status: "ready", BaseRevision: base,
		Target: target(actions), Actions: actions, By: "alice"}
	id, err := f.st.AddPlan(p)
	if err != nil {
		f.t.Fatal(err)
	}
	return id
}

// finish waits until the deployer finished the deployment and returns it.
func (f *fixture) finish(d *Deployer, id int64) *api.Deployment {
	f.t.Helper()
	select {
	case <-d.Done(id):
	case <-time.After(10 * time.Second):
		f.t.Fatalf("deployment %d did not finish", id)
	}
	dep, err := f.st.Deployment(id)
	if err != nil {
		f.t.Fatal(err)
	}
	return dep
}

func (f *fixture) planStatus(id int64) string {
	f.t.Helper()
	p, err := f.st.Plan(id)
	if err != nil {
		f.t.Fatal(err)
	}
	return p.Status
}

func (f *fixture) logText(id int64) []string {
	f.t.Helper()
	rows, err := f.st.Log(id, 0, 0)
	if err != nil {
		f.t.Fatal(err)
	}
	var out []string
	for _, r := range rows {
		out = append(out, r.Agent+"|"+r.Service+"|"+r.Text)
	}
	return out
}

func stepsText(d *api.Deployment) []string {
	var out []string
	for _, s := range d.Steps {
		line := fmt.Sprintf("%d %s %s %s/%s %s", s.Seq, s.Stage, s.Kind, s.Agent, state.UnitName(s.Service, s.Slot), s.Status)
		if s.Error != "" {
			line += ": " + s.Error
		}
		if s.Serves != "" {
			line += " serves " + s.Serves
		}
		out = append(out, line)
	}
	return out
}

func sameLines(t *testing.T, what string, got, want []string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("%s:\n got %q\nwant %q", what, got, want)
	}
}

func TestApplyHappyPath(t *testing.T) {
	f := newFixture(t)
	actions := []api.Action{create("b", "web", "2"), create("a", "web", "2"), update("a", "api", "1", "2")}
	plan := f.plan(0, actions...)
	dep, err := f.d.Start(plan, "alice")
	if err != nil || dep.ID == 0 || dep.Status != "running" || dep.PlanID != plan || dep.By != "alice" {
		t.Fatalf("%+v %v", dep, err)
	}
	got := f.finish(f.d, dep.ID)
	keys := f.run.keys()
	if len(keys) != 6 {
		t.Fatalf("tasks %q", keys)
	}
	prepares := slices.Clone(keys[:3])
	if i, j := slices.Index(prepares, "prepare a/api"), slices.Index(prepares, "prepare a/web"); i < 0 || j < i || !slices.Contains(prepares, "prepare b/web") {
		t.Errorf("prepares %q: one agent's own in order", prepares)
	}
	sameLines(t, "releases", keys[3:], []string{"release a/api", "release a/web", "release b/web"})
	for _, a := range f.run.added() {
		if a.task.DeploymentID != dep.ID || a.task.Spec == nil || a.task.Product != "crafter" || a.task.Environment != "testing" {
			t.Errorf("task %+v", a.task)
		}
	}
	sameLines(t, "steps", stepsText(got), []string{
		"1 prepare prepare a/api done", "2 prepare prepare a/web done", "3 prepare prepare b/web done",
		"4 release release a/api done", "5 release release a/web done", "6 release release b/web done",
	})
	for _, s := range got.Steps {
		if s.Started == nil || s.Finished == nil {
			t.Errorf("step %d without times", s.Seq)
		}
	}
	if got.Status != "applied" || got.Stage != "release" || got.Revision != 1 || got.Finished == nil || got.Error != "" {
		t.Errorf("%+v", got)
	}
	f.checkApplied(dep.ID, plan, target(actions))
}

// checkApplied checks what deployment 1 of the plan left: the revision,
// the plan, the log, Done.
func (f *fixture) checkApplied(id, plan int64, want *state.State) {
	t := f.t
	t.Helper()
	desired, err := f.st.Desired("crafter", "testing")
	if err != nil || desired == nil || desired.Number != 1 || desired.DeploymentID != id || desired.Source != "release 7" ||
		desired.By != "alice" || desired.ContentHash != want.ContentHash() {
		t.Fatalf("desired %+v %v", desired, err)
	}
	if p, _ := f.st.Plan(plan); p.Status != "applied" || p.DeploymentID != id {
		t.Errorf("plan %+v", p)
	}
	log := f.logText(id)
	for _, want := range []string{"a|api|step 1 prepare api on a: started", "a|api|step 1 prepare api on a: done",
		"b|web|step 6 release web on b: done"} {
		if !slices.Contains(log, want) {
			t.Errorf("log lacks %q: %q", want, log)
		}
	}
	if log[len(log)-1] != "||deployment 1 applied" {
		t.Errorf("last line %q", log[len(log)-1])
	}
	select {
	case <-f.d.Done(id):
	default:
		t.Error("Done of a finished deployment is not closed")
	}
}

func TestPrepareFailureChangesNothing(t *testing.T) {
	f := newFixture(t)
	f.run.answer(key{"prepare", "b", "web", ""}, api.TaskResult{OK: false, Error: "pull failed"})
	f.run.block(key{"prepare", "a", "api", ""})
	plan := f.plan(0, create("a", "api", "1"), create("a", "web", "1"), create("b", "web", "1"))
	dep, err := f.d.Start(plan, "alice")
	if err != nil {
		t.Fatal(err)
	}
	f.run.awaitWaiting(t, key{"prepare", "a", "api", ""})
	eventually(t, func() bool {
		d, _ := f.st.Deployment(dep.ID)
		return d.Steps[2].Status == "failed"
	})
	if d, _ := f.st.Deployment(dep.ID); d.Status != "running" {
		t.Fatalf("the deployment ended while a prepare ran: %+v", d)
	}
	f.run.unblock(key{"prepare", "a", "api", ""})
	got := f.finish(f.d, dep.ID)
	if got.Status != "failed" || got.Stage != "prepare" || got.Revision != 0 || got.Error != "pull failed" {
		t.Errorf("%+v", got)
	}
	steps := stepsText(got)
	if steps[0] != "1 prepare prepare a/api done" || steps[2] != "3 prepare prepare b/web failed: pull failed" ||
		(steps[1] != "2 prepare prepare a/web skipped" && steps[1] != "2 prepare prepare a/web done") {
		t.Errorf("prepare steps %q", steps[:3])
	}
	sameLines(t, "release steps", steps[3:], []string{
		"4 release release a/api skipped", "5 release release a/web skipped", "6 release release b/web skipped"})
	for _, k := range f.run.keys() {
		if strings.HasPrefix(k, "release") {
			t.Errorf("a release ran: %s", k)
		}
	}
	if desired, _ := f.st.Desired("crafter", "testing"); desired != nil {
		t.Errorf("a revision was recorded: %+v", desired)
	}
	if s := f.planStatus(plan); s != "failed" {
		t.Errorf("plan %s", s)
	}
	log := f.logText(dep.ID)
	if !slices.Contains(log, "b|web|step 3 prepare web on b: failed: pull failed") || log[len(log)-1] != "||deployment 1 failed in prepare: pull failed" {
		t.Errorf("log %q", log)
	}
}

// eventually polls cond: for what no channel tells.
func eventually(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("the condition never held")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestReleaseFailureStops(t *testing.T) {
	f := newFixture(t)
	f.run.answer(key{"release", "a", "web", ""}, api.TaskResult{OK: false, Error: "health check failed", Serves: "previous"})
	plan := f.plan(0, create("a", "api", "1"), create("a", "web", "1"), create("b", "web", "1"))
	dep, err := f.d.Start(plan, "alice")
	if err != nil {
		t.Fatal(err)
	}
	got := f.finish(f.d, dep.ID)
	sameLines(t, "releases", f.run.keys()[3:], []string{"release a/api", "release a/web"})
	sameLines(t, "release steps", stepsText(got)[3:], []string{
		"4 release release a/api done", "5 release release a/web failed: health check failed serves previous",
		"6 release release b/web skipped"})
	if got.Status != "failed" || got.Stage != "release" || got.Revision != 1 || got.Error != "health check failed" {
		t.Errorf("%+v", got)
	}
	if desired, _ := f.st.Desired("crafter", "testing"); desired == nil || desired.Number != 1 {
		t.Errorf("the revision was not recorded: %+v", desired)
	}
	if s := f.planStatus(plan); s != "failed" {
		t.Errorf("plan %s", s)
	}
	log := f.logText(dep.ID)
	if log[len(log)-1] != "||deployment 1 failed in release: health check failed" {
		t.Errorf("log %q", log)
	}
}

func TestFailedReleaseKeepsServes(t *testing.T) {
	f := newFixture(t)
	f.run.answer(key{"release", "a", "api", ""}, api.TaskResult{OK: false, Error: "2 of 3 replicas started", Serves: "mixed"})
	dep, err := f.d.Start(f.plan(0, create("a", "api", "1")), "alice")
	if err != nil {
		t.Fatal(err)
	}
	got := f.finish(f.d, dep.ID)
	if s := got.Steps[1]; s.Status != "failed" || s.Serves != "mixed" || s.Error != "2 of 3 replicas started" {
		t.Errorf("%+v", s)
	}
}

func TestRunnerErrorsFailTheStep(t *testing.T) {
	f := newFixture(t)
	f.run.addErr["b"] = errors.New("agent b is offline")
	dep, err := f.d.Start(f.plan(0, create("a", "api", "1"), create("b", "api", "1")), "alice")
	if err != nil {
		t.Fatal(err)
	}
	got := f.finish(f.d, dep.ID)
	if s := got.Steps[1]; s.Status != "failed" || s.Error != "agent b is offline" {
		t.Errorf("%+v", s)
	}
	f2 := newFixture(t)
	f2.run.answer(key{"release", "a", "api", ""}, api.TaskResult{OK: false, Error: "agent a went offline"})
	dep, err = f2.d.Start(f2.plan(0, create("a", "api", "1")), "alice")
	if err != nil {
		t.Fatal(err)
	}
	got = f2.finish(f2.d, dep.ID)
	if s := got.Steps[1]; s.Status != "failed" || s.Error != "agent a went offline" || got.Stage != "release" {
		t.Errorf("%+v", got)
	}
}

// TestAStoreErrorOfWaitDoesNotFailTheStep: Wait failing with an error of
// the store is the store's failure, not the step's: the step's task is
// waited for again and the deployment is applied.
func TestAStoreErrorOfWaitDoesNotFailTheStep(t *testing.T) {
	f := newFixture(t)
	k := key{"release", "a", "api", ""}
	f.run.errs[k], f.run.errOnce[k] = fmt.Errorf("finish task 2: %w", errFlaky), true
	dep, err := f.d.Start(f.plan(0, create("a", "api", "1")), "alice")
	if err != nil {
		t.Fatal(err)
	}
	got := f.finish(f.d, dep.ID)
	if got.Status != "applied" {
		t.Errorf("%+v", got)
	}
	sameLines(t, "tasks", f.run.keys(), []string{"prepare a/api", "release a/api"})
}

// TestStoreFailuresAreRetried: writes and reads of the store fail here and
// there; the deployment is continued from what is stored and ends applied,
// every task queued once and the revision recorded once.
func TestStoreFailuresAreRetried(t *testing.T) {
	f := newFixture(t)
	f.flaky.failOn("SetStep", 2, 5, 9)
	f.flaky.failOn("AppendLog", 3)
	f.flaky.failOn("AddRevision", 1)
	f.flaky.failOn("UpdateDeployment", 1)
	f.flaky.failOn("FinishDeployment", 1)
	f.flaky.failOn("Deployment", 1) // the first reload
	actions := []api.Action{create("a", "api", "1"), create("a", "web", "1"), create("b", "web", "1")}
	plan := f.plan(0, actions...)
	dep, err := f.d.Start(plan, "alice")
	if err != nil {
		t.Fatal(err)
	}
	got := f.finish(f.d, dep.ID)
	if got.Status != "applied" || got.Revision != 1 {
		t.Fatalf("%+v", got)
	}
	keys := f.run.keys()
	slices.Sort(keys)
	sameLines(t, "tasks", keys, []string{"prepare a/api", "prepare a/web", "prepare b/web", "release a/api", "release a/web", "release b/web"})
	if revs, _ := f.st.Revisions("crafter", "testing", 0); len(revs) != 1 {
		t.Errorf("%d revisions", len(revs))
	}
	desired, err := f.st.Desired("crafter", "testing")
	if err != nil || desired == nil || desired.DeploymentID != dep.ID || desired.ContentHash != target(actions).ContentHash() {
		t.Errorf("desired %+v %v", desired, err)
	}
	if s := f.planStatus(plan); s != "applied" {
		t.Errorf("plan %s", s)
	}
	// A line whose write failed is not written again; the closing line may
	// be written twice (a failed FinishDeployment after it).
	if log := f.logText(dep.ID); log[len(log)-1] != "||deployment 1 applied" {
		t.Errorf("log %q", log)
	}
}

// TestADeploymentIsDrivenWhileTheStoreIsDown: while the store fails, the
// deployment stays the deployer's own (Resume does not start it twice) and
// it ends when the store answers again.
func TestADeploymentIsDrivenWhileTheStoreIsDown(t *testing.T) {
	f := newFixture(t)
	f.flaky.setDown("FinishDeployment", true)
	dep, err := f.d.Start(f.plan(0, create("a", "api", "1")), "alice")
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool {
		f.flaky.mu.Lock()
		defer f.flaky.mu.Unlock()
		return f.flaky.calls["FinishDeployment"] >= 3
	})
	if err := f.d.Resume(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-f.d.Done(dep.ID):
		t.Fatal("Done is closed while the deployment cannot end")
	default:
	}
	f.flaky.setDown("FinishDeployment", false)
	if got := f.finish(f.d, dep.ID); got.Status != "applied" {
		t.Errorf("%+v", got)
	}
	sameLines(t, "tasks", f.run.keys(), []string{"prepare a/api", "release a/api"})
	if n := strings.Count(strings.Join(f.logText(dep.ID), "\n"), "release api on a: done"); n != 1 {
		t.Errorf("the release ran %d times: %q", n, f.logText(dep.ID))
	}
}

// TestAPlanWithoutATargetFails: such a deployment ends failed in prepare
// and runs nothing.
// syncBuffer is a buffer for a log written from several goroutines.
type syncBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestStoreRetryBacksOffAcrossCycles: while the store can be read but not
// written, every cycle of the deployment fails before it gets further; the
// wait doubles from one cycle to the next, the ERROR and the INFO are
// logged once per outage, and the count starts again after progress.
func TestStoreRetryBacksOffAcrossCycles(t *testing.T) {
	f := newFixture(t)
	logs := &syncBuffer{}
	f.d.log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	var (
		mu    sync.Mutex
		waits []time.Duration
	)
	f.d.sleep = func(w time.Duration) bool {
		mu.Lock()
		waits = append(waits, w)
		mu.Unlock()
		return f.d.ctx.Err() == nil
	}
	// The first outage: three writes fail, three cycles in a row. Then three
	// writes pass (step 1 started, its task stored) and the second outage
	// fails two (step 1 done, then the task of the running step stored
	// again).
	f.flaky.scriptWrites("xxx...xx")
	dep, err := f.d.Start(f.plan(0, create("a", "api", "1")), "alice")
	if err != nil {
		t.Fatal(err)
	}
	got := f.finish(f.d, dep.ID)
	if got.Status != "applied" || got.Revision != 1 {
		t.Fatalf("%+v", got)
	}
	sameLines(t, "tasks", f.run.keys(), []string{"prepare a/api", "release a/api"})
	m := f.d.retryMin
	mu.Lock()
	if !slices.Equal(waits, []time.Duration{m, 2 * m, 4 * m, m, 2 * m}) {
		t.Errorf("waits %v, want 1, 2, 4, then 1, 2 times %v", waits, m)
	}
	mu.Unlock()
	text := logs.String()
	for _, msg := range []string{
		"the store failed; the deployment is continued when the store answers again",
		"the store answers again; the deployment continues",
	} {
		if n := strings.Count(text, msg); n != 2 {
			t.Errorf("%q logged %d times, want once per outage (2):\n%s", msg, n, text)
		}
	}
	errAt := strings.Index(text, "level=ERROR msg=\"the store failed")
	infoAt := strings.Index(text, "level=INFO msg=\"the store answers again")
	if errAt < 0 || infoAt < errAt {
		t.Errorf("the ERROR and then the INFO:\n%s", text)
	}
}

// TestStalePlansAfterARetriedRevision: the revision was recorded but the
// plans could not be made stale; the next cycle finds the revision
// recorded and still makes the pair's other ready plans stale.
func TestStalePlansAfterARetriedRevision(t *testing.T) {
	f := newFixture(t)
	f.flaky.failOn("StalePlans", 1)
	plan := f.plan(0, create("a", "api", "1"))
	other := f.plan(0, create("a", "api", "2"))
	dep, err := f.d.Start(plan, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if got := f.finish(f.d, dep.ID); got.Status != "applied" || got.Revision != 1 {
		t.Fatalf("%+v", got)
	}
	if revs, _ := f.st.Revisions("crafter", "testing", 0); len(revs) != 1 {
		t.Errorf("%d revisions", len(revs))
	}
	if s := f.planStatus(other); s != "stale" {
		t.Errorf("the other plan is %s, want stale", s)
	}
}

func TestAPlanWithoutATargetFails(t *testing.T) {
	f := newFixture(t)
	id, err := f.st.AddPlan(&api.Plan{Product: "crafter", Environment: "testing", Source: "release 7", Status: "ready",
		Actions: []api.Action{create("a", "api", "1")}, By: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	dep, err := f.d.Start(id, "alice")
	if err != nil {
		t.Fatal(err)
	}
	got := f.finish(f.d, dep.ID)
	if got.Status != "failed" || got.Stage != "prepare" || got.Error != "the plan has no target" || len(f.run.added()) != 0 {
		t.Errorf("%+v %q", got, f.run.keys())
	}
}

// TestDoneWhenTheStoreFails: Done of a deployment this deployer does not
// run, when the store cannot be read, is not closed: a long poll of the
// log then waits its time instead of spinning.
func TestDoneWhenTheStoreFails(t *testing.T) {
	f := newFixture(t)
	d := f.startStored(f.plan(0, create("a", "api", "1")))
	f.flaky.setDown("Deployment", true)
	select {
	case <-f.d.Done(d.ID):
		t.Fatal("Done is closed although the deployment may run")
	default:
	}
	f.flaky.setDown("Deployment", false)
	select {
	case <-f.d.Done(d.ID + 100):
	default:
		t.Error("Done of an unknown deployment is not closed")
	}
}

func TestRemoveStepsComeLast(t *testing.T) {
	f := newFixture(t)
	plan := f.plan(0, remove("a", "old", "1"), create("a", "zeta", "2"), update("a", "api", "1", "2"), remove("b", "aaa", "4"),
		none("b", "keep", "1"))
	dep, err := f.d.Start(plan, "alice")
	if err != nil {
		t.Fatal(err)
	}
	got := f.finish(f.d, dep.ID)
	sameLines(t, "steps", stepsText(got), []string{
		"1 prepare prepare a/api done", "2 prepare prepare a/zeta done",
		"3 release release a/api done", "4 release release a/zeta done", "5 release remove a/old done", "6 release remove b/aaa done",
	})
	sameLines(t, "tasks", f.run.keys(), []string{"prepare a/api", "prepare a/zeta", "release a/api", "release a/zeta",
		"remove a/old", "remove b/aaa"})
	for _, a := range f.run.added() {
		if a.task.Kind == "remove" && (a.task.Spec == nil || a.task.Spec.Artifact.Version != map[string]string{"old": "1", "aaa": "4"}[a.task.Service]) {
			t.Errorf("a remove carries the service as it is: %+v", a.task)
		}
	}
	if got.Status != "applied" {
		t.Errorf("%+v", got)
	}
}

func TestApplyNotReady(t *testing.T) {
	f := newFixture(t)
	id, err := f.st.AddPlan(&api.Plan{Product: "crafter", Environment: "testing", Status: "failed", By: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.d.Start(id, "alice")
	if !errors.Is(err, ErrNotReady) || err.Error() != "plan 1 is failed: only a ready plan can be applied" {
		t.Errorf("err=%v", err)
	}
	if _, err := f.d.Start(99, "alice"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown plan: %v", err)
	}
	if all, _ := f.st.Deployments("", "", 0); len(all) != 0 {
		t.Errorf("%+v", all)
	}
}

func TestApplyStale(t *testing.T) {
	f := newFixture(t)
	plan := f.plan(0, create("a", "api", "1"))
	if _, err := f.st.AddRevision(target([]api.Action{create("a", "api", "0")}), "manual", "bob", 0); err != nil {
		t.Fatal(err)
	}
	_, err := f.d.Start(plan, "alice")
	if !errors.Is(err, ErrStale) || err.Error() != "the environment changed since this plan was built; build a new plan" {
		t.Errorf("err=%v", err)
	}
	if s := f.planStatus(plan); s != "stale" {
		t.Errorf("plan %s", s)
	}
	if all, _ := f.st.Deployments("", "", 0); len(all) != 0 {
		t.Errorf("%+v", all)
	}
}

func TestApplyConcurrentIsRefused(t *testing.T) {
	f := newFixture(t)
	f.run.block(key{"prepare", "a", "api", ""})
	p1, p2 := f.plan(0, create("a", "api", "1")), f.plan(0, create("a", "api", "2"))
	var wg sync.WaitGroup
	errs := make([]error, 2)
	deps := make([]*api.Deployment, 2)
	for i, p := range []int64{p1, p2} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			deps[i], errs[i] = f.d.Start(p, "alice")
		}()
	}
	wg.Wait()
	ok := 0
	for i, err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, store.ErrBusy):
			if err.Error() != fmt.Sprintf("deployment %d is running for crafter/testing", deps[1-i].ID) {
				t.Errorf("busy text %q", err)
			}
		case errors.Is(err, ErrStale):
		default:
			t.Errorf("err=%v", err)
		}
	}
	if running, _ := f.st.RunningDeployments(); ok != 1 || len(running) != 1 {
		t.Fatalf("%d started, %d running", ok, len(running))
	}
	f.run.unblock(key{"prepare", "a", "api", ""})
	for _, d := range deps {
		if d != nil {
			f.finish(f.d, d.ID)
		}
	}
}

// TestStartRacesACancel: a plan cancelled while it is applied is either
// applied or cancelled, never a cancelled plan with a deployment.
func TestStartRacesACancel(t *testing.T) {
	f := newFixture(t)
	for range 10 {
		base := 0
		if d, _ := f.st.Desired("crafter", "testing"); d != nil {
			base = d.Number
		}
		plan := f.plan(base, create("a", "api", fmt.Sprint(base+1)))
		var wg sync.WaitGroup
		var dep *api.Deployment
		var startErr, cancelErr error
		wg.Add(2)
		go func() { defer wg.Done(); dep, startErr = f.d.Start(plan, "alice") }()
		go func() { defer wg.Done(); cancelErr = f.st.MovePlan(plan, "ready", "cancelled", 0) }()
		wg.Wait()
		if (startErr == nil) == (cancelErr == nil) {
			t.Fatalf("start %v, cancel %v", startErr, cancelErr)
		}
		p, _ := f.st.Plan(plan)
		if cancelErr == nil {
			if !errors.Is(startErr, ErrNotReady) || p.Status != "cancelled" || p.DeploymentID != 0 {
				t.Fatalf("%v %+v", startErr, p)
			}
			continue
		}
		if got := f.finish(f.d, dep.ID); got.Status != "applied" {
			t.Fatalf("%+v", got)
		}
	}
	for _, d := range mustDeployments(t, f.st) {
		if p, _ := f.st.Plan(d.PlanID); p.Status == "cancelled" {
			t.Errorf("deployment %d applies cancelled plan %d", d.ID, p.ID)
		}
	}
}

func mustDeployments(t *testing.T, st *store.Store) []api.Deployment {
	t.Helper()
	all, err := st.Deployments("", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	return all
}

func TestRetryTargetEqualToDesiredAddsNoRevision(t *testing.T) {
	f := newFixture(t)
	api1 := create("a", "api", "2")
	if _, err := f.st.AddRevision(target([]api.Action{api1}), "release 7", "bob", 0); err != nil {
		t.Fatal(err)
	}
	retry := update("a", "api", "2", "2")
	retry.Fields = []string{"health"}
	dep, err := f.d.Start(f.plan(1, retry), "alice")
	if err != nil {
		t.Fatal(err)
	}
	got := f.finish(f.d, dep.ID)
	revs, _ := f.st.Revisions("crafter", "testing", 0)
	if got.Status != "applied" || got.Revision != 1 || len(revs) != 1 {
		t.Errorf("%+v, %d revisions", got, len(revs))
	}
}

func TestStepTimeout(t *testing.T) {
	f := newFixture(t)
	a := create("a", "api", "1")
	a.ReleaseTimeoutMS = 5000
	dep, err := f.d.Start(f.plan(0, a, create("a", "web", "1")), "alice")
	if err != nil {
		t.Fatal(err)
	}
	f.finish(f.d, dep.ID)
	want := map[string]int64{"prepare a/api": 600000, "prepare a/web": 600000, "release a/api": 5000, "release a/web": 600000}
	for _, x := range f.run.added() {
		k := key{x.task.Kind, x.agent, x.task.Service, x.task.Slot}.String()
		if x.task.TimeoutMS != want[k] {
			t.Errorf("%s: timeout %d, want %d", k, x.task.TimeoutMS, want[k])
		}
	}
}

func TestNoResultWithinTheTimeout(t *testing.T) {
	f := newFixture(t)
	f.d.grace = 20 * time.Millisecond
	f.run.block(key{"release", "a", "api", ""})
	a := create("a", "api", "1")
	a.ReleaseTimeoutMS = 1
	dep, err := f.d.Start(f.plan(0, a), "alice")
	if err != nil {
		t.Fatal(err)
	}
	got := f.finish(f.d, dep.ID)
	if s := got.Steps[1]; s.Status != "failed" || s.Error != "no result from agent a within 21ms" {
		t.Errorf("%+v", s)
	}
	if got.Status != "failed" || got.Stage != "release" {
		t.Errorf("%+v", got)
	}
}

func TestPlanOfNoneActionsRecordsTheRevision(t *testing.T) {
	f := newFixture(t)
	dep, err := f.d.Start(f.plan(0, none("a", "api", "1")), "alice")
	if err != nil {
		t.Fatal(err)
	}
	got := f.finish(f.d, dep.ID)
	if got.Status != "applied" || len(got.Steps) != 0 || got.Revision != 1 || len(f.run.added()) != 0 {
		t.Errorf("%+v, %d tasks", got, len(f.run.added()))
	}
	if desired, _ := f.st.Desired("crafter", "testing"); desired == nil || desired.Number != 1 {
		t.Errorf("%+v", desired)
	}
}

// TestDeployerResumesAfterRestart: the master stops while step 3 waits;
// nothing changes; a new deployer resumes: steps 1-2 are not run again,
// step 3 is waited for (not queued again), the revision is recorded once.
func TestDeployerResumesAfterRestart(t *testing.T) {
	f := newFixture(t)
	rel := key{"release", "a", "api", ""}
	f.run.block(rel)
	plan := f.plan(0, create("a", "api", "1"), create("a", "web", "1"))
	dep, err := f.d.Start(plan, "alice")
	if err != nil {
		t.Fatal(err)
	}
	f.run.awaitWaiting(t, rel)
	first := f.d
	f.cancel()
	first.Wait()
	mid, _ := f.st.Deployment(dep.ID)
	sameLines(t, "steps after the stop", stepsText(mid), []string{
		"1 prepare prepare a/api done", "2 prepare prepare a/web done", "3 release release a/api running", "4 release release a/web pending"})
	if task, _ := f.st.StepTask(dep.ID, 3); mid.Status != "running" || mid.Stage != "release" || mid.Revision != 1 || task == 0 {
		t.Errorf("%+v task %d", mid, task)
	}
	if s := f.planStatus(plan); s != "applying" {
		t.Errorf("plan %s", s)
	}
	f.run.unblock(rel)
	second := f.deployer()
	if err := second.Resume(); err != nil {
		t.Fatal(err)
	}
	got := f.finish(second, dep.ID)
	if got.Status != "applied" {
		t.Errorf("%+v", got)
	}
	sameLines(t, "tasks", f.run.keys(), []string{"prepare a/api", "prepare a/web", "release a/api", "release a/web"})
	if revs, _ := f.st.Revisions("crafter", "testing", 0); len(revs) != 1 {
		t.Errorf("%d revisions", len(revs))
	}
	if s := f.planStatus(plan); s != "applied" {
		t.Errorf("plan %s", s)
	}
}

// TestResumeDuringPrepare: stopped during the prepare stage, the resumed
// deployment records the revision once.
func TestResumeDuringPrepare(t *testing.T) {
	f := newFixture(t)
	prep := key{"prepare", "b", "api", ""}
	f.run.block(prep)
	dep, err := f.d.Start(f.plan(0, create("a", "api", "1"), create("b", "api", "1")), "alice")
	if err != nil {
		t.Fatal(err)
	}
	f.run.awaitWaiting(t, prep)
	first := f.d
	f.cancel()
	first.Wait()
	if desired, _ := f.st.Desired("crafter", "testing"); desired != nil {
		t.Fatalf("recorded before the prepare stage ended: %+v", desired)
	}
	f.run.unblock(prep)
	second := f.deployer()
	if err := second.Resume(); err != nil {
		t.Fatal(err)
	}
	if got := f.finish(second, dep.ID); got.Status != "applied" || got.Revision != 1 {
		t.Errorf("%+v", got)
	}
	if n := len(f.run.added()); n != 4 {
		t.Errorf("%d tasks: %q", n, f.run.keys())
	}
}

// startStored stores a running deployment of the plan as Start would,
// without running it.
func (f *fixture) startStored(planID int64) *api.Deployment {
	f.t.Helper()
	p, err := f.st.Plan(planID)
	if err != nil {
		f.t.Fatal(err)
	}
	d := &api.Deployment{PlanID: planID, Status: "running", Stage: "prepare", Started: t0, By: "alice", Steps: buildSteps(p)}
	if _, err := f.st.StartDeployment(d); err != nil {
		f.t.Fatal(err)
	}
	return d
}

func TestDeployerFailsStepWhoseTaskWasLost(t *testing.T) {
	f := newFixture(t)
	d := f.startStored(f.plan(0, create("a", "api", "1")))
	step := d.Steps[0]
	step.Status = "running"
	if err := f.st.SetStep(d.ID, step, 999); err != nil {
		t.Fatal(err)
	}
	second := f.deployer()
	if err := second.Resume(); err != nil {
		t.Fatal(err)
	}
	got := f.finish(second, d.ID)
	sameLines(t, "steps", stepsText(got), []string{
		"1 prepare prepare a/api failed: the task was lost in a restart", "2 release release a/api skipped"})
	if got.Status != "failed" || got.Stage != "prepare" || len(f.run.added()) != 0 {
		t.Errorf("%+v %q", got, f.run.keys())
	}
}

func TestResumeAdoptsATaskWithoutID(t *testing.T) {
	f := newFixture(t)
	d := f.startStored(f.plan(0, create("a", "api", "1")))
	step := d.Steps[0]
	step.Status = "running"
	if err := f.st.SetStep(d.ID, step, 0); err != nil {
		t.Fatal(err)
	}
	// The master died between queuing the task and storing its id.
	tid, err := f.st.AddTask("a", api.Task{Kind: "prepare", Product: "crafter", Environment: "testing", Service: "api",
		Spec: spec("api", "1"), DeploymentID: d.ID})
	if err != nil {
		t.Fatal(err)
	}
	second := f.deployer()
	if err := second.Resume(); err != nil {
		t.Fatal(err)
	}
	got := f.finish(second, d.ID)
	sameLines(t, "tasks", f.run.keys(), []string{"release a/api"})
	if held, _ := f.st.StepTask(d.ID, 1); held != tid || got.Status != "applied" {
		t.Errorf("step 1 holds task %d, want %d; %+v", held, tid, got)
	}
}

func TestResumeAdoptsTheTaskOfItsOwnSlot(t *testing.T) {
	f := newFixture(t)
	d := f.startStored(f.plan(0, slotAction("a", state.Create, "", "8"), slotAction("a", state.Create, "", "7")))
	// The master died between queuing the tasks of both prepare steps and
	// storing their ids; the newest task is the one of the second step.
	tids := map[string]int64{}
	for _, i := range []int{0, 1} {
		step := d.Steps[i]
		step.Status = "running"
		if err := f.st.SetStep(d.ID, step, 0); err != nil {
			t.Fatal(err)
		}
	}
	for _, i := range []int{0, 1} {
		step := d.Steps[i]
		tid, err := f.st.AddTask("a", api.Task{Kind: "prepare", Product: "crafter", Environment: "testing", Service: "static",
			Slot: step.Slot, Spec: slotSpec(step.Slot), DeploymentID: d.ID})
		if err != nil {
			t.Fatal(err)
		}
		tids[step.Slot] = tid
	}
	second := f.deployer()
	if err := second.Resume(); err != nil {
		t.Fatal(err)
	}
	got := f.finish(second, d.ID)
	if got.Status != "applied" {
		t.Fatalf("%+v", got)
	}
	sameLines(t, "tasks", f.run.keys(), []string{"release a/static@8", "release a/static@7"})
	for _, i := range []int{0, 1} {
		st := got.Steps[i]
		if held, _ := f.st.StepTask(d.ID, st.Seq); st.Kind != "prepare" || held != tids[st.Slot] {
			t.Errorf("step %d (%s %s) holds task %d, want %d", st.Seq, st.Kind, st.Slot, held, tids[st.Slot])
		}
	}
}

func TestResumeQueuesAStepWithoutATask(t *testing.T) {
	f := newFixture(t)
	d := f.startStored(f.plan(0, create("a", "api", "1")))
	step := d.Steps[0]
	step.Status = "running"
	if err := f.st.SetStep(d.ID, step, 0); err != nil {
		t.Fatal(err)
	}
	second := f.deployer()
	if err := second.Resume(); err != nil {
		t.Fatal(err)
	}
	got := f.finish(second, d.ID)
	sameLines(t, "tasks", f.run.keys(), []string{"prepare a/api", "release a/api"})
	if got.Status != "applied" {
		t.Errorf("%+v", got)
	}
}

func TestStartAfterTheEndRefuses(t *testing.T) {
	f := newFixture(t)
	plan := f.plan(0, create("a", "api", "1"))
	f.cancel()
	if _, err := f.d.Start(plan, "alice"); err == nil || err.Error() != "the master is stopping" {
		t.Errorf("err=%v", err)
	}
	if s := f.planStatus(plan); s != "ready" {
		t.Errorf("plan %s", s)
	}
}

func TestTasksCarryTheSecretRefs(t *testing.T) {
	f := newFixture(t)
	f.d.WithSecretsPath("apps/{product}/{environment}/{service}/{name}")
	a := create("a", "api", "1")
	a.To.Secrets = state.Secrets{"db_password": 3, "api_key": 1}
	dep, err := f.d.Start(f.plan(0, a, create("a", "web", "1")), "alice")
	if err != nil {
		t.Fatal(err)
	}
	f.finish(f.d, dep.ID)
	want := []api.SecretRef{
		{Name: "api_key", Path: "apps/crafter/testing/api/api_key", Version: 1},
		{Name: "db_password", Path: "apps/crafter/testing/api/db_password", Version: 3},
	}
	n := 0
	for _, x := range f.run.added() {
		switch {
		case x.task.Service == "web" && x.task.Secrets != nil:
			t.Errorf("%s of web carries %v", x.task.Kind, x.task.Secrets)
		case x.task.Service == "api":
			n++
			if !slices.Equal(x.task.Secrets, want) {
				t.Errorf("%s of api carries %v", x.task.Kind, x.task.Secrets)
			}
		}
	}
	if n != 2 {
		t.Errorf("%d tasks of api", n)
	}
}

// TestRetriedStalePlansKeepsAPlanOnTheRecordedRevision: the plans could
// not be made stale after the revision was recorded; a plan built on that
// revision meanwhile is still good when the next cycle makes the others
// stale.
func TestRetriedStalePlansKeepsAPlanOnTheRecordedRevision(t *testing.T) {
	f := newFixture(t)
	f.flaky.failOn("StalePlans", 1)
	plan := f.plan(0, create("a", "api", "1"))
	older := f.plan(0, create("a", "api", "2"))
	onIt := f.plan(1, create("a", "api", "3"))
	dep, err := f.d.Start(plan, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if got := f.finish(f.d, dep.ID); got.Status != "applied" || got.Revision != 1 {
		t.Fatalf("%+v", got)
	}
	if s := f.planStatus(older); s != "stale" {
		t.Errorf("the older plan is %s, want stale", s)
	}
	if s := f.planStatus(onIt); s != "ready" {
		t.Errorf("the plan built on revision 1 is %s, want ready", s)
	}
}

// TestEqualDesiredOfAnotherDeploymentStalesNothing: when the desired
// revision has the target's content and another deployment recorded it,
// no revision is added and no plan is made stale.
func TestEqualDesiredOfAnotherDeploymentStalesNothing(t *testing.T) {
	f := newFixture(t)
	api1 := create("a", "api", "2")
	if _, err := f.st.AddRevision(target([]api.Action{api1}), "release 7", "bob", 0); err != nil {
		t.Fatal(err)
	}
	retry := update("a", "api", "2", "2")
	retry.Fields = []string{"health"}
	other := f.plan(1, update("a", "api", "2", "3"))
	dep, err := f.d.Start(f.plan(1, retry), "alice")
	if err != nil {
		t.Fatal(err)
	}
	if got := f.finish(f.d, dep.ID); got.Status != "applied" || got.Revision != 1 {
		t.Fatalf("%+v", got)
	}
	if n := f.flaky.count("StalePlans"); n != 0 {
		t.Errorf("StalePlans was called %d times", n)
	}
	if s := f.planStatus(other); s != "ready" {
		t.Errorf("the other plan is %s, want ready", s)
	}
}

// TestStartAutoRefusesHeld: automation's start is refused on a pair on
// hold; on a pair without hold it starts and sets no hold, whatever the
// plan.
func TestStartAutoRefusesHeld(t *testing.T) {
	f := newFixture(t)
	if err := f.st.SetHold("crafter", "testing", true, "alice", "r"); err != nil {
		t.Fatal(err)
	}
	plan := f.plan(0, create("a", "api", "1"))
	if _, err := f.d.StartAuto(plan, "automation"); !errors.Is(err, store.ErrHeld) {
		t.Fatalf("err=%v", err)
	}
	if s := f.planStatus(plan); s != "ready" {
		t.Errorf("plan %s", s)
	}
	if err := f.st.SetHold("crafter", "testing", false, "", ""); err != nil {
		t.Fatal(err)
	}
	dep, err := f.d.StartAuto(plan, "automation")
	if err != nil {
		t.Fatal(err)
	}
	if got := f.finish(f.d, dep.ID); got.Status != "applied" || got.By != "automation" || dep.HoldSet != nil {
		t.Errorf("%+v %+v", got, dep.HoldSet)
	}
	if es, _ := f.st.EnvState("crafter", "testing"); es.Hold {
		t.Errorf("hold set: %+v", es)
	}
}

// finished records the deployments the hook was called with.
type finished struct {
	mu   sync.Mutex
	deps []api.Deployment
	ch   chan struct{}
}

func newFinished() *finished { return &finished{ch: make(chan struct{}, 10)} }

func (h *finished) hook(d *api.Deployment) {
	h.mu.Lock()
	h.deps = append(h.deps, *d)
	h.mu.Unlock()
	h.ch <- struct{}{}
}

func (h *finished) list() []api.Deployment {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.deps)
}

// TestOnFinishOncePerDeployment: the hook is told of the end of every
// deployment once, with its status, also of a deployment resumed after a
// restart; a deployment interrupted by the end of the lifetime is not
// reported as finished.
func TestOnFinishOncePerDeployment(t *testing.T) {
	f := newFixture(t)
	h := newFinished()
	f.d.OnFinish(h.hook)
	f.run.answer(key{"release", "a", "api", ""}, api.TaskResult{Error: "boom"})
	dep, err := f.d.Start(f.plan(0, create("a", "api", "1")), "alice")
	if err != nil {
		t.Fatal(err)
	}
	f.finish(f.d, dep.ID)
	if got := h.list(); len(got) != 1 || got[0].ID != dep.ID || got[0].Status != "failed" || got[0].Product != "crafter" ||
		got[0].Environment != "testing" || got[0].PlanID != dep.PlanID {
		t.Fatalf("%+v", got)
	}

	rel := key{"release", "a", "web", ""}
	f.run.block(rel)
	dep2, err := f.d.Start(f.plan(1, create("a", "web", "1")), "alice")
	if err != nil {
		t.Fatal(err)
	}
	f.run.awaitWaiting(t, rel)
	first := f.d
	f.cancel()
	first.Wait()
	if got := h.list(); len(got) != 1 {
		t.Fatalf("an interrupted deployment was reported: %+v", got)
	}
	f.run.unblock(rel)
	second := f.deployer()
	second.OnFinish(h.hook)
	if err := second.Resume(); err != nil {
		t.Fatal(err)
	}
	f.finish(second, dep2.ID)
	got := h.list()
	if len(got) != 2 || got[1].ID != dep2.ID || got[1].Status != "applied" {
		t.Fatalf("%+v", got)
	}
}

// slotSpec is the spec of one version of the keep_versions service static,
// as an action carries it.
func slotSpec(version string) *state.Service {
	sp := spec("static", version)
	sp.Secrets = state.Secrets{"token": 2}
	return sp
}

func slotAction(agent string, act state.Action, from, to string) api.Action {
	a := api.Action{Agent: agent, Service: "static", Slot: state.SlotName(cmp.Or(to, from)), Action: act}
	if from != "" {
		a.From = slotSpec(from)
	}
	if to != "" {
		a.To = slotSpec(to)
	}
	return a
}

// slotPlan stores a ready plan of shop/prod for agents a and b (both
// registered) whose target is static at 8 with keep_versions 2, kept 7,
// and web; on each agent: static@8 create (on b: update), static@7
// update, static@5 remove, web update.
func (f *fixture) slotPlan() int64 {
	f.t.Helper()
	var actions []api.Action
	for _, agent := range []string{"a", "b"} {
		if err := f.st.UpsertAgent(api.Hello{Name: agent, Version: "0.3.0"}, t0); err != nil {
			f.t.Fatal(err)
		}
		first := slotAction(agent, state.Create, "", "8")
		if agent == "b" {
			first = slotAction(agent, state.Update, "8", "8")
		}
		actions = append(actions, first, slotAction(agent, state.Update, "7", "7"), slotAction(agent, state.Remove, "5", ""),
			update(agent, "web", "1", "2"))
	}
	static := *slotSpec("8")
	static.KeepVersions, static.Kept = 2, []state.Kept{{Version: "7"}}
	tgt := &state.State{Format: 1, Product: "shop", Environment: "prod",
		Services: map[string]state.Service{"static": static, "web": *spec("web", "2")}}
	p := &api.Plan{Product: "shop", Environment: "prod", Source: "release 8", Status: "ready", Target: tgt, Actions: actions, By: "alice"}
	id, err := f.st.AddPlan(p)
	if err != nil {
		f.t.Fatal(err)
	}
	return id
}

// slotReleaseOrder is the release stage of slotPlan.
var slotReleaseOrder = []string{
	"release a/static@8", "release b/static@8",
	"release a/static@7", "release a/web", "remove a/static@5",
	"release b/static@7", "release b/web", "remove b/static@5",
}

// unitSteps are the steps of a stage as "kind agent/unit".
func unitSteps(steps []api.Step, stage string) []string {
	var out []string
	for _, s := range steps {
		if s.Stage == stage {
			out = append(out, s.Kind+" "+s.Agent+"/"+state.UnitName(s.Service, s.Slot))
		}
	}
	return out
}

func TestCurrentVersionsOfKeepVersionsServicesGoFirst(t *testing.T) {
	f := newFixture(t)
	p, err := f.st.Plan(f.slotPlan())
	if err != nil {
		t.Fatal(err)
	}
	steps := buildSteps(p)
	sameLines(t, "release stage", unitSteps(steps, "release"), slotReleaseOrder)
	sameLines(t, "prepare stage", unitSteps(steps, "prepare"), []string{
		"prepare a/static@8", "prepare a/static@7", "prepare a/web", "prepare b/static@8", "prepare b/static@7", "prepare b/web"})
	for i, s := range steps {
		if s.Seq != i+1 || s.Status != "pending" {
			t.Errorf("step %d: %+v", i, s)
		}
	}
	p.Target = nil
	sameLines(t, "without a target", unitSteps(buildSteps(p), "release"), []string{
		"release a/static@8", "release a/static@7", "release a/web", "remove a/static@5",
		"release b/static@8", "release b/static@7", "release b/web", "remove b/static@5"})
}

// stepTask is the task queued for a step, by "kind agent/unit".
func (f *fixture) stepTask(name string) api.Task {
	f.t.Helper()
	for _, a := range f.run.added() {
		if k := (key{a.task.Kind, a.agent, a.task.Service, a.task.Slot}); k.String() == name {
			return a.task
		}
	}
	f.t.Fatalf("no task of %s in %q", name, f.run.keys())
	return api.Task{}
}

func TestStepsTasksAndLogLinesCarryTheSlot(t *testing.T) {
	f := newFixture(t)
	f.d.WithSecretsPath("apps/{product}/{environment}/{service}/{name}")
	dep, err := f.d.Start(f.slotPlan(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	got := f.finish(f.d, dep.ID)
	if got.Status != "applied" {
		t.Fatalf("%+v", got)
	}
	rel := f.stepTask("release a/static@8")
	if rel.Slot != "8" || rel.Spec == nil || rel.Spec.Artifact.Version != "8" ||
		!slices.Equal(rel.Secrets, []api.SecretRef{{Name: "token", Path: "apps/shop/prod/static/token", Version: 2}}) {
		t.Errorf("release a/static@8: %+v", rel)
	}
	if rm := f.stepTask("remove a/static@5"); rm.Slot != "5" || rm.Spec == nil || rm.Spec.Artifact.Version != "5" {
		t.Errorf("remove a/static@5: %+v", rm)
	}
	var step *api.Step
	for i, s := range got.Steps {
		if s.Kind == "release" && s.Agent == "a" && s.Service == "static" && s.Slot == "8" {
			step = &got.Steps[i]
		}
	}
	if step == nil || step.Seq != 7 {
		t.Fatalf("the step of release a/static@8: %+v", step)
	}
	rows, err := f.st.Log(dep.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	text := fmt.Sprintf("step %d release static@8 on a: started", step.Seq)
	found := false
	for _, r := range rows {
		if r.Text == text {
			found = true
			if r.Agent != "a" || r.Service != "static" || r.Slot != "8" {
				t.Errorf("line %+v", r)
			}
		}
	}
	if !found {
		t.Errorf("no line %q", text)
	}
}

func TestResumeAfterTheFirstPartRunsTheRest(t *testing.T) {
	f := newFixture(t)
	k := key{"release", "a", "static", "7"}
	f.run.block(k)
	dep, err := f.d.Start(f.slotPlan(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	f.run.awaitWaiting(t, k)
	first := f.d
	f.cancel()
	first.Wait()
	second := f.deployer()
	if err := second.Resume(); err != nil {
		t.Fatal(err)
	}
	f.run.unblock(k)
	got := f.finish(second, dep.ID)
	if got.Status != "applied" {
		t.Fatalf("%+v", got)
	}
	keys := f.run.keys()
	for _, name := range []string{"release a/static@8", "release b/static@8"} {
		if n := countOf(keys, name); n != 1 {
			t.Errorf("%s asked %d times: %q", name, n, keys)
		}
	}
	var released []string
	for _, k := range keys {
		if !strings.HasPrefix(k, "prepare ") {
			released = append(released, k)
		}
	}
	sameLines(t, "release tasks", released, slotReleaseOrder)
	sameLines(t, "release steps", unitSteps(got.Steps, "release"), slotReleaseOrder)
	for _, s := range got.Steps {
		if s.Status != "done" {
			t.Errorf("step %d %s", s.Seq, s.Status)
		}
	}
}

func countOf(list []string, s string) int {
	n := 0
	for _, x := range list {
		if x == s {
			n++
		}
	}
	return n
}

func TestADoneReleaseIsNotedForTheNextPlan(t *testing.T) {
	f := newFixture(t)
	dep, err := f.d.Start(f.slotPlan(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	if got := f.finish(f.d, dep.ID); got.Status != "applied" {
		t.Fatalf("%+v", got)
	}
	rows, err := f.st.AgentServices("shop", "prod")
	if err != nil {
		t.Fatal(err)
	}
	var row *api.ServiceStatus
	for i, x := range rows["a"] {
		if x.Service == "static" && x.Slot == "8" {
			row = &rows["a"][i]
		}
	}
	if row == nil || row.Released == nil || row.Released.Artifact.Version != "8" || row.Module != "docker" {
		t.Errorf("a: %+v", rows["a"])
	}

	g := newFixture(t)
	g.run.answer(key{"release", "a", "static", "8"}, api.TaskResult{Error: "health check failed"})
	dep, err = g.d.Start(g.slotPlan(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	if got := g.finish(g.d, dep.ID); got.Status != "failed" {
		t.Fatalf("%+v", got)
	}
	if rows, err := g.st.AgentServices("shop", "prod"); err != nil || len(rows) != 0 {
		t.Errorf("a failed release noted %+v %v", rows, err)
	}
}

// TestAFailedNoteIsRepeated: the store fails to note a release; the step
// stays running, its result is read again on the next cycle and the note
// made then; the task is not queued again.
func TestAFailedNoteIsRepeated(t *testing.T) {
	f := newFixture(t)
	f.flaky.failOn("NoteReleased", 1)
	dep, err := f.d.Start(f.slotPlan(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	if got := f.finish(f.d, dep.ID); got.Status != "applied" {
		t.Fatalf("%+v", got)
	}
	if n := countOf(f.run.keys(), "release a/static@8"); n != 1 {
		t.Errorf("release a/static@8 asked %d times", n)
	}
	if n := f.flaky.count("NoteReleased"); n != 7 {
		t.Errorf("%d notes, want 7: one per release and the repeated one", n)
	}
	rows, _ := f.st.AgentServices("shop", "prod")
	if len(rows["a"]) != 3 {
		t.Errorf("a: %+v", rows["a"])
	}
}

func TestGateBeforeStartOrResume(t *testing.T) {
	f := newFixture(t)
	id := f.plan(0, create("a", "web", "1"))
	f.d.WithGate(func(context.Context, *api.Plan) error { return errors.New("unverified") })
	for _, start := range []func(int64, string) (*api.Deployment, error){f.d.Start, f.d.StartAuto} {
		if _, err := start(id, "alice"); !errors.Is(err, ErrGate) {
			t.Fatalf("gate: %v", err)
		}
	}
	if runs, err := f.st.RunningDeployments(); err != nil || len(runs) != 0 {
		t.Fatalf("%v %v", runs, err)
	}
	p, err := f.st.Plan(id)
	if err != nil {
		t.Fatal(err)
	}
	dep := &api.Deployment{PlanID: id, Status: statusRunning, Stage: stagePrepare, Started: t0, Steps: buildSteps(p)}
	if _, err := f.st.StartAutomatic(dep); err != nil {
		t.Fatal(err)
	}
	if err := f.d.Resume(); err == nil {
		t.Fatal("resumed unverified plan")
	}
	if len(f.run.added()) != 0 {
		t.Fatal("queued work")
	}
}
