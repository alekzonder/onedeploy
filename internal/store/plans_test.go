package store

import (
	"encoding/json"
	"testing"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/params"
	"github.com/alekzonder/onedeploy/internal/state"
)

func planService() state.Service {
	var p params.Map
	if err := json.Unmarshal([]byte(`{"cpus":0.50,"replicas":2,"env":{"A":"1"}}`), &p); err != nil {
		panic(err)
	}
	return state.Service{
		Module:   "docker",
		Artifact: state.Artifact{Ref: "img", Version: "1.0"},
		Params:   p,
	}
}

func TestPlanRoundTrip(t *testing.T) {
	s, _ := openTemp(t)
	svc := planService()
	p := &api.Plan{
		Product: "shop", Environment: "prod", Source: "release 3", Status: "ready", BaseRevision: 4,
		Target:   &state.State{Format: 1, Product: "shop", Environment: "prod", Services: map[string]state.Service{"web": svc}},
		Actions:  []api.Action{{Agent: "a1", Service: "web", Action: state.Create, To: &svc, Downtime: true, ReleaseTimeoutMS: 5000, Fields: []string{"params"}}},
		Checks:   []api.Check{{Name: "state", OK: true, Details: []string{"fine"}}},
		Warnings: []string{"careful"},
		By:       "alice",
	}
	id, err := s.AddPlan(p)
	if err != nil || id == 0 || p.ID != id {
		t.Fatalf("id=%d p.ID=%d err=%v", id, p.ID, err)
	}
	got, err := s.Plan(id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "ready" || got.BaseRevision != 4 || got.By != "alice" || got.Source != "release 3" || got.Created.IsZero() {
		t.Errorf("%+v", got)
	}
	web := got.Target.Services["web"]
	if !web.Equal(svc) {
		t.Errorf("target service differs: %+v", web)
	}
	b, _ := json.Marshal(web.Params)
	if string(b) != `{"cpus":0.50,"env":{"A":"1"},"replicas":2}` {
		t.Errorf("params as stored: %s", b)
	}
	if len(got.Actions) != 1 || got.Actions[0].To == nil || !got.Actions[0].To.Equal(svc) || got.Actions[0].Action != state.Create ||
		!got.Actions[0].Downtime || got.Actions[0].ReleaseTimeoutMS != 5000 || got.Actions[0].From != nil {
		t.Errorf("actions: %+v", got.Actions)
	}
	if len(got.Checks) != 1 || got.Checks[0].Name != "state" || len(got.Warnings) != 1 {
		t.Errorf("%+v %+v", got.Checks, got.Warnings)
	}
	if _, err := s.Plan(999); err == nil {
		t.Error("unknown plan must fail")
	}
}

func TestPlansListing(t *testing.T) {
	s, _ := openTemp(t)
	for _, pe := range [][2]string{{"shop", "prod"}, {"shop", "dev"}, {"blog", "prod"}, {"shop", "prod"}} {
		if _, err := s.AddPlan(&api.Plan{Product: pe[0], Environment: pe[1], Status: "ready", By: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	all, _ := s.Plans("", "", 0)
	if len(all) != 4 || all[0].ID != 4 {
		t.Errorf("all: %+v", all)
	}
	shop, _ := s.Plans("shop", "", 0)
	prod, _ := s.Plans("shop", "prod", 1)
	if len(shop) != 3 || len(prod) != 1 || prod[0].ID != 4 {
		t.Errorf("%d %+v", len(shop), prod)
	}
}

func TestStalePlans(t *testing.T) {
	s, _ := openTemp(t)
	mk := func(product, env, status string) int64 {
		id, err := s.AddPlan(&api.Plan{Product: product, Environment: env, Status: status, By: "x"})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	a, b := mk("shop", "prod", "ready"), mk("shop", "prod", "ready")
	failed, other := mk("shop", "prod", "failed"), mk("shop", "dev", "ready")
	if err := s.StalePlans("shop", "prod", b); err != nil {
		t.Fatal(err)
	}
	want := map[int64]string{a: "stale", b: "ready", failed: "failed", other: "ready"}
	for id, st := range want {
		if p, _ := s.Plan(id); p.Status != st {
			t.Errorf("plan %d: %q want %q", id, p.Status, st)
		}
	}
	if err := s.SetPlanStatus(b, "applying", 9); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.Plan(b); p.Status != "applying" || p.DeploymentID != 9 {
		t.Errorf("%+v", p)
	}
	if err := s.SetPlanStatus(999, "x", 0); err == nil {
		t.Error("unknown plan must fail")
	}
}
