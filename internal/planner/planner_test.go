package planner

import (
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
