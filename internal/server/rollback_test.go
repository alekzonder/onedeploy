package server

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/pkg/module"
)

// deploy plans crafter/testing to dev at the version (a state file) and
// applies the plan through the deployer with the fake runner; with
// failRelease the release step fails. It returns the deployment as the
// deployer finished it.
func (e *env) deploy(run *fakeDeployRunner, version string, failRelease bool) api.Deployment {
	e.t.Helper()
	return e.applyRequest(run, api.PlanRequest{Source: "file", State: devState(version)}, failRelease)
}

// applyRequest builds the plan of the request, applies it and waits.
func (e *env) applyRequest(run *fakeDeployRunner, req api.PlanRequest, failRelease bool) api.Deployment {
	e.t.Helper()
	code, body := e.do("POST", plansPath, e.user, req)
	var p api.Plan
	decode(e.t, body, &p)
	if code != 201 || p.Status != "ready" {
		e.t.Fatalf("plan %+v: %d %s", req, code, body)
	}
	run.mu.Lock()
	if failRelease {
		run.fail["release"] = api.TaskResult{OK: false, Error: "health check failed", Serves: "previous"}
	} else {
		delete(run.fail, "release")
	}
	run.mu.Unlock()
	code, body = e.apply(p.ID)
	var d api.Deployment
	decode(e.t, body, &d)
	if code != 202 {
		e.t.Fatalf("apply %d: %d %s", p.ID, code, body)
	}
	e.finished(d.ID)
	got, err := e.st.Deployment(d.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	return *got
}

// rollback asks for a rollback plan; revision 0 lets the master choose.
func (e *env) rollback(revision int) (int, []byte) {
	e.t.Helper()
	return e.do("POST", plansPath, e.user, api.PlanRequest{Source: "rollback", Revision: revision})
}

// rollbackPlan asks for a rollback plan that must be made.
func (e *env) rollbackPlan(revision int) api.Plan {
	e.t.Helper()
	code, body := e.rollback(revision)
	var p api.Plan
	decode(e.t, body, &p)
	if code != 201 || p.Status != "ready" {
		e.t.Fatalf("rollback %d: %d %s", revision, code, body)
	}
	return p
}

func devVersion(p api.Plan) string {
	if p.Target == nil {
		return ""
	}
	return p.Target.Services["dev"].Artifact.Version
}

func TestRollbackPlanTargetsPreviousRevision(t *testing.T) {
	e := newEnv(t)
	e.withRunner()
	run := e.withDeployRunner()
	e.register("web1", crafterTesting)
	e.deploy(run, "1", false)
	e.deploy(run, "2", false)

	p := e.rollbackPlan(0)
	if p.Source != "rollback to 1" || devVersion(p) != "1" || p.BaseRevision != 2 {
		t.Fatalf("plan: source %q, version %q, base %d", p.Source, devVersion(p), p.BaseRevision)
	}
	d := e.applyPlanOf(run, p.ID)
	if d.Status != "applied" || d.Revision != 3 {
		t.Fatalf("deployment %+v", d)
	}
	rev, err := e.st.Revision("crafter", "testing", 3)
	if err != nil || rev.Source != "rollback to 1" || rev.State.Services["dev"].Artifact.Version != "1" {
		t.Fatalf("revision 3: %+v %v", rev, err)
	}
	entries, err := e.st.AuditEntries("crafter", "testing", 0)
	if err != nil {
		t.Fatal(err)
	}
	var details []string
	for _, a := range entries {
		if a.Action == "plan.create" {
			details = append(details, a.Detail)
		}
	}
	if want := fmt.Sprintf("plan %d ready (rollback to 1)", p.ID); len(details) == 0 || details[0] != want {
		t.Errorf("audit details %q, want first %q", details, want)
	}
}

// applyPlanOf applies a ready plan and waits for its deployment.
func (e *env) applyPlanOf(run *fakeDeployRunner, id int64) api.Deployment {
	e.t.Helper()
	run.mu.Lock()
	delete(run.fail, "release")
	run.mu.Unlock()
	code, body := e.apply(id)
	var d api.Deployment
	decode(e.t, body, &d)
	if code != 202 {
		e.t.Fatalf("apply %d: %d %s", id, code, body)
	}
	e.finished(d.ID)
	got, err := e.st.Deployment(d.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	return *got
}

func TestRollbackSkipsFailedAndEqualRevisions(t *testing.T) {
	e := newEnv(t)
	e.withRunner()
	run := e.withDeployRunner()
	e.register("web1", crafterTesting)
	e.deploy(run, "1", false)
	e.deploy(run, "2", false)
	failed := e.deploy(run, "3", true)
	if failed.Status != "failed" || failed.Revision != 3 {
		t.Fatalf("the failed deployment did not record revision 3: %+v", failed)
	}

	p := e.rollbackPlan(0)
	if p.Source != "rollback to 2" || devVersion(p) != "2" || p.BaseRevision != 3 {
		t.Fatalf("first rollback: source %q, version %q, base %d", p.Source, devVersion(p), p.BaseRevision)
	}
	if d := e.applyPlanOf(run, p.ID); d.Status != "applied" || d.Revision != 4 {
		t.Fatalf("first rollback: %+v", d)
	}

	// 4 has the content of 2: 3 failed, 2 equals the desired one, so 1.
	p = e.rollbackPlan(0)
	if p.Source != "rollback to 1" || devVersion(p) != "1" || p.BaseRevision != 4 {
		t.Fatalf("second rollback: source %q, version %q, base %d", p.Source, devVersion(p), p.BaseRevision)
	}
	if d := e.applyPlanOf(run, p.ID); d.Status != "applied" || d.Revision != 5 {
		t.Fatalf("second rollback: %+v", d)
	}
}

func TestRollbackTo(t *testing.T) {
	e := newEnv(t)
	plans := e.withRunner()
	run := e.withDeployRunner()
	e.register("web1", crafterTesting)
	e.deploy(run, "1", false)
	e.deploy(run, "2", false)
	e.deploy(run, "3", true)

	// Any revision may be named, also the one whose deployment failed.
	for _, n := range []int{1, 3} {
		p := e.rollbackPlan(n)
		if p.Source != fmt.Sprintf("rollback to %d", n) || devVersion(p) != fmt.Sprint(n) {
			t.Errorf("rollback to %d: source %q, version %q", n, p.Source, devVersion(p))
		}
	}
	cases := []struct {
		name     string
		revision int
		want     int
		msg      string
	}{
		{"unknown", 9, 404, "revision 9 of crafter/testing does not exist"},
		{"negative", -1, 400, "release and revision must be numbers from 1"},
	}
	for _, c := range cases {
		code, body := e.rollback(c.revision)
		if code != c.want || !strings.Contains(errorOf(t, body).Error, c.msg) {
			t.Errorf("%s: %d %s", c.name, code, body)
		}
	}
	code, body := e.do("POST", plansPath, e.user, api.PlanRequest{Source: "rollback", Release: 1})
	if code != 400 || errorOf(t, body).Error != "release is only for source release" {
		t.Errorf("release with rollback: %d %s", code, body)
	}

	// Equal in content to the desired revision: nothing to change.
	e.applyPlanOf(run, e.rollbackPlan(2).ID)
	e.reports("web1", api.ServiceStatus{Service: "dev", Module: "docker", Released: released(t, "2")})
	plans.set("web1", "dev", &module.StatusResponse{Present: true, Converged: true})
	code, body = e.rollback(2)
	if code != 200 || strings.TrimSpace(string(body)) != `{"plan":null,"message":"nothing to change","revision":4}` {
		t.Errorf("equal: %d %s", code, body)
	}
	entries, err := e.st.AuditEntries("crafter", "testing", 1)
	if err != nil || len(entries) != 1 || entries[0].Detail != "nothing to change (rollback to 2)" {
		t.Errorf("audit %+v %v", entries, err)
	}
}

func TestRollbackNothing(t *testing.T) {
	e := newEnv(t)
	e.withRunner()
	run := e.withDeployRunner()
	e.register("web1", crafterTesting)
	nothing := func(when string) {
		t.Helper()
		code, body := e.rollback(0)
		if code != 409 || errorOf(t, body).Error != "nothing to roll back to" {
			t.Errorf("%s: %d %s", when, code, body)
		}
	}
	nothing("no revision")
	e.revision(devState("0")) // revision 1, recorded without a deployment
	nothing("one revision")
	if d := e.deploy(run, "1", true); d.Revision != 2 {
		t.Fatalf("the failed deployment: %+v", d)
	}
	nothing("the other revision has no deployment")
	e.deploy(run, "2", false)
	nothing("the older revisions failed or have no deployment")

	entries, err := e.st.AuditEntries("crafter", "testing", 1)
	if err != nil || len(entries) != 1 || entries[0].Action != "plan.create" || entries[0].OK || entries[0].Detail != "nothing to roll back to" {
		t.Errorf("audit %+v %v", entries, err)
	}
}

// rollbackApplied asks for a default rollback, checks its source and
// version, applies it and checks the revision it recorded.
func (e *env) rollbackApplied(run *fakeDeployRunner, source, version string, revision int) {
	e.t.Helper()
	p := e.rollbackPlan(0)
	if p.Source != source || devVersion(p) != version {
		e.t.Fatalf("rollback: source %q, version %q; want %q, %q", p.Source, devVersion(p), source, version)
	}
	if d := e.applyPlanOf(run, p.ID); d.Status != "applied" || d.Revision != revision {
		e.t.Fatalf("rollback to %s: %+v", version, d)
	}
}

// Every default rollback goes one applied state further back, until there
// is none; a number goes anywhere, forward too.
func TestRollbackWalksBack(t *testing.T) {
	e := newEnv(t)
	e.withRunner()
	run := e.withDeployRunner()
	e.register("web1", crafterTesting)
	e.deploy(run, "A", false)
	e.deploy(run, "B", false)
	e.deploy(run, "C", false)

	e.rollbackApplied(run, "rollback to 2", "B", 4)
	e.rollbackApplied(run, "rollback to 1", "A", 5)
	code, body := e.rollback(0)
	if code != 409 || errorOf(t, body).Error != "nothing to roll back to" {
		t.Errorf("third rollback: %d %s", code, body)
	}
	p := e.rollbackPlan(3)
	if p.Source != "rollback to 3" || devVersion(p) != "C" {
		t.Errorf("rollback to 3: source %q, version %q", p.Source, devVersion(p))
	}
}

// An ordinary apply after rollbacks starts the walk again from itself. The
// rule looks at the source of the desired revision only, one level: the
// rollback to revision 5, itself a rollback to 1, walks on below 5.
func TestRollbackWalkStartsAgainAfterAnApply(t *testing.T) {
	e := newEnv(t)
	e.withRunner()
	run := e.withDeployRunner()
	e.register("web1", crafterTesting)
	e.deploy(run, "A", false)
	e.deploy(run, "B", false)
	e.deploy(run, "C", false)
	e.rollbackApplied(run, "rollback to 2", "B", 4)
	e.rollbackApplied(run, "rollback to 1", "A", 5)
	if d := e.deploy(run, "D", false); d.Revision != 6 {
		t.Fatalf("the apply of D: %+v", d)
	}

	e.rollbackApplied(run, "rollback to 5", "A", 7)
	e.rollbackApplied(run, "rollback to 4", "B", 8)
	e.rollbackApplied(run, "rollback to 3", "C", 9)
	// Below 3: B (2) and A (1) differ from C and were applied.
	e.rollbackApplied(run, "rollback to 2", "B", 10)
}

// keepDevState is devState with keep_versions 1 and, unless kept is "",
// the key kept.
func keepDevState(version, kept string) string {
	doc := devState(version) + "    keep_versions: 1\n"
	if kept != "" {
		doc += "    kept: " + kept + "\n"
	}
	return doc
}

func TestRollbackPicksWithoutComparingKept(t *testing.T) {
	e := newEnv(t)
	e.withRunner()
	run := e.withDeployRunner()
	hello := helloOf("web1", crafterTesting)
	hello.Modules[0].Slots = true
	if err := e.st.UpsertAgent(hello, e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	e.applyRequest(run, api.PlanRequest{Source: "file", State: keepDevState("7", "")}, false)
	e.applyRequest(run, api.PlanRequest{Source: "file", State: keepDevState("8", `[{version: "7"}]`)}, false)
	// Version 7 removed by hand: revision 3 differs from 2 only in kept.
	e.applyRequest(run, api.PlanRequest{Source: "file", State: keepDevState("8", "[]")}, false)

	p := e.rollbackPlan(0)
	if p.Source != "rollback to 1" || devVersion(p) != "7" {
		t.Fatalf("plan: source %q, version %q", p.Source, devVersion(p))
	}
}

func TestRetryCannotUndoLaterSuccess(t *testing.T) {
	e := newEnv(t)
	e.withRunner()
	run := e.withDeployRunner()
	e.register("web1", crafterTesting)
	failed := e.deploy(run, "1", true)
	e.deploy(run, "2", false)
	code, body := e.do("POST", plansPath, e.user, map[string]any{"source": "retry", "deployment": failed.ID})
	if code != 422 || !strings.Contains(string(body), "rollback") {
		t.Fatalf("%d %s", code, body)
	}
}

func TestRetryAlreadyRecovered(t *testing.T) {
	e := newEnv(t)
	runner := e.withRunner()
	run := e.withDeployRunner()
	e.register("web1", crafterTesting)
	failed := e.deploy(run, "1", true)
	svc := mustState(t, devState("1")).Services["dev"]
	if err := e.st.ReplaceAgentServices("web1", []api.ServiceStatus{{Product: "crafter", Environment: "testing", Service: "dev", Module: svc.Module, Released: &svc, At: e.clock.Now()}}); err != nil {
		t.Fatal(err)
	}
	runner.set("web1", "dev", &module.StatusResponse{Present: true, Converged: true, Version: "1"})
	d := e.applyRequest(run, api.PlanRequest{Source: "retry", Deployment: failed.ID}, false)
	if d.Status != "applied" || d.RetryOf != failed.ID || d.Revision != failed.Revision || len(d.Steps) != 0 {
		t.Fatalf("unexpected retry %+v", d)
	}
}

func TestRollbackConfirmsReplacement(t *testing.T) {
	e := newEnv(t)
	e.withRunner()
	run := e.withDeployRunner()
	e.register("web1", crafterTesting)
	e.deploy(run, "1", false)
	e.deploy(run, "2", false)
	now := e.clock.Now()
	deadline := now.Add(time.Hour)
	old := &api.Deployment{PlanID: e.readyPlan(2, "3"), Status: "running", Stage: "prepare", Started: now,
		Recovery: &api.Recovery{Attempt: 1, Started: now, FirstFailure: &now, PausedAt: &now, Deadline: &deadline, NextAttempt: &deadline,
			Policy: api.RetryPolicy{Enabled: true, Timeout: time.Hour, Intervals: []time.Duration{time.Minute}, RemindEvery: time.Hour}}}
	if _, err := e.st.StartDeployment(old); err != nil {
		t.Fatal(err)
	}
	if err := e.s.deployer.Resume(); err != nil {
		t.Fatal(err)
	}
	p := e.rollbackPlan(1)
	if p.Replaces != old.ID {
		t.Fatalf("missing replacement id: %+v", p)
	}
	if code, _ := e.apply(p.ID); code != 409 {
		t.Fatalf("unconfirmed replacement: %d", code)
	}
	if code, _ := e.do("POST", plansPath, e.user, api.PlanRequest{Source: "retry", Deployment: old.ID}); code != 422 {
		t.Fatalf("retry of active deployment: %d", code)
	}
	path := fmt.Sprintf("/api/v1/plans/%d/apply?replace=%d", p.ID, old.ID)
	code, body := e.do("POST", path, e.user, nil)
	if code != 202 {
		t.Fatalf("%d: %s", code, body)
	}
	var d api.Deployment
	decode(t, body, &d)
	e.finished(d.ID)
	previous, err := e.st.Deployment(old.ID)
	if err != nil || d.Replaces != old.ID || previous.Status != "superseded" || previous.ReplacedBy != d.ID {
		t.Fatalf("replacement %+v previous %+v err %v", d, previous, err)
	}
}
