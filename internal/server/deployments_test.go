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
)

// fakeDeployRunner runs the tasks of deployments: Add queues the task in
// the store; Wait answers OK, or what fail says for the task's kind, after
// release is closed when hold is set.
type fakeDeployRunner struct {
	st      *store.Store
	mu      sync.Mutex
	hold    chan struct{}
	fail    map[string]api.TaskResult // kind
	waiting chan struct{}             // a Wait began
}

func (r *fakeDeployRunner) Add(agent string, t api.Task) (int64, error) {
	return r.st.AddTask(agent, t)
}

func (r *fakeDeployRunner) Wait(ctx context.Context, id int64, _ func([]api.LogLine)) (api.TaskResult, error) {
	row, err := r.st.Task(id)
	if err != nil {
		return api.TaskResult{}, err
	}
	r.mu.Lock()
	hold, res, failed := r.hold, r.fail[row.Task.Kind], r.fail[row.Task.Kind].Error != ""
	r.mu.Unlock()
	select {
	case r.waiting <- struct{}{}:
	default:
	}
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return api.TaskResult{}, fmt.Errorf("task %d: %w", id, ctx.Err())
		}
	}
	if !failed {
		res = api.TaskResult{OK: true}
	}
	_, err = r.st.FinishTask(id, res)
	return res, err
}

func (r *fakeDeployRunner) holdAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hold = make(chan struct{})
}

func (r *fakeDeployRunner) releaseAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.hold != nil {
		close(r.hold)
		r.hold = nil
	}
}

func (e *env) withDeployRunner() *fakeDeployRunner {
	r := &fakeDeployRunner{st: e.st, fail: map[string]api.TaskResult{}, waiting: make(chan struct{}, 100)}
	e.s.deployRunner = r
	return r
}

// readyPlan stores a ready plan of crafter/testing that creates dev at
// the version on web1, made against the revision base.
func (e *env) readyPlan(base int, version string) int64 {
	e.t.Helper()
	target := mustState(e.t, devState(version))
	svc := target.Services["dev"]
	id, err := e.st.AddPlan(&api.Plan{Product: "crafter", Environment: "testing", Source: "manual", Status: "ready",
		BaseRevision: base, Target: target, By: "alice",
		Actions: []api.Action{{Agent: "web1", Service: "dev", Action: state.Create, To: &svc}}})
	if err != nil {
		e.t.Fatal(err)
	}
	return id
}

// finished waits until the deployer finished the deployment.
func (e *env) finished(id int64) {
	e.t.Helper()
	select {
	case <-e.s.deployer.Done(id):
	case <-time.After(10 * time.Second):
		e.t.Fatalf("deployment %d did not finish", id)
	}
}

func (e *env) apply(plan int64) (int, []byte) {
	e.t.Helper()
	return e.do("POST", fmt.Sprintf("/api/v1/plans/%d/apply", plan), e.user, nil)
}

func TestApplyRoute(t *testing.T) {
	e := newEnv(t)
	run := e.withDeployRunner()
	code, body := e.apply(e.readyPlan(0, "12"))
	var d api.Deployment
	decode(t, body, &d)
	if code != 202 || d.ID != 1 || d.PlanID != 1 || d.Status != "running" || d.By != "alice" || d.Product != "crafter" || len(d.Steps) != 2 {
		t.Fatalf("%d %s", code, body)
	}
	e.finished(d.ID)
	code, body = e.apply(1)
	if code != 409 || errorOf(t, body).Error != "plan 1 is applied: only a ready plan can be applied" {
		t.Errorf("again: %d %s", code, body)
	}
	if code, body = e.apply(99); code != 404 || errorOf(t, body).Error != "there is no plan 99" {
		t.Errorf("unknown: %d %s", code, body)
	}
	if code, body = e.apply(e.readyPlan(0, "13")); code != 409 ||
		errorOf(t, body).Error != "the environment changed since this plan was built; build a new plan" {
		t.Errorf("stale: %d %s", code, body)
	}
	run.holdAll()
	if code, body = e.apply(e.readyPlan(1, "13")); code != 202 {
		t.Fatalf("second: %d %s", code, body)
	}
	if code, body = e.apply(e.readyPlan(1, "14")); code != 409 || errorOf(t, body).Error != "deployment 2 is running for crafter/testing" {
		t.Errorf("busy: %d %s", code, body)
	}
	if code, _ = e.do("POST", "/api/v1/plans/1/apply", e.agent, nil); code != 403 {
		t.Errorf("agent token: %d", code)
	}
	if code, body = e.do("POST", "/api/v1/plans/4/cancel", e.user, nil); code != 200 {
		t.Errorf("cancel a ready plan: %d %s", code, body)
	}
	if code, body = e.do("POST", "/api/v1/plans/3/cancel", e.user, nil); code != 409 ||
		errorOf(t, body).Error != "plan 3 is applying: only a ready plan can be cancelled" {
		t.Errorf("cancel an applying plan: %d %s", code, body)
	}
	run.releaseAll()
	e.finished(2)
	entries, _ := e.st.AuditEntries("crafter", "testing", 0)
	var applies []string
	for _, a := range entries {
		if a.Action == "plan.apply" {
			applies = append(applies, fmt.Sprintf("%s %v %s", a.Token, a.OK, a.Detail))
		}
	}
	want := []string{
		"alice false deployment 2 is running for crafter/testing",
		"alice true deployment 2 of plan 3 started",
		"alice false the environment changed since this plan was built; build a new plan",
		"alice false plan 1 is applied: only a ready plan can be applied",
		"alice true deployment 1 of plan 1 started; hold set: manual apply of plan 1",
	}
	if strings.Join(applies, "\n") != strings.Join(want, "\n") {
		t.Errorf("audit:\n%s", strings.Join(applies, "\n"))
	}
}

func TestDeploymentsListAndGet(t *testing.T) {
	e := newEnv(t)
	e.withDeployRunner()
	_, body := e.apply(e.readyPlan(0, "12"))
	var d api.Deployment
	decode(t, body, &d)
	e.finished(d.ID)
	code, body := e.do("GET", "/api/v1/deployments", e.user, nil)
	var list []api.Deployment
	decode(t, body, &list)
	if code != 200 || len(list) != 1 || list[0].Status != "applied" || list[0].Revision != 1 || list[0].Steps != nil {
		t.Errorf("%d %s", code, body)
	}
	code, body = e.do("GET", "/api/v1/deployments?product=flat683", e.user, nil)
	if code != 200 || strings.TrimSpace(string(body)) != "[]" {
		t.Errorf("filtered: %d %s", code, body)
	}
	if code, _ = e.do("GET", "/api/v1/deployments?limit=0", e.user, nil); code != 400 {
		t.Errorf("limit 0: %d", code)
	}
	code, body = e.do("GET", "/api/v1/deployments/1", e.user, nil)
	var got api.Deployment
	decode(t, body, &got)
	if code != 200 || len(got.Steps) != 2 || got.Steps[1].Kind != "release" || got.Steps[1].Status != "done" {
		t.Errorf("%d %s", code, body)
	}
	if code, body = e.do("GET", "/api/v1/deployments/7", e.user, nil); code != 404 || errorOf(t, body).Error != "there is no deployment 7" {
		t.Errorf("%d %s", code, body)
	}
	if code, _ = e.do("GET", "/api/v1/deployments/x", e.user, nil); code != 400 {
		t.Errorf("bad id: %d", code)
	}
}

func (e *env) logOf(id int64, query string) (int, api.DeploymentLog) {
	e.t.Helper()
	code, body := e.do("GET", fmt.Sprintf("/api/v1/deployments/%d/log%s", id, query), e.user, nil)
	var l api.DeploymentLog
	if code == 200 {
		decode(e.t, body, &l)
	}
	return code, l
}

func TestLogEndpointLongPoll(t *testing.T) {
	e := newEnv(t)
	run := e.withDeployRunner()
	run.holdAll()
	_, body := e.apply(e.readyPlan(0, "12"))
	var d api.Deployment
	decode(t, body, &d)
	<-run.waiting // step 1 waits: its "started" line is stored
	code, l := e.logOf(d.ID, "")
	if code != 200 || len(l.Lines) != 1 || l.Finished || l.Lines[0].Seq != 1 || l.Lines[0].Agent != "web1" ||
		l.Lines[0].Service != "dev" || l.Lines[0].Text != "step 1 prepare dev on web1: started" {
		t.Fatalf("%d %+v", code, l)
	}
	// Nothing after line 1 yet: the poll waits until a line comes.
	got := make(chan api.DeploymentLog, 1)
	go func() {
		_, l := e.logOf(d.ID, "?after=1&wait=30s")
		got <- l
	}()
	if err := e.st.AppendLog(d.ID, "web1", "dev", "", []api.LogLine{{Time: e.clock.Now(), Text: "pulling \x1b[2J"}}); err != nil {
		t.Fatal(err)
	}
	select {
	case l := <-got:
		if len(l.Lines) == 0 || l.Lines[0].Seq != 2 || l.Lines[0].Text != "pulling \x1b[2J" || l.Finished {
			t.Errorf("%+v", l)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the long poll did not return on a new line")
	}
	// An empty poll with no wait answers at once.
	if code, l = e.logOf(d.ID, "?after=99"); code != 200 || len(l.Lines) != 0 || l.Lines == nil || l.Finished {
		t.Errorf("%d %+v", code, l)
	}
	// The end of the deployment ends a poll.
	go func() {
		_, l := e.logOf(d.ID, "?after=99&wait=30s")
		got <- l
	}()
	run.releaseAll()
	e.finished(d.ID)
	select {
	case l := <-got:
		if !l.Finished {
			// The poll may have read just before the end; it then sees lines.
			if _, again := e.logOf(d.ID, "?after=99"); !again.Finished {
				t.Errorf("%+v", again)
			}
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the long poll did not return at the end")
	}
}

// TestLogFinishedOnlyWithTheWholeLog: finished is true only in an answer
// that holds the last line.
func TestLogFinishedOnlyWithTheWholeLog(t *testing.T) {
	e := newEnv(t)
	e.withDeployRunner()
	_, body := e.apply(e.readyPlan(0, "12"))
	var d api.Deployment
	decode(t, body, &d)
	e.finished(d.ID)
	_, all := e.logOf(d.ID, "")
	n := len(all.Lines)
	if n < 3 || !all.Finished || all.Lines[n-1].Text != "deployment 1 applied" {
		t.Fatalf("%+v", all)
	}
	_, part := e.logOf(d.ID, "?limit=2")
	if len(part.Lines) != 2 || part.Finished {
		t.Errorf("a partial answer says finished: %+v", part)
	}
	_, rest := e.logOf(d.ID, fmt.Sprintf("?after=2&limit=%d", n-2))
	if len(rest.Lines) != n-2 || !rest.Finished {
		t.Errorf("the rest: %+v", rest)
	}
	for _, q := range []string{"?after=-1", "?after=x", "?wait=61s", "?wait=soon", "?wait=-1s", "?limit=0", "?limit=1001"} {
		if code, _ := e.logOf(d.ID, q); code != 400 {
			t.Errorf("%s: %d", q, code)
		}
	}
	if code, _ := e.logOf(9, ""); code != 404 {
		t.Errorf("unknown: %d", code)
	}
}

// TestLogPollEndsWhenTheMasterStops: a long poll returns when the server
// is closed.
func TestLogPollEndsWhenTheMasterStops(t *testing.T) {
	e := newEnv(t)
	run := e.withDeployRunner()
	run.holdAll()
	_, body := e.apply(e.readyPlan(0, "12"))
	var d api.Deployment
	decode(t, body, &d)
	<-run.waiting
	got := make(chan int, 1)
	go func() {
		code, _ := e.logOf(d.ID, "?after=99&wait=60s")
		got <- code
	}()
	e.s.Close()
	select {
	case code := <-got:
		if code != 200 {
			t.Errorf("%d", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the long poll did not end")
	}
	if dep, _ := e.st.Deployment(d.ID); dep.Status != "running" {
		t.Errorf("stopping changed the deployment: %+v", dep)
	}
}

// TestRunResumesDeployments: a deployment left running by a previous
// master is continued when the server starts.
func TestRunResumesDeployments(t *testing.T) {
	e := newEnv(t)
	e.withDeployRunner()
	d := &api.Deployment{PlanID: e.readyPlan(0, "12"), Status: "running", Stage: "prepare", Started: e.clock.Now(), By: "alice",
		Steps: []api.Step{
			{Seq: 1, Stage: "prepare", Agent: "web1", Service: "dev", Kind: "prepare", Status: "pending"},
			{Seq: 2, Stage: "release", Agent: "web1", Service: "dev", Kind: "release", Status: "pending"},
		}}
	if _, err := e.st.StartDeployment(d); err != nil {
		t.Fatal(err)
	}
	_, stopped, cancel := e.start()
	e.finished(d.ID)
	cancel()
	if err := <-stopped; err != nil {
		t.Errorf("Run: %v", err)
	}
	if got, _ := e.st.Deployment(d.ID); got.Status != "applied" {
		t.Errorf("%+v", got)
	}
}
