package planner

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/state"
)

func TestReportsOfAgentsOutsideThePairAreIgnored(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.agent(t, "off", map[string]string{"role": "web"}, fakeModule())
	gone := api.Hello{Name: "gone", Version: "test", Labels: map[string]string{"role": "web"},
		Modules: nil, Serves: []api.Pair{{Product: "shop", Environment: "test"}}}
	if err := f.st.UpsertAgent(gone, testNow); err != nil {
		t.Fatal(err)
	}
	legacy := state.Service{Module: "fake", Artifact: state.Artifact{Ref: "img/legacy", Version: "3"}}
	f.reports(t, "off", map[string]*state.Service{"legacy": &legacy})
	f.reports(t, "gone", map[string]*state.Service{"legacy": &legacy})
	if err := f.st.SetAgentDisabled("off", true); err != nil {
		t.Fatal(err)
	}
	p := f.build(t, fileSource(stateDoc("prod", "1", 0)))
	if got := describeActions(p); got != "a/web:create[]" {
		t.Errorf("actions %s", got)
	}
}

func TestARemoveAloneIsAChange(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.agent(t, "b", map[string]string{"role": "db"}, fakeModule())
	f.revision(t, stateDoc("prod", "1", 0))
	f.run.set("a", "web", "status", converged())
	web := parseState(t, stateDoc("prod", "1", 0)).Services["web"]
	f.reports(t, "a", map[string]*state.Service{"web": &web})
	legacy := state.Service{Module: "fake", Artifact: state.Artifact{Ref: "img/legacy", Version: "3"}}
	f.reports(t, "b", map[string]*state.Service{"legacy": &legacy})
	p := f.build(t, fileSource(stateDoc("prod", "1", 0)))
	if p == nil || p.Status != "ready" || describeActions(p) != "a/web:none[] b/legacy:remove[]" {
		t.Fatalf("plan %+v", p)
	}
}

func TestRetryIgnoresAFailedPlanOfAnotherPair(t *testing.T) {
	f := newFixture(t)
	failed := &api.Plan{Product: "shop", Environment: "test", Source: "manual", Status: StatusFailed,
		Target: parseState(t, stateDoc("test", "1", 0)), Created: testNow, By: "alice"}
	if _, err := f.st.AddPlan(failed); err != nil {
		t.Fatal(err)
	}
	_, err := f.p.Build(context.Background(), "shop", "prod", Source{Kind: SourceRetry}, "alice")
	if !errors.Is(err, ErrCannotPlan) || err.Error() != "no plan of shop/prod yet" {
		t.Errorf("error %v", err)
	}
}

func TestEmptyTargetWarnsWhenItRemoves(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	empty := "format: 1\nproduct: shop\nenvironment: prod\nservices: {}\n"
	p := f.build(t, fileSource(empty))
	if len(p.Warnings) != 0 {
		t.Errorf("nothing removed, warnings %q", p.Warnings)
	}
	web := parseState(t, stateDoc("prod", "1", 0)).Services["web"]
	f.reports(t, "a", map[string]*state.Service{"web": &web})
	p = f.build(t, fileSource(empty))
	want := []string{"the target has no services: every service of shop/prod is removed"}
	if describeActions(p) != "a/web:remove[]" || !slices.Equal(p.Warnings, want) {
		t.Errorf("actions %s, warnings %q", describeActions(p), p.Warnings)
	}
}

func TestCheckWithoutAnAnswerIsADetail(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.run.set("a", "web", "check", api.TaskResult{OK: true})
	p := f.build(t, fileSource(stateDoc("prod", "1", 0)))
	wantCheck(t, p, CheckArtifact, "service web on a: the agent sent no answer")
	if p.Status != StatusFailed {
		t.Errorf("status %q", p.Status)
	}
}
