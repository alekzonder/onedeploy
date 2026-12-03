package store

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/state"
)

func addPlan(t *testing.T, s *Store, product, env, status string, base int) int64 {
	t.Helper()
	id, err := s.AddPlan(&api.Plan{Product: product, Environment: env, Status: status, BaseRevision: base, By: "x"})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestMovePlan(t *testing.T) {
	s, _ := openTemp(t)
	id := addPlan(t, s, "shop", "prod", "ready", 0)
	if err := s.MovePlan(id, "ready", "applying", 9); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.Plan(id); p.Status != "applying" || p.DeploymentID != 9 {
		t.Errorf("%+v", p)
	}
	// 0 keeps the deployment.
	if err := s.MovePlan(id, "applying", "applied", 0); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.Plan(id); p.Status != "applied" || p.DeploymentID != 9 {
		t.Errorf("%+v", p)
	}
	err := s.MovePlan(id, "ready", "cancelled", 0)
	var pse *PlanStatusError
	if !errors.Is(err, ErrPlanStatus) || !errors.As(err, &pse) || pse.Status != "applied" || pse.ID != id {
		t.Errorf("err=%v", err)
	}
	if err.Error() != "plan 1 is applied" {
		t.Errorf("text %q", err)
	}
	if p, _ := s.Plan(id); p.Status != "applied" {
		t.Errorf("a refused move changed the plan: %+v", p)
	}
	if err := s.MovePlan(999, "ready", "cancelled", 0); !errors.Is(err, ErrNotFound) {
		t.Errorf("err=%v", err)
	}
}

func startDepl(planID int64) *api.Deployment {
	return &api.Deployment{PlanID: planID, Status: "running", Stage: "prepare", Started: t0, By: "alice",
		Steps: []api.Step{
			{Seq: 1, Stage: "prepare", Agent: "a1", Service: "web", Kind: "prepare", Status: "pending"},
			{Seq: 2, Stage: "release", Agent: "a1", Service: "web", Kind: "release", Status: "pending"},
		}}
}

func TestStartDeployment(t *testing.T) {
	s, _ := openTemp(t)
	id := addPlan(t, s, "shop", "prod", "ready", 0)
	d := startDepl(id)
	did, err := s.StartDeployment(d)
	if err != nil || did == 0 || d.ID != did || d.Product != "shop" || d.Environment != "prod" {
		t.Fatalf("%d %v %+v", did, err, d)
	}
	got, err := s.Deployment(did)
	if err != nil || len(got.Steps) != 2 || got.Steps[1].Status != "pending" || got.Status != "running" {
		t.Fatalf("%+v %v", got, err)
	}
	if p, _ := s.Plan(id); p.Status != "applying" || p.DeploymentID != did {
		t.Errorf("%+v", p)
	}
	// The plan is no longer ready.
	_, err = s.StartDeployment(startDepl(id))
	var pse *PlanStatusError
	if !errors.As(err, &pse) || pse.Status != "applying" {
		t.Errorf("err=%v", err)
	}
	// Another ready plan of the pair: busy, and the plan stays ready.
	other := addPlan(t, s, "shop", "prod", "ready", 0)
	if _, err := s.StartDeployment(startDepl(other)); !errors.Is(err, ErrBusy) {
		t.Errorf("err=%v", err)
	}
	if p, _ := s.Plan(other); p.Status != "ready" || p.DeploymentID != 0 {
		t.Errorf("%+v", p)
	}
	if _, err := s.StartDeployment(startDepl(999)); !errors.Is(err, ErrNotFound) {
		t.Errorf("err=%v", err)
	}
}

func TestStartDeploymentStale(t *testing.T) {
	s, _ := openTemp(t)
	st := &state.State{Format: 1, Product: "shop", Environment: "prod", Services: map[string]state.Service{"web": planService()}}
	if _, err := s.AddRevision(st, "manual", "x", 0); err != nil {
		t.Fatal(err)
	}
	stale := addPlan(t, s, "shop", "prod", "ready", 0)
	if _, err := s.StartDeployment(startDepl(stale)); !errors.Is(err, ErrBaseChanged) {
		t.Errorf("err=%v", err)
	}
	if p, _ := s.Plan(stale); p.Status != "stale" {
		t.Errorf("%+v", p)
	}
	if all, _ := s.Deployments("", "", 0); len(all) != 0 {
		t.Errorf("a deployment was stored: %+v", all)
	}
	fresh := addPlan(t, s, "shop", "prod", "ready", 1)
	if _, err := s.StartDeployment(startDepl(fresh)); err != nil {
		t.Error(err)
	}
}

func TestStartDeploymentRacesACancel(t *testing.T) {
	s, _ := openTemp(t)
	for i := range 20 {
		env := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l", "m", "n", "o", "p", "q", "r", "s", "t"}[i]
		id := addPlan(t, s, "shop", env, "ready", 0)
		var wg sync.WaitGroup
		var startErr, cancelErr error
		wg.Add(2)
		go func() { defer wg.Done(); _, startErr = s.StartDeployment(startDepl(id)) }()
		go func() { defer wg.Done(); cancelErr = s.MovePlan(id, "ready", "cancelled", 0) }()
		wg.Wait()
		if (startErr == nil) == (cancelErr == nil) {
			t.Fatalf("start %v, cancel %v: exactly one must win", startErr, cancelErr)
		}
		p, _ := s.Plan(id)
		depls, _ := s.Deployments("shop", env, 0)
		if startErr == nil && (p.Status != "applying" || len(depls) != 1) {
			t.Errorf("start won: %+v %d", p, len(depls))
		}
		if cancelErr == nil && (p.Status != "cancelled" || len(depls) != 0) {
			t.Errorf("cancel won: %+v %d", p, len(depls))
		}
	}
}

func TestFinishDeployment(t *testing.T) {
	s, _ := openTemp(t)
	id := addPlan(t, s, "shop", "prod", "ready", 0)
	d := startDepl(id)
	if _, err := s.StartDeployment(d); err != nil {
		t.Fatal(err)
	}
	end := t0.Add(time.Minute)
	d.Status, d.Stage, d.Revision, d.Finished, d.Error = "failed", "release", 3, &end, "boom"
	if err := s.FinishDeployment(d, "failed"); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Deployment(d.ID)
	if got.Status != "failed" || got.Stage != "release" || got.Revision != 3 || got.Error != "boom" || got.Finished == nil {
		t.Errorf("%+v", got)
	}
	if p, _ := s.Plan(id); p.Status != "failed" || p.DeploymentID != d.ID {
		t.Errorf("%+v", p)
	}
	// A plan that is no longer applying is left as it is.
	if err := s.FinishDeployment(d, "applied"); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.Plan(id); p.Status != "failed" {
		t.Errorf("%+v", p)
	}
}

func TestDeploymentTasksAndStepTasks(t *testing.T) {
	s, _ := openTemp(t)
	id := addPlan(t, s, "shop", "prod", "ready", 0)
	d := startDepl(id)
	if _, err := s.StartDeployment(d); err != nil {
		t.Fatal(err)
	}
	t1, _ := s.AddTask("a1", api.Task{Kind: "prepare", Service: "web", DeploymentID: d.ID})
	_, _ = s.AddTask("a1", api.Task{Kind: "check", Service: "web"})
	t3, _ := s.AddTask("a1", api.Task{Kind: "release", Service: "web", DeploymentID: d.ID})
	rows, err := s.DeploymentTasks(d.ID)
	if err != nil || len(rows) != 2 || rows[0].ID != t1 || rows[1].ID != t3 || rows[1].Task.Kind != "release" || rows[0].Status != TaskQueued {
		t.Fatalf("%+v %v", rows, err)
	}
	if err := s.SetStep(d.ID, api.Step{Seq: 1, Stage: "prepare", Agent: "a1", Service: "web", Kind: "prepare", Status: "running"}, t1); err != nil {
		t.Fatal(err)
	}
	held, err := s.StepTasks(d.ID)
	if err != nil || len(held) != 1 || held[1] != t1 {
		t.Errorf("%v %v", held, err)
	}
}
