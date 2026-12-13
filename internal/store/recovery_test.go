package store

import (
	"github.com/alekzonder/onedeploy/internal/api"
	"testing"
	"time"
)

func TestRecoveryRoundTrip(t *testing.T) {
	s, _ := openTemp(t)
	d := newDepl("shop", "test")
	d.Recovery = &api.Recovery{Attempt: 1, Policy: api.RetryPolicy{Enabled: true, Timeout: 12 * time.Hour}}
	id, err := s.AddDeployment(d)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SetStep(id, d.Steps[0], 42); err != nil {
		t.Fatal(err)
	}
	got, err := s.Deployment(id)
	if err != nil || got.Recovery == nil || got.Recovery.Policy.Timeout != 12*time.Hour || got.Steps[0].TaskID != 42 {
		t.Fatalf("missing attempt: %+v %v", got, err)
	}
	got.Recovery.History = []api.Attempt{{Number: 1, Steps: got.Steps}}
	got.Recovery.Attempt++
	got.Recovery.Checking = true
	got.Steps = []api.Step{{Seq: 1, Stage: "release", Kind: "release", Status: "pending"}}
	if err = s.SaveRecovery(got, true); err != nil {
		t.Fatal(err)
	}
	after, err := s.Deployment(id)
	if err != nil || after.Recovery.History[0].Steps[0].TaskID != 42 || after.Steps[0].TaskID != 0 || after.Steps[0].Kind != "release" {
		t.Fatal(after, err)
	}
}

func TestLostReplyFencesMutationUntilAgentConfirms(t *testing.T) {
	for _, late := range []bool{false, true} {
		s, _ := openTemp(t)
		d := newDepl("shop", "test")
		id, err := s.AddDeployment(d)
		if err != nil {
			t.Fatal(err)
		}
		task := api.Task{Kind: "release", Instance: "original", Product: "shop", Environment: "test", Service: "api", DeploymentID: id}
		n, err := s.AddTask("host", task)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.NextTask("host"); err != nil {
			t.Fatal(err)
		}
		if err = s.ExpireTasks("host", "offline"); err != nil {
			t.Fatal(err)
		}
		if _, err = s.AddTask("host", task); err == nil {
			t.Fatal("new mutation before the previous task ended")
		}
		if late {
			if first, err := s.FinishTask(n, api.TaskResult{OK: true}); err != nil || first {
				t.Fatal(first, err)
			}
		} else {
			for _, instance := range []string{"other", "original"} {
				status := task
				status.Kind, status.Instance, status.DeploymentID = "status", instance, 0
				k, err := s.AddTask("host", status)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = s.NextTask("host"); err != nil {
					t.Fatal(err)
				}
				if _, err = s.FinishTask(k, api.TaskResult{OK: true}); err != nil {
					t.Fatal(err)
				}
				if instance == "other" {
					if _, err = s.AddTask("host", task); err == nil {
						t.Fatal("another host cannot confirm")
					}
				}
			}
		}
		if _, err = s.AddTask("host", task); err != nil {
			t.Fatal(err)
		}
		if res, _, err := s.TaskResult(n); err != nil || res.OK || res.Error != "offline" {
			t.Fatal(res, err)
		}
	}
}

func TestCommitRejectsAgentReplacedAfterFinalProbe(t *testing.T) {
	s, _ := openTemp(t)
	h := hello("a1")
	h.Instance = "approved"
	if err := s.UpsertAgent(h, t0); err != nil {
		t.Fatal(err)
	}
	p := &api.Plan{Product: "shop", Environment: "prod", Status: "ready", Actions: []api.Action{{Agent: "a1", Instance: h.Instance}}}
	if _, err := s.AddPlan(p); err != nil {
		t.Fatal(err)
	}
	d := newDepl("shop", "prod")
	d.PlanID = p.ID
	d.Recovery = &api.Recovery{Attempt: 1}
	if _, err := s.StartDeployment(d); err != nil {
		t.Fatal(err)
	}
	h.Instance = "replacement"
	if err := s.UpsertAgent(h, t0); err != nil {
		t.Fatal(err)
	}
	d.Status, d.Finished = "applied", &t0
	if err := s.FinishDeployment(d, d.Status); err == nil {
		t.Fatal("promoted a different agent")
	}
	got, err := s.Deployment(d.ID)
	if err != nil || got.Status != "running" {
		t.Fatal(got, err)
	}
}

func TestNextTaskHonorsRecoveryClock(t *testing.T) {
	deadline := t0.Add(time.Minute + 3*time.Nanosecond)
	for _, tc := range []struct {
		name                 string
		now                  time.Time
		paused, legacy, send bool
	}{
		{"before", deadline.Add(-time.Nanosecond), false, false, true},
		{"deadline", deadline, false, false, false},
		{"overdue", deadline.Add(time.Hour), false, false, false},
		{"paused", deadline.Add(time.Hour), true, false, false},
		{"legacy", deadline.Add(time.Hour), false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := openTemp(t)
			d := newDepl("shop", "test")
			if !tc.legacy {
				d.Recovery = &api.Recovery{Attempt: 2, Deadline: &deadline}
				if tc.paused {
					d.Recovery.PausedAt = &t0
				}
			}
			id, err := s.AddDeployment(d)
			if err != nil {
				t.Fatal(err)
			}
			n, err := s.AddTask("host", api.Task{Kind: "release", Instance: "original", DeploymentID: id})
			if err != nil {
				t.Fatal(err)
			}
			s.now = func() time.Time { return tc.now }
			task, err := s.NextTask("host")
			if err != nil || (task != nil) != tc.send {
				t.Fatalf("sent %+v, want send %v, err %v", task, tc.send, err)
			}
			if tc.paused {
				if _, status, err := s.TaskResult(n); err != nil || status != TaskQueued {
					t.Fatalf("paused: %v %v", status, err)
				}
				probe := addTask(t, s, "host", "other", 0)
				if task, err := s.NextTask("host"); err != nil || task == nil || task.ID != probe {
					t.Fatalf("unrelated task: %+v %v", task, err)
				}
				shifted := tc.now.Add(time.Minute)
				d.Recovery.PausedAt, d.Recovery.Deadline = nil, &shifted
				if err := s.SaveRecovery(d, false); err != nil {
					t.Fatal(err)
				}
				if task, err := s.NextTask("host"); err != nil || task == nil || task.ID != n {
					t.Fatalf("resume: %+v %v", task, err)
				}
			}
		})
	}
}
