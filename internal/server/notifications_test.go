package server

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/notify"
	"github.com/alekzonder/onedeploy/internal/reconciler"
	"github.com/alekzonder/onedeploy/internal/server/config"
	"github.com/alekzonder/onedeploy/internal/state"
	"github.com/alekzonder/onedeploy/internal/testmods"
)

// rejectedDoc is a release of crafter whose dev has no artifact.
const rejectedDoc = `format: 1
product: crafter
revision: a1b2c3d4e5f60718293a4b5c6d7e8f9012345678
subject: add the dev service
created: 2026-12-03T10:00:00Z
spec:
  product: crafter
  services:
    dev:
      module: docker
      artifact: { ref: registry.example/crafter/dev }
      environments:
        testing: {}
artifacts: {}
`

// TestReleaseRejectedIsNotified: a rejected release newly stored is told
// about once, with the reason and the commit of the document.
func TestReleaseRejectedIsNotified(t *testing.T) {
	e := newEnv(t)
	rec := e.recordNotifications()
	for range 2 {
		if code, body := e.do("POST", "/api/v1/products/crafter/releases", e.publisher, []byte(rejectedDoc)); code != 422 {
			t.Fatalf("%d %s", code, body)
		}
	}
	msgs := rec.all()
	if len(msgs) != 1 || msgs[0].Title != "RELEASE REJECTED crafter" || msgs[0].Kind != notify.KindReleaseRejected ||
		!strings.HasPrefix(msgs[0].Text, "release: 1\nreason: ") || !strings.HasSuffix(msgs[0].Text, "\ncommit: a1b2c3d add the dev service") {
		t.Fatalf("%+v", msgs)
	}
}

// TestEventsAreNotifiedWithTheirDetails: the events of automation are
// logged as before and notified with what the store knows: the release's
// commit, the deploy mode, the failed step and its last log lines.
func TestEventsAreNotifiedWithTheirDetails(t *testing.T) {
	e := newEnv(t)
	rec := e.recordNotifications()
	e.pushDev("14")
	at := e.clock.Now()
	plan := &api.Plan{ID: 5, Product: "crafter", Environment: "testing", Source: "release 1", Status: "applying", Auto: true,
		Actions: []api.Action{{Agent: "web1", Service: "dev", Action: state.Create,
			To: &state.Service{Module: "docker", Artifact: state.Artifact{Version: "14", Revision: "9f8e7d6c5b4a"}}}}}
	d := &api.Deployment{PlanID: 5, Product: "crafter", Environment: "testing", Status: "running", Stage: "release", Started: at, By: "automation",
		Steps: []api.Step{{Seq: 1, Stage: "release", Agent: "web1", Service: "dev", Kind: "release", Status: "pending"}}}
	id, err := e.st.AddDeployment(d)
	if err != nil {
		t.Fatal(err)
	}
	var lines []api.LogLine
	for i := range 25 {
		lines = append(lines, api.LogLine{Time: at, Text: "health " + strings.Repeat("x", i%3)})
	}
	if err := e.st.AppendLog(id, "web1", "dev", lines); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetStep(id, api.Step{Seq: 1, Stage: "release", Agent: "web1", Service: "dev", Kind: "release", Status: "failed",
		Error: "not healthy"}, 0); err != nil {
		t.Fatal(err)
	}
	end := at.Add(75 * time.Second)
	d.Status, d.Finished, d.Error = "failed", &end, "release dev on web1: not healthy"
	if err := e.st.FinishDeployment(d, "failed"); err != nil {
		t.Fatal(err)
	}
	e.s.notifyEvent(reconciler.Event{Kind: reconciler.EventApplyFailed, Product: "crafter", Environment: "testing", Plan: plan,
		Deployment: d, Text: "crafter/testing: deployment 1 failed"})
	e.s.notifyEvent(reconciler.Event{Kind: reconciler.EventPlanReady, Product: "crafter", Environment: "production", Plan: plan,
		Text: "ready"})
	msgs := rec.all()
	if len(msgs) != 2 {
		t.Fatalf("%+v", msgs)
	}
	failed := msgs[0].Text
	for _, want := range []string{"failed at: release dev on web1\nerror: not healthy\n", "source: release 1 (9f8e7d6",
		"retry: onedeploy retry crafter testing"} {
		if !strings.Contains(failed, want) {
			t.Errorf("apply-failed lacks %q:\n%s", want, failed)
		}
	}
	if n := strings.Count(failed, "\n  health"); n != 20 {
		t.Errorf("%d log lines:\n%s", n, failed)
	}
	if !strings.HasSuffix(msgs[1].Text, "\napply: onedeploy apply 5") {
		t.Errorf("production is approve:\n%s", msgs[1].Text)
	}
	if !strings.Contains(e.logText(), `msg=event kind=apply-failed product=crafter environment=testing plan=5`) {
		t.Errorf("the event is not logged:\n%s", e.logText())
	}
}

// TestNotifyThroughOnenotify: a master with notify enabled hands its
// messages to onenotify (the fake, first in PATH) without waiting for it;
// without notify nothing is run.
func TestNotifyThroughOnenotify(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", testmods.FakeOnenotify()+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_ONENOTIFY_DIR", dir)
	cfg := testConfig()
	cfg.Notify = config.Notify{Enabled: true, Command: "onenotify", Tags: []string{"deploy"}, On: []string{notify.KindReleaseRejected}}
	e := newEnvWith(t, cfg)
	if code, _ := e.do("POST", "/api/v1/products/crafter/releases", e.publisher, []byte(rejectedDoc)); code != 422 {
		t.Fatal(code)
	}
	e.hello()
	e.clock.Advance(e.cfg.AgentTimeout + time.Second)
	e.s.sweepPresence() // agent-offline is not in on
	waitFor(t, "onenotify called", func() bool {
		calls, err := testmods.OnenotifyCalls(dir)
		return err == nil && len(calls) == 1
	})
	e.s.Close()
	calls, err := testmods.OnenotifyCalls(dir)
	if err != nil || len(calls) != 1 {
		t.Fatalf("%+v %v", calls, err)
	}
	if got := strings.Join(calls[0].Args, " "); got != "send --title=RELEASE REJECTED crafter --level=error --text-file=- --tag=deploy" {
		t.Errorf("args %s", got)
	}
	if !strings.Contains(calls[0].Stdin, "commit: a1b2c3d add the dev service") {
		t.Errorf("stdin %q", calls[0].Stdin)
	}

	// notify off: onenotify is never run.
	dir = t.TempDir()
	t.Setenv("FAKE_ONENOTIFY_DIR", dir)
	e = newEnv(t)
	if code, _ := e.do("POST", "/api/v1/products/crafter/releases", e.publisher, []byte(rejectedDoc)); code != 422 {
		t.Fatal(code)
	}
	e.s.Close()
	if calls, _ := testmods.OnenotifyCalls(dir); len(calls) != 0 {
		t.Errorf("notify off: %+v", calls)
	}
}
