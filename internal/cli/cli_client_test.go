package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/alekzonder/onedeploy/internal/api"
	rt "github.com/alekzonder/onedeploy/internal/registry/registrytest"
	"github.com/alekzonder/onedeploy/internal/release"
	"github.com/alekzonder/onedeploy/internal/server"
	"github.com/alekzonder/onedeploy/internal/server/config"
	"github.com/alekzonder/onedeploy/internal/state"
	"github.com/alekzonder/onedeploy/internal/store"
	"github.com/alekzonder/onedeploy/pkg/module"
)

// cliRunner answers the tasks of plans: a check echoes the artifact (with
// downtime or a missing artifact when told), a status answers from status
// or says "not present".
type cliRunner struct {
	mu       sync.Mutex
	status   map[string]module.StatusResponse
	downtime map[string]bool
	missing  map[string]bool
	// warnings and checkError (agent/service) go into the check answer.
	warnings   map[string][]string
	checkError map[string]string

	// The tasks of deployments: queued in st; a task's result is what
	// results says (kind agent/service), else OK; logs (kind
	// agent/service) are appended to the deployment's log at Add, as an
	// agent would send them; while hold is set, Wait waits for it to be
	// closed; waiting is told when a Wait begins.
	st      *store.Store
	results map[string]api.TaskResult
	logs    map[string][]string
	hold    chan struct{}
	waiting chan struct{}
}

func (r *cliRunner) Add(agent string, t api.Task) (int64, error) {
	id, err := r.st.AddTask(agent, t)
	if err != nil {
		return 0, err
	}
	r.mu.Lock()
	lines := r.logs[t.Kind+" "+agent+"/"+t.Service]
	r.mu.Unlock()
	for _, l := range lines {
		if err := r.st.AppendLog(t.DeploymentID, agent, t.Service, "", []api.LogLine{{Time: time.Now().UTC(), Text: l}}); err != nil {
			return 0, err
		}
	}
	return id, nil
}

func (r *cliRunner) Wait(ctx context.Context, id int64, _ func([]api.LogLine)) (api.TaskResult, error) {
	row, err := r.st.Task(id)
	if err != nil {
		return api.TaskResult{}, err
	}
	r.mu.Lock()
	res, ok := r.results[row.Task.Kind+" "+row.Agent+"/"+row.Task.Service]
	hold := r.hold
	r.mu.Unlock()
	select {
	case r.waiting <- struct{}{}:
	default:
	}
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return api.TaskResult{}, fmt.Errorf("task %d: %w", id, ctx.Err())
		}
	}
	if !ok {
		res = api.TaskResult{OK: true}
	}
	_, err = r.st.FinishTask(id, res)
	return res, err
}

func (r *cliRunner) Run(_ context.Context, agent string, t api.Task, _ func([]api.LogLine)) (api.TaskResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := agent + "/" + t.Service
	switch t.Kind {
	case "check":
		if r.missing[k] {
			return api.TaskResult{OK: true, Check: &module.CheckResponse{Missing: true}}, nil
		}
		if msg := r.checkError[k]; msg != "" {
			return api.TaskResult{OK: false, Error: msg}, nil
		}
		a := t.Spec.Artifact
		return api.TaskResult{OK: true, Check: &module.CheckResponse{Downtime: r.downtime[k], Warnings: r.warnings[k],
			Artifact: &module.Artifact{Ref: a.Ref, Version: a.Version, Revision: a.Revision}}}, nil
	case "status":
		st := r.status[k]
		return api.TaskResult{OK: true, Status: &st}, nil
	}
	return api.TaskResult{}, fmt.Errorf("unexpected task %q", t.Kind)
}

type cliEnv struct {
	t     *testing.T
	st    *store.Store
	run   *cliRunner
	url   string
	token string
	ts    *httptest.Server
	srv   *server.Server
	reg   *rt.Registry // the registry crafter's set is read from
}

// newCLIEnv serves a master over a store in a temporary directory and
// points the client at it through the environment.
func newCLIEnv(t *testing.T) *cliEnv {
	t.Helper()
	return newCLIEnvWith(t, false)
}

// newCLIEnvWith serves the master over https with a certificate of its own
// when tls is true.
func newCLIEnvWith(t *testing.T, tls bool) *cliEnv {
	t.Helper()
	return newCLIEnvConfig(t, tls, nil)
}

// newCLIEnvConfig is newCLIEnvWith with the configuration changed by
// change (when not nil) before the master starts.
func newCLIEnvConfig(t *testing.T, tls bool, change func(*config.Config)) *cliEnv {
	t.Helper()
	reg := rt.New(t, "crafter/deploy-config")
	st, err := store.Open(filepath.Join(t.TempDir(), "onedeploy.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := &config.Config{
		TLS: config.TLS{Off: true}, AgentTimeout: 90 * time.Second, CheckTimeout: time.Minute,
		Products: map[string]config.Product{
			"crafter": {Release: config.ReleaseApprove,
				Registry: config.Registry{Description: reg.RefOf("crafter/deploy-config"), Interval: time.Hour, Wait: 10 * time.Minute},
				Environments: map[string]config.Environment{
					"testing":    {Deploy: config.DeployAuto},
					"production": {Deploy: config.DeployApprove, After: "testing"},
				}},
		},
	}
	if change != nil {
		change(cfg)
	}
	run := &cliRunner{status: map[string]module.StatusResponse{}, downtime: map[string]bool{}, missing: map[string]bool{},
		st: st, results: map[string]api.TaskResult{}, logs: map[string][]string{}, waiting: make(chan struct{}, 100)}
	s := server.New(cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)), server.WithTaskRunner(run), server.WithDeployRunner(run))
	ts := httptest.NewUnstartedServer(s.Handler())
	if tls {
		ts.StartTLS()
	} else {
		ts.Start()
	}
	t.Cleanup(ts.Close)
	t.Cleanup(s.Close)
	tok, _, err := st.CreateToken(store.KindUser, "alice", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ONEDEPLOY_SERVER", ts.URL)
	t.Setenv("ONEDEPLOY_TOKEN", tok)
	t.Setenv("ONEDEPLOY_CA_FILE", "")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	return &cliEnv{t: t, st: st, run: run, url: ts.URL, token: tok, ts: ts, srv: s, reg: reg}
}

func (e *cliEnv) exec(stdin string, args ...string) (int, string, string) {
	e.t.Helper()
	var out, errb bytes.Buffer
	code := Execute(args, strings.NewReader(stdin), &out, &errb)
	return code, out.String(), errb.String()
}

func (e *cliEnv) agent(name string, labels map[string]string) {
	e.t.Helper()
	h := api.Hello{Name: name, Version: "1.0.0", Labels: labels,
		Serves:  []api.Pair{{Product: "crafter", Environment: "testing"}},
		Modules: []module.Description{{Protocol: 1, Name: "docker", Version: "1"}}}
	if err := e.st.UpsertAgent(h, time.Now().UTC()); err != nil {
		e.t.Fatal(err)
	}
}

func (e *cliEnv) revision(doc string) {
	e.t.Helper()
	s, err := state.Parse([]byte(doc))
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.st.AddRevision(s, "manual", "alice", 0); err != nil {
		e.t.Fatal(err)
	}
}

func (e *cliEnv) report(agent string, released map[string]state.Service) {
	e.t.Helper()
	var out []api.ServiceStatus
	for name, svc := range released {
		out = append(out, api.ServiceStatus{Product: "crafter", Environment: "testing", Service: name,
			Module: "docker", Released: &svc, At: time.Now().UTC()})
	}
	if err := e.st.ReplaceAgentServices(agent, out); err != nil {
		e.t.Fatal(err)
	}
}

func (e *cliEnv) writeFile(name, content string) string {
	e.t.Helper()
	p := filepath.Join(e.t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		e.t.Fatal(err)
	}
	return p
}

const devAt14 = `format: 1
product: crafter
environment: testing
services:
  dev:
    module: docker
    artifact: { ref: registry.example/crafter/dev, version: "14", revision: 9f8e7d6c5b4a }
    where: { role: web }
`

const planTarget = `format: 1
product: crafter
environment: testing
revision: 1
services:
  dev:
    module: docker
    artifact: { ref: registry.example/crafter/dev, version: "12", revision: 4c1a0b2d3e4f }
    where: { role: web }
  probe:
    module: docker
    artifact: { ref: registry.example/crafter/probe, version: "3", revision: 77d0e1a5b6c7 }
    where: { host: a }
`

func serviceOf(t *testing.T, doc, name string) state.Service {
	t.Helper()
	s, err := state.Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	return s.Services[name]
}

func TestCLIPlanOutput(t *testing.T) {
	e := newCLIEnv(t)
	e.agent("host-a", map[string]string{"role": "web", "host": "a"})
	e.agent("host-b", map[string]string{"role": "web", "host": "b"})
	e.revision(devAt14)
	e.report("host-a", map[string]state.Service{"dev": serviceOf(t, devAt14, "dev")})
	e.report("host-b", map[string]state.Service{"dev": serviceOf(t, planTarget, "dev")})
	e.run.status["host-a/dev"] = module.StatusResponse{Present: true}
	e.run.status["host-b/dev"] = module.StatusResponse{Present: true, Converged: true}
	e.run.downtime["host-a/dev"] = true
	file := e.writeFile("state.yaml", planTarget)

	code, out, errs := e.exec("", "plan", "crafter", "testing", "-f", file)
	want := `plan 1  crafter/testing  (manual, from revision 1)  READY
  host-a
    ~ dev    14 (9f8e7d6) -> 12 (4c1a0b2) (stops the service)
    + probe  3 (77d0e1a)
  host-b
    = dev    12 (4c1a0b2)
  checks: state ok, placement ok, artifact ok, secrets ok
apply with: onedeploy apply 1
`
	if code != 0 || out != want || errs != "" {
		t.Errorf("ready: code=%d err=%q\n%s\nwant\n%s", code, errs, out, want)
	}

	e.run.missing["host-b/dev"] = true
	code, out, _ = e.exec(planTarget, "plan", "crafter", "testing", "-f", "-")
	want = `plan 2  crafter/testing  (manual, from revision 1)  FAILED
  host-a
    ~ dev    14 (9f8e7d6) -> 12 (4c1a0b2) (stops the service)
    + probe  3 (77d0e1a)
  host-b
    = dev    12 (4c1a0b2)
  checks:
    state ok
    placement ok
    artifact FAILED
      service dev on host-b: the artifact registry.example/crafter/dev:12 does not exist
    secrets ok
`
	if code != 1 || out != want {
		t.Errorf("failed: code=%d\n%s\nwant\n%s", code, out, want)
	}

	code, out, _ = e.exec("", "plans", "show", "1")
	if code != 0 || !strings.HasPrefix(out, "plan 1  crafter/testing  (manual, from revision 1)  READY\n") {
		t.Errorf("plans show: %d %s", code, out)
	}
	code, out, _ = e.exec("", "plans", "cancel", "1")
	if code != 0 || out != "plan 1 cancelled\n" {
		t.Errorf("plans cancel: %d %q", code, out)
	}
	code, _, errs = e.exec("", "plans", "cancel", "1")
	if code != 1 || errs != "onedeploy: plan 1 is cancelled: only a ready plan can be cancelled\n" {
		t.Errorf("cancel again: %d %q", code, errs)
	}
}

func TestCLIPlanNothingToChange(t *testing.T) {
	e := newCLIEnv(t)
	e.agent("host-a", map[string]string{"role": "web"})
	e.revision(devAt14)
	e.report("host-a", map[string]state.Service{"dev": serviceOf(t, devAt14, "dev")})
	e.run.status["host-a/dev"] = module.StatusResponse{Present: true, Converged: true}
	code, out, errs := e.exec("", "plan", "crafter", "testing", "--revision", "1")
	if code != 0 || out != "nothing to change: crafter/testing is at revision 1\n" || errs != "" {
		t.Errorf("code=%d out=%q err=%q", code, out, errs)
	}
	code, _, errs = e.exec("", "plan", "crafter", "testing", "--revision", "1", "--release", "2")
	if code != 2 || !strings.Contains(errs, "only one of") {
		t.Errorf("two sources: code=%d err=%q", code, errs)
	}
}

func TestCLIStateGetIsParseable(t *testing.T) {
	e := newCLIEnv(t)
	code, _, errs := e.exec("", "state", "get", "crafter", "testing")
	if code != 1 || errs != "onedeploy: nothing has been applied yet\n" {
		t.Errorf("before: code=%d err=%q", code, errs)
	}
	e.revision(devAt14)
	code, out, _ := e.exec("", "state", "get", "crafter", "testing")
	s, err := state.Parse([]byte(out))
	if code != 0 || err != nil || s.Revision != 1 || s.Services["dev"].Artifact.Version != "14" {
		t.Errorf("code=%d err=%v\n%s", code, err, out)
	}
	code, _, _ = e.exec("", "state", "get", "crafter", "testing", "--revision", "1", "--release", "1")
	if code != 2 {
		t.Errorf("both: code=%d", code)
	}
}

func TestCLINoServerConfigured(t *testing.T) {
	t.Setenv("ONEDEPLOY_SERVER", "")
	t.Setenv("ONEDEPLOY_TOKEN", "")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	var out, errb bytes.Buffer
	code := Execute([]string{"plans"}, strings.NewReader(""), &out, &errb)
	for _, w := range []string{"--server", "ONEDEPLOY_SERVER", "client.yaml"} {
		if !strings.Contains(errb.String(), w) {
			t.Errorf("message lacks %q: %q", w, errb.String())
		}
	}
	if code != 2 || out.Len() != 0 {
		t.Errorf("code=%d out=%q", code, out.String())
	}
}

func TestCLIJSONOutput(t *testing.T) {
	e := newCLIEnv(t)
	if code, out, _ := e.exec("", "plans"); code != 0 || out != "no plans\n" {
		t.Errorf("empty: %d %q", code, out)
	}
	e.agent("host-a", map[string]string{"role": "web", "host": "a"})
	if code, _, errs := e.exec(planTarget, "plan", "crafter", "testing", "-f", "-"); code != 0 {
		t.Fatalf("plan: %d %s", code, errs)
	}
	code, out, _ := e.exec("", "plans", "--output", "json")
	var plans []api.Plan
	dec := json.NewDecoder(strings.NewReader(out))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&plans); code != 0 || err != nil || len(plans) != 1 || plans[0].ID != 1 || !strings.HasPrefix(out, "[\n  {") {
		t.Errorf("json: code=%d err=%v\n%s", code, err, out)
	}
	code, out, _ = e.exec("", "plans", "crafter")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if code != 0 || len(lines) != 2 || strings.Join(strings.Fields(lines[0]), " ") != "ID CREATED PRODUCT ENVIRONMENT SOURCE STATUS BY" ||
		!strings.Contains(lines[1], "crafter") || !strings.Contains(lines[1], "ready") {
		t.Errorf("text: %d\n%s", code, out)
	}
	if code, _, errs := e.exec("", "plans", "--output", "yaml"); code != 2 || !strings.Contains(errs, `--output "yaml"`) {
		t.Errorf("yaml: %d %q", code, errs)
	}
}

func TestCLIServerFromFlags(t *testing.T) {
	e := newCLIEnv(t)
	t.Setenv("ONEDEPLOY_SERVER", "")
	t.Setenv("ONEDEPLOY_TOKEN", "")
	code, out, errs := e.exec("", "--server", e.url, "--token", e.token, "plans")
	if code != 0 || out != "no plans\n" {
		t.Errorf("code=%d out=%q err=%q", code, out, errs)
	}
}

func TestCLIServerFromFile(t *testing.T) {
	e := newCLIEnv(t)
	t.Setenv("ONEDEPLOY_SERVER", "")
	t.Setenv("ONEDEPLOY_TOKEN", "")
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	dir := filepath.Join(xdg, "onedeploy")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte(e.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "client.yaml")
	if err := os.WriteFile(cfg, []byte("server: "+e.url+"\ntoken_file: token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errs := e.exec("", "plans")
	if code != 0 || out != "no plans\n" {
		t.Errorf("code=%d out=%q err=%q", code, out, errs)
	}
	if err := os.WriteFile(cfg, []byte("server: "+e.url+"\ntokn: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, errs = e.exec("", "plans")
	if code != 2 || !strings.Contains(errs, `unknown key "tokn"`) || !strings.Contains(errs, cfg) {
		t.Errorf("bad file: code=%d err=%q", code, errs)
	}
}

func TestCLIServerErrors(t *testing.T) {
	e := newCLIEnv(t)
	code, _, errs := e.exec("", "--token", "od_wrong", "plans")
	if code != 1 || !strings.Contains(errs, "onedeploy: the token is unknown or revoked") || !strings.Contains(errs, "ONEDEPLOY_TOKEN") ||
		strings.Contains(errs, "od_wrong") {
		t.Errorf("401: code=%d err=%q", code, errs)
	}
	code, _, errs = e.exec("", "--server", "http://127.0.0.1:1", "plans")
	if code != 1 || !strings.Contains(errs, "http://127.0.0.1:1") || strings.Contains(errs, e.token) {
		t.Errorf("unreachable: code=%d err=%q", code, errs)
	}
	code, out, _ := e.exec("", "plans", "--help")
	if code != 0 || strings.Contains(out, e.token) || !strings.Contains(out, "--token") {
		t.Errorf("help: %d %s", code, out)
	}
}

// seedRelease stores the example release with another subject (another
// content) as made in the way given; without the commit when asked.
func (e *cliEnv) seedRelease(subject, madeBy, by string, withCommit bool) {
	e.t.Helper()
	data, err := os.ReadFile("../../examples/release.yaml")
	if err != nil {
		e.t.Fatal(err)
	}
	doc := strings.Replace(string(data), `subject: "fix login redirect"`, `subject: "`+subject+`"`, 1)
	if !withCommit {
		var lines []string
		for _, l := range strings.Split(doc, "\n") {
			if !strings.HasPrefix(l, "revision:") {
				lines = append(lines, l)
			}
		}
		doc = strings.Join(lines, "\n")
	}
	rel, err := release.Parse([]byte(doc))
	if err != nil {
		e.t.Fatal(err)
	}
	if _, _, err := e.st.AddRelease(rel, []byte(doc), madeBy, by); err != nil {
		e.t.Fatal(err)
	}
}

func TestCLIReleasePushAndDocument(t *testing.T) {
	e := newCLIEnv(t)
	doc, err := os.ReadFile("../../examples/release.yaml")
	if err != nil {
		t.Fatal(err)
	}
	file := e.writeFile("release.yaml", string(doc))
	if code, out, errs := e.exec("", "release", "push", "-f", file); code != 0 || out != "release 1 of crafter accepted\n" {
		t.Errorf("push: %d %q %q", code, out, errs)
	}
	if code, out, _ := e.exec(string(doc), "release", "push", "-f", "-", "crafter"); code != 0 || out != "already known as release 1\n" {
		t.Errorf("push again: %d %q", code, out)
	}
	code, out, _ := e.exec("", "release", "show", "crafter", "latest", "--document")
	if code != 0 || !strings.HasPrefix(out, "release 1 of crafter  made by alice with \"onedeploy release push\"\n") || !strings.HasSuffix(out, string(doc)) {
		t.Errorf("show: %d\n%s", code, out)
	}
	if code, _, _ = e.exec("", "release", "show", "crafter", "x"); code != 2 {
		t.Errorf("show x: %d", code)
	}
}

// TestCLIReleasePushRefused: a document that cannot be a release is
// refused with the reason, exit 1, and takes no number.
func TestCLIReleasePushRefused(t *testing.T) {
	e := newCLIEnv(t)
	bad := e.writeFile("bad.yaml", "format: 1\nproduct: crafter\n")
	code, out, errs := e.exec("", "release", "push", "-f", bad)
	if code != 1 || out != "" || !strings.Contains(errs, "release of crafter refused: ") || strings.Contains(errs, "rejected") {
		t.Errorf("refused: %d %q %q", code, out, errs)
	}
	if rows, _ := e.st.Releases("crafter", 0); len(rows) != 0 {
		t.Errorf("stored %+v", rows)
	}
}

// TestCLIReleaseShow: the head says how the release was made; the lines
// say what the document holds.
func TestCLIReleaseShow(t *testing.T) {
	e := newCLIEnv(t)
	e.seedRelease("fix login redirect", store.MadeByReport, "", true)
	e.seedRelease("b", store.MadeByReport, "", false)
	e.seedRelease("c", store.MadeByRegistry, "", true)
	e.seedRelease("d", store.MadeByCreate, "alice", true)
	e.seedRelease("e", store.MadeByPush, "bob", true)
	want := map[string]string{
		"1": `release 1 of crafter  made by automation from the report of a1b2c3d`,
		"2": `release 2 of crafter  made by automation from a report`,
		"3": `release 3 of crafter  made by automation from the versions in the registry`,
		"4": `release 4 of crafter  made by alice with "onedeploy release create"`,
		"5": `release 5 of crafter  made by bob with "onedeploy release push"`,
	}
	for n, head := range want {
		code, out, errs := e.exec("", "release", "show", "crafter", n)
		if code != 0 || errs != "" || strings.Split(out, "\n")[0] != head {
			t.Errorf("show %s: %d %q\n%s", n, code, errs, out)
		}
	}
	_, out, _ := e.exec("", "release", "show", "crafter", "1")
	var got []string
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		got = append(got, strings.Join(strings.Fields(l), " "))
	}
	wantLines := []string{
		"release 1 of crafter made by automation from the report of a1b2c3d",
		"commit a1b2c3d4e5f60718293a4b5c6d7e8f9012345678",
		"subject fix login redirect",
		"created 2026-12-03 10:00:00",
		"received " + got[4][len("received "):],
		"digest " + got[5][len("digest "):],
		"description registry.example.internal/crafter/deploy-config 4 (77aa001)",
		"artifact registry.example.internal/crafter/dev 14 (9f8e7d6)",
		"artifact registry.example.internal/crafter/probe 5 (a1b2c3d, modified tree)",
	}
	if strings.Join(got, "\n") != strings.Join(wantLines, "\n") {
		t.Errorf("show 1:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(wantLines, "\n"))
	}
	_, out, _ = e.exec("", "release", "show", "crafter", "2")
	if !strings.Contains(out, "commit       -\n") {
		t.Errorf("no commit:\n%s", out)
	}
}

// TestCLIReleasesList: the list has the columns number, how it was made,
// commit, created and subject.
func TestCLIReleasesList(t *testing.T) {
	e := newCLIEnv(t)
	e.seedRelease("fix login redirect", store.MadeByPush, "alice", true)
	e.seedRelease("b", store.MadeByRegistry, "", false)
	code, out, _ := e.exec("", "releases", "crafter")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if code != 0 || len(lines) != 3 || strings.Join(strings.Fields(lines[0]), " ") != "NUMBER MADE COMMIT CREATED SUBJECT" ||
		strings.Join(strings.Fields(lines[1]), " ") != "2 registry - 2026-12-03 10:00:00 b" ||
		strings.Join(strings.Fields(lines[2]), " ") != "1 push a1b2c3d 2026-12-03 10:00:00 fix login redirect" {
		t.Errorf("releases: %d\n%s", code, out)
	}
}

func TestCLIReleaseCheck(t *testing.T) {
	e := newCLIEnv(t)
	if code, out, errs := e.exec("", "release", "check", "crafter"); code != 0 ||
		out != "asked the master to check "+e.reg.RefOf("crafter/deploy-config")+" now\n" {
		t.Errorf("check: %d %q %q", code, out, errs)
	}
	code, out, _ := e.exec("", "release", "check", "crafter", "--output", "json")
	var res api.CheckResult
	if code != 0 || json.Unmarshal([]byte(out), &res) != nil || !res.Checking || res.Ref != e.reg.RefOf("crafter/deploy-config") {
		t.Errorf("json: %d %q", code, out)
	}
	if code, _, errs := e.exec("", "release", "check", "nosuch"); code != 1 || !strings.Contains(errs, "unknown product nosuch") {
		t.Errorf("unknown: %d %q", code, errs)
	}
	for _, args := range [][]string{{"release", "check"}, {"release", "check", "Bad_Name"}, {"release", "check", "crafter", "-o", "xml"}} {
		if code, _, _ := e.exec("", args...); code != 2 {
			t.Errorf("%v: %d", args, code)
		}
	}
	entries, _ := e.st.AuditEntries("crafter", "", 0)
	if len(entries) == 0 || entries[0].Action != "release.check" {
		t.Errorf("audit %+v", entries)
	}
}

func TestCLIStatusAndHistory(t *testing.T) {
	e := newCLIEnv(t)
	e.agent("host-a", map[string]string{"role": "web"})
	e.revision(devAt14)
	e.report("host-a", map[string]state.Service{"dev": serviceOf(t, planTarget, "dev")})
	code, out, _ := e.exec("", "status")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if code != 0 || len(lines) != 3 || strings.Join(strings.Fields(lines[0]), " ") != "PRODUCT ENVIRONMENT DEPLOY REVISION SOURCE SYNC AGENTS" ||
		strings.Join(strings.Fields(lines[2]), " ") != "crafter testing auto 1 manual out of sync 1/1" {
		t.Errorf("status: %d\n%s", code, out)
	}
	code, out, _ = e.exec("", "status", "crafter", "testing")
	lines = strings.Split(out, "\n")
	if code != 0 || lines[0] != "crafter/testing  auto  revision 1 (manual)  OUT OF SYNC" || lines[1] != "  host-a  online" ||
		strings.Join(strings.Fields(lines[2]), " ") != "dev 14 (9f8e7d6) 12 (4c1a0b2) 0/0 released 12, desired 14" {
		t.Errorf("detail: %d\n%s", code, out)
	}
	code, out, _ = e.exec("", "history", "crafter", "testing")
	if code != 0 || !strings.HasPrefix(out, "revision 1  ") || !strings.HasSuffix(out, "  manual  by alice\n  + dev  14 (9f8e7d6)\n") {
		t.Errorf("history: %d %q", code, out)
	}
	if code, out, _ = e.exec("", "agents", "disable", "host-a"); code != 0 || out != "agent host-a disabled\n" {
		t.Errorf("disable: %d %q", code, out)
	}
	code, out, _ = e.exec("", "agents")
	lines = strings.Split(strings.TrimSpace(out), "\n")
	if code != 0 || len(lines) != 2 || !strings.HasPrefix(lines[1], "host-a") || !strings.Contains(lines[1], "disabled") {
		t.Errorf("agents: %d\n%s", code, out)
	}
}

func TestEveryCommandHasExample(t *testing.T) {
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		if c.Runnable() && (c.Long == "" || c.Example == "") {
			t.Errorf("%s: Long %t, Example %t", c.CommandPath(), c.Long != "", c.Example != "")
		}
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk((&app{}).rootCmd())
}

func svcAt(version, revision string) *state.Service {
	return &state.Service{Module: "docker", Artifact: state.Artifact{Ref: "registry.example/x", Version: version, Revision: revision}}
}

func TestRenderPlanText(t *testing.T) {
	ok := []api.Check{{Name: "state", OK: true}, {Name: "placement", OK: true}, {Name: "artifact", OK: true}, {Name: "secrets", OK: true}}
	p := &api.Plan{ID: 57, Product: "crafter", Environment: "testing", Source: "manual", Status: "ready", BaseRevision: 41,
		Actions: []api.Action{
			{Agent: "host-b", Service: "dev", Action: state.None, From: svcAt("12", "4c1a0b2d"), To: svcAt("12", "4c1a0b2d")},
			{Agent: "host-a", Service: "probe", Action: state.Create, To: svcAt("3", "77d0e1a9")},
			{Agent: "host-a", Service: "dev", Action: state.Update, Fields: []string{"version"}, From: svcAt("14", "9f8e7d6c"), To: svcAt("12", "4c1a0b2d")},
		},
		Checks:   ok,
		Warnings: []string{"the file was exported from revision 40, the environment is at 41; changed since: ~ dev  13 -> 14"},
	}
	var buf bytes.Buffer
	renderPlan(&buf, p)
	want := `plan 57  crafter/testing  (manual, from revision 41)  READY
  host-a
    ~ dev    14 (9f8e7d6) -> 12 (4c1a0b2)
    + probe  3 (77d0e1a)
  host-b
    = dev    12 (4c1a0b2)
  checks: state ok, placement ok, artifact ok, secrets ok
  warning: the file was exported from revision 40, the environment is at 41; changed since: ~ dev  13 -> 14
apply with: onedeploy apply 57
`
	if buf.String() != want {
		t.Errorf("got\n%s\nwant\n%s", buf.String(), want)
	}

	p = &api.Plan{ID: 58, Product: "crafter", Environment: "production", Source: "release 118", Status: "failed",
		Actions: []api.Action{
			{Agent: "web-1", Service: "dev", Action: state.Update, Fields: []string{"params.env", "params.replicas", "version"},
				From: svcAt("14", ""), To: svcAt("15", ""), Downtime: true},
			{Agent: "web-1", Service: "redis", Action: state.Update, Fields: []string{"health"}, From: svcAt("7.4", ""), To: svcAt("7.4", "")},
			{Agent: "web-1", Service: "old", Action: state.Remove, From: nil},
			{Agent: "web-1", Service: "worker", Action: state.Update, Fields: []string{"unknown"}, To: svcAt("2", "abc")},
			{Agent: "web-1", Service: "cron", Action: state.None, To: svcAt("1", ""), Downtime: true},
		},
		Checks: []api.Check{{Name: "state", OK: true}, {Name: "placement", Details: []string{"agent web-2 is offline (never seen)"}},
			{Name: "artifact", OK: true}, {Name: "secrets", Details: []string{"a", "b"}}},
	}
	buf.Reset()
	renderPlan(&buf, p)
	want = `plan 58  crafter/production  (release 118)  FAILED
  web-1
    = cron    1
    ~ dev     14 -> 15 (stops the service)
      changed: params, replicas
    - old     ?
    ~ redis   7.4 -> 7.4
      changed: health
    ~ worker  ? -> 2 (abc)
      changed: unknown
  checks:
    state ok
    placement FAILED
      agent web-2 is offline (never seen)
    artifact ok
    secrets FAILED
      a
      b
`
	if buf.String() != want {
		t.Errorf("got\n%s\nwant\n%s", buf.String(), want)
	}
}

const devModified = `format: 1
product: crafter
environment: testing
services:
  dev:
    module: docker
    artifact: { ref: registry.example/crafter/dev, version: "16", revision: a1b2c3d4e5f6, modified: true }
    where: { role: web }
`

func TestRenderPlanShowsTheMark(t *testing.T) {
	to := svcAt("16", "a1b2c3d4e5f6")
	to.Artifact.Modified = true
	p := &api.Plan{ID: 5, Product: "crafter", Environment: "testing", Source: "manual", Status: "ready",
		Actions: []api.Action{{Agent: "host-a", Service: "dev", Action: state.Update, Fields: []string{"version"},
			From: svcAt("14", "9f8e7d6c"), To: to}}}
	var buf bytes.Buffer
	renderPlan(&buf, p)
	if !strings.Contains(buf.String(), "    ~ dev  14 (9f8e7d6) -> 16 (a1b2c3d, modified tree)\n") {
		t.Errorf("plan:\n%s", buf.String())
	}
}

func TestStatusShowsTheMark(t *testing.T) {
	e := newCLIEnv(t)
	e.agent("host-a", map[string]string{"role": "web"})
	e.revision(devModified)
	e.report("host-a", map[string]state.Service{"dev": serviceOf(t, devModified, "dev")})
	code, out, _ := e.exec("", "status", "crafter", "testing")
	if code != 0 || !strings.Contains(strings.Join(strings.Fields(out), " "), "dev 16 (a1b2c3d, modified tree) 16 (a1b2c3d, modified tree)") {
		t.Errorf("status: %d\n%s", code, out)
	}
}

func TestHistoryShowsTheMark(t *testing.T) {
	e := newCLIEnv(t)
	e.revision(devModified)
	code, out, _ := e.exec("", "history", "crafter", "testing")
	if code != 0 || !strings.HasSuffix(out, "\n  + dev  16 (a1b2c3d, modified tree)\n") {
		t.Errorf("history: %d %q", code, out)
	}
}

// fakeMaster serves fixed JSON answers, by "METHOD path", and points the
// client at it through the environment.
func fakeMaster(t *testing.T, answers map[string]any) {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer, ok := answers[r.Method+" "+r.URL.Path]
		if !ok {
			http.Error(w, `{"error":"not here"}`, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answer)
	}))
	t.Cleanup(ts.Close)
	t.Setenv("ONEDEPLOY_SERVER", ts.URL)
	t.Setenv("ONEDEPLOY_TOKEN", "test-token")
	t.Setenv("ONEDEPLOY_CA_FILE", "")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
}

func artAt(version, revision string) state.Artifact {
	return state.Artifact{Ref: "registry.example/crafter/dev", Version: version, Revision: revision}
}

func specAt(version, revision string) *state.Service {
	return &state.Service{Module: "docker", Artifact: artAt(version, revision)}
}

// unitsPlan is the plan of the spec: dev from 7 to 8 and the slots of
// dev-static.
func unitsPlan() api.Plan {
	ok := []api.Check{{Name: "state", OK: true}, {Name: "placement", OK: true}, {Name: "artifact", OK: true}, {Name: "secrets", OK: true}}
	return api.Plan{ID: 12, Product: "crafter", Environment: "testing", Source: "release 9", BaseRevision: 11, Status: "ready",
		Actions: []api.Action{
			{Agent: "web-1", Service: "dev", Action: state.Update, Fields: []string{"version"},
				From: specAt("7", "1a2b3c4d"), To: specAt("8", "9f8e7d6c")},
			{Agent: "web-1", Service: "dev-static", Slot: "8", Action: state.Create, To: specAt("8", "9f8e7d6c")},
			{Agent: "web-1", Service: "dev-static", Slot: "7", Action: state.None, From: specAt("7", "1a2b3c4d"), To: specAt("7", "1a2b3c4d")},
			{Agent: "web-1", Service: "dev-static", Slot: "6", Action: state.None, From: specAt("6", ""), To: specAt("6", "")},
			{Agent: "web-1", Service: "dev-static", Slot: "5", Action: state.Remove, From: specAt("5", "")},
		},
		Checks: ok}
}

func TestPlanShowsUnits(t *testing.T) {
	fakeMaster(t, map[string]any{"GET /api/v1/plans/12": unitsPlan()})
	code, out, errs := (&cliEnv{t: t}).exec("", "plans", "show", "12")
	want := `plan 12  crafter/testing  (release 9, from revision 11)  READY
  web-1
    ~ dev           7 (1a2b3c4) -> 8 (9f8e7d6)
    + dev-static@8  8 (9f8e7d6)
    = dev-static@7  7 (1a2b3c4)
    = dev-static@6  6
    - dev-static@5  5
  checks: state ok, placement ok, artifact ok, secrets ok
apply with: onedeploy apply 12
`
	if code != 0 || out != want {
		t.Errorf("code=%d err=%q\n%s\nwant\n%s", code, errs, out, want)
	}
}

// trimLines drops the spaces at the end of every line: a row of a table
// with an empty last column ends with the padding.
func trimLines(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " ")
	}
	return strings.Join(lines, "\n")
}

func unitsStatus() api.EnvironmentStatus {
	row := func(service, slot, version, revision string) api.ServiceSync {
		a := artAt(version, revision)
		return api.ServiceSync{Service: service, Slot: slot, Desired: &a, Actual: &a, Serving: 1, Wanted: 1, Converged: true, InSync: true}
	}
	return api.EnvironmentStatus{Product: "crafter", Environment: "testing", Deploy: "auto", Revision: 12, Source: "release 9",
		Sync: api.SyncSynced, AgentsOnline: 1, AgentsTotal: 1,
		Agents: []api.AgentSync{{Name: "web-1", Online: true, LastSeen: time.Now().UTC(), Services: []api.ServiceSync{
			row("dev", "", "8", "9f8e7d6c"),
			row("dev-static", "8", "8", "9f8e7d6c"),
			row("dev-static", "7", "7", "1a2b3c4d"),
			row("dev-static", "6", "6", ""),
		}}}}
}

func TestStatusShowsUnits(t *testing.T) {
	st := unitsStatus()
	answers := map[string]any{"GET /api/v1/products/crafter/environments/testing": st}
	fakeMaster(t, answers)
	e := &cliEnv{t: t}
	code, out, errs := e.exec("", "status", "crafter", "testing")
	want := `crafter/testing  auto  revision 12 (release 9)  SYNCED
  web-1  online
    dev           8 (9f8e7d6)  8 (9f8e7d6)  1/1
    dev-static@8  8 (9f8e7d6)  8 (9f8e7d6)  1/1
    dev-static@7  7 (1a2b3c4)  7 (1a2b3c4)  1/1
    dev-static@6  6            6            1/1
`
	if code != 0 || trimLines(out) != want {
		t.Errorf("code=%d err=%q\n%s\nwant\n%s", code, errs, out, want)
	}

	st.Pins = map[string]string{"dev-static": "8"}
	answers["GET /api/v1/products/crafter/environments/testing"] = st
	_, out, _ = e.exec("", "status", "crafter", "testing")
	lines := strings.Split(out, "\n")
	if !strings.HasSuffix(lines[3], "1/1  pinned 8") || strings.Contains(lines[4]+lines[5], "pinned") {
		t.Errorf("pin:\n%s", out)
	}

	// The plain row the service left when it got keep_versions is not the
	// pinned version.
	old := artAt("5", "")
	ag := &st.Agents[0]
	ag.Services = append(ag.Services, api.ServiceSync{Service: "dev-static", Actual: &old, Serving: 1, Wanted: 1,
		Reason: "not in the desired revision"})
	answers["GET /api/v1/products/crafter/environments/testing"] = st
	_, out, _ = e.exec("", "status", "crafter", "testing")
	lines = strings.Split(trimLines(out), "\n")
	if !strings.HasSuffix(lines[3], "1/1  pinned 8") || !strings.HasSuffix(lines[6], "1/1  not in the desired revision") {
		t.Errorf("pin with a plain row:\n%s", out)
	}
}

const staticAt7 = `format: 1
product: crafter
environment: testing
services:
  dev-static:
    module: docker
    artifact: { ref: registry.example/crafter/dev-static, version: "7", revision: 1a2b3c4d5e6f }
    keep_versions: 2
    kept: [{version: "6"}, {version: "5"}]
    where: { role: web }
`

const staticAt8 = `format: 1
product: crafter
environment: testing
services:
  dev-static:
    module: docker
    artifact: { ref: registry.example/crafter/dev-static, version: "8", revision: 9f8e7d6c5b4a }
    keep_versions: 2
    kept: [{version: "7", revision: 1a2b3c4d5e6f}, {version: "6"}]
    where: { role: web }
`

func TestHistoryAndStateGetShowKept(t *testing.T) {
	e := newCLIEnv(t)
	e.revision(staticAt7)
	e.revision(staticAt8)
	code, out, _ := e.exec("", "history", "crafter", "testing")
	if code != 0 || !strings.Contains(out, "\n  ~ dev-static  7 (1a2b3c4) -> 8 (9f8e7d6), kept 7, 6 (was 6, 5)\n") {
		t.Errorf("history: %d\n%s", code, out)
	}
	code, out, _ = e.exec("", "state", "get", "crafter", "testing")
	if code != 0 || !strings.Contains(out, "keep_versions: 2") || !strings.Contains(out, "kept:") {
		t.Errorf("state get: %d\n%s", code, out)
	}
}
