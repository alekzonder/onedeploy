package reconciler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/pkg/module"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/deployer"
	"github.com/alekzonder/onedeploy/internal/planner"
	"github.com/alekzonder/onedeploy/internal/release"
	"github.com/alekzonder/onedeploy/internal/secrets"
	"github.com/alekzonder/onedeploy/internal/server/config"
	"github.com/alekzonder/onedeploy/internal/state"
	"github.com/alekzonder/onedeploy/internal/store"
)

var t0 = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

// hosts is what the fake agents run: by agent, by unit (state.UnitName),
// the spec released last.
type hosts struct {
	st *store.Store
	mu sync.Mutex
	// run is by agent, by unit.
	run map[string]map[string]state.Service
	// busy agents do not answer the tasks of plans until their context ends.
	busy map[string]bool
	// failVersion makes the release of this version fail.
	failVersion string
	// failPrepare makes the prepare of this version fail.
	failPrepare string
	releases    int
	// duringRelease, when set, runs while a release task runs (outside
	// the lock).
	duringRelease func()
}

// drift makes the agent no longer run the service.
func (h *hosts) drift(agent, service string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.run[agent], service)
}

func (h *hosts) setBusy(agent string, busy bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.busy[agent] = busy
}

func (h *hosts) setFail(version string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.failVersion = version
}

func (h *hosts) version(agent, service string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.run[agent][service].Artifact.Version
}

// Run is the planner's TaskRunner: a check echoes the artifact, a status
// says what the host runs.
func (h *hosts) Run(ctx context.Context, agent string, t api.Task, _ func([]api.LogLine)) (api.TaskResult, error) {
	h.mu.Lock()
	busy := h.busy[agent]
	svc, present := h.run[agent][state.UnitName(t.Service, t.Slot)]
	h.mu.Unlock()
	if busy {
		<-ctx.Done()
		return api.TaskResult{}, ctx.Err()
	}
	switch t.Kind {
	case "check":
		a := t.Spec.Artifact
		return api.TaskResult{OK: true, Check: &module.CheckResponse{Artifact: &module.Artifact{Ref: a.Ref, Version: a.Version, Revision: a.Revision}}}, nil
	case "status":
		return api.TaskResult{OK: true, Status: &module.StatusResponse{Present: present, Converged: present && svc.SameRelease(*t.Spec)}}, nil
	}
	return api.TaskResult{}, fmt.Errorf("unexpected task %s", t.Kind)
}

// deployRunner is the deployer's Runner over the hosts.
type deployRunner struct{ h *hosts }

func (d deployRunner) Add(agent string, t api.Task) (int64, error) { return d.h.st.AddTask(agent, t) }

func (d deployRunner) Wait(_ context.Context, id int64, _ func([]api.LogLine)) (api.TaskResult, error) {
	row, err := d.h.st.Task(id)
	if err != nil {
		return api.TaskResult{}, err
	}
	t := row.Task
	res := api.TaskResult{OK: true, Changed: true}
	d.h.mu.Lock()
	during := d.h.duringRelease
	d.h.mu.Unlock()
	if t.Kind == "release" && during != nil {
		during()
	}
	unit := state.UnitName(t.Service, t.Slot)
	d.h.mu.Lock()
	switch {
	case t.Kind == "release" && t.Spec.Artifact.Version == d.h.failVersion:
		res = api.TaskResult{Error: "release failed as scripted"}
	case t.Kind == "prepare" && t.Spec.Artifact.Version == d.h.failPrepare:
		res = api.TaskResult{Error: "prepare failed as scripted"}
	case t.Kind == "release":
		d.h.releases++
		if d.h.run[row.Agent] == nil {
			d.h.run[row.Agent] = map[string]state.Service{}
		}
		d.h.run[row.Agent][unit] = *t.Spec
	case t.Kind == "remove":
		delete(d.h.run[row.Agent], unit)
	}
	var report []api.ServiceStatus
	for name, svc := range d.h.run[row.Agent] {
		service, slot, _ := strings.Cut(name, "@")
		report = append(report, api.ServiceStatus{Product: t.Product, Environment: t.Environment, Service: service,
			Slot: slot, Module: svc.Module, Released: &svc, At: t0})
	}
	d.h.mu.Unlock()
	if err := d.h.st.ReplaceAgentServices(row.Agent, report); err != nil {
		return api.TaskResult{}, err
	}
	if _, err := d.h.st.FinishTask(id, res); err != nil {
		return api.TaskResult{}, err
	}
	return res, nil
}

// countingDeployer counts the starts of automation.
type countingDeployer struct {
	d      *deployer.Deployer
	mu     sync.Mutex
	starts int
}

func (c *countingDeployer) StartAuto(planID int64, by string) (*api.Deployment, error) {
	c.mu.Lock()
	c.starts++
	c.mu.Unlock()
	return c.d.StartAuto(planID, by)
}

func (c *countingDeployer) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.starts
}

type world struct {
	t     *testing.T
	st    *store.Store
	cfg   *config.Config
	hosts *hosts
	pl    *planner.Planner
	dp    *deployer.Deployer
	cd    *countingDeployer
	r     *Reconciler

	mu       sync.Mutex
	online   map[string]bool
	events   []Event
	finished int // deployments whose end the hook was told
	baseline int // deployments a previous run of the world finished
	delays   []time.Duration
	retries  []func()
	tick     chan struct{}

	stop func()
	logs logBuffer // what the reconciler logs, at debug
}

// logBuffer is a log that tests read while the reconciler writes it.
type logBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

// count is how many lines hold every one of the parts.
func (l *logBuffer) count(parts ...string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for line := range strings.SplitSeq(l.b.String(), "\n") {
		all := line != ""
		for _, p := range parts {
			all = all && strings.Contains(line, p)
		}
		if all {
			n++
		}
	}
	return n
}

// envs is testing (auto) and production (approve, after testing) unless
// given.
func newWorld(t *testing.T, envs map[string]config.Environment) *world {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "onedeploy.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if envs == nil {
		envs = map[string]config.Environment{
			"testing":    {Deploy: config.DeployAuto},
			"production": {Deploy: config.DeployApprove, After: "testing"},
		}
	}
	cfg := &config.Config{CheckTimeout: time.Minute, Products: map[string]config.Product{"shop": {Environments: envs}}}
	w := &world{t: t, st: st, cfg: cfg, online: map[string]bool{}, tick: make(chan struct{}, 10000),
		hosts: &hosts{st: st, run: map[string]map[string]state.Service{}, busy: map[string]bool{}}}
	w.pl = planner.New(st, cfg, w.hosts, w.isOnline, func() time.Time { return t0 })
	for env := range envs {
		w.agent(env[:1], env, true)
	}
	w.start()
	w.settle()
	return w
}

// start makes and runs a deployer and a reconciler over the store, as a
// master that starts does.
func (w *world) start() {
	ctx, cancel := context.WithCancel(context.Background())
	log := slog.New(slog.NewTextHandler(&w.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	w.dp = deployer.New(ctx, w.st, deployRunner{w.hosts}, time.Minute, func() time.Time { return t0 }, log)
	w.cd = &countingDeployer{d: w.dp}
	w.r = New(w.st, w.cfg, w.pl, w.cd, w.fingerprint, w.notify, log)
	w.r.after = w.schedule
	// Run queues every pair when it starts, on its own goroutine: start
	// returns after each pair had that pass, so that no trigger of a test
	// meets the queueing of the start (it would add a pass of its own).
	var seenMu sync.Mutex
	seen := map[api.Pair]bool{}
	pairs, first := 0, make(chan struct{})
	for _, product := range w.cfg.Products {
		pairs += len(product.Environments)
	}
	w.r.passed = func(pair api.Pair) {
		seenMu.Lock()
		if !seen[pair] {
			seen[pair] = true
			if len(seen) == pairs {
				close(first)
			}
		}
		seenMu.Unlock()
		w.tick <- struct{}{}
	}
	w.dp.OnFinish(func(d *api.Deployment) {
		w.r.Finished(d)
		w.mu.Lock()
		w.finished++
		w.mu.Unlock()
		w.tick <- struct{}{}
	})
	done := make(chan struct{})
	go func() {
		w.r.Run(ctx)
		close(done)
	}()
	stopped := false
	w.stop = func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		<-done
		w.dp.Wait()
	}
	w.t.Cleanup(w.stop)
	select {
	case <-first:
	case <-time.After(20 * time.Second):
		w.t.Fatalf("the reconciler did not make its first passes")
	}
}

// restart stops the reconciler and the deployer and starts new ones on
// the same store.
func (w *world) restart() {
	w.settle()
	w.stop()
	all, err := w.st.Deployments("", "", 0)
	if err != nil {
		w.t.Fatal(err)
	}
	w.mu.Lock()
	w.finished, w.baseline = 0, len(all)
	w.mu.Unlock()
	w.start()
	w.settle()
}

func (w *world) isOnline(a api.Agent) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.online[a.Name]
}

func (w *world) setOnline(name string, online bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.online[name] = online
}

func (w *world) fingerprint(product, environment string) string {
	agents, err := w.st.Agents()
	if err != nil {
		w.t.Error(err)
	}
	var names []string
	for _, a := range agents {
		if !a.Disabled && slices.Contains(a.Serves, api.Pair{Product: product, Environment: environment}) && w.isOnline(a) {
			names = append(names, a.Name)
		}
	}
	return strings.Join(names, ",")
}

func (w *world) notify(e Event) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.events = append(w.events, e)
}

func (w *world) schedule(d time.Duration, f func()) func() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.delays = append(w.delays, d)
	w.retries = append(w.retries, f)
	return func() {}
}

// agent registers an agent serving shop/<env>.
func (w *world) agent(name, env string, online bool) {
	w.t.Helper()
	mod := module.Description{Protocol: 1, Name: "fake", Version: "1", ParamsSchema: json.RawMessage(`{"type":"object"}`), Slots: true}
	h := api.Hello{Name: name, Version: "test", Modules: []module.Description{mod}, Serves: []api.Pair{{Product: "shop", Environment: env}}}
	if err := w.st.UpsertAgent(h, t0); err != nil {
		w.t.Fatal(err)
	}
	w.setOnline(name, online)
}

const releaseDoc = `format: 1
product: shop
revision: 1111111111111111111111111111111111111111
created: 2026-12-03T09:00:00Z
spec:
  product: shop
  services:
    web:
      module: fake
      artifact: { ref: img/web }
      environments:
        testing: {}
        production: {}
%sartifacts:
  img/web: { version: "%s", revision: 1111111111111111111111111111111111111111 }
`

// release stores a release with web at the version and triggers the
// product, as the server does when it accepts one; it returns its number.
func (w *world) release(version string) int {
	return w.releaseDoc(fmt.Sprintf(releaseDoc, "", version))
}

func (w *world) releaseDoc(doc string) int {
	w.t.Helper()
	rel, err := release.Parse([]byte(doc))
	if err != nil {
		w.t.Fatal(err)
	}
	row, _, err := w.st.AddRelease(rel, []byte(doc), store.MadeByPush, "")
	if err != nil {
		w.t.Fatal(err)
	}
	w.r.TriggerProduct("shop")
	return row.Number
}

// quiet: no reconciliation queued or running, and every deployment
// started has been reported finished.
func (w *world) quiet() bool {
	running, err := w.st.RunningDeployments()
	if err != nil {
		w.t.Fatal(err)
	}
	w.mu.Lock()
	reported := w.finished
	w.mu.Unlock()
	all, err := w.st.Deployments("", "", 0)
	if err != nil {
		w.t.Fatal(err)
	}
	return w.r.idle() && len(running) == 0 && reported >= len(all)-w.before()
}

// before is how many deployments a previous run of the world finished.
func (w *world) before() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.baseline
}

// settle waits until the world is quiet.
func (w *world) settle() {
	w.t.Helper()
	deadline := time.NewTimer(20 * time.Second)
	defer deadline.Stop()
	for !w.quiet() {
		select {
		case <-w.tick:
		case <-deadline.C:
			w.t.Fatalf("the world did not settle")
		}
	}
}

func (w *world) trigger(env string) {
	w.r.Trigger("shop", env)
	w.settle()
}

// busyBound is how long a plan of automation may take while an agent is
// busy: the agent never answers, so the plan ends when the bound does.
const busyBound = 20 * time.Millisecond

// setBusy makes the agent busy (it answers no check until the plan's
// bound ends) or not. While an agent is busy the plans of automation get
// busyBound; otherwise the reconciler's own bound, so that a plan whose
// agents do answer is never cut short on a loaded machine (a plan cut
// short is retried only by a timer the test fires itself). It settles
// the world first: no pass reads the bound while it changes.
func (w *world) setBusy(agent string, busy bool) {
	w.t.Helper()
	w.settle()
	w.hosts.setBusy(agent, busy)
	w.r.planBound = w.cfg.CheckTimeout + planGrace
	if busy {
		w.r.planBound = busyBound
	}
}

// retryCount is how many retries the reconciler asked for so far.
func (w *world) retryCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.delays)
}

func (w *world) eventKinds() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	for _, e := range w.events {
		out = append(out, e.Kind+" "+e.Environment)
	}
	return out
}

func (w *world) eventTexts() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	for _, e := range w.events {
		out = append(out, e.Text)
	}
	return out
}

func (w *world) envState(env string) store.EnvState {
	w.t.Helper()
	es, err := w.st.EnvState("shop", env)
	if err != nil {
		w.t.Fatal(err)
	}
	return es
}

func (w *world) plans(env string) []api.Plan {
	w.t.Helper()
	plans, err := w.st.Plans("shop", env, 0)
	if err != nil {
		w.t.Fatal(err)
	}
	return plans
}

func (w *world) plansText(env string) []string {
	var out []string
	for _, p := range w.plans(env) {
		out = append(out, fmt.Sprintf("%d %s %s auto=%v by=%s", p.ID, p.Source, p.Status, p.Auto, p.By))
	}
	slices.Reverse(out)
	return out
}

func (w *world) desired(env string) *store.RevisionRow {
	w.t.Helper()
	d, err := w.st.Desired("shop", env)
	if err != nil {
		w.t.Fatal(err)
	}
	return d
}

func (w *world) desiredVersion(env string) string {
	d := w.desired(env)
	if d == nil {
		return ""
	}
	return d.State.Services["web"].Artifact.Version
}

// apply applies a plan by hand and waits until the world settled.
func (w *world) apply(planID int64, by string) *api.Deployment {
	w.t.Helper()
	d, err := w.dp.Start(planID, by)
	if err != nil {
		w.t.Fatal(err)
	}
	w.settle()
	got, err := w.st.Deployment(d.ID)
	if err != nil {
		w.t.Fatal(err)
	}
	return got
}

func same(t *testing.T, what string, got, want []string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("%s:\n got %q\nwant %q", what, got, want)
	}
}

func TestEligibleLatest(t *testing.T) {
	w := newWorld(t, nil)
	if n, err := w.r.Eligible("shop", "testing"); err != nil || n != 0 {
		t.Fatalf("%d %v", n, err)
	}
	w.hosts.setFail("1") // nothing is applied, so that nothing is verified
	w.release("1")
	w.release("2")
	w.settle()
	if n, err := w.r.Eligible("shop", "testing"); err != nil || n != 2 {
		t.Fatalf("%d %v", n, err)
	}
}

func TestEligibleAfterUsesVerified(t *testing.T) {
	w := newWorld(t, nil)
	w.hosts.setFail("2")
	w.release("1")
	w.settle()
	w.release("2")
	w.settle()
	// Release 2 failed on testing: production may have release 1 only.
	if n, err := w.r.Eligible("shop", "production"); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	if es := w.envState("testing"); es.VerifiedRelease != 1 {
		t.Errorf("%+v", es)
	}
}

func TestAutoAppliesOnRelease(t *testing.T) {
	w := newWorld(t, map[string]config.Environment{"testing": {Deploy: config.DeployAuto}})
	w.release("1")
	w.settle()
	if v := w.hosts.version("t", "web"); v != "1" {
		t.Fatalf("web on t is %q", v)
	}
	same(t, "plans", w.plansText("testing"), []string{"1 release 1 applied auto=true by=automation"})
	same(t, "events", w.eventTexts(), []string{
		"shop/testing: plan 1 for release 1 is ready: 1 to create; applying it",
		"shop/testing: deployment 1 of plan 1 (release 1) applied: revision 1",
	})
	es := w.envState("testing")
	if es.Hold || es.VerifiedRelease != 1 || es.AutoOutcome != OutcomeApplied || es.AutoTargetRelease != 1 {
		t.Errorf("%+v", es)
	}
	if d := w.desired("testing"); d.By != By || d.Source != "release 1" {
		t.Errorf("%+v", d)
	}
	// Nothing more to do: no plan, no event.
	w.trigger("testing")
	if len(w.plans("testing")) != 1 || len(w.eventKinds()) != 2 {
		t.Errorf("%q %q", w.plansText("testing"), w.eventKinds())
	}
}

func TestApproveWaitsAndSupersedes(t *testing.T) {
	w := newWorld(t, map[string]config.Environment{"testing": {Deploy: config.DeployApprove}})
	w.release("1")
	w.settle()
	same(t, "plans", w.plansText("testing"), []string{"1 release 1 ready auto=true by=automation"})
	same(t, "events", w.eventTexts(), []string{
		"shop/testing: plan 1 for release 1 is ready: 1 to create; apply with: onedeploy apply 1"})
	if es := w.envState("testing"); es.AutoOutcome != OutcomeWaiting || es.AutoTargetRelease != 1 {
		t.Errorf("%+v", es)
	}
	// Triggers do not pile plans up.
	w.trigger("testing")
	w.trigger("testing")
	if len(w.plans("testing")) != 1 || len(w.eventKinds()) != 1 {
		t.Errorf("%q %q", w.plansText("testing"), w.eventKinds())
	}
	w.release("2")
	w.settle()
	same(t, "plans after release 2", w.plansText("testing"), []string{
		"1 release 1 superseded auto=true by=automation", "2 release 2 ready auto=true by=automation"})
	// A person applies it: no hold, the release is verified.
	if d := w.apply(2, "alice"); d.Status != "applied" {
		t.Fatalf("%+v", d)
	}
	es := w.envState("testing")
	if es.Hold || es.VerifiedRelease != 2 || es.AutoOutcome != OutcomeApplied {
		t.Errorf("%+v", es)
	}
	same(t, "events", w.eventKinds(), []string{"plan-ready testing", "plan-ready testing", "apply-succeeded testing"})
	if n := w.logs.count(`msg="automation: release verified"`, "environment=testing", "release=2"); n != 1 {
		t.Errorf("the verification at the end of a deployment was logged %d times", n)
	}
}

// TestPromotionAfterTesting: production gets a plan only once testing
// applied a release, with testing's versions.
func TestPromotionAfterTesting(t *testing.T) {
	w := newWorld(t, nil)
	w.setBusy("t", true)
	w.release("1")
	w.settle()
	if len(w.plans("production")) != 0 {
		t.Fatalf("production was planned before testing: %q", w.plansText("production"))
	}
	w.setBusy("t", false)
	retries := w.retryCount()
	w.trigger("testing")
	same(t, "production", w.plansText("production"), []string{"2 release 1 ready auto=true by=automation"})
	if n := w.retryCount() - retries; n != 0 {
		t.Errorf("%d passes did not get an answer after the agents answered again", n)
	}
	plans := w.plans("production")
	if len(plans) != 1 {
		t.FailNow()
	}
	p := plans[0]
	if v := p.Target.Services["web"].Artifact.Version; v != w.desiredVersion("testing") || v != "1" {
		t.Errorf("production gets %s, testing has %s", v, w.desiredVersion("testing"))
	}
	if len(p.Warnings) != 0 {
		t.Errorf("warnings %q", p.Warnings)
	}
}

func TestUnverifiedWarning(t *testing.T) {
	w := newWorld(t, nil)
	if err := w.st.SetPin("shop", "testing", "web", "0.9", "alice"); err != nil {
		t.Fatal(err)
	}
	w.release("1")
	w.settle()
	if v := w.desiredVersion("testing"); v != "0.9" {
		t.Fatalf("testing has %q", v)
	}
	plans := w.plans("production")
	if len(plans) != 1 || !slices.Contains(plans[0].Warnings, "service web: version 1 is not what testing runs now (testing runs 0.9)") {
		t.Fatalf("%+v", plans)
	}
}

func TestHoldSkips(t *testing.T) {
	w := newWorld(t, map[string]config.Environment{"testing": {Deploy: config.DeployAuto}})
	if err := w.st.SetHold("shop", "testing", true, "alice", "r"); err != nil {
		t.Fatal(err)
	}
	w.release("1")
	w.settle()
	if len(w.plans("testing")) != 0 || len(w.eventKinds()) != 0 || w.cd.count() != 0 {
		t.Fatalf("%q %q", w.plansText("testing"), w.eventKinds())
	}
}

// holdingPlanner puts the pair on hold while it builds a plan: the start
// must be refused.
type holdingPlanner struct {
	*planner.Planner
	st *store.Store
}

func (h holdingPlanner) Prepare(ctx context.Context, product, environment string, src planner.Source, by string) (*api.Plan, error) {
	p, err := h.Planner.Prepare(ctx, product, environment, src, by)
	if err := h.st.SetHold(product, environment, true, "alice", "while planning"); err != nil {
		return nil, err
	}
	return p, err
}

func TestHoldSetWhilePlanningWins(t *testing.T) {
	w := newWorld(t, map[string]config.Environment{"testing": {Deploy: config.DeployAuto}})
	w.r.pl = holdingPlanner{Planner: w.pl, st: w.st}
	w.release("1")
	w.settle()
	if w.cd.count() != 1 {
		t.Fatalf("starts %d", w.cd.count())
	}
	if all, _ := w.st.Deployments("", "", 0); len(all) != 0 {
		t.Errorf("a deployment was started on hold: %+v", all)
	}
	if es := w.envState("testing"); es.AutoOutcome != "" || len(w.eventKinds()) != 0 {
		t.Errorf("%+v %q", es, w.eventKinds())
	}
}

func TestFailedDeploymentIsNotRetried(t *testing.T) {
	w := newWorld(t, map[string]config.Environment{"testing": {Deploy: config.DeployAuto}})
	w.hosts.setFail("1")
	w.release("1")
	w.settle()
	for range 10 {
		w.r.Trigger("shop", "testing")
	}
	w.settle()
	if w.cd.count() != 1 {
		t.Errorf("starts %d", w.cd.count())
	}
	if es := w.envState("testing"); es.AutoOutcome != OutcomeDeployFailed || es.VerifiedRelease != 0 || es.Hold {
		t.Errorf("%+v", es)
	}
	same(t, "events", w.eventTexts(), []string{
		"shop/testing: plan 1 for release 1 is ready: 1 to create; applying it",
		"shop/testing: deployment 1 of plan 1 (release 1) failed in release: release failed as scripted; " +
			"retry with: onedeploy retry shop testing",
	})
	// The memory survives a restart of the master.
	w.restart()
	w.trigger("testing")
	if w.cd.count() != 0 || len(w.plans("testing")) != 1 {
		t.Errorf("after the restart: starts %d, plans %q", w.cd.count(), w.plansText("testing"))
	}
}

func TestFailedPlanRebuiltOnlyOnChange(t *testing.T) {
	w := newWorld(t, map[string]config.Environment{"testing": {Deploy: config.DeployAuto}})
	w.agent("u", "testing", false)
	w.release("1")
	w.settle()
	same(t, "plans", w.plansText("testing"), []string{"1 release 1 failed auto=true by=automation"})
	for range 5 {
		w.trigger("testing")
	}
	same(t, "plans after triggers", w.plansText("testing"), []string{"1 release 1 failed auto=true by=automation"})
	same(t, "events", w.eventKinds(), []string{"plan-failed testing"})
	if n := w.logs.count(`msg="automation: the plan of the target failed its checks before with these agents: nothing is told again"`, "environment=testing"); n != 5 {
		t.Errorf("%d passes logged the repeated failure, want 5", n)
	}
	if es := w.envState("testing"); es.AutoOutcome != OutcomePlanFailed || es.AutoAgents != "t" || !es.AutoNotified {
		t.Errorf("%+v", es)
	}
	w.restart()
	w.trigger("testing")
	if len(w.plans("testing")) != 1 || len(w.eventKinds()) != 1 {
		t.Errorf("after a restart: %q %q", w.plansText("testing"), w.eventKinds())
	}
	// The agent comes online: a new plan, applied.
	w.setOnline("u", true)
	w.trigger("testing")
	same(t, "plans after u came online", w.plansText("testing"), []string{
		"1 release 1 failed auto=true by=automation", "2 release 1 applied auto=true by=automation"})
	if v := w.hosts.version("u", "web"); v != "1" {
		t.Errorf("web on u: %q", v)
	}
}

func TestNewReleaseAfterFailureIsApplied(t *testing.T) {
	w := newWorld(t, map[string]config.Environment{"testing": {Deploy: config.DeployAuto}})
	w.hosts.setFail("1")
	w.release("1")
	w.settle()
	w.release("2")
	w.settle()
	if v := w.hosts.version("t", "web"); v != "2" {
		t.Errorf("web on t: %q", v)
	}
	if es := w.envState("testing"); es.AutoOutcome != OutcomeApplied || es.VerifiedRelease != 2 {
		t.Errorf("%+v", es)
	}
}

func TestPinTriggersReconcile(t *testing.T) {
	w := newWorld(t, map[string]config.Environment{"testing": {Deploy: config.DeployAuto}})
	w.release("1")
	w.settle()
	if err := w.st.SetPin("shop", "testing", "web", "0.5", "alice"); err != nil {
		t.Fatal(err)
	}
	w.trigger("testing")
	if v := w.hosts.version("t", "web"); v != "0.5" {
		t.Errorf("web on t: %q", v)
	}
	if es := w.envState("testing"); es.Hold || w.cd.count() != 2 {
		t.Errorf("%+v, starts %d", es, w.cd.count())
	}
}

// TestVerifiedNeverDecreases: testing rolled back by hand keeps its
// verified release, and production its eligible release.
func TestVerifiedNeverDecreases(t *testing.T) {
	w := newWorld(t, nil)
	w.release("1")
	w.settle()
	w.release("2")
	w.settle()
	if n, _ := w.r.Eligible("shop", "production"); n != 2 {
		t.Fatalf("eligible %d", n)
	}
	p, err := w.pl.Build(context.Background(), "shop", "testing", planner.Source{Kind: planner.SourceRevision, Revision: 1}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if d := w.apply(p.ID, "alice"); d.Status != "applied" || w.desiredVersion("testing") != "1" {
		t.Fatalf("%+v", d)
	}
	if es := w.envState("testing"); !es.Hold || es.VerifiedRelease != 2 {
		t.Errorf("%+v", es)
	}
	if n, _ := w.r.Eligible("shop", "production"); n != 2 {
		t.Errorf("eligible %d after the rollback", n)
	}
}

// blockingPlanner blocks Prepare until released and counts the calls.
type blockingPlanner struct {
	mu      sync.Mutex
	calls   map[string]int
	entered chan string
	release chan struct{}
}

func (b *blockingPlanner) Prepare(ctx context.Context, product, environment string, _ planner.Source, _ string) (*api.Plan, error) {
	b.mu.Lock()
	b.calls[environment]++
	b.mu.Unlock()
	b.entered <- environment
	select {
	case <-b.release:
	case <-ctx.Done():
	}
	return nil, nil
}

func (b *blockingPlanner) Save(*api.Plan) error { return errors.New("not expected") }

func (b *blockingPlanner) Eligible(string, string) (int, error) { return 1, nil }

func (b *blockingPlanner) count(env string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls[env]
}

func TestReconcileCoalescesTriggers(t *testing.T) {
	w := newWorld(t, map[string]config.Environment{"testing": {Deploy: config.DeployAuto}, "staging": {Deploy: config.DeployAuto}})
	w.settle()
	bp := &blockingPlanner{calls: map[string]int{}, entered: make(chan string, 100), release: make(chan struct{})}
	w.r.pl = bp
	w.r.Trigger("shop", "testing")
	if env := <-bp.entered; env != "testing" {
		t.Fatalf("entered %s", env)
	}
	for range 10 {
		w.r.Trigger("shop", "testing")
	}
	// Another pair is reconciled meanwhile.
	w.r.Trigger("shop", "staging")
	if env := <-bp.entered; env != "staging" {
		t.Fatalf("entered %s", env)
	}
	close(bp.release)
	w.settle()
	if n := bp.count("testing"); n != 2 {
		t.Errorf("testing was reconciled %d times, want 2", n)
	}
	if n := bp.count("staging"); n != 1 {
		t.Errorf("staging was reconciled %d times, want 1", n)
	}
}

func TestBusyAgentsAreRetriedNotFailed(t *testing.T) {
	w := newWorld(t, map[string]config.Environment{"testing": {Deploy: config.DeployAuto}})
	w.setBusy("t", true)
	w.release("1")
	w.settle()
	fire := func() {
		w.mu.Lock()
		n := len(w.retries)
		var f func()
		if n > 0 {
			f = w.retries[n-1]
		}
		w.mu.Unlock()
		if f == nil {
			t.Fatal("no retry was asked for")
		}
		f()
		w.settle()
	}
	for range 5 {
		fire()
	}
	w.mu.Lock()
	delays := slices.Clone(w.delays)
	w.mu.Unlock()
	want := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 5 * time.Minute, 5 * time.Minute}
	if !slices.Equal(delays, want) {
		t.Errorf("delays %v, want %v", delays, want)
	}
	if len(w.plans("testing")) != 0 || len(w.eventKinds()) != 0 || w.envState("testing").AutoOutcome != "" {
		t.Errorf("%q %q %+v", w.plansText("testing"), w.eventKinds(), w.envState("testing"))
	}
	// A trigger tries at once; success resets the wait.
	w.setBusy("t", false)
	w.trigger("testing")
	if v := w.hosts.version("t", "web"); v != "1" {
		t.Fatalf("web on t: %q", v)
	}
	w.setBusy("t", true)
	retries := w.retryCount()
	w.release("2")
	w.settle()
	if w.retryCount() == retries {
		t.Fatal("no retry was asked for release 2")
	}
	w.mu.Lock()
	last := w.delays[len(w.delays)-1]
	w.mu.Unlock()
	if last != 30*time.Second {
		t.Errorf("the wait after a success is %s", last)
	}
}

// outage is a secrets provider that fails until it is up.
type outage struct {
	mu sync.Mutex
	up bool
}

func (o *outage) Latest(context.Context, string) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.up {
		return 0, errors.New("connection refused")
	}
	return 3, nil
}

func (o *outage) Usable(context.Context, string, int) (bool, error) { return o.up, nil }

var _ secrets.Meta = (*outage)(nil)

func TestSecretsOutageNotifiesOnce(t *testing.T) {
	w := newWorld(t, map[string]config.Environment{"testing": {Deploy: config.DeployAuto}})
	o := &outage{}
	w.pl.WithSecrets(o, secrets.DefaultPath)
	w.releaseDoc(strings.Replace(fmt.Sprintf(releaseDoc, "", "1"), "      artifact: { ref: img/web }\n", "      artifact: { ref: img/web }\n      secrets: [db_password]\n", 1))
	w.settle()
	for range 5 {
		w.trigger("testing")
	}
	same(t, "events", w.eventKinds(), []string{"plan-failed testing"})
	same(t, "plans", w.plansText("testing"), []string{"1 release 1 failed auto=true by=automation"})
	o.mu.Lock()
	o.up = true
	o.mu.Unlock()
	w.trigger("testing")
	same(t, "events after the outage", w.eventKinds(), []string{"plan-failed testing", "plan-ready testing", "apply-succeeded testing"})
	if d := w.desired("testing"); d == nil || d.State.Services["web"].Secrets["db_password"] != 3 {
		t.Errorf("%+v", d)
	}
	texts := w.eventTexts()
	if !strings.HasPrefix(texts[0], "shop/testing: plan 1 for release 1 failed its checks (secrets); retry with: onedeploy plan shop testing") {
		t.Errorf("%q", texts[0])
	}
}

// TestNothingToChangeVerifies: a pair whose desired revision is the
// eligible release (here applied by hand, which verifies nothing) gets it
// verified when automation finds nothing to change; this also covers a
// master that stopped between a deployment's end and noting it.
func TestNothingToChangeVerifies(t *testing.T) {
	w := newWorld(t, map[string]config.Environment{"testing": {Deploy: config.DeployAuto}})
	if err := w.st.SetHold("shop", "testing", true, "alice", ""); err != nil {
		t.Fatal(err)
	}
	w.release("1")
	w.settle()
	p, err := w.pl.Build(context.Background(), "shop", "testing", planner.Source{Kind: planner.SourceRelease, Release: 1}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if d := w.apply(p.ID, "alice"); d.Status != "applied" {
		t.Fatalf("%+v", d)
	}
	if es := w.envState("testing"); es.VerifiedRelease != 0 || es.AutoOutcome != "" {
		t.Fatalf("a manual apply verified: %+v", es)
	}
	if err := w.st.SetHold("shop", "testing", false, "", ""); err != nil {
		t.Fatal(err)
	}
	w.trigger("testing")
	if es := w.envState("testing"); es.VerifiedRelease != 1 || es.AutoOutcome != OutcomeApplied || w.cd.count() != 0 {
		t.Errorf("%+v, starts %d", es, w.cd.count())
	}
	if n := w.logs.count(`msg="automation: release verified"`, "environment=testing", "release=1"); n != 1 {
		t.Errorf("the verification was logged %d times", n)
	}
}

func TestPreviewStoresNothing(t *testing.T) {
	w := newWorld(t, nil)
	if p, what, err := w.r.Preview(context.Background(), "shop", "production"); err != nil || p != nil || what.Action != PreviewWaiting {
		t.Fatalf("no verified release: %+v %+v %v", p, what, err)
	}
	if err := w.st.SetHold("shop", "testing", true, "alice", ""); err != nil {
		t.Fatal(err)
	}
	w.release("1")
	w.settle()
	p, what, err := w.r.Preview(context.Background(), "shop", "testing")
	if err != nil || p == nil || p.ID != 0 || !p.Auto || p.Source != "release 1" || p.Status != "ready" || what.Action != PreviewApply {
		t.Fatalf("%+v %+v %v", p, what, err)
	}
	if len(w.plans("testing")) != 0 {
		t.Errorf("preview stored a plan")
	}
}

// An agent that goes offline and comes back on an environment at its
// target: the checks fail, but automation acts on a new target only.
func TestAgentOfflineAtTargetDoesNothing(t *testing.T) {
	w := newWorld(t, map[string]config.Environment{"testing": {Deploy: config.DeployAuto}})
	w.release("1")
	w.settle()
	for range 3 {
		w.setOnline("t", false)
		w.trigger("testing")
		w.setOnline("t", true)
		w.trigger("testing")
	}
	same(t, "plans", w.plansText("testing"), []string{"1 release 1 applied auto=true by=automation"})
	same(t, "events", w.eventKinds(), []string{"plan-ready testing", "apply-succeeded testing"})
	if es := w.envState("testing"); es.AutoOutcome != OutcomeApplied || es.AutoNotified {
		t.Errorf("%+v", es)
	}
}

// Hosts that drifted from the desired revision are not repaired by
// automation; a new target is applied as always, drift or not.
func TestDriftAtTargetIsLeftAlone(t *testing.T) {
	w := newWorld(t, map[string]config.Environment{"testing": {Deploy: config.DeployAuto}})
	w.release("1")
	w.settle()
	w.hosts.drift("t", "web")
	for range 10 {
		w.trigger("testing")
	}
	if w.cd.count() != 1 || len(w.plans("testing")) != 1 {
		t.Fatalf("starts %d, plans %q", w.cd.count(), w.plansText("testing"))
	}
	same(t, "events", w.eventKinds(), []string{"plan-ready testing", "apply-succeeded testing"})
	w.release("2")
	w.settle()
	if w.cd.count() != 2 || w.desiredVersion("testing") != "2" || w.hosts.version("t", "web") != "2" {
		t.Fatalf("a new target with drift: starts %d, desired %q, host %q, plans %q", w.cd.count(),
			w.desiredVersion("testing"), w.hosts.version("t", "web"), w.plansText("testing"))
	}
}

// Hold set while a deployment of automation runs: the release it applied
// is not verified, the environments after it get nothing; resume
// verifies it and they get their plan.
func TestHoldDuringDeploymentDoesNotVerify(t *testing.T) {
	w := newWorld(t, nil)
	w.hosts.mu.Lock()
	w.hosts.duringRelease = func() {
		if err := w.st.SetHold("shop", "testing", true, "alice", "r"); err != nil {
			t.Error(err)
		}
	}
	w.hosts.mu.Unlock()
	w.release("1")
	w.settle()
	if d := w.desiredVersion("testing"); d != "1" {
		t.Fatalf("testing: %q %q", d, w.plansText("testing"))
	}
	if es := w.envState("testing"); es.VerifiedRelease != 0 {
		t.Fatalf("verified on hold: %+v", es)
	}
	if got := w.plans("production"); len(got) != 0 {
		t.Fatalf("production: %q", w.plansText("production"))
	}
	w.hosts.mu.Lock()
	w.hosts.duringRelease = nil
	w.hosts.mu.Unlock()
	if err := w.st.SetHold("shop", "testing", false, "", ""); err != nil {
		t.Fatal(err)
	}
	w.trigger("testing")
	w.settle()
	if es := w.envState("testing"); es.VerifiedRelease != 1 {
		t.Fatalf("resume did not verify: %+v", es)
	}
	same(t, "production", w.plansText("production"), []string{"2 release 1 ready auto=true by=automation"})
}

// An environment moved by hand to another release, then resumed while its
// hosts differ: automation finds it at its target and notes that target
// (applied, the target's hash and release), once, without a plan or an
// event, so that status does not show the outcome of an older target.
func TestAtTargetNotesTheTarget(t *testing.T) {
	w := newWorld(t, map[string]config.Environment{"testing": {Deploy: config.DeployAuto}})
	w.release("1")
	w.settle()
	if err := w.st.SetHold("shop", "testing", true, "alice", "by hand"); err != nil {
		t.Fatal(err)
	}
	w.release("2")
	w.settle()
	p, err := w.pl.Build(context.Background(), "shop", "testing", planner.Source{Kind: planner.SourceRelease, Release: 2}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	w.apply(p.ID, "alice")
	if es := w.envState("testing"); es.AutoTargetRelease != 1 {
		t.Fatalf("before: %+v", es)
	}
	w.hosts.drift("t", "web")
	if err := w.st.SetHold("shop", "testing", false, "", ""); err != nil {
		t.Fatal(err)
	}
	events, plans := len(w.eventKinds()), len(w.plans("testing"))
	for range 3 {
		w.trigger("testing")
	}
	es := w.envState("testing")
	if es.AutoOutcome != OutcomeApplied || es.AutoTargetHash != w.desired("testing").ContentHash || es.AutoTargetRelease != 2 || es.AutoNotified {
		t.Errorf("after: %+v", es)
	}
	if len(w.eventKinds()) != events || len(w.plans("testing")) != plans || w.cd.count() != 1 {
		t.Errorf("events %q, plans %q, starts %d", w.eventKinds(), w.plansText("testing"), w.cd.count())
	}
}

// A deployment of automation that failed in release after its revision
// was recorded leaves the pair at that target: the outcome stays
// deploy-failed (the at-target note does not turn it into applied), and
// nothing is tried again.
func TestFailedAtTargetKeepsDeployFailed(t *testing.T) {
	w := newWorld(t, map[string]config.Environment{"testing": {Deploy: config.DeployAuto}})
	w.hosts.setFail("1")
	w.release("1")
	w.settle()
	p := w.plans("testing")
	if len(p) != 1 || w.desired("testing") == nil || w.desired("testing").ContentHash != p[0].Target.ContentHash() {
		t.Fatalf("the failed deployment recorded no revision of its target: %q", w.plansText("testing"))
	}
	for range 3 {
		w.trigger("testing")
	}
	es := w.envState("testing")
	if es.AutoOutcome != OutcomeDeployFailed || es.AutoTargetHash != p[0].Target.ContentHash() || w.cd.count() != 1 {
		t.Errorf("%+v, starts %d", es, w.cd.count())
	}
}

// TestWaitingSaysWhyNoTargetIsBuilt: an environment automation can build
// no target for says why, and stops saying it once it can.
func TestWaitingSaysWhyNoTargetIsBuilt(t *testing.T) {
	w := newWorld(t, nil)
	// A pass of each, which the start of the reconciler may not have run
	// yet.
	w.trigger("testing")
	w.trigger("production")
	if got := w.r.Waiting("shop", "testing"); got != "no release of shop has been accepted yet" {
		t.Errorf("testing before a release: %q", got)
	}
	if got := w.r.Waiting("shop", "production"); got != "no release has been verified on testing yet" {
		t.Errorf("production before a release: %q", got)
	}
	w.hosts.setFail("1")
	w.release("1")
	w.settle()
	if got := w.r.Waiting("shop", "testing"); got != "" {
		t.Errorf("testing with a release: %q", got)
	}
	if got := w.r.Waiting("shop", "production"); got != "no release has been verified on testing yet" {
		t.Errorf("production after a failed release on testing: %q", got)
	}
	w.hosts.setFail("")
	w.release("2")
	w.settle()
	if got := w.r.Waiting("shop", "production"); got != "" {
		t.Errorf("production after release 2 was verified on testing: %q", got)
	}
	if got := w.r.Waiting("shop", "staging"); got != "" {
		t.Errorf("an unknown environment: %q", got)
	}
}

// TestUnverifiedWarningSaysWhatRunsNow: the warning compares with the
// desired revision of testing only; version 1 ran on testing, but it is
// not what testing runs now.
func TestUnverifiedWarningSaysWhatRunsNow(t *testing.T) {
	w := newWorld(t, nil)
	w.release("1")
	w.settle()
	w.release("2")
	w.settle()
	if v := w.desiredVersion("testing"); v != "2" {
		t.Fatalf("testing's desired revision has %q", v)
	}
	p, err := w.pl.Prepare(context.Background(), "shop", "production", planner.Source{Kind: planner.SourceRelease, Release: 1}, "alice")
	if err != nil || p == nil {
		t.Fatalf("%+v %v", p, err)
	}
	same(t, "release 1 on production", p.Warnings, []string{"service web: version 1 is not what testing runs now (testing runs 2)"})
	p, err = w.pl.Prepare(context.Background(), "shop", "production", planner.Source{Kind: planner.SourceAuto}, "alice")
	if err != nil || p == nil {
		t.Fatalf("%+v %v", p, err)
	}
	if p.Source != "release 2" || len(p.Warnings) != 0 {
		t.Errorf("release 2 on production: %s %q", p.Source, p.Warnings)
	}
}

// TestWaitingIsWhatKeepsAutomationNow: hold and a pass that gets a
// target clear the reason; agents that do not answer are named.
func TestWaitingIsWhatKeepsAutomationNow(t *testing.T) {
	w := newWorld(t, map[string]config.Environment{"testing": {Deploy: config.DeployAuto}})
	w.trigger("testing")
	if got := w.r.Waiting("shop", "testing"); got != "no release of shop has been accepted yet" {
		t.Fatalf("before a release: %q", got)
	}
	if err := w.st.SetHold("shop", "testing", true, "alice", "r"); err != nil {
		t.Fatal(err)
	}
	w.trigger("testing")
	if got := w.r.Waiting("shop", "testing"); got != "" {
		t.Errorf("on hold: %q", got)
	}
	if err := w.st.SetHold("shop", "testing", false, "alice", ""); err != nil {
		t.Fatal(err)
	}
	w.setBusy("t", true)
	w.release("1")
	w.settle()
	if got := w.r.Waiting("shop", "testing"); got != "the plan was not built: no answer within 20ms from: agent t" {
		t.Errorf("agents silent: %q", got)
	}
	w.setBusy("t", false)
	w.trigger("testing")
	if got := w.r.Waiting("shop", "testing"); got != "" {
		t.Errorf("the agents answer again: %q", got)
	}
	if v := w.hosts.version("t", "web"); v != "1" {
		t.Errorf("web on t: %q", v)
	}
}

// TestAtTargetSupersedesPlansOfAutomation: a ready plan of automation for
// a pin is superseded by the pass after unpin, which finds production at
// its target; a person's plan stays ready.
func TestAtTargetSupersedesPlansOfAutomation(t *testing.T) {
	w := newWorld(t, nil)
	w.release("1")
	w.settle()
	plans := w.plans("production")
	if len(plans) != 1 {
		t.Fatalf("%q", w.plansText("production"))
	}
	if d := w.apply(plans[0].ID, "alice"); d.Status != "applied" {
		t.Fatalf("%+v", d)
	}
	w.settle()
	if err := w.st.SetPin("shop", "production", "web", "0.5", "alice"); err != nil {
		t.Fatal(err)
	}
	w.trigger("production")
	mine, err := w.pl.Prepare(context.Background(), "shop", "production", planner.Source{Kind: planner.SourceRelease, Release: 1}, "alice")
	if err != nil || mine == nil {
		t.Fatalf("%+v %v", mine, err)
	}
	if err := w.pl.Save(mine); err != nil {
		t.Fatal(err)
	}
	same(t, "plans while pinned", w.plansText("production"), []string{
		"2 release 1 applied auto=true by=automation", "3 release 1 ready auto=true by=automation",
		"4 release 1 ready auto=false by=alice"})
	events := len(w.eventKinds())
	var moves atomic.Int32
	w.r.movePlan = func(id int64, from, to string, d int64) error {
		moves.Add(1)
		return w.st.MovePlan(id, from, to, d)
	}
	if _, err := w.st.DeletePin("shop", "production", "web"); err != nil {
		t.Fatal(err)
	}
	w.trigger("production")
	same(t, "plans after unpin", w.plansText("production"), []string{
		"2 release 1 applied auto=true by=automation", "3 release 1 superseded auto=true by=automation",
		"4 release 1 ready auto=false by=alice"})
	if n := len(w.eventKinds()); n != events {
		t.Errorf("events after unpin: %q", w.eventKinds()[events:])
	}
	// Nothing left to supersede: further passes write nothing.
	w.trigger("production")
	w.trigger("production")
	if n := moves.Load(); n != 1 {
		t.Errorf("%d plans were moved, want 1", n)
	}
}

// TestRepairPlanAtTargetIsKept: a plan without a source that a person
// builds to repair drift has the desired revision as its target; passes
// at the target leave it ready, it can be applied, and that sets no
// hold. Nothing is written by a pass with nothing to supersede.
func TestRepairPlanAtTargetIsKept(t *testing.T) {
	w := newWorld(t, map[string]config.Environment{"testing": {Deploy: config.DeployAuto}})
	w.release("1")
	w.settle()
	var moves atomic.Int32
	w.r.movePlan = func(id int64, from, to string, d int64) error {
		moves.Add(1)
		return w.st.MovePlan(id, from, to, d)
	}
	w.hosts.drift("t", "web")
	repair, err := w.pl.Prepare(context.Background(), "shop", "testing", planner.Source{Kind: planner.SourceAuto}, "alice")
	if err != nil || repair == nil {
		t.Fatalf("%+v %v", repair, err)
	}
	if err := w.pl.Save(repair); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		w.trigger("testing")
	}
	same(t, "plans", w.plansText("testing"), []string{
		"1 release 1 applied auto=true by=automation", "2 release 1 ready auto=true by=alice"})
	if n := moves.Load(); n != 0 {
		t.Errorf("%d plans were moved by passes at the target", n)
	}
	if d := w.apply(repair.ID, "alice"); d.Status != "applied" {
		t.Fatalf("%+v", d)
	}
	if es := w.envState("testing"); es.Hold {
		t.Errorf("applying the repair set hold: %+v", es)
	}
	if v := w.hosts.version("t", "web"); v != "1" {
		t.Errorf("web on t: %q", v)
	}
}

const keepReleaseDoc = `format: 1
product: shop
revision: 1111111111111111111111111111111111111111
created: 2026-12-03T09:00:00Z
spec:
  product: shop
  services:
    static:
      module: fake
      artifact: { ref: img/web }
      keep_versions: 2
      environments:
        testing: {}
artifacts:
  img/web: { version: "%s", revision: 1111111111111111111111111111111111111111 }
`

// A target derived from a release has no kept of its own; the planner
// computes it, so that once the units run, automation sees nothing to
// change instead of a change on every pass.
func TestAutomationSettlesOnAKeepVersionsService(t *testing.T) {
	w := newWorld(t, map[string]config.Environment{"testing": {Deploy: config.DeployAuto}})
	desired, err := state.Parse([]byte(`format: 1
product: shop
environment: testing
services:
  static:
    module: fake
    artifact: { ref: img/web, version: "7" }
    keep_versions: 2
    kept: [{version: "6"}]
`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.st.AddRevision(desired, "manual", "alice", 0); err != nil {
		t.Fatal(err)
	}
	var report []api.ServiceStatus
	w.hosts.mu.Lock()
	w.hosts.run["t"] = map[string]state.Service{}
	for _, u := range desired.Services["static"].Units("static") {
		w.hosts.run["t"][u.Name()] = u.Spec
		report = append(report, api.ServiceStatus{Product: "shop", Environment: "testing", Service: u.Service, Slot: u.Slot,
			Module: "fake", Released: &u.Spec, At: t0})
	}
	w.hosts.mu.Unlock()
	if err := w.st.ReplaceAgentServices("t", report); err != nil {
		t.Fatal(err)
	}

	w.releaseDoc(fmt.Sprintf(keepReleaseDoc, "8"))
	w.settle()
	same(t, "plans", w.plansText("testing"), []string{"1 release 1 applied auto=true by=automation"})
	if got := w.desired("testing").State.Services["static"]; got.Artifact.Version != "8" ||
		!slices.Equal(got.KeptVersions(), []string{"7", "6"}) {
		t.Errorf("desired static %s, kept %v; want 8, kept 7 6", got.Artifact.Version, got.KeptVersions())
	}
	w.hosts.mu.Lock()
	units := slices.Sorted(maps.Keys(w.hosts.run["t"]))
	w.hosts.mu.Unlock()
	if want := []string{"static@6", "static@7", "static@8"}; !slices.Equal(units, want) {
		t.Errorf("t runs %q, want %q", units, want)
	}

	for range 3 {
		w.trigger("testing")
	}
	same(t, "plans", w.plansText("testing"), []string{"1 release 1 applied auto=true by=automation"})
	if n := w.cd.count(); n != 1 {
		t.Errorf("%d deployments started, want 1", n)
	}
}

func TestLateConvergenceDoesNotPromoteFailedDeployment(t *testing.T) {
	w := newWorld(t, nil)
	w.hosts.setFail("1")
	w.release("1")
	w.settle()
	svc := w.desired("testing").State.Services["web"]
	w.hosts.mu.Lock()
	w.hosts.run["t"] = map[string]state.Service{"web": svc}
	w.hosts.mu.Unlock()
	if err := w.st.ReplaceAgentServices("t", []api.ServiceStatus{{Product: "shop", Environment: "testing", Service: "web", Released: &svc, Module: svc.Module, At: t0}}); err != nil {
		t.Fatal(err)
	}
	w.trigger("testing")
	if es := w.envState("testing"); es.VerifiedRelease != 0 {
		t.Fatalf("promoted failed deployment: %+v", es)
	}
}

func (c *countingDeployer) Replace(ctx context.Context, planID, oldID int64, by string, auto bool) (*api.Deployment, error) {
	return c.d.Replace(ctx, planID, oldID, by, auto)
}

type replacementRecorder struct {
	Deployer
	old, plan int64
}

func (r *replacementRecorder) Replace(_ context.Context, planID, oldID int64, _ string, auto bool) (*api.Deployment, error) {
	if !auto {
		return nil, errors.New("expected automatic replacement")
	}
	r.old, r.plan = oldID, planID
	return &api.Deployment{}, nil
}

func TestReplacementSelection(t *testing.T) {
	for _, mode := range []string{config.DeployAuto, config.DeployApprove} {
		t.Run(mode, func(t *testing.T) {
			w := newWorld(t, map[string]config.Environment{"testing": {Deploy: mode}})
			w.stop() // Exercise one pass at a time, keeping the recovering deployment active.
			pair := api.Pair{Product: "shop", Environment: "testing"}
			w.release("1")
			p, err := w.pl.Build(t.Context(), "shop", "testing", planner.Source{Kind: planner.SourceAuto}, By)
			if err != nil {
				t.Fatal(err)
			}
			old := &api.Deployment{PlanID: p.ID, Status: "running", Stage: "prepare", Started: t0, Recovery: &api.Recovery{Attempt: 1, FirstFailure: &t0}}
			if _, err = w.st.StartAutomatic(old); err != nil {
				t.Fatal(err)
			}
			rec := &replacementRecorder{Deployer: w.cd}
			w.r.dp = rec
			pass := func() {
				t.Helper()
				if w.r.pass(t.Context(), pair, false) {
					t.Fatal("unexpected retry")
				}
			}
			pass()
			if len(w.plans("testing")) != 1 {
				t.Fatal("same release offered again")
			}
			w.release("2")
			w.setOnline("t", false)
			pass()
			same(t, "failed plan", w.eventKinds(), []string{"plan-failed testing"})
			if rec.old != 0 {
				t.Fatal("failed plan replaced the current deployment")
			}
			w.setOnline("t", true)
			w.release("3")
			w.release("4")
			pass()
			plans := w.plans("testing")
			if len(plans) != 3 || plans[0].Source != "release 4" || plans[0].Status != "ready" {
				t.Fatal(w.plansText("testing"))
			}
			if mode == config.DeployAuto {
				if rec.old != old.ID || rec.plan != plans[0].ID {
					t.Fatalf("wrong replacement %+v", rec)
				}
			} else if rec.old != 0 || !strings.Contains(w.eventTexts()[1], "replaces deployment 1") {
				t.Fatal(w.eventTexts())
			}
			old.Status = "superseded"
			old.ReplacedBy = 2
			w.r.Finished(old)
			same(t, "events", w.eventKinds(), []string{"plan-failed testing", "plan-ready testing", "apply-superseded testing"})
			if es := w.envState("testing"); es.VerifiedRelease != 0 || es.AutoOutcome == OutcomeDeployFailed {
				t.Fatal(es)
			}
		})
	}
}

func TestApprovalRechecksAfter(t *testing.T) {
	w := newWorld(t, nil)
	w.stop()
	w.release("1")
	w.release("2")
	if err := w.st.SetVerifiedRelease("shop", "testing", 1); err != nil {
		t.Fatal(err)
	}
	p, err := w.pl.Build(t.Context(), "shop", "production", planner.Source{Kind: planner.SourceAuto}, By)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.st.SetVerifiedRelease("shop", "testing", 2); err != nil {
		t.Fatal(err)
	}
	var changed *planner.ChangedPlanError
	if err := w.pl.Revalidate(t.Context(), p); !errors.As(err, &changed) {
		t.Fatalf("expected new approval: %v", err)
	}
	fresh, err := w.st.Plan(changed.PlanID)
	if err != nil || fresh.Source != "release 2" || fresh.Status != "ready" {
		t.Fatalf("fresh %+v: %v", fresh, err)
	}
}

func TestReplacementProofFailureNotifiedOnce(t *testing.T) {
	w := newWorld(t, nil)
	w.stop()
	pair := api.Pair{Product: "shop", Environment: "testing"}
	src := planner.Source{Kind: planner.SourceAuto, Release: 2, Replaces: 1}
	for range 2 {
		if !w.r.prepareFailed(t.Context(), w.r.log, pair, src, w.envState("testing"), planner.ErrRegistry) {
			t.Fatal("registry outage should be rechecked")
		}
	}
	same(t, "events", w.eventKinds(), []string{"plan-failed testing"})
	if p := w.plans("testing"); len(p) != 1 || p[0].Source != "release 2" || p[0].Status != "failed" {
		t.Fatal(p)
	}
}

func TestResumeSelectsReplacementBeforeFirstFailure(t *testing.T) {
	w := newWorld(t, nil)
	w.stop()
	pair := api.Pair{Product: "shop", Environment: "testing"}
	w.release("1")
	p, err := w.pl.Build(t.Context(), pair.Product, pair.Environment, planner.Source{Kind: planner.SourceAuto}, By)
	if err != nil {
		t.Fatal(err)
	}
	old := &api.Deployment{PlanID: p.ID, Status: "running", Stage: "prepare", Started: t0, Recovery: &api.Recovery{Attempt: 1, PausedAt: &t0}}
	if _, err := w.st.StartAutomatic(old); err != nil {
		t.Fatal(err)
	}
	if err := w.st.PauseDeployment(old, true); err != nil {
		t.Fatal(err)
	}
	w.release("2")
	w.release("3")
	rec := &replacementRecorder{Deployer: w.cd}
	w.r.dp = rec
	old.Recovery.PausedAt = nil
	if err := w.st.PauseDeployment(old, false); err != nil {
		t.Fatal(err)
	}
	w.r.safePass(t.Context(), pair, false)
	if len(w.plans("testing")) != 1 || rec.old != 0 {
		t.Fatal("ordinary pass interrupted first attempt")
	}
	w.r.CheckReplacement(t.Context(), pair.Product, pair.Environment)
	plans := w.plans("testing")
	if len(plans) != 2 || plans[0].Source != "release 3" || rec.old != old.ID || rec.plan != plans[0].ID {
		t.Fatalf("resume did not replace with latest: %v", w.plansText("testing"))
	}
}

func TestApprovalMustPinAgentAfterUpgrade(t *testing.T) {
	w := newWorld(t, map[string]config.Environment{"production": {Deploy: config.DeployApprove, Retry: api.RetryPolicy{Enabled: true}}})
	pair := api.Pair{Product: "shop", Environment: "production"}
	p := &api.Plan{Product: pair.Product, Environment: pair.Environment, Auto: true, Status: planner.StatusReady,
		Target: &state.State{Product: pair.Product, Environment: pair.Environment, Format: 1}, Actions: []api.Action{{Agent: "p", Service: "web"}}}
	if _, err := w.st.AddPlan(p); err != nil {
		t.Fatal(err)
	}
	if id, err := w.r.readyPlanOf(pair, p.Target.ContentHash(), 0); err != nil || id != 0 {
		t.Fatalf("reused a pre-upgrade plan without an agent instance: %d %v", id, err)
	}
	p.Actions[0].Instance = "p1"
	if _, err := w.st.AddPlan(p); err != nil {
		t.Fatal(err)
	}
	if id, err := w.r.readyPlanOf(pair, p.Target.ContentHash(), 0); err != nil || id != p.ID {
		t.Fatalf("lost fresh approval: %d %v", id, err)
	}
}
