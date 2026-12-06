package planner

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/alekzonder/onedeploy/pkg/module"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/params"
	"github.com/alekzonder/onedeploy/internal/state"
)

const twoServices = `format: 1
product: shop
environment: prod
services:
  web:
    module: fake
    artifact: { ref: img/web, version: "2" }
    where: { role: web }
    params: { port: 80 }
  worker:
    module: fake
    artifact: { ref: img/worker, version: "1" }
`

func TestActionsCreateUpdateRemoveNone(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.agent(t, "b", map[string]string{"role": "web"}, fakeModule())
	f.agent(t, "c", map[string]string{"role": "db"}, fakeModule())
	target := parseState(t, twoServices)
	web, worker := target.Services["web"], target.Services["worker"]
	oldWeb := web
	oldWeb.Artifact.Version = "1"
	legacy := state.Service{Module: "fake", Artifact: state.Artifact{Ref: "img/legacy", Version: "3"}}

	f.reports(t, "a", map[string]*state.Service{"web": &web, "legacy": &legacy})
	f.reports(t, "b", map[string]*state.Service{"web": &oldWeb, "worker": &worker})
	f.reports(t, "c", map[string]*state.Service{"web": &oldWeb})
	f.run.set("a", "web", "status", converged())
	f.run.set("b", "web", "status", presentNotConverged())
	f.run.set("b", "worker", "status", converged())

	p := f.build(t, fileSource(twoServices))
	want := "a/legacy:remove[] a/web:none[] a/worker:create[] b/web:update[version] b/worker:none[] c/web:remove[] c/worker:create[]"
	if got := describeActions(p); got != want {
		t.Errorf("actions\n got %s\nwant %s", got, want)
	}
	if p.Status != "ready" {
		t.Errorf("status %q, checks %+v", p.Status, p.Checks)
	}
	if a := action(t, p, "a", "legacy"); a.From == nil || a.From.Artifact.Ref != "img/legacy" || a.To != nil {
		t.Errorf("remove %+v", a)
	}
	if a := action(t, p, "b", "web"); a.From == nil || a.From.Artifact.Version != "1" || a.To == nil || a.To.Artifact.Version != "2" {
		t.Errorf("update %+v", a)
	}
	if a := action(t, p, "a", "worker"); a.From != nil || a.To == nil || a.To.Artifact.Ref != "img/worker" {
		t.Errorf("create %+v", a)
	}
	for _, c := range f.run.callsOf("a") {
		if c.task.Service == "legacy" {
			t.Errorf("a task was run for a service to remove: %+v", c.task)
		}
	}
}

func TestUpdateOfAnUnknownReleaseNamesUnknown(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.run.set("a", "web", "status", presentNotConverged())
	p := f.build(t, fileSource(stateDoc("prod", "1", 0)))
	if got := describeActions(p); got != "a/web:update[unknown]" {
		t.Errorf("actions %s", got)
	}
	if a := action(t, p, "a", "web"); a.From != nil {
		t.Errorf("from %+v", a.From)
	}
}

// A converged host whose agent recorded another release is an update of
// the fields that differ: the release is a no-op for the module and makes
// the agent record it (the status would be out of sync for good otherwise).
func TestConvergedHostWithAnotherRecordIsUpdate(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	old := parseState(t, stateDoc("prod", "0", 0)).Services["web"]
	f.reports(t, "a", map[string]*state.Service{"web": &old})
	f.run.set("a", "web", "status", converged())
	p := f.build(t, fileSource(stateDoc("prod", "1", 0)))
	if got := describeActions(p); got != "a/web:update[version]" {
		t.Errorf("actions %s", got)
	}
	if a := action(t, p, "a", "web"); a.From == nil || a.From.Artifact.Version != "0" || a.To == nil || a.To.Artifact.Version != "1" {
		t.Errorf("update %+v", a)
	}
}

func TestConvergedHostWithoutARecordIsUpdateOfTheRecord(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.run.set("a", "web", "status", converged())
	p := f.build(t, fileSource(stateDoc("prod", "1", 0)))
	if got := describeActions(p); got != "a/web:update[record]" {
		t.Errorf("actions %s", got)
	}
	if a := action(t, p, "a", "web"); a.From != nil {
		t.Errorf("from %+v", a.From)
	}
}

// where is placement, not part of a release: a host that still matches
// and runs the release has nothing to do.
func TestWhereOnlyChangeIsNone(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web", "zone": "a"}, fakeModule())
	recorded := parseState(t, stateDoc("prod", "1", 0)).Services["web"]
	f.reports(t, "a", map[string]*state.Service{"web": &recorded})
	f.revision(t, stateDoc("prod", "1", 0))
	f.run.set("a", "web", "status", converged())
	doc := strings.Replace(stateDoc("prod", "1", 0), "where: { role: web }", "where: { role: web, zone: a }", 1)
	p := f.build(t, fileSource(doc))
	if p == nil || describeActions(p) != "a/web:none[]" || p.Status != "ready" {
		t.Fatalf("plan %+v", p)
	}
	// Not converged: the fields named are those of the release, not where.
	f.run.set("a", "web", "status", presentNotConverged())
	if p = f.build(t, fileSource(doc)); describeActions(p) != "a/web:update[health]" {
		t.Errorf("actions %s", describeActions(p))
	}
}

func TestUnhealthyServiceIsUpdate(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	same := parseState(t, stateDoc("prod", "1", 0)).Services["web"]
	f.reports(t, "a", map[string]*state.Service{"web": &same})
	f.run.set("a", "web", "status", presentNotConverged())
	p := f.build(t, fileSource(stateDoc("prod", "1", 0)))
	if got := describeActions(p); got != "a/web:update[health]" {
		t.Errorf("actions %s", got)
	}
}

func TestUpdateFieldsComeFromTheDiff(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	old := parseState(t, stateDoc("prod", "1", 0)).Services["web"]
	old.Params = params.Map{"port": "81"}
	f.reports(t, "a", map[string]*state.Service{"web": &old})
	f.run.set("a", "web", "status", presentNotConverged())
	p := f.build(t, fileSource(stateDoc("prod", "2", 0)))
	if got := describeActions(p); got != "a/web:update[params.port version]" {
		t.Errorf("actions %s", got)
	}
}

func TestDowntimeAndTimeoutComeFromCheck(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.agent(t, "b", map[string]string{"role": "web"}, fakeModule())
	f.run.set("a", "web", "check", api.TaskResult{OK: true, Check: &module.CheckResponse{
		Artifact: &module.Artifact{Ref: "img/web", Version: "1"}, Downtime: true, ReleaseTimeoutMS: 90000}})
	p := f.build(t, fileSource(stateDoc("prod", "1", 0)))
	if a := action(t, p, "a", "web"); !a.Downtime || a.ReleaseTimeoutMS != 90000 {
		t.Errorf("a: %+v", a)
	}
	if b := action(t, p, "b", "web"); b.Downtime || b.ReleaseTimeoutMS != 0 {
		t.Errorf("b: %+v", b)
	}
}

func TestNothingToChangeIsNilPlan(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.revision(t, stateDoc("prod", "1", 0))
	recorded := parseState(t, stateDoc("prod", "1", 0)).Services["web"]
	f.reports(t, "a", map[string]*state.Service{"web": &recorded})
	f.run.set("a", "web", "status", converged())
	if p := f.build(t, fileSource(stateDoc("prod", "1", 0))); p != nil {
		t.Errorf("plan %+v, want none", p)
	}
	if plans, _ := f.st.Plans("shop", "prod", 0); len(plans) != 0 {
		t.Errorf("%d plans stored", len(plans))
	}

	// Converged hosts but another desired content: a plan with only none
	// actions, so that the revision is recorded.
	noWhere := strings.Replace(stateDoc("prod", "1", 0), "    where: { role: web }\n", "", 1)
	other := f.build(t, fileSource(noWhere))
	if other == nil || other.Status != "ready" || describeActions(other) != "a/web:none[]" {
		t.Fatalf("plan %+v", other)
	}

	// Nothing differs but a check fails: the plan is stored, failed.
	f.agent(t, "b", map[string]string{"role": "web"}, fakeModule())
	f.setOffline("b")
	p := f.build(t, fileSource(stateDoc("prod", "1", 0)))
	if p == nil || p.Status != "failed" {
		t.Errorf("plan %+v", p)
	}
	if !slices.Equal(check(t, p, "placement").Details, []string{"agent b is offline (last seen 2026-12-03T10:00:00Z)"}) {
		t.Errorf("placement %+v", check(t, p, "placement"))
	}
}

// The status of a service is asked about the artifact the plan would
// release: when the target has no revision, the one the check found.
func TestStatusAsksAboutTheRevisionTheCheckFound(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.run.set("a", "web", "check", api.TaskResult{OK: true, Check: &module.CheckResponse{
		Artifact: &module.Artifact{Ref: "img/web", Version: "1", Revision: "abc"}}})
	p := f.build(t, fileSource(stateDoc("prod", "1", 0)))
	if got := p.Target.Services["web"].Artifact.Revision; got != "abc" {
		t.Errorf("target revision %q", got)
	}
	revs := map[string]string{}
	for _, c := range f.run.callsOf("a") {
		revs[c.task.Kind] = c.task.Spec.Artifact.Revision
	}
	if revs["check"] != "" || revs["status"] != "abc" {
		t.Errorf("revisions asked about: %v", revs)
	}
}

func TestActionsPerUnit(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", nil, slotModule())
	u := parseState(t, keepState("8", 2, `[{version: "7"}, {version: "6"}]`)).Services["static"].Units("static")
	old := parseState(t, keepState("5", 2, "")).Services["static"].Units("static")[0].Spec // the unit of version 5
	f.reports(t, "a", map[string]*state.Service{"static@7": &u[1].Spec, "static@6": &u[2].Spec, "static@5": &old})
	f.run.set("a", "static@7", "status", converged())
	f.run.set("a", "static@6", "status", presentNotConverged())
	p := f.build(t, fileSource(keepState("8", 2, `[{version: "7"}, {version: "6"}]`)))
	want := "a/static@8:create[] a/static@7:none[] a/static@6:update[health] a/static@5:remove[]"
	if got := describeActions(p); got != want {
		t.Fatalf("actions\n got %s\nwant %s", got, want)
	}
	if p.Status != "ready" {
		t.Errorf("status %q, checks %+v", p.Status, p.Checks)
	}
	if a := p.Actions[0]; a.Slot != "8" || a.To == nil || a.To.Artifact.Version != "8" || a.To.KeepVersions != 0 || a.To.Kept != nil {
		t.Errorf("create %+v", a)
	}
	if a := p.Actions[3]; a.Slot != "5" || a.From == nil || a.From.Artifact.Version != "5" || a.To != nil {
		t.Errorf("remove %+v", a)
	}
	calls := f.run.callsOf("a")
	if len(calls) != 6 {
		t.Errorf("%d tasks, want 6", len(calls))
	}
	for _, c := range calls {
		task := c.task
		if task.Slot == "" || task.Slot == "5" || task.Spec == nil || task.Spec.KeepVersions != 0 ||
			task.Spec.Kept != nil || task.Spec.Artifact.Version != task.Slot {
			t.Errorf("task %+v", task)
		}
	}
}

func TestKeepVersionsNeedsAModuleWithSlots(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", nil, fakeModule())
	f.agent(t, "b", nil, fakeModule())
	p := f.build(t, fileSource(keepState("8", 2, "")))
	wantCheck(t, p, "state", "service static: module fake does not run several versions of a service (keep_versions)")
	if p.Status != "failed" {
		t.Errorf("status %q", p.Status)
	}
	if n := len(f.run.callsOf("a")) + len(f.run.callsOf("b")); n != 0 {
		t.Errorf("%d tasks were run", n)
	}
}

func TestPlainToKeepVersionsAndBack(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", nil, slotModule())
	plain := parseState(t, keepState("7", 0, "")).Services["static"]
	f.reports(t, "a", map[string]*state.Service{"static": &plain})
	f.run.set("a", "static", "status", converged())
	p := f.build(t, fileSource(keepState("8", 2, "")))
	if got, want := describeActions(p), "a/static@8:create[] a/static:remove[]"; got != want {
		t.Errorf("to keep_versions\n got %s\nwant %s", got, want)
	}

	u := parseState(t, keepState("8", 2, `[{version: "7"}]`)).Services["static"].Units("static")
	f.reports(t, "a", map[string]*state.Service{"static@8": &u[0].Spec, "static@7": &u[1].Spec})
	f.run.set("a", "static@8", "status", converged())
	f.run.set("a", "static@7", "status", converged())
	f.run.set("a", "static", "status", api.TaskResult{OK: true, Status: &module.StatusResponse{}}) // gone from the host
	p = f.build(t, fileSource(keepState("9", 0, "")))
	if got, want := describeActions(p), "a/static:create[] a/static@7:remove[] a/static@8:remove[]"; got != want {
		t.Errorf("back\n got %s\nwant %s", got, want)
	}
}

func TestVersionsThatShareASlotFailTheStateCheck(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", nil, slotModule())
	target := parseState(t, keepState("1.2", 1, ""))
	slot := state.SlotName("1.2")
	svc := target.Services["static"]
	svc.Kept = []state.Kept{{Version: slot}}
	target.Services["static"] = svc
	failed := &api.Plan{Product: "shop", Environment: "prod", Source: "manual", Target: target,
		Status: "failed", Created: testNow, By: "alice", Actions: []api.Action{}}
	if err := f.p.Save(failed); err != nil {
		t.Fatal(err)
	}
	p := f.build(t, Source{Kind: "retry"})
	wantCheck(t, p, "state", fmt.Sprintf(`service static: versions "1.2" and %q share the slot %q`, slot, slot))
	for _, c := range f.run.callsOf("a") {
		if c.task.Service == "static" {
			t.Errorf("a task was run for static: %+v", c.task)
		}
	}
}
