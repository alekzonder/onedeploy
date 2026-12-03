package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/alekzonder/onedeploy/internal/api"
)

func TestPlanRequestSources(t *testing.T) {
	a := &app{}
	for _, c := range []struct {
		release string
		want    api.PlanRequest
	}{
		{"", api.PlanRequest{Source: "auto"}},
		{"latest", api.PlanRequest{Source: "latest"}},
		{"118", api.PlanRequest{Source: "release", Release: 118}},
	} {
		got, err := a.planRequest("", c.release, 0, false)
		if err != nil || got != c.want {
			t.Errorf("--release %q: %+v %v", c.release, got, err)
		}
	}
	for _, bad := range []string{"0", "-1", "x", "1.5", "Latest"} {
		if _, err := a.planRequest("", bad, 0, false); err == nil || !strings.Contains(err.Error(), "want a number from 1 or latest") {
			t.Errorf("--release %q: %v", bad, err)
		}
	}
	if _, err := a.planRequest("", "latest", 3, false); err == nil || !strings.Contains(err.Error(), "only one of") {
		t.Errorf("two sources: %v", err)
	}
}

func TestStatusShowsAutomation(t *testing.T) {
	for outcome, want := range map[string]string{
		"applied":       "  automation: applied: release 14 is applied\n",
		"waiting":       "  automation: waiting: the plan of release 14 waits for \"onedeploy apply\"\n",
		"plan-failed":   "  automation: plan-failed: the plan of release 14 failed its checks; automation builds it again when the target, the online agents or its secrets change\n",
		"deploy-failed": "  automation: deploy-failed: release 14 failed on this environment; automation waits for a new release, a rollback or a retry\n",
	} {
		var out bytes.Buffer
		st := api.EnvironmentStatus{Product: "crafter", Environment: "testing", Deploy: "auto", Sync: "empty",
			Automation: &api.AutomationStatus{Outcome: outcome, TargetRelease: 14}}
		if err := printEnvironmentStatus(&out, st); err != nil {
			t.Fatal(err)
		}
		lines := strings.SplitAfter(out.String(), "\n")
		if len(lines) < 2 || lines[1] != want {
			t.Errorf("%s:\n%s", outcome, out.String())
		}
	}
	// A release that changes nothing here: the desired revision came from
	// an older release.
	var unchanged bytes.Buffer
	st := api.EnvironmentStatus{Product: "crafter", Environment: "testing", Deploy: "auto", Sync: "synced", Revision: 3,
		Source: "release 13", Automation: &api.AutomationStatus{Outcome: "applied", TargetRelease: 14, AtTarget: true}}
	if err := printEnvironmentStatus(&unchanged, st); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(unchanged.String(), "  automation: applied: release 14 changes nothing here; revision 3 (release 13) runs\n") {
		t.Errorf("a release that changes nothing here:\n%s", unchanged.String())
	}
	st.Source = "release 14"
	unchanged.Reset()
	if err := printEnvironmentStatus(&unchanged, st); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(unchanged.String(), "  automation: applied: release 14 is applied\n") {
		t.Errorf("the release applied:\n%s", unchanged.String())
	}
	var out bytes.Buffer
	st = api.EnvironmentStatus{Product: "crafter", Environment: "testing", Deploy: "auto", Sync: "empty",
		Automation: &api.AutomationStatus{Outcome: "deploy-failed"}}
	if err := printEnvironmentStatus(&out, st); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "  automation: deploy-failed: the target failed on this environment;") {
		t.Errorf("without a release:\n%s", out.String())
	}
	for sync, want := range map[string]string{
		"out of sync": "  automation: at release 14; the hosts differ from revision 9; automation acts on a new release only: onedeploy plan crafter testing\n",
		"synced":      "  automation: applied: release 14 is applied\n",
	} {
		out.Reset()
		st := api.EnvironmentStatus{Product: "crafter", Environment: "testing", Deploy: "auto", Sync: sync, Revision: 9, Source: "release 14",
			Automation: &api.AutomationStatus{Outcome: "applied", TargetRelease: 14, AtTarget: true}}
		if err := printEnvironmentStatus(&out, st); err != nil {
			t.Fatal(err)
		}
		if lines := strings.SplitAfter(out.String(), "\n"); len(lines) < 2 || lines[1] != want {
			t.Errorf("at the target, %s:\n%s", sync, out.String())
		}
	}
}

// TestStatusOnHoldShowsAutomationOff: on hold automation does nothing, so
// the automation line says so instead of the last attempt or the hint.
func TestStatusOnHoldShowsAutomationOff(t *testing.T) {
	for _, a := range []*api.AutomationStatus{
		{Outcome: "applied", TargetRelease: 14, AtTarget: true},
		{Outcome: "deploy-failed", TargetRelease: 14},
	} {
		var out bytes.Buffer
		st := api.EnvironmentStatus{Product: "crafter", Environment: "testing", Deploy: "auto", Sync: "out of sync", Revision: 9,
			Source: "release 15", Hold: &api.Hold{By: "alice", Reason: "by hand"}, Automation: a}
		if err := printEnvironmentStatus(&out, st); err != nil {
			t.Fatal(err)
		}
		if lines := strings.SplitAfter(out.String(), "\n"); len(lines) < 2 || lines[1] != "  automation: off (hold)\n" {
			t.Errorf("%+v:\n%s", a, out.String())
		}
	}
}

// TestStatusShowsWhyAutomationWaits: an environment automation can build
// no plan for says why on one line, escaped, also before any attempt.
func TestStatusShowsWhyAutomationWaits(t *testing.T) {
	for _, a := range []*api.AutomationStatus{nil, {Outcome: "applied", TargetRelease: 14}} {
		var out bytes.Buffer
		st := api.EnvironmentStatus{Product: "crafter", Environment: "production", Deploy: "approve", Sync: "empty",
			Automation: a, AutomationWaiting: "no release has been verified on testing yet\n  apply: x"}
		if err := printEnvironmentStatus(&out, st); err != nil {
			t.Fatal(err)
		}
		want := "  automation: waiting; no release has been verified on testing yet\\n  apply: x\n"
		if lines := strings.SplitAfter(out.String(), "\n"); len(lines) < 2 || lines[1] != want {
			t.Errorf("%+v:\n%s", a, out.String())
		}
	}
	var out bytes.Buffer
	st := api.EnvironmentStatus{Product: "crafter", Environment: "production", Deploy: "approve", Sync: "empty",
		Hold: &api.Hold{By: "alice"}, AutomationWaiting: "no release has been verified on testing yet"}
	if err := printEnvironmentStatus(&out, st); err != nil {
		t.Fatal(err)
	}
	if lines := strings.SplitAfter(out.String(), "\n"); len(lines) < 2 || lines[1] != "  automation: off (hold)\n" {
		t.Errorf("on hold:\n%s", out.String())
	}
	// On hold, automation never having acted and the master sending no
	// reason: the line is there all the same.
	out.Reset()
	st = api.EnvironmentStatus{Product: "crafter", Environment: "production", Deploy: "approve", Sync: "empty",
		Hold: &api.Hold{By: "alice"}}
	if err := printEnvironmentStatus(&out, st); err != nil {
		t.Fatal(err)
	}
	if lines := strings.SplitAfter(out.String(), "\n"); len(lines) < 2 || lines[1] != "  automation: off (hold)\n" {
		t.Errorf("on hold, no attempt and no reason:\n%s", out.String())
	}
	// A control character in the reason is shown escaped.
	if got := automationLine(api.EnvironmentStatus{AutomationWaiting: "agent \x1b[31mweb1\u202e"}); got != `waiting; agent \x1b[31mweb1\u202e` {
		t.Errorf("escaped: %q", got)
	}
}
