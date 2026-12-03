package planner

import (
	"reflect"
	"testing"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/state"
)

func TestPlace(t *testing.T) {
	target := &state.State{Services: map[string]state.Service{
		"any":  {},
		"web":  {Where: map[string]string{"role": "web"}},
		"both": {Where: map[string]string{"role": "web", "zone": "a"}},
		"none": {Where: map[string]string{"role": "db"}},
	}}
	agents := []api.Agent{
		{Name: "c", Labels: map[string]string{"role": "web", "zone": "a", "extra": "x"}},
		{Name: "a", Labels: map[string]string{"role": "web", "zone": "b"}},
		{Name: "b", Labels: nil},
	}
	got := Place(target, agents)
	want := map[string][]string{
		"any":  {"a", "b", "c"},
		"web":  {"a", "c"},
		"both": {"c"},
		"none": nil,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Place = %v, want %v", got, want)
	}
}

func TestPlacementChecks(t *testing.T) {
	t.Run("offline agent", func(t *testing.T) {
		f := newFixture(t)
		f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
		f.agent(t, "b", map[string]string{"role": "web"}, fakeModule())
		f.setOffline("b")
		p := f.build(t, fileSource(stateDoc("prod", "1", 0)))
		wantCheck(t, p, "placement", "agent b is offline (last seen 2026-12-03T10:00:00Z)")
		if p.Status != "failed" {
			t.Errorf("status %q", p.Status)
		}
		if n := len(f.run.callsOf("b")); n != 0 {
			t.Errorf("%d tasks sent to the offline agent", n)
		}
	})
	t.Run("disabled agent is not expected", func(t *testing.T) {
		f := newFixture(t)
		f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
		f.agent(t, "b", map[string]string{"role": "web"}, fakeModule())
		if err := f.st.SetAgentDisabled("b", true); err != nil {
			t.Fatal(err)
		}
		f.setOffline("b")
		p := f.build(t, fileSource(stateDoc("prod", "1", 0)))
		if p.Status != "ready" || describeActions(p) != "a/web:create[]" {
			t.Errorf("status %q checks %+v actions %s", p.Status, p.Checks, describeActions(p))
		}
	})
	t.Run("agent of another pair is not expected", func(t *testing.T) {
		f := newFixture(t)
		f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
		if err := f.st.UpsertAgent(api.Hello{Name: "z", Labels: map[string]string{"role": "web"},
			Serves: []api.Pair{{Product: "shop", Environment: "test"}}}, testNow); err != nil {
			t.Fatal(err)
		}
		f.setOffline("z")
		p := f.build(t, fileSource(stateDoc("prod", "1", 0)))
		if p.Status != "ready" || describeActions(p) != "a/web:create[]" {
			t.Errorf("status %q checks %+v actions %s", p.Status, p.Checks, describeActions(p))
		}
	})
	t.Run("no matching agent", func(t *testing.T) {
		f := newFixture(t)
		f.agent(t, "a", map[string]string{"role": "db"}, fakeModule())
		p := f.build(t, fileSource(stateDoc("prod", "1", 0)))
		wantCheck(t, p, "placement", "service web: no agent matches where {role: web}")
		if p.Status != "failed" {
			t.Errorf("status %q", p.Status)
		}
	})
	t.Run("no agent at all", func(t *testing.T) {
		f := newFixture(t)
		p := f.build(t, fileSource("format: 1\nproduct: shop\nenvironment: prod\nservices:\n  web: {module: fake, artifact: {ref: img/web, version: \"1\"}}\n"))
		wantCheck(t, p, "placement", "service web: no agent serves shop/prod")
	})
	t.Run("agent without the module", func(t *testing.T) {
		f := newFixture(t)
		f.agent(t, "a", map[string]string{"role": "web"})
		f.agent(t, "b", map[string]string{"role": "web"}, fakeModule())
		p := f.build(t, fileSource(stateDoc("prod", "1", 0)))
		wantCheck(t, p, "state", "service web on a: module fake is not installed")
		wantCheck(t, p, "placement")
		if p.Status != "failed" || len(f.run.callsOf("a")) != 0 || describeActions(p) != "b/web:create[]" {
			t.Errorf("status %q, calls to a %d, actions %s", p.Status, len(f.run.callsOf("a")), describeActions(p))
		}
	})
}

func TestChecksAlwaysAllInOrder(t *testing.T) {
	f := newFixture(t)
	p := f.build(t, fileSource(stateDoc("prod", "1", 0)))
	var names []string
	for _, c := range p.Checks {
		names = append(names, c.Name)
	}
	if !reflect.DeepEqual(names, []string{"state", "placement", "artifact", "secrets"}) {
		t.Errorf("checks %v", names)
	}
}
