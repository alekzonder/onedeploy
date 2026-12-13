package server

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/store"
)

const (
	holdPath   = "/api/v1/products/crafter/environments/testing/hold"
	resumePath = "/api/v1/products/crafter/environments/testing/resume"
)

func (e *env) resume(confirm bool) api.ResumeResult {
	e.t.Helper()
	code, body := e.do("POST", resumePath, e.user, api.ResumeRequest{Confirm: confirm})
	if code != 200 {
		e.t.Fatalf("resume (confirm %v): %d %s", confirm, code, body)
	}
	var res api.ResumeResult
	decode(e.t, body, &res)
	return res
}

func (e *env) envState() store.EnvState {
	e.t.Helper()
	st, err := e.st.EnvState("crafter", "testing")
	if err != nil {
		e.t.Fatal(err)
	}
	return st
}

// hold puts crafter/testing on hold with the token and checks the answer.
func (e *env) hold(token, reason string, want api.HoldResult) {
	e.t.Helper()
	code, body := e.do("POST", holdPath, token, api.HoldRequest{Reason: reason})
	var got api.HoldResult
	decode(e.t, body, &got)
	if code != 200 || got != want {
		e.t.Fatalf("hold: %d %s, want %+v", code, body, want)
	}
}

// checkPreview checks that resume answered what automation said.
func checkPreview(t *testing.T, got, want *api.AutomationPreview) {
	t.Helper()
	if got == nil || *got != *want {
		t.Errorf("automation: %+v, want %+v", got, want)
	}
}

// checkConfirmedResume resumes, confirmed: the answer says what automation
// will do, asked after hold is cleared and before the pass is triggered.
func checkConfirmedResume(t *testing.T, e *env, auto *fakeAutomation) {
	t.Helper()
	auto.mu.Lock()
	auto.preview = &api.AutomationPreview{Action: "apply", Text: "automation will apply this plan of release 1 (deploy: auto)"}
	auto.order = nil
	auto.onPrev = func() {
		if e.envState().Hold {
			t.Error("the preview of the confirmed resume ran on hold")
		}
	}
	auto.mu.Unlock()
	res := e.resume(true)
	if res.Plan != nil || !res.Resumed || res.Hold {
		t.Errorf("resume, confirmed: %+v", res)
	}
	checkPreview(t, res.Automation, auto.preview)
	auto.mu.Lock()
	defer auto.mu.Unlock()
	if strings.Join(auto.order, ",") != "preview,trigger" {
		t.Errorf("confirmed: calls %q", auto.order)
	}
}

func TestHoldAndResumeFlow(t *testing.T) {
	e := newEnv(t)
	bob := e.token(store.KindUser, "bob", nil)
	e.hold(e.user, "investigating", api.HoldResult{By: "alice", Reason: "investigating"})
	e.hold(bob, "other", api.HoldResult{By: "alice", Reason: "investigating", Already: true})
	if st := e.envState(); !st.Hold || st.HoldBy != "alice" || st.HoldReason != "investigating" {
		t.Fatalf("state %+v", st)
	}

	auto := e.withAutomation()
	auto.plan = &api.Plan{ID: 77, Product: "crafter", Environment: "testing", Status: "ready", Actions: []api.Action{}}
	auto.preview = &api.AutomationPreview{Action: "approve", Text: "automation will leave this plan of release 1 ready for a person (deploy: approve)"}
	res := e.resume(false)
	if res.Plan == nil || res.Plan.ID != 77 || res.Resumed || !res.Hold {
		t.Errorf("resume, not confirmed: %+v", res)
	}
	checkPreview(t, res.Automation, auto.preview)
	previews, triggers := auto.calls()
	if len(previews) != 1 || previews[0] != "crafter/testing" || len(triggers) != 0 {
		t.Errorf("not confirmed: previews %q, triggers %q", previews, triggers)
	}
	if !e.envState().Hold {
		t.Error("a resume that was not confirmed cleared hold")
	}

	checkConfirmedResume(t, e, auto)
	if st := e.envState(); st.Hold || st.HoldBy != "" || st.HoldReason != "" {
		t.Errorf("state after resume %+v", st)
	}
	if _, triggers = auto.calls(); len(triggers) != 1 || triggers[0] != "crafter/testing" {
		t.Errorf("confirmed: triggers %q", triggers)
	}
	// Nothing to resume: nothing changes, nothing is triggered.
	if res = e.resume(true); res.Resumed || res.Hold || res.Automation != nil {
		t.Errorf("resume without hold: %+v", res)
	}
	if _, triggers = auto.calls(); len(triggers) != 1 {
		t.Errorf("a resume without hold triggered: %q", triggers)
	}

	want := []string{
		"alice hold.set true hold: investigating",
		"bob hold.set true already on hold by alice: investigating",
		"alice hold.resume true hold cleared",
		"alice hold.resume true not on hold",
	}
	if got := e.auditOf("hold.set", "hold.resume"); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("audit:\n%s", strings.Join(got, "\n"))
	}
}

// TestConfirmedResumeWhenThePreviewFails: hold is cleared and the pass
// triggered all the same; the answer says nothing of automation.
func TestConfirmedResumeWhenThePreviewFails(t *testing.T) {
	e := newEnv(t)
	e.hold(e.user, "", api.HoldResult{By: "alice"})
	auto := e.withAutomation()
	auto.err = errors.New("the agents did not answer")
	res := e.resume(true)
	if !res.Resumed || res.Hold || res.Automation != nil || e.envState().Hold {
		t.Errorf("resume, confirmed: %+v", res)
	}
	if _, triggers := auto.calls(); len(triggers) != 1 {
		t.Errorf("triggers %q", triggers)
	}
}

func TestResumeWithoutAutomation(t *testing.T) {
	e := newEnv(t)
	e.hold(e.user, "", api.HoldResult{By: "alice"})
	// No plan to show, and confirming only clears hold.
	if res := e.resume(false); res.Plan != nil || res.Resumed || !res.Hold {
		t.Errorf("resume, not confirmed: %+v", res)
	}
	if res := e.resume(true); res.Plan != nil || !res.Resumed || res.Hold || e.envState().Hold {
		t.Errorf("resume, confirmed: %+v", res)
	}
}

func TestHoldChecksItsCalls(t *testing.T) {
	e := newEnv(t)
	// An empty reason is fine; a reason with a control character is not.
	if code, body := e.do("POST", holdPath, e.user, api.HoldRequest{}); code != 200 {
		t.Errorf("hold without a reason: %d %s", code, body)
	}
	if code, body := e.do("POST", holdPath, e.user, api.HoldRequest{Reason: "a\x1bb"}); code != 400 ||
		errorOf(t, body).Error != "reason must not hold control characters" {
		t.Errorf("hold with a control character: %d %s", code, body)
	}
	for _, tok := range []string{e.publisher, e.agent} {
		if code, _ := e.do("POST", holdPath, tok, api.HoldRequest{}); code != 403 {
			t.Errorf("hold with a token that is not a user's: %d", code)
		}
		if code, _ := e.do("POST", resumePath, tok, api.ResumeRequest{Confirm: true}); code != 403 {
			t.Errorf("resume with a token that is not a user's: %d", code)
		}
	}
	if code, _ := e.do("POST", "/api/v1/products/crafter/environments/nope/hold", e.user, api.HoldRequest{}); code != 404 {
		t.Errorf("hold of an unknown environment: %d", code)
	}
	if code, _ := e.do("POST", "/api/v1/products/crafter/environments/nope/resume", e.user, api.ResumeRequest{}); code != 404 {
		t.Errorf("resume of an unknown environment: %d", code)
	}

	// The resume above only asked (confirm false): a question about an
	// unknown pair is not audited, as no read is; the refused hold is.
	if entries, _ := e.st.AuditEntries("crafter", "nope", 0); len(entries) != 1 || entries[0].Action != "hold.set" {
		t.Errorf("audit of crafter/nope: %+v", entries)
	}
	// A confirmed resume of an unknown pair changes something if it can:
	// refused, it is audited.
	if code, _ := e.do("POST", "/api/v1/products/crafter/environments/nope/resume", e.user, api.ResumeRequest{Confirm: true}); code != 404 {
		t.Errorf("confirmed resume of an unknown environment: %d", code)
	}
	entries, _ := e.st.AuditEntries("crafter", "nope", 0)
	if len(entries) != 2 || entries[0].Action != "hold.resume" || entries[0].OK || entries[0].Token != "alice" {
		t.Errorf("audit of crafter/nope after the confirmed resume: %+v", entries)
	}
	want := []string{
		"alice hold.set true hold",
		"alice hold.set false reason must not hold control characters",
	}
	if got := e.auditOf("hold.set", "hold.resume"); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("audit:\n%s", strings.Join(got, "\n"))
	}
}

func TestManualApplySetsHold(t *testing.T) {
	e := newEnv(t)
	e.withDeployRunner()
	code, body := e.apply(e.readyPlan(0, "12"))
	var d api.Deployment
	decode(t, body, &d)
	if code != 202 || d.HoldSet == nil || d.HoldSet.By != "alice" || d.HoldSet.Reason != "manual apply of plan 1" {
		t.Fatalf("apply: %d %s", code, body)
	}
	if st := e.envState(); !st.Hold || st.HoldBy != "alice" || st.HoldReason != "manual apply of plan 1" {
		t.Errorf("state %+v", st)
	}
	e.finished(d.ID)
	// Already on hold: the first holder stays and the answer sets nothing.
	code, body = e.apply(e.readyPlan(1, "13"))
	d = api.Deployment{}
	decode(t, body, &d)
	if code != 202 || d.HoldSet != nil {
		t.Errorf("second apply: %d %s", code, body)
	}
	if st := e.envState(); st.HoldReason != "manual apply of plan 1" {
		t.Errorf("state %+v", st)
	}
	e.finished(d.ID)
	if got := e.auditOf("plan.apply"); len(got) != 2 || got[0] != "alice plan.apply true deployment 1 of plan 1 started; hold set: manual apply of plan 1" ||
		got[1] != "alice plan.apply true deployment 2 of plan 2 started" {
		t.Errorf("audit %q", got)
	}
	// The deployment as read later has no hold_set.
	if code, body = e.do("GET", "/api/v1/deployments/1", e.user, nil); code != 200 || strings.Contains(string(body), "hold_set") {
		t.Errorf("get: %d %s", code, body)
	}
}

func TestAutoApplyDoesNotSetHold(t *testing.T) {
	e := newEnv(t)
	e.withDeployRunner()
	id := e.readyPlan(0, "12")
	p, err := e.st.Plan(id)
	if err != nil {
		t.Fatal(err)
	}
	p.ID, p.Auto = 0, true
	auto, err := e.st.AddPlan(p)
	if err != nil {
		t.Fatal(err)
	}
	code, body := e.apply(auto)
	var d api.Deployment
	decode(t, body, &d)
	if code != 202 || d.HoldSet != nil {
		t.Fatalf("apply: %d %s", code, body)
	}
	e.finished(d.ID)
	if st := e.envState(); st.Hold {
		t.Errorf("an automatic plan set hold: %+v", st)
	}
}

func TestStatusShowsHoldAndPins(t *testing.T) {
	e := newEnv(t)
	st := e.detail()
	if st.Hold != nil || len(st.Pins) != 0 || st.VerifiedRelease != 0 {
		t.Errorf("before: %+v", st)
	}
	if code, body := e.do("POST", holdPath, e.user, api.HoldRequest{Reason: "db migration"}); code != 200 {
		t.Fatalf("hold: %d %s", code, body)
	}
	if code, body := e.do("PUT", pinsPath+"/dev", e.user, api.PinRequest{Version: "12"}); code != 200 {
		t.Fatalf("pin: %d %s", code, body)
	}
	if err := e.st.SetVerifiedRelease("crafter", "testing", 4); err != nil {
		t.Fatal(err)
	}
	st = e.detail()
	if st.Hold == nil || st.Hold.By != "alice" || st.Hold.Reason != "db migration" || st.Pins["dev"] != "12" || st.VerifiedRelease != 4 {
		t.Errorf("detail: %+v", st)
	}
	code, body := e.do("GET", "/api/v1/status?product=crafter", e.user, nil)
	var all []api.EnvironmentStatus
	decode(t, body, &all)
	if code != 200 || len(all) != 2 || all[1].Environment != "testing" || all[1].Hold == nil || all[1].Pins["dev"] != "12" ||
		all[1].VerifiedRelease != 4 || all[0].Hold != nil || all[0].Pins != nil {
		t.Errorf("list: %d %s", code, body)
	}
}

func TestHoldRunningDeployment(t *testing.T) {
	for _, manual := range []bool{false, true} {
		e := newEnv(t)
		runner := e.withDeployRunner()
		runner.holdAll()
		h := helloOf("web1", crafterTesting)
		h.Instance = "web-host"
		if err := e.st.UpsertAgent(h, e.clock.Now()); err != nil {
			t.Fatal(err)
		}
		envs := e.s.cfg.Products["crafter"].Environments
		env := envs["testing"]
		env.Retry = api.RetryPolicy{Enabled: true, Timeout: time.Hour, Intervals: []time.Duration{time.Minute}, NotifyAfter: time.Minute, RemindEvery: time.Hour}
		envs["testing"] = env
		p, err := e.st.Plan(e.readyPlan(0, "12"))
		if err != nil {
			t.Fatal(err)
		}
		p.Actions[0].Instance = h.Instance
		p.Auto = !manual
		id, err := e.st.AddPlan(p)
		if err != nil {
			t.Fatal(err)
		}
		code, body := e.apply(id)
		if code != 202 {
			t.Fatalf("apply: %d %s", code, body)
		}
		var dep api.Deployment
		decode(t, body, &dep)
		select {
		case <-runner.waiting:
		case <-time.After(5 * time.Second):
			t.Fatal("no step started")
		}
		e.hold(e.user, "drain", api.HoldResult{DeploymentID: dep.ID, By: "alice", Reason: "drain"})
		e.hold(e.user, "again", api.HoldResult{DeploymentID: dep.ID, By: "alice", Reason: "drain", Already: true})
		if q := e.resume(false); !q.Hold || q.DeploymentID != dep.ID || q.Resumed {
			t.Fatal(q)
		}
		if a := e.resume(true); !a.Resumed || a.Hold != manual || a.DeploymentID != dep.ID {
			t.Fatal(a)
		}
		if st := e.envState(); st.Hold != manual {
			t.Fatal(st)
		}
	}
}
