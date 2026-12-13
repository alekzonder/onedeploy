package planner

import (
	"context"
	"testing"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/state"
	"github.com/alekzonder/onedeploy/pkg/module"
)

func TestRecoveryFreshReplicasAndRemoval(t *testing.T) {
	f := newFixture(t)
	h := api.Hello{Name: "a", Instance: "first", Labels: map[string]string{"role": "web"}, Modules: []module.Description{fakeModule()}, Serves: []api.Pair{{Product: "shop", Environment: "prod"}}}
	if err := f.st.UpsertAgent(h, testNow); err != nil {
		t.Fatal(err)
	}
	doc := stateDoc("prod", "1", 0)
	web := parseState(t, doc).Services["web"]
	f.reports(t, "a", map[string]*state.Service{"web": &web, "legacy": &web})
	f.run.set("a", "web", "status", converged())
	plan := f.build(t, fileSource(doc))
	status := &module.StatusResponse{Present: true, Converged: true, Version: "1", Wanted: 2, Serving: 1, Instances: []module.Instance{{ID: "one", Serving: true, Version: "1"}}}
	f.run.set("a", "web", "status", api.TaskResult{OK: true, Recorded: true, Released: &web, Status: status})
	remaining, progress, err := f.p.Recovery(t.Context(), plan, true)
	if err != nil || len(remaining) != 1 || remaining[0].Action != state.Update || len(progress) != 2 || !progress[0].Changed || progress[1].Changed || progress[1].Serving != 1 {
		t.Fatalf("remaining %+v progress %+v err %v", remaining, progress, err)
	}
	status.Serving = 2
	status.Instances = append(status.Instances, module.Instance{ID: "two", Serving: true, Version: "1"})
	if left, _, err := f.p.Recovery(t.Context(), plan, false); err != nil || len(left) != 0 {
		t.Fatalf("left %+v err %v", left, err)
	}
	status.Instances[1].Version = "2"
	if left, _, err := f.p.Recovery(t.Context(), plan, false); err == nil && len(left) == 0 {
		t.Fatal("wrong replica accepted")
	}
	h.Instance = "replacement"
	if err := f.st.UpsertAgent(h, testNow); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.p.Recovery(t.Context(), plan, true); err == nil {
		t.Fatal("replacement accepted")
	}
	f.setOffline("a")
	if _, _, err := f.p.Recovery(t.Context(), plan, false); err == nil {
		t.Fatal("offline agent accepted")
	}
}

func TestRecoveryRechecksApprovedInputs(t *testing.T) {
	f, registry, _ := proven(t)
	plan := f.build(t, Source{Kind: SourceAuto})
	plan.Status = "applying"
	if _, _, err := f.p.Recovery(t.Context(), plan, true); err != nil {
		t.Fatal(err)
	}
	registry.PushLabelled("img/web", "2", nil)
	if _, _, err := f.p.Recovery(t.Context(), plan, true); err == nil {
		t.Fatal("moved verified tag was accepted")
	}

	f = newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	bao, _ := f.withSecrets(t, map[string]map[int]bool{"db_password": {1: true, 2: true}})
	plan = f.build(t, fileSource(withSecretsDoc("{ db_password: 1 }")))
	bao.mu.Lock()
	bao.versions["onedeploy/shop/prod/web/db_password"][1] = false
	bao.mu.Unlock()
	if left, _, err := f.p.Recovery(t.Context(), plan, true); err == nil || len(left) != 0 {
		t.Fatal("deleted secret accepted")
	}
	if v := plan.Target.Services["web"].Secrets["db_password"]; v != 1 {
		t.Fatalf("unpinned to %d", v)
	}
}

func TestRecoveryDoesNotExpandApproval(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	plan := f.build(t, fileSource(stateDoc("prod", "1", 0)))
	f.agent(t, "b", map[string]string{"role": "web"}, fakeModule())
	if left, _, err := f.p.Recovery(t.Context(), plan, true); err == nil || len(left) != 0 {
		t.Fatalf("added host allowed %+v", left)
	}
	f.agent(t, "b", nil, fakeModule())
	f.reports(t, "b", map[string]*state.Service{"extra": plan.Actions[0].To})
	if left, _, err := f.p.Recovery(t.Context(), plan, false); err == nil || len(left) != 0 {
		t.Fatalf("extra service allowed %+v", left)
	}
}

func TestRetryRequiresOriginalAgent(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	plan := f.build(t, fileSource(stateDoc("prod", "1", 0)))
	env := f.cfg.Products["shop"].Environments["prod"]
	env.Retry.Enabled = true
	f.cfg.Products["shop"].Environments["prod"] = env
	if err := f.p.CheckStart(t.Context(), plan); err == nil {
		t.Fatal("unidentified agent accepted")
	}
	plan.Status = "applying"
	if err := f.p.CheckStart(t.Context(), plan); err != nil {
		t.Fatalf("already running legacy plan: %v", err)
	}
}

type replacingRunner struct {
	TaskRunner
	replace func()
}

func (r replacingRunner) Run(ctx context.Context, agent string, task api.Task, log func([]api.LogLine)) (api.TaskResult, error) {
	if agent == "b" && task.Kind == taskStatus {
		r.replace()
	}
	return r.TaskRunner.Run(ctx, agent, task, log)
}

func TestRecoveryRechecksEarlierAgents(t *testing.T) {
	f := newFixture(t)
	h := api.Hello{Name: "a", Instance: "original", Labels: map[string]string{"role": "web"}, Modules: []module.Description{fakeModule()}, Serves: []api.Pair{{Product: "shop", Environment: "prod"}}}
	if err := f.st.UpsertAgent(h, testNow); err != nil {
		t.Fatal(err)
	}
	f.agent(t, "b", h.Labels, fakeModule())
	plan := f.build(t, fileSource(stateDoc("prod", "1", 0)))
	for _, a := range plan.Actions {
		s := &module.StatusResponse{Present: true, Converged: true, Version: "1", Wanted: 1, Serving: 1, Instances: []module.Instance{{ID: "one", Serving: true, Version: "1"}}}
		f.run.set(a.Agent, "web", taskStatus, api.TaskResult{OK: true, Recorded: true, Released: a.To, Status: s})
	}
	f.p.run = replacingRunner{f.run, func() {
		h.Instance = "replacement"
		if err := f.st.UpsertAgent(h, testNow); err != nil {
			t.Fatal(err)
		}
	}}
	if left, units, err := f.p.Recovery(t.Context(), plan, false); err == nil || len(left) != 0 || units[0].Status != "unknown" || units[0].Changed {
		t.Fatalf("stale confirmation %+v %v", units, err)
	}
}
