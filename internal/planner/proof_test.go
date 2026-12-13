package planner

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/registry/registrytest"
	"github.com/alekzonder/onedeploy/internal/release"
	"github.com/alekzonder/onedeploy/internal/server/config"
	"github.com/alekzonder/onedeploy/internal/state"
	"github.com/alekzonder/onedeploy/internal/store"
)

func TestStrictSources(t *testing.T) {
	f := newFixture(t)
	n := f.release(t, "1")
	rev := f.revision(t, stateDoc("prod", "1", 0))
	old := f.build(t, Source{Kind: SourceRelease, Release: n})
	f.cfg.Products["shop"].Environments["prod"] = config.Environment{RequireDeployConfig: true}
	if err := f.p.CheckStart(t.Context(), old); err == nil {
		t.Fatal("pre-upgrade plan allowed")
	}
	for _, src := range []Source{fileSource(twoServices), {Kind: SourceRevision, Revision: rev}, {Kind: SourceRetry}, {Kind: SourceRelease, Release: n}, {Kind: SourceLatest}, {Kind: SourceAuto}} {
		if _, err := f.p.Prepare(t.Context(), "shop", "prod", src, "alice"); !errors.Is(err, ErrCannotPlan) {
			t.Errorf("%s: %v", src.Kind, err)
		}
	}
	if n, err := f.p.Eligible("shop", "test"); err != nil || n != 1 {
		t.Fatalf("ordinary environment: %d %v", n, err)
	}
}

func proven(t *testing.T) (*fixture, *registrytest.Registry, string) {
	f := newFixture(t)
	reg := registrytest.New(t, "config")
	web := reg.RefOf("img/web")
	digest := reg.PushLabelled("img/web", "2", map[string]string{"version": "2"})
	desc := reg.PushLabelled("config", "3", nil)
	cfg := f.cfg.Products["shop"]
	cfg.Registry.Description = reg.Ref()
	cfg.Environments["prod"] = config.Environment{RequireDeployConfig: true}
	f.cfg.Products["shop"] = cfg
	doc := strings.ReplaceAll(fmt.Sprintf(keepReleaseDoc, 1, "2"), "img/web", web)
	doc += fmt.Sprintf("description: {ref: %s, version: \"3\"}\n", reg.Ref())
	rel, err := release.Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = f.st.AddProvenRelease(rel, []byte(doc), store.MadeByRegistry, "", &store.Proof{DescriptionDigest: desc, Digests: map[string]string{web: digest}})
	if err != nil {
		t.Fatal(err)
	}
	d := slotModule()
	d.Digests = true
	f.agent(t, "a", nil, d)
	return f, reg, digest
}

func TestProofAtPlanAndApply(t *testing.T) {
	f, r, digest := proven(t)
	src := Source{Kind: SourceAuto}
	if err := f.st.SetPin("shop", "prod", "static", "1", "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.p.Prepare(t.Context(), "shop", "prod", src, "alice"); !errors.Is(err, ErrCannotPlan) {
		t.Fatalf("pin: %v", err)
	}
	if _, err := f.st.DeletePin("shop", "prod", "static"); err != nil {
		t.Fatal(err)
	}
	plan := f.build(t, src)
	if plan.Status != StatusReady || plan.Actions[0].To.Artifact.Digest != digest {
		t.Fatalf("%+v", plan)
	}
	restarted := New(f.st, f.cfg, f.run, f.online, f.p.now)
	saved, err := f.st.Plan(plan.ID)
	if err != nil {
		t.Fatal(err)
	}
	r.PushLabelled("img/web", "latest", nil)
	if err := restarted.CheckStart(t.Context(), saved); err != nil {
		t.Fatal(err)
	}
	r.PushLabelled("img/web", "2", nil)
	if err := restarted.CheckStart(t.Context(), saved); err == nil {
		t.Fatal("version replaced after plan")
	}
}

func TestStrictConvergenceAndKept(t *testing.T) {
	f, r, digest := proven(t)
	doc := strings.ReplaceAll(keepState("1", 1, ""), "img/web", r.RefOf("img/web"))
	f.revision(t, doc)
	f.runs(t, "a", doc)
	src := Source{Kind: SourceAuto}
	if p := f.build(t, src); p.Status != StatusReady || p.Actions[1].Action != state.None {
		t.Fatalf("%+v", p)
	}
	d := slotModule()
	d.Digests = true
	f.agent(t, "b", nil, d)
	p := f.build(t, src)
	if p.Status != StatusFailed || !strings.Contains(fmt.Sprint(p.Checks), "static@1 on b") {
		t.Fatalf("%+v", p)
	}
	for _, a := range []string{"a", "b"} {
		f.runs(t, a, doc)
		status := converged()
		status.Status.Version = "2"
		status.Status.Digest = "wrong"
		f.run.set(a, "static@2", "status", status)
	}
	if p = f.build(t, src); p.Status != StatusFailed {
		t.Fatalf("wrong digest: %+v", p)
	}
	for _, a := range []string{"a", "b"} {
		status := converged()
		status.Status.Version = "2"
		status.Status.Digest = digest
		f.run.set(a, "static@2", "status", status)
	}
	p = f.build(t, Source{Kind: SourceRetry})
	if p.Status != StatusReady {
		t.Fatalf("retry: %+v", p)
	}
}

func TestProvenHistoryAndLiveNoOp(t *testing.T) {
	f, _, digest := proven(t)
	src := Source{Kind: SourceAuto}
	p := f.build(t, src)
	dep := &api.Deployment{PlanID: p.ID, Status: "running", Stage: "prepare", Started: testNow}
	if _, err := f.st.StartAutomatic(dep); err != nil {
		t.Fatal(err)
	}
	rev, err := f.st.AddRevision(p.Target, p.Source, "alice", dep.ID)
	if err != nil {
		t.Fatal(err)
	}
	dep.Revision, dep.Status, dep.Finished = rev.Number, "applied", &testNow
	if err := f.st.FinishDeployment(dep, "applied"); err != nil {
		t.Fatal(err)
	}
	if p = f.build(t, Source{Kind: SourceRevision, Revision: rev.Number}); p.Status != StatusReady || p.Target.VerifiedRelease != 1 {
		t.Fatalf("rollback: %+v", p)
	}
	status := converged()
	status.Status.Version = "2"
	status.Status.Digest = digest
	f.run.set("a", "static@2", "status", status)
	f.reports(t, "a", map[string]*state.Service{"static@2": p.Actions[0].To})
	if p = f.build(t, src); p != nil {
		t.Fatalf("expected live no-op, got %+v", p)
	}
	plan := &api.Plan{Product: "shop", Environment: "prod", Target: rev.State, Actions: []api.Action{{Agent: "a", Service: "static", Slot: "2", Action: state.None, To: &rev.State.Services["static"].Units("static")[0].Spec}}}
	if err := f.p.CheckStart(t.Context(), plan); err != nil {
		t.Fatal(err)
	}
	status.Status.Digest = ""
	f.run.set("a", "static@2", "status", status)
	if err := f.p.CheckStart(t.Context(), plan); err == nil {
		t.Fatal("approved after losing live proof")
	}
	if p = f.build(t, src); p == nil || p.Status != StatusFailed {
		t.Fatalf("verified without live proof: %+v", p)
	}
}

func TestStrictAfter(t *testing.T) {
	f, _, _ := proven(t)
	f.cfg.Products["shop"].Environments["prod"] = config.Environment{RequireDeployConfig: true, After: "test"}
	src := Source{Kind: SourceRelease, Release: 1}
	if _, err := f.p.Prepare(t.Context(), "shop", "prod", src, "alice"); !errors.Is(err, ErrCannotPlan) {
		t.Fatalf("bypassed after: %v", err)
	}
	if _, err := f.st.VerifyRelease("shop", "test", 1); err != nil {
		t.Fatal(err)
	}
	if p := f.build(t, src); p.Status != StatusReady {
		t.Fatalf("verified: %+v", p)
	}
}

func TestStrictMigrationRecordsDigestAndPreservesLegacySlot(t *testing.T) {
	f, r, digest := proven(t)
	doc := strings.ReplaceAll(keepState("2", 1, `[{version: "1"}]`), "img/web", r.RefOf("img/web"))
	f.revision(t, doc)
	f.runs(t, "a", doc)
	status := converged()
	status.Status.Version = "2"
	status.Status.Digest = digest
	f.run.set("a", "static@2", "status", status)
	p := f.build(t, Source{Kind: SourceAuto})
	if p == nil || p.Status != StatusReady || len(p.Actions) != 2 || p.Actions[0].Action != state.Update || fmt.Sprint(p.Actions[0].Fields) != "[digest]" || p.Actions[1].Action != state.None || p.Target.VerifiedRelease != 1 {
		t.Fatalf("migration: %+v", p)
	}
	if err := f.p.CheckStart(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	f.run.set("a", "static@2", "status", presentNotConverged())
	if err := f.p.CheckStart(t.Context(), p); err == nil {
		t.Fatal("approved digest-only migration after live proof was lost")
	}
}

type admissionRunner struct {
	deadlines []time.Time
}

func (r *admissionRunner) Run(ctx context.Context, _ string, task api.Task, _ func([]api.LogLine)) (api.TaskResult, error) {
	deadline, _ := ctx.Deadline()
	r.deadlines = append(r.deadlines, deadline)
	status := converged()
	status.Status.Version = task.Spec.Artifact.Version
	status.Status.Digest = task.Spec.Artifact.Digest
	return status, nil
}

func TestAdmissionAllowsOneTimeoutPerSequentialStatus(t *testing.T) {
	f, _, _ := proven(t)
	d := slotModule()
	d.Digests = true
	f.agent(t, "b", nil, d)
	p := f.build(t, Source{Kind: SourceAuto})
	for i := range p.Actions {
		p.Actions[i].Action = state.None
	}
	runner := &admissionRunner{}
	f.p.run = runner
	start := time.Now()
	if err := f.p.CheckStart(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	if len(runner.deadlines) != 2 || runner.deadlines[0].Before(start.Add(f.cfg.CheckTimeout)) || !runner.deadlines[1].After(runner.deadlines[0]) {
		t.Fatalf("admission deadlines %v", runner.deadlines)
	}
}
