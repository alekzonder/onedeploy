package server

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/intake"
	"github.com/alekzonder/onedeploy/internal/notify"
	"github.com/alekzonder/onedeploy/internal/reconciler"
	rt "github.com/alekzonder/onedeploy/internal/registry/registrytest"
	"github.com/alekzonder/onedeploy/internal/server/config"
	"github.com/alekzonder/onedeploy/internal/state"
	"github.com/alekzonder/onedeploy/internal/testmods"
)

// TestReleaseFailedIsNotified: a set of the registry that cannot make a
// release is told about once, with the reason and the images; no release
// is stored.
func TestReleaseFailedIsNotified(t *testing.T) {
	e := newAutoSetEnv(t)
	rec := e.recordNotifications()
	e.image("crafter/deploy-config", "5", rt.File{Name: ".onedeploy.yaml",
		Body: []byte("product: crafter\ndefaults: {module: docker}\nservices:\n  web: {environments: {testing: {}}}\n")})
	for range 3 {
		if l, _ := e.s.watcher.Look(context.Background(), "crafter"); l.Set == nil || l.Set.State != intake.SetUnusable {
			t.Fatalf("look %+v", l)
		}
	}
	msgs := rec.all()
	if len(msgs) != 1 || msgs[0].Title != "RELEASE FAILED crafter" || msgs[0].Kind != notify.KindReleaseFailed || msgs[0].Level != notify.LevelError ||
		!strings.HasPrefix(msgs[0].Text, "reason: description: ") ||
		!strings.Contains(msgs[0].Text, "\ndescription: "+e.desc+" 5\n") ||
		!strings.HasSuffix(msgs[0].Text, "\nlook: onedeploy release next crafter") {
		t.Fatalf("%+v", msgs)
	}
	if row, err := e.st.LatestRelease("crafter"); err != nil || row != nil {
		t.Errorf("stored %+v %v", row, err)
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
	if err := e.st.AppendLog(id, "web1", "dev", "", lines); err != nil {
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
	cfg.Notify = config.Notify{Enabled: true, Command: "onenotify", Tags: []string{"deploy"}, On: []string{notify.KindAgentOffline}}
	e := newEnvWith(t, cfg)
	goOffline := func(e *env) {
		e.hello()
		e.s.sweepPresence()
		e.clock.Advance(e.cfg.AgentTimeout + time.Second)
		e.s.sweepPresence()
	}
	goOffline(e)
	e.hello()
	e.s.sweepPresence() // agent-online is not in on
	waitFor(t, "onenotify called", func() bool {
		calls, err := testmods.OnenotifyCalls(dir)
		return err == nil && len(calls) == 1
	})
	e.s.Close()
	calls, err := testmods.OnenotifyCalls(dir)
	if err != nil || len(calls) != 1 {
		t.Fatalf("%+v %v", calls, err)
	}
	if got := strings.Join(calls[0].Args, " "); got != "send --title=AGENT OFFLINE web1 --level=warning --text-file=- --tag=deploy" {
		t.Errorf("args %s", got)
	}
	if !strings.Contains(calls[0].Stdin, "serves: crafter/testing") {
		t.Errorf("stdin %q", calls[0].Stdin)
	}

	// notify off: onenotify is never run.
	dir = t.TempDir()
	t.Setenv("FAKE_ONENOTIFY_DIR", dir)
	e = newEnv(t)
	goOffline(e)
	e.s.Close()
	if calls, _ := testmods.OnenotifyCalls(dir); len(calls) != 0 {
		t.Errorf("notify off: %+v", calls)
	}
}

func TestRecoveryStatusAndWarning(t *testing.T) {
	e := newEnv(t)
	rec := e.recordNotifications()
	d := &api.Deployment{ID: 4, Product: "crafter", Environment: "testing", Status: "running", Recovery: &api.Recovery{Attempt: 2}}
	st := environmentSync(syncInput{running: d})
	if st.Sync != api.SyncApplying || st.DeploymentID != 4 || st.Recovery == nil || st.Recovery.Attempt != 2 {
		t.Errorf("%+v", st)
	}
	e.s.notifyRecovery(d, nil)
	if msgs := rec.all(); len(msgs) != 1 || msgs[0].Title != "BLOCKED crafter/testing" {
		t.Fatal(msgs)
	}
}
