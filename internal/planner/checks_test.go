package planner

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/pkg/module"

	"github.com/alekzonder/onedeploy/internal/api"
)

func TestTasksCarryTheTargetAndTheCheckTimeout(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.build(t, fileSource(stateDoc("prod", "1", 0)))
	calls := f.run.callsOf("a")
	var kinds []string
	for _, c := range calls {
		kinds = append(kinds, c.task.Kind)
		task := c.task
		if task.Product != "shop" || task.Environment != "prod" || task.Service != "web" ||
			task.TimeoutMS != (2*time.Minute).Milliseconds() || task.DeploymentID != 0 ||
			task.Spec == nil || task.Spec.Artifact.Version != "1" || task.Spec.Params["port"] == nil {
			t.Errorf("task %+v", task)
		}
	}
	slices.Sort(kinds)
	if !slices.Equal(kinds, []string{"check", "status"}) {
		t.Errorf("kinds %v", kinds)
	}
}

func TestParamsCheckedAgainstSchema(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	doc := strings.Replace(stateDoc("prod", "1", 0), "params: { port: 80 }", "params: { port: 80, colour: red }", 1)
	p := f.build(t, fileSource(doc))
	c := check(t, p, "state")
	if c.OK || len(c.Details) != 1 || !strings.HasPrefix(c.Details[0], "service web on a: module fake: invalid params: ") ||
		!strings.Contains(c.Details[0], "colour") {
		t.Errorf("state check %+v", c)
	}
	if p.Status != "failed" || len(f.run.callsOf("a")) != 0 || len(p.Actions) != 0 {
		t.Errorf("status %q, %d calls, actions %s", p.Status, len(f.run.callsOf("a")), describeActions(p))
	}
}

func TestArtifactCheckFillsRevision(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.run.set("a", "web", "check", api.TaskResult{OK: true, Check: &module.CheckResponse{
		Artifact: &module.Artifact{Ref: "img/web", Version: "1", Revision: "abc", Digest: "sha256:1"}}})
	p := f.build(t, fileSource(stateDoc("prod", "1", 0)))
	wantCheck(t, p, "artifact")
	if got := p.Target.Services["web"].Artifact.Revision; got != "abc" {
		t.Errorf("revision %q", got)
	}
	if a := action(t, p, "a", "web"); a.To == nil || a.To.Artifact.Revision != "abc" {
		t.Errorf("action %+v", a)
	}

	// A target that names another revision.
	doc := strings.Replace(stateDoc("prod", "1", 0), `version: "1" }`, `version: "1", revision: def }`, 1)
	p = f.build(t, fileSource(doc))
	wantCheck(t, p, "artifact", "service web on a: the artifact is built from abc, the state says def")
	if p.Status != "failed" {
		t.Errorf("status %q", p.Status)
	}
}

func TestArtifactMissingFailsPlan(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.agent(t, "b", map[string]string{"role": "web"}, fakeModule())
	f.run.set("a", "web", "check", api.TaskResult{Error: "image img/web:1 does not exist", Check: &module.CheckResponse{
		Missing: true, Error: &module.Error{Message: "image img/web:1 does not exist"}}})
	f.run.set("b", "web", "check", api.TaskResult{OK: true, Check: &module.CheckResponse{Missing: true}})
	p := f.build(t, fileSource(stateDoc("prod", "1", 0)))
	wantCheck(t, p, "artifact",
		"service web on a: image img/web:1 does not exist",
		"service web on b: the artifact img/web:1 does not exist")
	if p.Status != "failed" {
		t.Errorf("status %q", p.Status)
	}
}

func TestCheckErrorIsADetail(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.run.set("a", "web", "check", api.TaskResult{Error: "registry unreachable",
		Check: &module.CheckResponse{Error: &module.Error{Message: "registry unreachable"}}})
	p := f.build(t, fileSource(stateDoc("prod", "1", 0)))
	wantCheck(t, p, "artifact", "service web on a: registry unreachable")
}

func TestAgentsDisagreeOnDigest(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.agent(t, "b", map[string]string{"role": "web"}, fakeModule())
	f.agent(t, "c", map[string]string{"role": "web"}, fakeModule())
	art := func(rev, digest string) api.TaskResult {
		return api.TaskResult{OK: true, Check: &module.CheckResponse{
			Artifact: &module.Artifact{Ref: "img/web", Version: "1", Revision: rev, Digest: digest}}}
	}
	f.run.set("a", "web", "check", art("abc", "sha256:1"))
	f.run.set("b", "web", "check", art("abc", "sha256:2"))
	f.run.set("c", "web", "check", art("fed", "sha256:1"))
	p := f.build(t, fileSource(stateDoc("prod", "1", 0)))
	wantCheck(t, p, "artifact",
		"service web: agent a says digest sha256:1, agent b says digest sha256:2",
		"service web: agent a says revision abc, agent c says revision fed")
	if p.Status != "failed" || p.Target.Services["web"].Artifact.Revision != "abc" {
		t.Errorf("status %q, revision %q", p.Status, p.Target.Services["web"].Artifact.Revision)
	}
}

func TestSecretsFailWithoutProvider(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	doc := stateDoc("prod", "1", 0) + "    secrets: [db_password]\n"
	p := f.build(t, fileSource(doc))
	wantCheck(t, p, "secrets", "service web: secrets need a secrets provider, none is configured")
	wantCheck(t, p, "state")
	if p.Status != "failed" {
		t.Errorf("status %q", p.Status)
	}
}

func TestStatusErrorFailsTheStateCheck(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.run.set("a", "web", "status", api.TaskResult{Error: "docker: cannot connect",
		Status: &module.StatusResponse{Error: &module.Error{Message: "docker: cannot connect"}}})
	p := f.build(t, fileSource(stateDoc("prod", "1", 0)))
	wantCheck(t, p, "state", "service web on a: status: docker: cannot connect")
	if p.Status != "failed" || len(p.Actions) != 0 {
		t.Errorf("status %q, actions %s (an unknown host must not be planned as empty)", p.Status, describeActions(p))
	}
}

func TestCheckWarningsBecomePlanWarnings(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.run.set("a", "web", "check", api.TaskResult{OK: true, Check: &module.CheckResponse{
		Artifact: &module.Artifact{Ref: "img/web", Version: "1"},
		Warnings: []string{"port 80 needs root", "image is 2 GB"}}})
	p := f.build(t, fileSource(stateDoc("prod", "1", 0)))
	want := []string{"service web on a: image is 2 GB", "service web on a: port 80 needs root"}
	if !slices.Equal(p.Warnings, want) || p.Status != "ready" {
		t.Errorf("warnings %q, status %q", p.Warnings, p.Status)
	}
}

func TestRunErrorIsADetailNotAPanic(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.agent(t, "b", map[string]string{"role": "web"}, fakeModule())
	f.run.fail["a"] = errors.New("agent a is offline")
	p := f.build(t, fileSource(stateDoc("prod", "1", 0)))
	wantCheck(t, p, "state", "service web on a: status: agent a is offline")
	wantCheck(t, p, "artifact", "service web on a: agent a is offline")
	if p.Status != "failed" || describeActions(p) != "b/web:create[]" {
		t.Errorf("status %q, actions %s", p.Status, describeActions(p))
	}
}

func TestBuildRespectsTheContext(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.run.block["a"] = true
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	p, err := f.p.Build(ctx, "shop", "prod", fileSource(stateDoc("prod", "1", 0)), "alice")
	if !errors.Is(err, context.DeadlineExceeded) || p != nil {
		t.Errorf("plan %v, error %v", p, err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("Build took %v", d)
	}
	if plans, _ := f.st.Plans("shop", "prod", 0); len(plans) != 0 {
		t.Errorf("%d plans stored after the context ended", len(plans))
	}
}

func TestRevisionsPerUnit(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", nil, slotModule())
	f.run.set("a", "static@7", "check", api.TaskResult{OK: true, Check: &module.CheckResponse{
		Artifact: &module.Artifact{Ref: "img/web", Version: "7", Revision: "r7"}}})
	p := f.build(t, fileSource(keepState("8", 2, `[{version: "7"}]`)))
	wantCheck(t, p, "artifact")
	svc := p.Target.Services["static"]
	if svc.Kept[0].Revision != "r7" || svc.Artifact.Revision != "" {
		t.Errorf("artifact %+v, kept %+v", svc.Artifact, svc.Kept)
	}
	for _, a := range p.Actions {
		if a.Slot == "7" && (a.To == nil || a.To.Artifact.Revision != "r7") {
			t.Errorf("action %+v", a)
		}
	}

	p = f.build(t, fileSource(keepState("8", 2, `[{version: "7", revision: x}]`)))
	wantCheck(t, p, "artifact", "service static@7 on a: the artifact is built from r7, the state says x")
}
