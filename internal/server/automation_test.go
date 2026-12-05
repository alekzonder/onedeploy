package server

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	rt "github.com/alekzonder/onedeploy/internal/registry/registrytest"
	"github.com/alekzonder/onedeploy/internal/server/config"
	"github.com/alekzonder/onedeploy/internal/store"
)

// devRelease is a release of crafter with dev at the version, in testing
// and production.
func devRelease(version string) []byte {
	return []byte(fmt.Sprintf(`format: 1
product: crafter
revision: 9f8e7d6c5b4a39281706f5e4d3c2b1a098765432
created: 2026-12-03T10:00:00Z
spec:
  product: crafter
  services:
    dev:
      module: docker
      artifact: { ref: registry.example/crafter/dev }
      where: { role: web }
      environments:
        testing: {}
        production: {}
artifacts:
  registry.example/crafter/dev: { version: "%s", revision: 9f8e7d6c5b4a39281706f5e4d3c2b1a098765432 }
`, version))
}

func (e *env) pushDev(version string) {
	e.t.Helper()
	if code, body := e.do("POST", "/api/v1/products/crafter/releases", e.user, devRelease(version)); code != 201 && code != 200 {
		e.t.Fatalf("push: %d %s", code, body)
	}
}

func TestPlanWithoutSourceIsAuto(t *testing.T) {
	e := newEnv(t)
	e.withRunner()
	e.withDeployRunner()
	e.register("web1", crafterTesting)
	e.pushDev("14")
	for _, body := range []any{struct{}{}, api.PlanRequest{Source: "auto"}} {
		code, raw := e.do("POST", plansPath, e.user, body)
		var p api.Plan
		decode(t, raw, &p)
		if code != 201 || !p.Auto || p.Source != "release 1" || p.Status != "ready" || p.By != "alice" {
			t.Fatalf("%d %s", code, raw)
		}
	}
	code, raw := e.do("POST", plansPath, e.user, api.PlanRequest{Source: "latest"})
	var latest api.Plan
	decode(t, raw, &latest)
	if code != 201 || latest.Auto || latest.Source != "release 1" {
		t.Fatalf("latest: %d %s", code, raw)
	}
	// Applying the plan of source auto by hand sets no hold.
	code, raw = e.apply(2)
	var d api.Deployment
	decode(t, raw, &d)
	if code != 202 || d.HoldSet != nil {
		t.Fatalf("apply: %d %s", code, raw)
	}
	e.finished(d.ID)
	if es := e.envState(); es.Hold {
		t.Errorf("hold: %+v", es)
	}
	// Production comes after testing: nothing was verified there.
	code, raw = e.do("POST", "/api/v1/products/crafter/environments/production/plans", e.user, struct{}{})
	if code != 422 || errorOf(t, raw).Error != "no release has been verified on testing yet" {
		t.Errorf("production: %d %s", code, raw)
	}
	if code, raw = e.do("POST", plansPath, e.user, api.PlanRequest{Source: "auto", Release: 1}); code != 400 {
		t.Errorf("auto with a release: %d %s", code, raw)
	}
}

func TestAcceptedReleaseTriggersTheProduct(t *testing.T) {
	e := newEnv(t)
	auto := e.withAutomation()
	e.pushDev("14")
	e.pushDev("14") // the same content again: nothing new
	if _, triggers := auto.calls(); !slices.Equal(triggers, []string{"crafter/production", "crafter/testing"}) {
		t.Errorf("triggers %q", triggers)
	}
}

// TestPresenceTransitions: the first look only notes who is online; then
// an agent that went silent for agent_timeout, and one that says hello
// again, are reported with the pairs they serve, and those are triggered.
func TestPresenceTransitions(t *testing.T) {
	e := newEnv(t)
	auto := e.withAutomation()
	e.hello()
	if got := e.s.presence(); got != nil {
		t.Fatalf("the first look: %+v", got)
	}
	if got := e.s.presence(); got != nil {
		t.Fatalf("nothing changed: %+v", got)
	}
	e.clock.Advance(e.cfg.AgentTimeout + time.Second)
	got := e.s.presence()
	if len(got) != 1 || got[0].Agent != "web1" || got[0].Online || !slices.Equal(got[0].Pairs, []api.Pair{crafterTesting}) {
		t.Fatalf("offline: %+v", got)
	}
	e.s.sweepPresence()
	if _, triggers := auto.calls(); len(triggers) != 0 {
		t.Fatalf("a transition reported twice: %q", triggers)
	}
	e.hello() // reports web1 online again, and triggers its pair
	if _, triggers := auto.calls(); !slices.Equal(triggers, []string{"crafter/testing"}) {
		t.Errorf("triggers %q", triggers)
	}
	if got := e.s.presence(); got != nil {
		t.Errorf("after the hello: %+v", got)
	}
	if !strings.Contains(e.logText(), `msg="agent came online" agent=web1`) {
		t.Errorf("log:\n%s", e.logText())
	}
}

func TestStatusShowsAutomation(t *testing.T) {
	e := newEnv(t)
	path := "/api/v1/products/crafter/environments/testing"
	code, raw := e.do("GET", path, e.user, nil)
	if code != 200 || strings.Contains(string(raw), `"automation"`) {
		t.Fatalf("%d %s", code, raw)
	}
	if err := e.st.SetAutoAttempt("crafter", "testing", store.AutoAttempt{TargetHash: "h", TargetRelease: 14, Outcome: "deploy-failed"}); err != nil {
		t.Fatal(err)
	}
	code, raw = e.do("GET", path, e.user, nil)
	var st api.EnvironmentStatus
	decode(t, raw, &st)
	if code != 200 || st.Automation == nil || st.Automation.Outcome != "deploy-failed" || st.Automation.TargetRelease != 14 {
		t.Fatalf("%d %s", code, raw)
	}
	code, raw = e.do("GET", "/api/v1/status", e.user, nil)
	if code != 200 || !strings.Contains(string(raw), `"automation":{"outcome":"deploy-failed","target_release":14}`) {
		t.Errorf("%d %s", code, raw)
	}
}

// TestAutomationRunsWithTheServer: a server with automation applies a
// release on its own, logs the events, and stops cleanly.
func TestAutomationRunsWithTheServer(t *testing.T) {
	e := newEnvWithOptions(t, testConfig(), WithAutomation())
	e.withRunner()
	e.withDeployRunner()
	e.hello()
	_, stopped, cancel := e.start()
	e.pushDev("14")
	waitFor(t, "the release applied", func() bool {
		d, err := e.st.Desired("crafter", "testing")
		return err == nil && d != nil && d.By == "automation" && strings.Contains(e.logText(), "apply-succeeded")
	})
	es := e.envState()
	if es.Hold || es.VerifiedRelease != 1 || es.AutoOutcome != "applied" {
		t.Errorf("%+v", es)
	}
	code, raw := e.do("GET", "/api/v1/products/crafter/environments/testing", e.user, nil)
	var st api.EnvironmentStatus
	decode(t, raw, &st)
	if code != 200 || st.Automation == nil || !st.Automation.AtTarget || st.Automation.TargetRelease != 1 {
		t.Errorf("status after the apply of automation: %d %s", code, raw)
	}
	for _, want := range []string{
		`msg=event kind=plan-ready product=crafter environment=testing plan=1 deployment=0 text="crafter/testing: plan 1 for release 1 is ready: 1 to create; applying it"`,
		`msg=event kind=apply-succeeded product=crafter environment=testing plan=1 deployment=1 text="crafter/testing: deployment 1 of plan 1 (release 1) applied: revision 1"`,
	} {
		if !strings.Contains(e.logText(), want) {
			t.Errorf("the log lacks %s:\n%s", want, e.logText())
		}
	}
	cancel()
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
}

// TestStatusSaysWhyAutomationWaits: the status of an environment that has
// nothing verified on the environment its after names carries the reason;
// it is gone once automation has a target there.
func TestStatusSaysWhyAutomationWaits(t *testing.T) {
	e := newEnvWithOptions(t, testConfig(), WithAutomation())
	e.withRunner()
	e.withDeployRunner()
	e.hello()
	_, stopped, cancel := e.start()
	status := func(env string) api.EnvironmentStatus {
		code, raw := e.do("GET", "/api/v1/products/crafter/environments/"+env, e.user, nil)
		var st api.EnvironmentStatus
		decode(t, raw, &st)
		if code != 200 {
			t.Fatalf("%d %s", code, raw)
		}
		return st
	}
	waitFor(t, "the reason on production", func() bool {
		return status("production").AutomationWaiting == "no release has been verified on testing yet"
	})
	// On hold there is no reason: at once, before a pass of production ...
	if err := e.st.SetHold("crafter", "production", true, "alice", "r"); err != nil {
		t.Fatal(err)
	}
	if st := status("production"); st.AutomationWaiting != "" || st.Hold == nil {
		t.Errorf("on hold before a pass: %+v", st)
	}
	// ... and after one, which hold through the API triggers.
	if code, raw := e.do("POST", "/api/v1/products/crafter/environments/production/hold", e.user, api.HoldRequest{}); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	if st := status("production"); st.AutomationWaiting != "" {
		t.Errorf("on hold after a pass: %+v", st)
	}
	if code, raw := e.do("POST", "/api/v1/products/crafter/environments/production/resume", e.user, api.ResumeRequest{Confirm: true}); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	waitFor(t, "the reason back on production", func() bool {
		return status("production").AutomationWaiting == "no release has been verified on testing yet"
	})
	e.pushDev("14")
	waitFor(t, "release 1 verified on testing", func() bool { return e.envState().VerifiedRelease == 1 })
	waitFor(t, "the reason gone on production", func() bool { return status("production").AutomationWaiting == "" })
	if st := status("testing"); st.AutomationWaiting != "" {
		t.Errorf("testing: %+v", st)
	}
	cancel()
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
}

// newAutoSetEnv is newSetEnv whose crafter has release: auto, with the
// options given.
func newAutoSetEnv(t *testing.T, opts ...Option) *setEnv {
	t.Helper()
	reg := rt.New(t, "crafter/deploy-config")
	cfg := registryConfig(reg)
	p := cfg.Products["crafter"]
	p.Release = config.ReleaseAuto
	cfg.Products["crafter"] = p
	return &setEnv{env: newEnvWithOptions(t, cfg, opts...), reg: reg,
		desc: reg.RefOf("crafter/deploy-config"), api: reg.RefOf("crafter/api"), wb: reg.RefOf("crafter/web")}
}

// cleanReport is a report of the builder whose every build is done.
const cleanReport = `{"format":1,"revision":"a1b2c3d4e5f60718293a4b5c6d7e8f9012345678","subject":"fix login redirect","complete":true,"builds":[{"build":"api","status":"built"},{"build":"web","status":"skipped"}]}`

// TestAutoReleaseTriggersAutomation: a release the watcher makes on its
// own is planned by automation like a pushed one, with no command.
func TestAutoReleaseTriggersAutomation(t *testing.T) {
	e := newAutoSetEnv(t, WithAutomation())
	e.withRunner()
	e.withDeployRunner()
	e.hello()
	e.description("4")
	e.image("crafter/api", "15")
	e.image("crafter/web", "32")
	e.report(e.publisher, cleanReport)
	_, stopped, cancel := e.start()
	waitFor(t, "the plan of release 1 on testing", func() bool {
		plans, err := e.st.Plans("crafter", "testing", 0)
		return err == nil && len(plans) > 0 && plans[len(plans)-1].Source == "release 1" && plans[len(plans)-1].Auto
	})
	row, err := e.st.LatestRelease("crafter")
	if err != nil || row.Number != 1 || row.MadeBy != store.MadeByReport || row.Revision != reportCommit {
		t.Fatalf("release %+v %v", row, err)
	}
	cancel()
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
}
