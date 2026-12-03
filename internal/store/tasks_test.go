package store

import (
	"errors"
	"sync"
	"testing"

	"github.com/alekzonder/onedeploy/internal/api"
)

func addTask(t *testing.T, s *Store, agent, svcName string, depl int64) int64 {
	t.Helper()
	id, err := s.AddTask(agent, api.Task{Kind: "check", Product: "shop", Environment: "prod", Service: svcName, TimeoutMS: 1000, DeploymentID: depl})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestNextTaskIsOldestAndMarksSent(t *testing.T) {
	s, _ := openTemp(t)
	a := addTask(t, s, "a1", "one", 0)
	b := addTask(t, s, "a1", "two", 0)
	addTask(t, s, "a2", "other", 0)
	got, err := s.NextTask("a1")
	if err != nil || got == nil || got.ID != a || got.Service != "one" || got.TimeoutMS != 1000 {
		t.Fatalf("%+v %v", got, err)
	}
	if _, status, _ := s.TaskResult(a); status != "sent" {
		t.Errorf("status %q", status)
	}
	got, _ = s.NextTask("a1")
	if got == nil || got.ID != b {
		t.Fatalf("%+v", got)
	}
	if got, err = s.NextTask("a1"); err != nil || got != nil {
		t.Errorf("empty queue: %+v %v", got, err)
	}
}

func TestNextTaskConcurrent(t *testing.T) {
	s, _ := openTemp(t)
	const n = 20
	for i := 0; i < n; i++ {
		addTask(t, s, "a1", "svc", 0)
	}
	var mu sync.Mutex
	seen := map[int64]int{}
	var wg sync.WaitGroup
	for i := 0; i < 2*n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			task, err := s.NextTask("a1")
			if err != nil {
				t.Error(err)
				return
			}
			if task != nil {
				mu.Lock()
				seen[task.ID]++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if len(seen) != n {
		t.Errorf("got %d distinct tasks, want %d", len(seen), n)
	}
	for id, c := range seen {
		if c != 1 {
			t.Errorf("task %d returned %d times", id, c)
		}
	}
}

func TestFinishTaskIsIdempotent(t *testing.T) {
	s, _ := openTemp(t)
	id := addTask(t, s, "a1", "one", 0)
	if r, status, err := s.TaskResult(id); err != nil || r != nil || status != "queued" {
		t.Fatalf("%v %q %v", r, status, err)
	}
	first, err := s.FinishTask(id, api.TaskResult{OK: true, Changed: true, ConfigHash: "h1"})
	if err != nil || !first {
		t.Fatalf("first=%v err=%v", first, err)
	}
	first, err = s.FinishTask(id, api.TaskResult{OK: false, Error: "late"})
	if err != nil || first {
		t.Fatalf("second: first=%v err=%v", first, err)
	}
	r, status, err := s.TaskResult(id)
	if err != nil || status != "done" || r == nil || !r.OK || r.ConfigHash != "h1" || r.Error != "" {
		t.Errorf("%+v %q %v", r, status, err)
	}
	if _, err := s.FinishTask(999, api.TaskResult{}); err == nil {
		t.Error("unknown id must fail")
	}
	if _, _, err := s.TaskResult(999); err == nil {
		t.Error("unknown id must fail")
	}
}

func TestFinishTaskFailed(t *testing.T) {
	s, _ := openTemp(t)
	id := addTask(t, s, "a1", "one", 0)
	_, _ = s.FinishTask(id, api.TaskResult{OK: false, Error: "boom", Serves: "previous"})
	r, status, _ := s.TaskResult(id)
	if status != "failed" || r.Error != "boom" || r.Serves != "previous" {
		t.Errorf("%+v %q", r, status)
	}
}

func TestExpireTasks(t *testing.T) {
	s, _ := openTemp(t)
	q := addTask(t, s, "a1", "one", 5)
	sent := addTask(t, s, "a1", "two", 0)
	if _, err := s.NextTask("a1"); err != nil { // sends q
		t.Fatal(err)
	}
	done := addTask(t, s, "a1", "three", 0)
	_, _ = s.FinishTask(done, api.TaskResult{OK: true})
	other := addTask(t, s, "a2", "four", 0)
	if err := s.ExpireTasks("a1", "agent went away"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{q, sent} {
		r, status, _ := s.TaskResult(id)
		if status != "failed" || r == nil || r.OK || r.Error != "agent went away" {
			t.Errorf("task %d: %+v %q", id, r, status)
		}
	}
	if r, status, _ := s.TaskResult(done); status != "done" || !r.OK {
		t.Errorf("done task changed: %+v %q", r, status)
	}
	if _, status, _ := s.TaskResult(other); status != "queued" {
		t.Errorf("other agent: %q", status)
	}
	if first, _ := s.FinishTask(q, api.TaskResult{OK: true}); first {
		t.Error("an expired task is finished")
	}
}

func TestExpireOrphanTasksKeepsDeploymentTasks(t *testing.T) {
	s, _ := openTemp(t)
	orphan := addTask(t, s, "a1", "one", 0)
	owned := addTask(t, s, "a1", "two", 7)
	if err := s.ExpireOrphanTasks("master restarted"); err != nil {
		t.Fatal(err)
	}
	r, status, _ := s.TaskResult(orphan)
	if status != "failed" || r.Error != "master restarted" {
		t.Errorf("%+v %q", r, status)
	}
	if _, status, _ := s.TaskResult(owned); status != "queued" {
		t.Errorf("owned: %q", status)
	}
}

func TestTaskReturnsTheRow(t *testing.T) {
	s, _ := openTemp(t)
	id := addTask(t, s, "a1", "one", 0)
	row, err := s.Task(id)
	if err != nil {
		t.Fatal(err)
	}
	if row.ID != id || row.Agent != "a1" || row.Status != TaskQueued || row.Task.ID != id || row.Task.Service != "one" {
		t.Fatalf("%+v", row)
	}
	if _, err := s.Task(id + 100); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
}
