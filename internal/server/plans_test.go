package server

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/state"
	"github.com/alekzonder/onedeploy/internal/store"
	"github.com/alekzonder/onedeploy/pkg/module"
)

// fakeRunner answers the tasks of plans: a check echoes the artifact of
// the task, a status answers from status (agent/service), else "not
// present". An agent in block waits until the context ends.
type fakeRunner struct {
	mu     sync.Mutex
	status map[string]*module.StatusResponse
	block  map[string]bool
	tasks  int // how many tasks were run
}

func (r *fakeRunner) Run(ctx context.Context, agent string, t api.Task, _ func([]api.LogLine)) (api.TaskResult, error) {
	r.mu.Lock()
	st, blk := r.status[agent+"/"+t.Service], r.block[agent]
	r.tasks++
	r.mu.Unlock()
	if ctx.Err() != nil {
		return api.TaskResult{}, fmt.Errorf("wait: %w", ctx.Err())
	}
	if blk {
		<-ctx.Done()
		return api.TaskResult{}, fmt.Errorf("wait: %w", ctx.Err())
	}
	switch t.Kind {
	case "check":
		a := t.Spec.Artifact
		return api.TaskResult{OK: true, Check: &module.CheckResponse{
			Artifact: &module.Artifact{Ref: a.Ref, Version: a.Version, Revision: a.Revision}}}, nil
	case "status":
		if st == nil {
			st = &module.StatusResponse{}
		}
		return api.TaskResult{OK: true, Status: st}, nil
	}
	return api.TaskResult{}, fmt.Errorf("unexpected task %q", t.Kind)
}

func (r *fakeRunner) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.tasks
}

func (r *fakeRunner) set(agent, service string, st *module.StatusResponse) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status[agent+"/"+service] = st
}

// withRunner makes the plans of the server use a fake runner.
func (e *env) withRunner() *fakeRunner {
	r := &fakeRunner{status: map[string]*module.StatusResponse{}, block: map[string]bool{}}
	e.s.runner = r
	return r
}

// register registers an agent at the clock's time, labelled role: web,
// with the docker module.
func (e *env) register(name string, serves ...api.Pair) {
	e.t.Helper()
	if err := e.st.UpsertAgent(helloOf(name, serves...), e.clock.Now()); err != nil {
		e.t.Fatal(err)
	}
}

// devState is a state of crafter/testing with dev at the version.
func devState(version string) string {
	return fmt.Sprintf(`format: 1
product: crafter
environment: testing
services:
  dev:
    module: docker
    artifact: { ref: registry.example/crafter/dev, version: "%s" }
    where: { role: web }
`, version)
}

func mustState(t *testing.T, doc string) *state.State {
	t.Helper()
	s, err := state.Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// revision stores a state as the next revision of its pair.
func (e *env) revision(doc string) int {
	e.t.Helper()
	row, err := e.st.AddRevision(mustState(e.t, doc), "manual", "alice", 0)
	if err != nil {
		e.t.Fatal(err)
	}
	return row.Number
}

// reports stores what an agent reports: crafter/testing service -> released.
func (e *env) reports(agent string, services ...api.ServiceStatus) {
	e.t.Helper()
	for i := range services {
		services[i].Product, services[i].Environment = "crafter", "testing"
		if services[i].At.IsZero() {
			services[i].At = e.clock.Now()
		}
	}
	if err := e.st.ReplaceAgentServices(agent, services); err != nil {
		e.t.Fatal(err)
	}
}

func released(t *testing.T, version string) *state.Service {
	t.Helper()
	svc := mustState(t, devState(version)).Services["dev"]
	return &svc
}

const plansPath = "/api/v1/products/crafter/environments/testing/plans"

func TestPlanEndpoint(t *testing.T) {
	e := newEnv(t)
	run := e.withRunner()
	e.register("web1", crafterTesting)
	code, body := e.do("POST", plansPath, e.user, api.PlanRequest{Source: "file", State: devState("12")})
	var p api.Plan
	decode(t, body, &p)
	if code != 201 || p.ID == 0 || p.Status != "ready" || p.By != "alice" || len(p.Actions) != 1 || p.Actions[0].Action != state.Create {
		t.Fatalf("plan: %d %s", code, body)
	}

	e.revision(devState("12"))
	e.reports("web1", api.ServiceStatus{Service: "dev", Module: "docker", Released: released(t, "12")})
	run.set("web1", "dev", &module.StatusResponse{Present: true, Converged: true})
	code, body = e.do("POST", plansPath, e.user, api.PlanRequest{Source: "file", State: devState("12")})
	if code != 200 || strings.TrimSpace(string(body)) != `{"plan":null,"message":"nothing to change","revision":1}` {
		t.Fatalf("nothing to change: %d %s", code, body)
	}

	cases := []struct {
		name string
		path string
		req  any
		want int
		msg  string
	}{
		{"unknown pair", "/api/v1/products/crafter/environments/staging/plans", api.PlanRequest{Source: "latest"}, 404, "crafter/staging is not configured on this master"},
		{"no release", plansPath, api.PlanRequest{Source: "latest"}, 422, "product crafter has no release"},
		{"unknown source", plansPath, api.PlanRequest{Source: "nope"}, 422, `unknown source "nope"`},
		{"missing release", plansPath, api.PlanRequest{Source: "release", Release: 9}, 404, "release 9 of crafter does not exist"},
		{"release without a number", plansPath, api.PlanRequest{Source: "release"}, 400, "source release needs release, a number from 1"},
		{"a field of another source", plansPath, api.PlanRequest{Source: "latest", Revision: 3}, 400, "revision is only for source revision"},
		{"unknown field", plansPath, map[string]any{"source": "latest", "nope": 1}, 400, "unknown field"},
	}
	for _, c := range cases {
		code, body := e.do("POST", c.path, e.user, c.req)
		if code != c.want || !strings.Contains(errorOf(t, body).Error, c.msg) {
			t.Errorf("%s: %d %s", c.name, code, body)
		}
	}

	entries, err := e.st.AuditEntries("crafter", "testing", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) < 2 || entries[len(entries)-1].Action != "plan.create" || entries[len(entries)-1].Detail != fmt.Sprintf("plan %d ready", p.ID) ||
		entries[len(entries)-2].Detail != "nothing to change" {
		t.Errorf("audit %+v", entries)
	}
}

func TestPlanThatFailsItsChecksIsCreated(t *testing.T) {
	e := newEnv(t)
	e.withRunner()
	e.register("web1", crafterTesting)
	e.clock.Advance(time.Minute) // web1 is offline
	code, body := e.do("POST", plansPath, e.user, api.PlanRequest{Source: "file", State: devState("12")})
	var p api.Plan
	decode(t, body, &p)
	if code != 201 || p.Status != "failed" {
		t.Fatalf("plan: %d %s", code, body)
	}
}

func TestPlanThatTakesTooLongIsUnavailable(t *testing.T) {
	cfg := testConfig()
	cfg.CheckTimeout = 20 * time.Millisecond
	e := newEnvWith(t, cfg)
	run := e.withRunner()
	run.block["web1"] = true
	e.s.planGrace = 0
	e.register("web1", crafterTesting)
	code, body := e.do("POST", plansPath, e.user, api.PlanRequest{Source: "file", State: devState("12")})
	if code != 503 || !strings.HasPrefix(errorOf(t, body).Error, "the plan was not built: ") {
		t.Fatalf("%d %s", code, body)
	}
	if plans, _ := e.st.Plans("", "", 0); len(plans) != 0 {
		t.Errorf("plans stored: %+v", plans)
	}
}

// TestPlanBehindABusyAgent: the 503 names the agents that did not answer
// and what each runs, with a reason a program can tell apart.
func TestPlanBehindABusyAgent(t *testing.T) {
	cfg := testConfig()
	// Allow the real SQLite instance lookups to finish under the race detector.
	cfg.CheckTimeout = 250 * time.Millisecond
	e := newEnvWith(t, cfg)
	run := e.withRunner()
	run.block["web1"], run.block["web2"] = true, true
	e.s.planGrace = 0
	e.register("web1", crafterTesting)
	e.register("web2", crafterTesting)
	// web1 runs the release of a deployment of another product.
	d := &api.Deployment{PlanID: 1, Product: "flat683", Environment: "production", Status: "running", Stage: "release",
		Started: e.clock.Now(), By: "alice"}
	if _, err := e.st.AddDeployment(d); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.AddTask("web1", api.Task{Kind: "release", Product: "flat683", Environment: "production", Service: "web",
		DeploymentID: d.ID}); err != nil {
		t.Fatal(err)
	}
	if task, err := e.st.NextTask("web1"); err != nil || task == nil {
		t.Fatalf("%+v %v", task, err)
	}
	code, body := e.do("POST", plansPath, e.user, api.PlanRequest{Source: "file", State: devState("12")})
	got := errorOf(t, body)
	want := fmt.Sprintf("the plan was not built: no answer within 250ms from: agent web1 (busy with deployment %d: release web), agent web2 (no task running)", d.ID)
	if code != 503 || got.Error != want || got.Reason != "agents_busy" {
		t.Errorf("%d %+v\nwant %q", code, got, want)
	}
	run.mu.Lock()
	run.block["web1"] = false
	run.mu.Unlock()
	code, body = e.do("POST", plansPath, e.user, api.PlanRequest{Source: "file", State: devState("12")})
	got = errorOf(t, body)
	if code != 503 || got.Error != "the plan was not built: no answer within 250ms from: agent web2 (no task running)" || got.Reason != "agents_silent" {
		t.Errorf("%d %+v", code, got)
	}
}

// newPlan asks for a plan of dev 12 on crafter/testing.
func (e *env) newPlan() api.Plan {
	e.t.Helper()
	code, body := e.do("POST", plansPath, e.user, api.PlanRequest{Source: "file", State: devState("12")})
	var p api.Plan
	decode(e.t, body, &p)
	if code != 201 {
		e.t.Fatalf("plan: %d %s", code, body)
	}
	return p
}

func TestCancelOnlyReady(t *testing.T) {
	e := newEnv(t)
	e.withRunner()
	e.register("web1", crafterTesting)
	ready := e.newPlan()
	path := fmt.Sprintf("/api/v1/plans/%d/cancel", ready.ID)
	code, body := e.do("POST", path, e.user, nil)
	var got api.Plan
	decode(t, body, &got)
	if code != 200 || got.Status != "cancelled" {
		t.Fatalf("cancel: %d %s", code, body)
	}
	if code, body = e.do("POST", path, e.user, nil); code != 409 || errorOf(t, body).Error != fmt.Sprintf("plan %d is cancelled: only a ready plan can be cancelled", ready.ID) {
		t.Errorf("cancel again: %d %s", code, body)
	}
	e.clock.Advance(time.Minute)
	failed := e.newPlan()
	if code, body = e.do("POST", fmt.Sprintf("/api/v1/plans/%d/cancel", failed.ID), e.user, nil); code != 409 {
		t.Errorf("cancel failed: %d %s", code, body)
	}
	if code, body = e.do("POST", "/api/v1/plans/99/cancel", e.user, nil); code != 404 || errorOf(t, body).Error != "there is no plan 99" {
		t.Errorf("cancel unknown: %d %s", code, body)
	}
	if code, _ = e.do("POST", "/api/v1/plans/x/cancel", e.user, nil); code != 400 {
		t.Errorf("cancel x: %d", code)
	}
	code, body = e.do("GET", fmt.Sprintf("/api/v1/plans/%d", ready.ID), e.user, nil)
	got = api.Plan{}
	decode(t, body, &got)
	if code != 200 || got.Status != "cancelled" || got.Target == nil {
		t.Errorf("get: %d %s", code, body)
	}

	entries, _ := e.st.AuditEntries("", "", 0)
	var cancels []api.AuditEntry
	for _, a := range entries {
		if a.Action == "plan.cancel" {
			cancels = append(cancels, a)
		}
	}
	if len(cancels) != 5 || !cancels[len(cancels)-1].OK || cancels[len(cancels)-1].Product != "crafter" ||
		cancels[len(cancels)-1].Environment != "testing" || cancels[len(cancels)-1].Detail != fmt.Sprintf("plan %d cancelled", ready.ID) {
		t.Errorf("audit %+v", cancels)
	}
}

func TestListPlans(t *testing.T) {
	e := newEnv(t)
	e.withRunner()
	e.register("web1", crafterTesting)
	e.newPlan()
	second := e.newPlan()
	code, body := e.do("GET", "/api/v1/plans?product=crafter&environment=testing&limit=1", e.user, nil)
	var list []api.Plan
	decode(t, body, &list)
	if code != 200 || len(list) != 1 || list[0].ID != second.ID {
		t.Errorf("list: %d %s", code, body)
	}
	if code, body = e.do("GET", "/api/v1/plans?product=flat683", e.user, nil); code != 200 || strings.TrimSpace(string(body)) != "[]" {
		t.Errorf("empty list: %d %s", code, body)
	}
	for _, q := range []string{"limit=x", "limit=0", "limit=1001"} {
		if code, _ = e.do("GET", "/api/v1/plans?"+q, e.user, nil); code != 400 {
			t.Errorf("%s: %d", q, code)
		}
	}
}

func TestPlanRoutesNeedAUserToken(t *testing.T) {
	e := newEnv(t)
	for _, path := range []string{"/api/v1/plans", "/api/v1/status", "/api/v1/agents",
		"/api/v1/products/crafter/environments/testing", "/api/v1/products/crafter/environments/testing/state",
		"/api/v1/products/crafter/environments/testing/revisions"} {
		if code, _ := e.do("GET", path, e.agent, nil); code != 403 {
			t.Errorf("GET %s with an agent token: %d", path, code)
		}
	}
	if code, _ := e.do("POST", plansPath, e.publisher, api.PlanRequest{Source: "latest"}); code != 403 {
		t.Errorf("plan with a publisher token: %d", code)
	}
}

func TestBusyWithNamesTheUnit(t *testing.T) {
	got := busyWith(&store.TaskRow{Task: api.Task{Kind: "release", Service: "static", Slot: "8", DeploymentID: 12}})
	if got != "busy with deployment 12: release static@8" {
		t.Errorf("%q", got)
	}
	got = busyWith(&store.TaskRow{Task: api.Task{Kind: "check", Product: "crafter", Environment: "testing", Service: "static", Slot: "8"}})
	if got != "busy with a plan of crafter/testing: check static@8" {
		t.Errorf("%q", got)
	}
}
