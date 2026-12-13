package planner

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/pkg/module"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/release"
	"github.com/alekzonder/onedeploy/internal/server/config"
	"github.com/alekzonder/onedeploy/internal/state"
	"github.com/alekzonder/onedeploy/internal/store"
)

// paramsSchema is the schema of the module "fake" in the tests: params may
// hold an integer port and nothing else.
const paramsSchema = `{"type":"object","properties":{"port":{"type":"integer"}},"additionalProperties":false}`

var testNow = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

// answer is what the fake runner returns for one task.
type answer struct {
	res api.TaskResult
	err error
}

type call struct {
	agent string
	task  api.Task
}

// fakeRunner answers tasks from a table keyed "agent/unit/kind" (a unit is
// "service" or "service@slot"); tasks
// not in the table get a successful check that echoes the artifact and a
// status of a service that is not present. An agent in block waits until
// the context ends; an agent in fail gets that error for every task.
type fakeRunner struct {
	mu      sync.Mutex
	calls   []call
	answers map[string]answer
	block   map[string]bool
	fail    map[string]error
}

func newRunner() *fakeRunner {
	return &fakeRunner{answers: map[string]answer{}, block: map[string]bool{}, fail: map[string]error{}}
}

// set answers the task of the kind about the unit ("static" or "static@7").
func (r *fakeRunner) set(agent, unit, kind string, res api.TaskResult) {
	service, slot, _ := strings.Cut(unit, "@")
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answers[agent+"/"+state.UnitName(service, slot)+"/"+kind] = answer{res: res}
}

func (r *fakeRunner) Run(ctx context.Context, agent string, t api.Task, _ func([]api.LogLine)) (api.TaskResult, error) {
	r.mu.Lock()
	r.calls = append(r.calls, call{agent: agent, task: t})
	a, ok := r.answers[agent+"/"+state.UnitName(t.Service, t.Slot)+"/"+t.Kind]
	blk, failErr := r.block[agent], r.fail[agent]
	r.mu.Unlock()
	if blk {
		<-ctx.Done()
		return api.TaskResult{}, fmt.Errorf("wait for the task: %w", ctx.Err())
	}
	if failErr != nil {
		return api.TaskResult{}, failErr
	}
	if ok {
		return a.res, a.err
	}
	switch t.Kind {
	case "check":
		art := t.Spec.Artifact
		return api.TaskResult{OK: true, Check: &module.CheckResponse{
			Artifact: &module.Artifact{Ref: art.Ref, Version: art.Version, Revision: art.Revision, Digest: art.Digest},
		}}, nil
	case "status":
		return api.TaskResult{OK: true, Status: &module.StatusResponse{}}, nil
	}
	return api.TaskResult{}, fmt.Errorf("unexpected task kind %q", t.Kind)
}

func (r *fakeRunner) callsOf(agent string) []call {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []call
	for _, c := range r.calls {
		if c.agent == agent {
			out = append(out, c)
		}
	}
	return out
}

type fixture struct {
	st      *store.Store
	cfg     *config.Config
	run     *fakeRunner
	mu      sync.Mutex
	offline map[string]bool
	p       *Planner
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "db", "onedeploy.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := &config.Config{
		CheckTimeout: 2 * time.Minute,
		Products: map[string]config.Product{
			"shop": {Environments: map[string]config.Environment{
				"prod": {Deploy: config.DeployApprove},
				"test": {Deploy: config.DeployAuto},
			}},
		},
	}
	f := &fixture{st: st, cfg: cfg, run: newRunner(), offline: map[string]bool{}}
	f.p = New(st, cfg, f.run, f.online, func() time.Time { return testNow })
	return f
}

func (f *fixture) online(a api.Agent) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.offline[a.Name]
}

func (f *fixture) setOffline(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.offline[name] = true
}

func fakeModule() module.Description {
	return module.Description{Protocol: 1, Name: "fake", Version: "1", ParamsSchema: json.RawMessage(paramsSchema)}
}

// slotModule is fakeModule that runs several versions of a service.
func slotModule() module.Description {
	d := fakeModule()
	d.Slots = true
	return d
}

// agent registers an agent serving shop/prod with the labels and modules.
func (f *fixture) agent(t *testing.T, name string, labels map[string]string, mods ...module.Description) {
	t.Helper()
	h := api.Hello{Name: name, Version: "test", Labels: labels, Modules: mods,
		Serves: []api.Pair{{Product: "shop", Environment: "prod"}}}
	if err := f.st.UpsertAgent(h, testNow); err != nil {
		t.Fatal(err)
	}
}

// reports stores what an agent reports for shop/prod: unit ("static" or
// "static@7") -> released.
func (f *fixture) reports(t *testing.T, agent string, released map[string]*state.Service) {
	t.Helper()
	var out []api.ServiceStatus
	for _, name := range sortedKeys(released) {
		service, slot, _ := strings.Cut(name, "@")
		out = append(out, api.ServiceStatus{Product: "shop", Environment: "prod", Service: service, Slot: slot,
			Module: "fake", Released: released[name], At: testNow})
	}
	if err := f.st.ReplaceAgentServices(agent, out); err != nil {
		t.Fatal(err)
	}
}

func sortedKeys[V any](m map[string]V) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

const releaseDoc = `format: 1
product: shop
revision: 1111111111111111111111111111111111111111
created: 2026-12-03T09:00:00Z
spec:
  product: shop
  services:
    web:
      module: fake
      artifact: { ref: img/web }
      where: { role: web }
      environments:
        prod: { params: { port: 80 } }
        staging: {}
        test: {}
artifacts:
  img/web: { version: "%s", revision: 1111111111111111111111111111111111111111 }
`

// release stores an accepted release with the web version and returns its number.
func (f *fixture) release(t *testing.T, version string) int {
	t.Helper()
	doc := []byte(fmt.Sprintf(releaseDoc, version))
	rel, err := release.Parse(doc)
	if err != nil {
		t.Fatal(err)
	}
	row, _, err := f.st.AddRelease(rel, doc, store.MadeByPush, "")
	if err != nil {
		t.Fatal(err)
	}
	return row.Number
}

const keepReleaseDoc = `format: 1
product: shop
revision: 1111111111111111111111111111111111111111
created: 2026-12-03T09:00:00Z
spec:
  product: shop
  services:
    static:
      module: fake
      artifact: { ref: img/web }
      keep_versions: %d
      environments:
        prod: { params: { port: 80 } }
artifacts:
  img/web: { version: "%s", revision: 1111111111111111111111111111111111111111 }
`

// keepRelease stores an accepted release whose product file has the one
// service static (as keepState has it) with keep_versions keep, in prod,
// with img/web at the version; it returns its number.
func (f *fixture) keepRelease(t *testing.T, version string, keep int) int {
	t.Helper()
	doc := []byte(fmt.Sprintf(keepReleaseDoc, keep, version))
	rel, err := release.Parse(doc)
	if err != nil {
		t.Fatal(err)
	}
	row, _, err := f.st.AddRelease(rel, doc, store.MadeByPush, "")
	if err != nil {
		t.Fatal(err)
	}
	return row.Number
}

// runs makes the agent run every unit of the state converged: it reports
// each as released (and nothing else) and answers its status converged.
func (f *fixture) runs(t *testing.T, agent string, doc string) {
	t.Helper()
	released := map[string]*state.Service{}
	for name, svc := range parseState(t, doc).Services {
		for _, u := range svc.Units(name) {
			released[u.Name()] = &u.Spec
			f.run.set(agent, u.Name(), "status", converged())
		}
	}
	f.reports(t, agent, released)
}

// stateDoc is a state of shop/<env> with web at the version, placed on role web.
func stateDoc(env, version string, revision int) string {
	rev := ""
	if revision > 0 {
		rev = fmt.Sprintf("revision: %d\n", revision)
	}
	return fmt.Sprintf(`format: 1
product: shop
environment: %s
%sservices:
  web:
    module: fake
    artifact: { ref: img/web, version: "%s" }
    where: { role: web }
    params: { port: 80 }
`, env, rev, version)
}

// keepState is a state of shop/prod with the one service static at the
// version, with keep_versions keep and, unless kept is "", the key kept.
func keepState(version string, keep int, kept string) string {
	doc := fmt.Sprintf(`format: 1
product: shop
environment: prod
services:
  static:
    module: fake
    artifact: { ref: img/web, version: "%s" }
    params: { port: 80 }
`, version)
	if keep > 0 {
		doc += fmt.Sprintf("    keep_versions: %d\n", keep)
	}
	if kept != "" {
		doc += "    kept: " + kept + "\n"
	}
	return doc
}

func parseState(t *testing.T, doc string) *state.State {
	t.Helper()
	s, err := state.Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// revision stores a state as the next revision of shop/prod.
func (f *fixture) revision(t *testing.T, doc string) int {
	t.Helper()
	row, err := f.st.AddRevision(parseState(t, doc), "manual", "test", 0)
	if err != nil {
		t.Fatal(err)
	}
	return row.Number
}

func (f *fixture) build(t *testing.T, src Source) *api.Plan {
	t.Helper()
	p, err := f.p.Build(context.Background(), "shop", "prod", src, "alice")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func fileSource(doc string) Source { return Source{Kind: "file", State: []byte(doc)} }

func check(t *testing.T, p *api.Plan, name string) api.Check {
	t.Helper()
	for _, c := range p.Checks {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("plan has no check %q: %+v", name, p.Checks)
	return api.Check{}
}

// wantCheck fails unless the check has exactly the details (and is ok when there are none).
func wantCheck(t *testing.T, p *api.Plan, name string, details ...string) {
	t.Helper()
	c := check(t, p, name)
	if c.OK != (len(details) == 0) || !slices.Equal(c.Details, details) {
		t.Errorf("check %s: ok=%v details=%q, want %q", name, c.OK, c.Details, details)
	}
}

func action(t *testing.T, p *api.Plan, agent, service string) api.Action {
	t.Helper()
	for _, a := range p.Actions {
		if a.Agent == agent && a.Service == service {
			return a
		}
	}
	t.Fatalf("plan has no action for %s on %s: %+v", service, agent, p.Actions)
	return api.Action{}
}

func describeActions(p *api.Plan) string {
	var parts []string
	for _, a := range p.Actions {
		parts = append(parts, fmt.Sprintf("%s/%s:%s%v", a.Agent, state.UnitName(a.Service, a.Slot), a.Action, a.Fields))
	}
	return strings.Join(parts, " ")
}

func converged() api.TaskResult {
	return api.TaskResult{OK: true, Status: &module.StatusResponse{Present: true, Converged: true}}
}

func presentNotConverged() api.TaskResult {
	return api.TaskResult{OK: true, Status: &module.StatusResponse{Present: true}}
}
