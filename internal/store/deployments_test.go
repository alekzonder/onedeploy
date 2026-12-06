package store

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
)

func newDepl(product, env string) *api.Deployment {
	return &api.Deployment{PlanID: 1, Product: product, Environment: env, Status: "running", Stage: "prepare", Started: t0, By: "alice",
		Steps: []api.Step{{Seq: 1, Stage: "prepare", Agent: "a1", Service: "web", Kind: "prepare", Status: "pending"}}}
}

func TestAddDeploymentBusy(t *testing.T) {
	s, _ := openTemp(t)
	d := newDepl("shop", "prod")
	id, err := s.AddDeployment(d)
	if err != nil || id == 0 || d.ID != id {
		t.Fatalf("%d %v", id, err)
	}
	if _, err := s.AddDeployment(newDepl("shop", "prod")); !errors.Is(err, ErrBusy) {
		t.Fatalf("err=%v", err)
	}
	if _, err := s.AddDeployment(newDepl("shop", "dev")); err != nil {
		t.Errorf("other pair: %v", err)
	}
	fin := t0.Add(time.Minute)
	d.Status, d.Finished, d.Revision, d.Stage = "applied", &fin, 5, "release"
	if err := s.UpdateDeployment(d); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddDeployment(newDepl("shop", "prod")); err != nil {
		t.Errorf("after finish: %v", err)
	}
	got, err := s.Deployment(id)
	if err != nil || got.Status != "applied" || got.Revision != 5 || got.Stage != "release" || got.Finished == nil || !got.Finished.Equal(fin) {
		t.Errorf("%+v %v", got, err)
	}
	if len(got.Steps) != 1 || got.Steps[0].Service != "web" {
		t.Errorf("steps %+v", got.Steps)
	}
	if _, err := s.Deployment(999); !errors.Is(err, ErrNotFound) {
		t.Errorf("err=%v", err)
	}
}

func TestBusyRollsBackSteps(t *testing.T) {
	s, _ := openTemp(t)
	_, _ = s.AddDeployment(newDepl("shop", "prod"))
	_, _ = s.AddDeployment(newDepl("shop", "prod"))
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM steps`).Scan(&n); err != nil || n != 1 {
		t.Errorf("steps %d %v", n, err)
	}
}

func TestAddDeploymentConcurrent(t *testing.T) {
	s, _ := openTemp(t)
	const n = 10
	var ok, busy int
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.AddDeployment(newDepl("shop", "prod"))
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				ok++
			case errors.Is(err, ErrBusy):
				busy++
			default:
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if ok != 1 || busy != n-1 {
		t.Errorf("ok=%d busy=%d", ok, busy)
	}
}

func TestStepsUpsert(t *testing.T) {
	s, _ := openTemp(t)
	d := newDepl("shop", "prod")
	id, _ := s.AddDeployment(d)
	start := t0.Add(time.Second)
	if err := s.SetStep(id, api.Step{Seq: 1, Stage: "prepare", Agent: "a1", Service: "web", Kind: "prepare", Status: "running", Started: &start}, 42); err != nil {
		t.Fatal(err)
	}
	if err := s.SetStep(id, api.Step{Seq: 2, Stage: "release", Agent: "a1", Service: "web", Kind: "release", Status: "pending"}, 0); err != nil {
		t.Fatal(err)
	}
	end := t0.Add(2 * time.Second)
	if err := s.SetStep(id, api.Step{Seq: 1, Stage: "prepare", Agent: "a1", Service: "web", Kind: "prepare", Status: "failed", Error: "boom", Serves: "previous", Started: &start, Finished: &end}, 42); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Deployment(id)
	if len(got.Steps) != 2 || got.Steps[0].Seq != 1 || got.Steps[1].Seq != 2 {
		t.Fatalf("%+v", got.Steps)
	}
	st := got.Steps[0]
	if st.Status != "failed" || st.Error != "boom" || st.Serves != "previous" || st.Finished == nil || !st.Finished.Equal(end) || !st.Started.Equal(start) {
		t.Errorf("%+v", st)
	}
	if tid, err := s.StepTask(id, 1); err != nil || tid != 42 {
		t.Errorf("task %d %v", tid, err)
	}
	if tid, err := s.StepTask(id, 2); err != nil || tid != 0 {
		t.Errorf("task %d %v", tid, err)
	}
	if _, err := s.StepTask(id, 9); !errors.Is(err, ErrNotFound) {
		t.Errorf("err=%v", err)
	}
}

func TestDeploymentListing(t *testing.T) {
	s, _ := openTemp(t)
	a := newDepl("shop", "prod")
	_, _ = s.AddDeployment(a)
	_, _ = s.AddDeployment(newDepl("shop", "dev"))
	a.Status = "failed"
	_ = s.UpdateDeployment(a)
	_, _ = s.AddDeployment(newDepl("shop", "prod"))
	all, _ := s.Deployments("", "", 0)
	prod, _ := s.Deployments("shop", "prod", 1)
	running, _ := s.RunningDeployments()
	if len(all) != 3 || all[0].ID != 3 || len(prod) != 1 || prod[0].ID != 3 || len(running) != 2 {
		t.Errorf("%d %+v %d", len(all), prod, len(running))
	}
}

func TestStepsKeepTheSlot(t *testing.T) {
	s, _ := openTemp(t)
	id, _ := s.AddDeployment(newDepl("shop", "prod"))
	if err := s.SetStep(id, api.Step{Seq: 2, Stage: "release", Agent: "a1", Service: "web", Slot: "7", Kind: "release", Status: "pending"}, 0); err != nil {
		t.Fatal(err)
	}
	check := func(when string) {
		t.Helper()
		got, _ := s.Deployment(id)
		if len(got.Steps) != 2 || got.Steps[0].Slot != "" || got.Steps[1].Slot != "7" {
			t.Errorf("%s: %+v", when, got.Steps)
		}
	}
	check("added")
	if err := s.SetStep(id, api.Step{Seq: 2, Stage: "release", Agent: "a1", Service: "web", Slot: "7", Kind: "release", Status: "running"}, 0); err != nil {
		t.Fatal(err)
	}
	check("updated")
}
