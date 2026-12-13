package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/cli"
	"github.com/alekzonder/onedeploy/internal/fsutil"
	"github.com/alekzonder/onedeploy/internal/intake"
	"github.com/alekzonder/onedeploy/internal/registry/registrytest"
	"github.com/alekzonder/onedeploy/internal/testmods"
)

func TestMain(m *testing.M) {
	code := m.Run()
	if err := testmods.Cleanup(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

// lockedBuffer collects what a command running in a goroutine writes.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// process is a long-running command (a master or an agent) in a goroutine.
type process struct {
	name   string
	cancel context.CancelFunc
	done   chan int
	log    *lockedBuffer
	code   int
	exited bool
}

// start runs onedeploy with args until stop; its stderr also goes to w,
// when given.
func start(t *testing.T, name string, args []string, w io.Writer) *process {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	p := &process{name: name, cancel: cancel, done: make(chan int, 1), log: &lockedBuffer{}}
	var stderr io.Writer = p.log
	if w != nil {
		stderr = io.MultiWriter(p.log, w)
	}
	go func() {
		var out bytes.Buffer
		p.done <- cli.ExecuteContext(ctx, args, strings.NewReader(""), &out, stderr)
	}()
	t.Cleanup(func() { p.stop(t) })
	return p
}

// stop ends the command and waits for it; it returns the exit code.
func (p *process) stop(t *testing.T) int {
	t.Helper()
	if p.exited {
		return p.code
	}
	p.cancel()
	select {
	case p.code = <-p.done:
		p.exited = true
	case <-time.After(30 * time.Second):
		t.Fatalf("%s did not stop:\n%s", p.name, p.log.String())
	}
	return p.code
}

// listeningRE finds the address in the master's listening line.
var listeningRE = regexp.MustCompile(`msg=listening address=(\S+)`)

// world is one master and its agents, each with its own directory.
type world struct {
	t       *testing.T
	dir     string
	config  string // the master's server.yaml
	modules string // the fake module's directory
	url     string
	user    string // alice's token
	master  *process
	agents  map[string]*process
	// agentExtra ends the agent.yaml of every agent started (top-level
	// sections; may be empty).
	agentExtra string
	// agentModules is the modules directory of an agent, by name, for
	// the agents that do not use modules.
	agentModules map[string]string
}

// agentTimeout is the master's agent_timeout in the tests: long enough
// that a slow status report under -race does not turn an agent offline.
const agentTimeout = "5s"

// offlineAgentTimeout is agent_timeout where a test waits for an agent to
// go offline.
const offlineAgentTimeout = "2s"

func newWorld(t *testing.T) *world {
	t.Helper()
	return newWorldTimeout(t, agentTimeout)
}

// newWorldTimeout is newWorld with the master's agent_timeout.
func newWorldTimeout(t *testing.T, timeout string) *world {
	t.Helper()
	testing := "testing: { deploy: approve }"
	if timeout == offlineAgentTimeout {
		// The scripted release fails immediately and exercises legacy rollback.
		testing = "testing: { deploy: approve, retry: { enabled: false } }"
	}
	w := newMasterYAML(t, "info", shopBody(testing, ""), "", timeout)
	// The master runs automation; these tests plan and apply by hand, so
	// both environments are on hold from the start (automation is covered
	// by TestE2EAutomation) and the plans name their source (--release
	// latest), as a plan without a source is automation's.
	for _, env := range []string{"testing", "production"} {
		w.ok("hold", "shop", env, "--reason", "e2e plans by hand")
	}
	return w
}

// newMaster starts a master with the product shop: testing as given,
// production with deploy approve after testing; logLevel is the master's.
func newMaster(t *testing.T, logLevel, testing string) *world {
	t.Helper()
	return newMasterWith(t, logLevel, testing, "")
}

// newMasterWith is newMaster with more keys of shop: lines indented by
// four spaces, such as "    release: approve\n    registry: { ... }\n";
// empty: none.
func newMasterWith(t *testing.T, logLevel, testing, lines string) *world {
	t.Helper()
	return newMasterYAML(t, logLevel, shopBody(testing, lines), "", agentTimeout)
}

// shopBody is the body of the product shop of newMasterWith.
func shopBody(testing, lines string) string {
	return fmt.Sprintf(`%s    environments:
      %s
      production: { deploy: approve, after: testing }
`, lines, testing)
}

// newMasterYAML starts a master whose product shop has the body given
// (its lines indented by four spaces), whose server.yaml ends with extra
// (top-level sections; may be empty) and whose agent_timeout is timeout.
func newMasterYAML(t *testing.T, logLevel, shop, extra, timeout string) *world {
	t.Helper()
	mods, err := testmods.BuildFake()
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, dir: t.TempDir(), modules: mods, agents: map[string]*process{}}
	// The client commands read no file of the person running the test.
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(w.dir, "xdg"))
	t.Setenv("ONEDEPLOY_CA_FILE", "")
	w.config = w.write("master/server.yaml", fmt.Sprintf(`listen: 127.0.0.1:0
tls: off
paths:
  data: data
log:
  level: %s
agent_timeout: %s
step_timeout: 30s
check_timeout: 20s
products:
  shop:
%s%s`, logLevel, timeout, shop, extra))
	w.user = w.token("--kind", "user", "--name", "alice")
	w.startMaster()
	t.Setenv("ONEDEPLOY_SERVER", w.url)
	t.Setenv("ONEDEPLOY_TOKEN", w.user)
	return w
}

func (w *world) write(name, content string) string {
	w.t.Helper()
	p := filepath.Join(w.dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		w.t.Fatal(err)
	}
	return p
}

// token makes a token with "server token create".
func (w *world) token(args ...string) string {
	w.t.Helper()
	code, out, errs := w.run("", append([]string{"server", "token", "create", "-c", w.config}, args...)...)
	if code != 0 || !strings.HasPrefix(out, "od_") {
		w.t.Fatalf("token create %v: %d %q %q", args, code, out, errs)
	}
	return strings.TrimSpace(out)
}

func (w *world) startMaster() {
	w.t.Helper()
	pr, pw := io.Pipe()
	addr := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(pr)
		for sc.Scan() {
			if g := listeningRE.FindStringSubmatch(sc.Text()); g != nil {
				select {
				case addr <- g[1]:
				default:
				}
			}
		}
	}()
	// Cleanups run last first: the pipe is closed after the master stopped,
	// which ends the reader.
	w.t.Cleanup(func() { _ = pw.Close() })
	w.master = start(w.t, "the master", []string{"server", "-c", w.config}, pw)
	select {
	case a := <-addr:
		w.url = "http://" + a
	case code := <-w.master.done:
		w.t.Fatalf("the master exited %d:\n%s", code, w.master.log.String())
	case <-time.After(20 * time.Second):
		w.t.Fatalf("the master does not listen:\n%s", w.master.log.String())
	}
}

// startAgent writes the agent's files and runs "onedeploy agent".
func (w *world) startAgent(name string, serves ...string) {
	w.t.Helper()
	args := []string{"--kind", "agent", "--name", name}
	var lines []string
	for _, s := range serves {
		args = append(args, "--serve", s)
		p, e, _ := strings.Cut(s, "/")
		lines = append(lines, fmt.Sprintf("  - { product: %s, environment: %s }", p, e))
	}
	w.write("agents/"+name+"/agent.token", w.token(args...)+"\n")
	mods := w.modules
	if m, ok := w.agentModules[name]; ok {
		mods = m
	}
	cfg := w.write("agents/"+name+"/agent.yaml", fmt.Sprintf(`name: %s
master: %s
token_file: agent.token
serves:
%s
labels: { role: web }
paths:
  modules: %s
  state: state
status_interval: 1s
poll_wait: 1s
%s`, name, w.url, strings.Join(lines, "\n"), mods, w.agentExtra))
	w.agents[name] = start(w.t, "agent "+name, []string{"agent", "-c", cfg}, nil)
}

func (w *world) agentConfig(name string) string {
	return filepath.Join(w.dir, "agents", name, "agent.yaml")
}

// run runs a command to its end; stdin is its input.
func (w *world) run(stdin string, args ...string) (int, string, string) {
	w.t.Helper()
	var out, errb bytes.Buffer
	code := cli.ExecuteContext(context.Background(), args, strings.NewReader(stdin), &out, &errb)
	return code, out.String(), errb.String()
}

// ok runs a command that must exit 0 and returns its stdout.
func (w *world) ok(args ...string) string {
	w.t.Helper()
	code, out, errs := w.run("", args...)
	if code != 0 {
		w.t.Fatalf("%v: exit %d\nstdout:\n%s\nstderr:\n%s", args, code, out, errs)
	}
	return out
}

// waitFor polls cond until it holds; it never sleeps a fixed time to let
// something happen.
func (w *world) waitFor(what string, cond func() bool) {
	w.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			w.t.Fatalf("timed out waiting for %s\nmaster:\n%s", what, w.master.log.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// listAgents returns the agents by name, as "agents -o json" lists them.
func (w *world) listAgents() map[string]api.Agent {
	w.t.Helper()
	var list []api.Agent
	if err := json.Unmarshal([]byte(w.ok("agents", "-o", "json")), &list); err != nil {
		w.t.Fatal(err)
	}
	out := map[string]api.Agent{}
	for _, a := range list {
		out[a.Name] = a
	}
	return out
}

// released is what the fake module of an agent stored for a service; nil
// when nothing is released.
type released struct {
	Artifact struct {
		Ref, Version, Revision string
	} `json:"artifact"`
	Params map[string]any `json:"params"`
}

func (w *world) released(agent, env, service string) *released {
	w.t.Helper()
	data, err := os.ReadFile(filepath.Join(w.dir, "agents", agent, "state", "services", "shop", env, service, "released"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		w.t.Fatal(err)
	}
	var r released
	if err := json.Unmarshal(data, &r); err != nil {
		w.t.Fatal(err)
	}
	return &r
}

// versionOn is the version the fake module released, "-" for none.
func (w *world) versionOn(agent, service string) string {
	w.t.Helper()
	r := w.released(agent, "testing", service)
	if r == nil {
		return "-"
	}
	return r.Artifact.Version
}

// releaseDoc is a release of shop with the given versions of web and worker;
// webParams are extra params of web in testing.
func releaseDoc(commit, web, worker, webParams string) string {
	return fmt.Sprintf(`format: 1
product: shop
revision: %s
subject: "release %s"
created: 2026-12-03T10:00:00Z
spec:
  product: shop
  defaults:
    module: fake
  services:
    web:
      artifact: { ref: shop/web }
      environments:
        testing:
          where: { role: web }
          params: { %s }
    worker:
      artifact: { ref: shop/worker }
      environments:
        testing: {}
artifacts:
  shop/web: { version: "%s" }
  shop/worker: { version: "%s" }
`, commit, web, webParams, web, worker)
}

func commit(n int) string { return fmt.Sprintf("%040x", n) }

// push sends a release with alice's token.
func (w *world) push(doc string) string {
	w.t.Helper()
	f := w.write(fmt.Sprintf("releases/%d.yaml", time.Now().UnixNano()), doc)
	return w.ok("release", "push", "-f", f)
}

var planIDRE = regexp.MustCompile(`(?m)^plan (\d+) `)

// planID finds the id in the text of a plan.
func (w *world) planID(out string) string {
	w.t.Helper()
	g := planIDRE.FindStringSubmatch(out)
	if g == nil {
		w.t.Fatalf("no plan id in:\n%s", out)
	}
	return g[1]
}

// mustContain fails the test when out lacks any of want.
func mustContain(t *testing.T, what, out string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("%s lacks %q:\n%s", what, w, out)
		}
	}
}

// actionLines returns the lines of a plan's text that are actions, trimmed.
func actionLines(plan string) []string {
	var out []string
	for _, l := range strings.Split(plan, "\n") {
		l = strings.TrimSpace(l)
		if len(l) > 2 && strings.ContainsRune("+~-=", rune(l[0])) && l[1] == ' ' {
			out = append(out, l)
		}
	}
	return out
}

// hostFiles is what the fake module keeps for every service of an agent.
func (w *world) hostFiles(agent string) map[string]string {
	w.t.Helper()
	out := map[string]string{}
	for _, svc := range []string{"web", "worker", "extra"} {
		data, err := os.ReadFile(filepath.Join(w.dir, "agents", agent, "state", "services", "shop", "testing", svc, "released"))
		if err == nil {
			out[svc] = string(data)
		}
	}
	return out
}

// waitStatus waits until "status shop testing" holds want. The status is
// what the agents reported last; an agent reports right after every task,
// so the report of the last release may come a moment after the apply
// ended.
func (w *world) waitStatus(want string) string {
	w.t.Helper()
	var out string
	w.waitFor("status "+want, func() bool {
		out = w.ok("status", "shop", "testing")
		return strings.Contains(out, want)
	})
	return out
}

// apply applies the plan printed in out with --yes and returns the exit
// code and the output.
func (w *world) apply(out string) (int, string) {
	w.t.Helper()
	code, aout, aerr := w.run("", "apply", w.planID(out), "--yes")
	return code, aout + aerr
}

func TestE2E(t *testing.T) {
	w := newWorldTimeout(t, offlineAgentTimeout) // it takes agent b offline
	w.startAgent("a", "shop/testing")
	w.startAgent("b", "shop/testing")
	w.startAgent("c", "shop/production")
	w.waitFor("three agents online", func() bool {
		ag := w.listAgents()
		return ag["a"].Online && ag["b"].Online && ag["c"].Online
	})
	w.release1()
	w.release2()
	w.manualChange()
	w.failedRelease()
	w.rollback()
	w.production()
	w.offlineAgent()
	w.journal()
	w.audit()
	w.stopAll()
}

// release1 pushes release 1, plans and applies it: it is released on both
// agents of testing.
func (w *world) release1() {
	t := w.t
	mustContain(t, "push 1", w.push(releaseDoc(commit(1), "1", "1", "")), "release 1 of shop accepted")
	plan := w.ok("plan", "shop", "testing", "--release", "latest")
	mustContain(t, "plan 1", plan, "plan 1  shop/testing  (release 1)  READY", "checks: state ok, placement ok, artifact ok, secrets ok")
	if got := actionLines(plan); len(got) != 4 || !strings.HasPrefix(got[0], "+ web") || !strings.HasPrefix(got[1], "+ worker") {
		t.Errorf("plan 1 actions: %q", got)
	}
	code, out := w.apply(plan)
	if code != 0 {
		t.Fatalf("apply 1: %d\n%s", code, out)
	}
	mustContain(t, "apply 1", out, "deployment 1 started", "deployment 1 applied: shop/testing is at revision 1")
	for _, agent := range []string{"a", "b"} {
		for _, svc := range []string{"web", "worker"} {
			if v := w.versionOn(agent, svc); v != "1" {
				t.Errorf("after apply 1, %s on %s is %s", svc, agent, v)
			}
		}
	}
	if r := w.released("a", "testing", "web"); r == nil || r.Artifact.Ref != "shop/web" || r.Artifact.Revision != "rev-1" {
		t.Errorf("web on a: %+v", r)
	}
	w.waitStatus("shop/testing  approve  revision 1 (release 1)  SYNCED")
	mustContain(t, "history 1", w.ok("history", "shop", "testing"), "revision 1 ", "release 1  by alice  deployment 1 applied", "+ web  1 (rev-1)")
}

// release2 pushes release 2, which changes web only: the plan updates web
// and leaves worker.
func (w *world) release2() {
	t := w.t
	mustContain(t, "push 2", w.push(releaseDoc(commit(2), "2", "1", "")), "release 2 of shop accepted")
	plan := w.ok("plan", "shop", "testing", "--release", "latest")
	for _, l := range actionLines(plan) {
		if strings.HasPrefix(l, "~ web") || strings.HasPrefix(l, "= worker") {
			continue
		}
		t.Errorf("plan 2: unexpected action %q\n%s", l, plan)
	}
	if n := strings.Count(plan, "~ web"); n != 2 {
		t.Errorf("plan 2 updates web %d times:\n%s", n, plan)
	}
	if code, out := w.apply(plan); code != 0 {
		t.Fatalf("apply 2: %d\n%s", code, out)
	}
	if va, vb := w.versionOn("a", "web"), w.versionOn("b", "web"); va != "2" || vb != "2" {
		t.Errorf("after apply 2, web is %s on a and %s on b", va, vb)
	}
}

// manualChange applies the exported state with worker at another version and
// a service the release does not have.
func (w *world) manualChange() {
	t := w.t
	doc := w.ok("state", "get", "shop", "testing")
	head, worker, found := strings.Cut(doc, "  worker:\n")
	if !found || !strings.Contains(worker, "version: \"1\"\n      revision: rev-1\n") {
		t.Fatalf("state get:\n%s", doc)
	}
	worker = strings.Replace(worker, "version: \"1\"\n      revision: rev-1\n", "version: \"1-hotfix\"\n", 1)
	doc = head + "  worker:\n" + worker + `  extra:
    module: fake
    artifact:
      ref: shop/extra
      version: "9"
    params: {}
`
	file := w.write("manual.yaml", doc)
	code, pout, perr := w.run("", "plan", "shop", "testing", "-f", file)
	if code != 0 || perr != "" || strings.Contains(strings.ToLower(pout), "warning") {
		t.Fatalf("plan -f: %d\n%s\n%s", code, pout, perr)
	}
	mustContain(t, "plan -f", pout, "(manual", "+ extra", "~ worker")
	if code, out := w.apply(pout); code != 0 {
		t.Fatalf("apply manual: %d\n%s", code, out)
	}
	if v, e := w.versionOn("b", "worker"), w.versionOn("b", "extra"); v != "1-hotfix" || e != "9" {
		t.Errorf("after the manual apply, worker %s and extra %s on b", v, e)
	}
	mustContain(t, "history 3", w.ok("history", "shop", "testing"), "manual  by alice  deployment 3 applied")
}

// failedRelease applies release 3, whose release of web fails: the
// deployment stops at the first agent, the second is untouched.
func (w *world) failedRelease() {
	t := w.t
	mustContain(t, "push 3", w.push(releaseDoc(commit(3), "3", "1", "fail: release")), "release 3 of shop accepted")
	before := w.hostFiles("b")
	plan := w.ok("plan", "shop", "testing", "--release", "latest")
	mustContain(t, "plan 4", plan, "plan 4  shop/testing  (release 3, from revision 3)  READY")
	code, out := w.apply(plan)
	if code != 1 {
		t.Fatalf("apply 3: %d\n%s", code, out)
	}
	mustContain(t, "apply 3", out, "deployment 4 failed in release at step 5 (release web on a): release failed as scripted; serves: previous")
	mustContain(t, "status 3", w.ok("status", "shop", "testing"), "revision 4 (release 3)  OUT OF SYNC", "released 2, desired 3")
	if after := w.hostFiles("b"); fmt.Sprint(after) != fmt.Sprint(before) || len(after) != 3 {
		t.Errorf("agent b was touched:\nbefore %v\nafter  %v", before, after)
	}
	if v := w.versionOn("a", "web"); v != "2" {
		t.Errorf("after the failed release, web on a is %s", v)
	}
}

// rollback rolls back to the last revision that worked.
func (w *world) rollback() {
	t := w.t
	code, rout, rerr := w.run("", "rollback", "shop", "testing", "--yes")
	if code != 0 {
		t.Fatalf("rollback: %d\n%s\n%s", code, rout, rerr)
	}
	mustContain(t, "rollback", rout, "plan 5  shop/testing  (rollback to 3, from revision 4)  READY",
		"deployment 5 applied: shop/testing is at revision 5")
	w.waitStatus("revision 5 (rollback to 3)  SYNCED")
	history := w.ok("history", "shop", "testing")
	mustContain(t, "history after rollback", history,
		"rollback to 3  by alice  deployment 5 applied", "release 3  by alice  deployment 4 failed",
		"manual  by alice  deployment 3 applied", "release 2  by alice  deployment 2 applied",
		"release 1  by alice  deployment 1 applied")
	if n := len(regexp.MustCompile(`(?m)^revision \d+ `).FindAllString(history, -1)); n != 5 {
		t.Errorf("history has %d revisions:\n%s", n, history)
	}
	for _, agent := range []string{"a", "b"} {
		if web, worker, extra := w.versionOn(agent, "web"), w.versionOn(agent, "worker"), w.versionOn(agent, "extra"); web != "2" || worker != "1-hotfix" || extra != "9" {
			t.Errorf("after the rollback on %s: web %s worker %s extra %s", agent, web, worker, extra)
		}
	}
}

// production checks that agent c, which serves production, where nothing was
// planned, has nothing.
func (w *world) production() {
	t := w.t
	if all := w.ok("status"); !regexp.MustCompile(`shop\s+production\s+approve\s+-\s+-\s+empty, on hold\s+1/1`).MatchString(all) {
		t.Errorf("status of every environment:\n%s", all)
	}
	if files := w.hostFiles("c"); len(files) != 0 {
		t.Errorf("agent c has services: %v", files)
	}
}

// offlineAgent stops agent b: once the master counts it offline, a plan
// fails its placement; disabled, b is left out and the plan is ready.
func (w *world) offlineAgent() {
	t := w.t
	if code := w.agents["b"].stop(t); code != 0 {
		t.Errorf("agent b exited %d:\n%s", code, w.agents["b"].log.String())
	}
	w.waitFor("agent b offline", func() bool { return !w.listAgents()["b"].Online })
	code, pout, _ := w.run("", "plan", "shop", "testing", "--release", "latest")
	if code != 1 {
		t.Errorf("plan with b offline: %d\n%s", code, pout)
	}
	mustContain(t, "plan with b offline", pout, "FAILED", "placement FAILED", "agent b is offline (last seen ")
	w.ok("agents", "disable", "b")
	plan := w.ok("plan", "shop", "testing", "--release", "latest")
	mustContain(t, "plan with b disabled", plan, "plan 7  shop/testing  (release 3, from revision 5)  READY", "\n  a\n")
	if strings.Contains(plan, "\n  b\n") {
		t.Errorf("the disabled agent is in the plan:\n%s", plan)
	}
	mustContain(t, "plans cancel", w.ok("plans", "cancel", "7"), "7")
}

// journal checks what agent a did, from its own journal: six releases, one
// failed (deployment 2 left worker alone, deployment 5 had nothing to do).
func (w *world) journal() {
	t := w.t
	journal := w.ok("agent", "history", "-c", w.agentConfig("a"))
	lines := strings.Split(strings.TrimSpace(journal), "\n")
	if len(lines) != 7 || !strings.HasPrefix(lines[0], "TIME") {
		t.Errorf("agent history:\n%s", journal)
	}
	mustContain(t, "agent history", journal, "shop/testing/web     release  2 (rev-2)  3 (rev-3)",
		"failed: release failed as scripted  4", "shop/testing/extra   release  -          9 (rev-9)")
}

// audit checks that the audit log names the token of every change.
func (w *world) audit() {
	t := w.t
	audit := w.ok("audit")
	for _, re := range []string{
		`alice \(user\)\s+release\.push\s+shop\s+ok\s+release 1 added`,
		`alice \(user\)\s+plan\.create\s+shop/testing\s+ok\s+plan 5 ready \(rollback to 3\)`,
		`alice \(user\)\s+plan\.apply\s+shop/testing\s+ok\s+deployment 4 of plan 4 started`,
		`alice \(user\)\s+plan\.create\s+shop/testing\s+ok\s+plan 6 failed`,
		`alice \(user\)\s+agent\.disable\s+-\s+ok\s+agent b disabled`,
		`alice \(user\)\s+plan\.cancel\s+shop/testing\s+ok`,
		`a \(agent\)\s+agent\.hello\s+-\s+ok\s+version dev, serves shop/testing`,
	} {
		if !regexp.MustCompile(re).MatchString(audit) {
			t.Errorf("the audit log lacks %s:\n%s", re, audit)
		}
	}
}

// stopAll stops the agents a and c and the master; each must stop cleanly.
func (w *world) stopAll() {
	t := w.t
	for _, name := range []string{"a", "c"} {
		if code := w.agents[name].stop(t); code != 0 {
			t.Errorf("agent %s exited %d", name, code)
		}
	}
	if code := w.master.stop(t); code != 0 {
		t.Errorf("the master exited %d:\n%s", code, w.master.log.String())
	}
	mustContain(t, "the master's log", w.master.log.String(), `msg="the master stopped" running_deployments=0`)
}

// TestE2ERecordAndWhere: "what is released" has one meaning. A change of
// where alone, on a host that still matches, ends synced and leaves
// nothing to change; an agent whose record is missing or old while the
// module runs the target is out of sync, and a plan brings the record up
// to date (changed: record) without changing the host.
func TestE2ERecordAndWhere(t *testing.T) {
	w := newWorld(t)
	w.startAgent("a", "shop/testing")
	w.waitFor("agent a online", func() bool { return w.listAgents()["a"].Online })
	w.push(releaseDoc(commit(1), "1", "1", ""))
	if code, out := w.apply(w.ok("plan", "shop", "testing", "--release", "latest")); code != 0 {
		t.Fatalf("apply release 1: %d\n%s", code, out)
	}
	w.waitStatus("revision 1 (release 1)  SYNCED")

	// where only: worker gets a where that host a still matches.
	doc := w.ok("state", "get", "shop", "testing")
	doc = strings.Replace(doc, "  worker:\n", "  worker:\n    where:\n      role: web\n", 1)
	file := w.write("where.yaml", doc)
	plan := w.ok("plan", "shop", "testing", "-f", file)
	if got := actionLines(plan); len(got) != 2 || !strings.HasPrefix(got[0], "= web") || !strings.HasPrefix(got[1], "= worker") {
		t.Errorf("where-only plan: %q\n%s", got, plan)
	}
	if code, out := w.apply(plan); code != 0 {
		t.Fatalf("apply where-only: %d\n%s", code, out)
	}
	w.waitStatus("revision 2 (manual)  SYNCED")
	mustContain(t, "plan after the where-only change", w.ok("plan", "shop", "testing", "-f", file),
		"nothing to change: shop/testing is at revision 2")

	// The record of web is lost and that of worker is old, while the
	// module still runs the target.
	svcDir := filepath.Join(w.dir, "agents", "a", "state", "services", "shop", "testing")
	if err := os.Remove(filepath.Join(svcDir, "web.json")); err != nil {
		t.Fatal(err)
	}
	old, err := os.ReadFile(filepath.Join(svcDir, "worker.json"))
	if err != nil {
		t.Fatal(err)
	}
	old = bytes.Replace(old, []byte(`"version": "1"`), []byte(`"version": "0"`), 1)
	// Atomically, as the agent writes it: a report never reads half a file.
	if err := fsutil.WriteFileAtomic(filepath.Join(svcDir, "worker.json"), old, 0o600); err != nil {
		t.Fatal(err)
	}
	before := w.hostFiles("a")
	// A report reads web.json, asks the module, then reads worker.json: one
	// that read web.json before it was removed and worker.json after it
	// was changed shows only the change of worker. Wait for a report that
	// shows both, the first one the plan below may rely on.
	var status string
	w.waitFor("a report of both records", func() bool {
		status = w.ok("status", "shop", "testing")
		return strings.Contains(status, "released 0, desired 1") && strings.Contains(status, "not released")
	})
	mustContain(t, "status with the records lost", status, "OUT OF SYNC")
	plan = w.ok("plan", "shop", "testing", "-f", file)
	got := actionLines(plan)
	if len(got) != 2 || !strings.HasPrefix(got[0], "~ web") || !strings.HasPrefix(got[1], "~ worker  0 (rev-1) -> 1 (rev-1)") {
		t.Errorf("plan with the records lost: %q\n%s", got, plan)
	}
	mustContain(t, "plan with the records lost", plan, "changed: record")
	if code, out := w.apply(plan); code != 0 {
		t.Fatalf("apply the records: %d\n%s", code, out)
	}
	w.waitStatus("revision 2 (manual)  SYNCED")
	if after := w.hostFiles("a"); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Errorf("the host changed:\nbefore %v\nafter  %v", before, after)
	}
	mustContain(t, "plan after the records", w.ok("plan", "shop", "testing", "-f", file), "nothing to change")
}

// TestE2EAutomation: the master plans and applies by itself. testing
// deploys on its own (deploy: auto), production waits for an apply
// (approve) and gets only what testing verified (after: testing).
func TestE2EAutomation(t *testing.T) {
	// debug: the master logs every pass that decides to do nothing, which
	// is how the test knows automation had its turn before it asserts that
	// nothing happened.
	w := newMaster(t, "debug", "testing: { deploy: auto, retry: {timeout: 2s, intervals: [100ms, 500ms]} }")
	w.startAgent("t", "shop/testing")
	w.startAgent("p", "shop/production")
	w.waitFor("agents t and p online", func() bool {
		ag := w.listAgents()
		return ag["t"].Online && ag["p"].Online
	})
	w.autoFirstRelease()
	w.autoPins()
	w.autoHold()
	w.autoFailedRelease()
	w.autoNextRelease()
	w.autoProductionOnly()
}

// autoReleaseDoc is a release of shop with web and worker in testing and
// production; webParams are extra params of web in testing only.
func autoReleaseDoc(commit, web, worker, webParams string) string {
	return fmt.Sprintf(`format: 1
product: shop
revision: %s
subject: "release %s"
created: 2026-12-03T10:00:00Z
spec:
  product: shop
  defaults:
    module: fake
  services:
    web:
      artifact: { ref: shop/web }
      environments:
        testing:
          params: { %s }
        production: {}
    worker:
      artifact: { ref: shop/worker }
      environments:
        testing: {}
        production: {}
artifacts:
  shop/web: { version: "%s" }
  shop/worker: { version: "%s" }
`, commit, web, webParams, web, worker)
}

// jsonOf runs a command with --output json and decodes its answer into v.
func (w *world) jsonOf(v any, args ...string) {
	w.t.Helper()
	if err := json.Unmarshal([]byte(w.ok(append(args, "--output", "json")...)), v); err != nil {
		w.t.Fatalf("%v: %v", args, err)
	}
}

func (w *world) envStatus(env string) api.EnvironmentStatus {
	w.t.Helper()
	var st api.EnvironmentStatus
	w.jsonOf(&st, "status", "shop", env)
	return st
}

func (w *world) plansOf(env string) []api.Plan {
	w.t.Helper()
	var list []api.Plan
	w.jsonOf(&list, "plans", "shop", env, "--limit", "1000")
	return list
}

// deploymentsOf lists the deployments of an environment, newest first,
// each with the source of its plan.
func (w *world) deploymentsOf(env string) []deployment {
	w.t.Helper()
	var list []api.Deployment
	w.jsonOf(&list, "deployments", "shop", env, "--limit", "1000")
	sources := map[int64]string{}
	for _, p := range w.plansOf(env) {
		sources[p.ID] = p.Source
	}
	out := make([]deployment, 0, len(list))
	for _, d := range list {
		out = append(out, deployment{Deployment: d, Source: sources[d.PlanID]})
	}
	return out
}

// deployment is a deployment with the source of its plan.
type deployment struct {
	api.Deployment
	Source string
}

// countSource counts the deployments whose plan has the source.
func countSource(list []deployment, source string) int {
	n := 0
	for _, d := range list {
		if d.Source == source {
			n++
		}
	}
	return n
}

// waitDeployment waits until the newest deployment of the environment has
// the source and has ended, and returns it.
func (w *world) waitDeployment(env, source string) deployment {
	w.t.Helper()
	var last deployment
	w.waitFor(fmt.Sprintf("a finished deployment of %s on %s", source, env), func() bool {
		list := w.deploymentsOf(env)
		if len(list) == 0 {
			return false
		}
		last = list[0]
		return last.Source == source && last.Finished != nil
	})
	return last
}

// waitSynced waits until env is synced at the revision from source.
func (w *world) waitSynced(env, source string) api.EnvironmentStatus {
	w.t.Helper()
	var st api.EnvironmentStatus
	w.waitFor(fmt.Sprintf("%s synced at %s", env, source), func() bool {
		st = w.envStatus(env)
		return st.Source == source && st.Sync == "synced"
	})
	return st
}

// waitVerified waits until the verified release of env is at least n and
// returns the status. A release is verified when automation is told of
// the end of its deployment, a moment after the deployment is stored as
// ended (and the environment may show synced).
func (w *world) waitVerified(env string, n int) api.EnvironmentStatus {
	w.t.Helper()
	var st api.EnvironmentStatus
	w.waitFor(fmt.Sprintf("release %d verified on %s", n, env), func() bool {
		st = w.envStatus(env)
		return st.VerifiedRelease >= n
	})
	return st
}

// waitReadyPlan waits for a ready plan of automation of the source on
// env and returns it.
func (w *world) waitReadyPlan(env, source string) api.Plan {
	w.t.Helper()
	var plan api.Plan
	w.waitFor(fmt.Sprintf("a ready plan of %s on %s", source, env), func() bool {
		for _, p := range w.plansOf(env) {
			if p.Source == source && p.Status == "ready" && p.Auto {
				plan = p
				return true
			}
		}
		return false
	})
	return plan
}

// passes counts the passes of automation on env the master logged with
// msg (at debug level).
func (w *world) passes(env, msg string) int {
	n := 0
	for _, l := range strings.Split(w.master.log.String(), "\n") {
		if strings.Contains(l, `msg="`+msg+`"`) && strings.Contains(l, " environment="+env) {
			n++
		}
	}
	return n
}

// waitPass runs act, then waits until automation has had a pass on env
// that began after act returned and logged msg (it decided to do
// nothing); or until env got a deployment act did not make, so that the
// caller's assertion, not a timeout, reports a pass that did something.
//
// A line logged after act may come from a pass that was already running
// (a trigger of before act, such as the end of a deployment); passes of a
// pair run one at a time, so at most one such line exists. So after act
// the master is triggered twice by a pin and an unpin of a service no
// release has (they leave the target as it is), each waited for: the
// second line is of a pass that began after act.
func (w *world) waitPass(env, msg string, act func()) {
	w.t.Helper()
	act()
	before := w.passes(env, msg)
	deployments := len(w.deploymentsOf(env))
	for i, args := range [][]string{{"pin", "shop", env, "absent", "1"}, {"unpin", "shop", env, "absent"}} {
		w.ok(args...)
		grew := false
		w.waitFor(fmt.Sprintf("pass %d of automation on %s after %s: %s", i+1, env, args[0], msg), func() bool {
			grew = len(w.deploymentsOf(env)) > deployments
			return grew || w.passes(env, msg) > before+i
		})
		if grew {
			return
		}
	}
}

const (
	passOnHold       = "automation: the environment is on hold"
	passFailedBefore = "automation: the target failed to deploy; it is not tried again"
)

// autoFirstRelease: release 1 goes to testing with no command, production
// gets a ready plan, and applying it sets no hold.
func (w *world) autoFirstRelease() {
	t := w.t
	mustContain(t, "push 1", w.push(autoReleaseDoc(commit(1), "1", "1", "")), "release 1 of shop accepted")
	w.waitSynced("testing", "release 1")
	d := w.waitDeployment("testing", "release 1")
	st := w.waitVerified("testing", 1)
	if d.By != "automation" || d.Status != "applied" || d.HoldSet != nil {
		t.Errorf("deployment of release 1 on testing: by %s, %s, hold set %v", d.By, d.Status, d.HoldSet)
	}
	if st.Hold != nil || st.VerifiedRelease != 1 {
		t.Errorf("testing after release 1: hold %v, verified release %d", st.Hold, st.VerifiedRelease)
	}
	if v := w.released("t", "testing", "web"); v == nil || v.Artifact.Version != "1" {
		t.Errorf("web on t: %+v", v)
	}

	plan := w.waitReadyPlan("production", "release 1")
	if plan.By != "automation" {
		t.Errorf("the plan of production is by %s", plan.By)
	}
	mustContain(t, "plans of production", w.ok("plans", "shop", "production"),
		fmt.Sprintf("%d ", plan.ID), "release 1", "ready", "automation")
	if n := len(w.deploymentsOf("production")); n != 0 || w.released("p", "production", "web") != nil {
		t.Fatalf("production was changed before an apply: %d deployments", n)
	}
	if a := w.envStatus("production").Automation; a == nil || a.Outcome != "waiting" || a.TargetRelease != 1 {
		t.Errorf("automation of production: %+v", a)
	}
	code, out, errs := w.run("", "apply", fmt.Sprint(plan.ID), "--yes")
	if code != 0 {
		t.Fatalf("apply the plan of production: %d\n%s%s", code, out, errs)
	}
	if strings.Contains(out, "hold") {
		t.Errorf("applying the plan of automation set hold:\n%s", out)
	}
	if st := w.waitSynced("production", "release 1"); st.Hold != nil {
		t.Errorf("production is on hold after the apply: %+v", st.Hold)
	}
	if v := w.released("p", "production", "web"); v == nil || v.Artifact.Version != "1" {
		t.Errorf("web on p: %+v", v)
	}
}

// autoPins: a pin changes testing by itself; unpin brings it back.
func (w *world) autoPins() {
	t := w.t
	before := len(w.deploymentsOf("testing"))
	w.ok("pin", "shop", "testing", "web", "1-pinned")
	w.waitFor("web pinned on t", func() bool { return w.versionOn("t", "web") == "1-pinned" })
	w.waitSynced("testing", "release 1")
	w.ok("unpin", "shop", "testing", "web")
	w.waitFor("web back at release 1 on t", func() bool { return w.versionOn("t", "web") == "1" })
	w.waitSynced("testing", "release 1")
	list := w.deploymentsOf("testing")
	if len(list) != before+2 {
		t.Fatalf("pin and unpin made %d deployments, want 2", len(list)-before)
	}
	for _, d := range list[:2] {
		if d.By != "automation" || d.Status != "applied" || d.HoldSet != nil {
			t.Errorf("deployment %d of a pin: by %s, %s, hold set %v", d.ID, d.By, d.Status, d.HoldSet)
		}
	}
}

// autoHold: a manual plan applied by hand sets hold; a new release then
// changes nothing on testing until resume.
func (w *world) autoHold() {
	t := w.t
	doc := w.ok("state", "get", "shop", "testing")
	if !strings.Contains(doc, "version: \"1\"\n      revision: rev-1\n") {
		t.Fatalf("state get:\n%s", doc)
	}
	head, worker, _ := strings.Cut(doc, "  worker:\n")
	worker = strings.Replace(worker, "version: \"1\"\n      revision: rev-1\n", "version: \"1-hotfix\"\n", 1)
	file := w.write("hotfix.yaml", head+"  worker:\n"+worker)
	w.waitPass("testing", passOnHold, func() {
		code, out := w.apply(w.ok("plan", "shop", "testing", "-f", file))
		if code != 0 {
			t.Fatalf("apply the manual plan: %d\n%s", code, out)
		}
		mustContain(t, "manual apply", out, "the environment is now on hold (manual apply of plan ",
			`run "onedeploy resume shop testing"`)
	})
	mustContain(t, "status on hold", w.ok("status", "shop", "testing"), "HOLD (by alice: manual apply of plan ")
	deployments := len(w.deploymentsOf("testing"))

	// Release 2 is accepted and automation has its pass on testing, which
	// stops at the hold.
	w.waitPass("testing", passOnHold, func() {
		mustContain(t, "push 2", w.push(autoReleaseDoc(commit(2), "2", "1", "")), "release 2 of shop accepted")
	})
	var releases []api.Release
	w.jsonOf(&releases, "releases", "shop")
	if len(releases) == 0 || releases[0].Number != 2 {
		t.Fatalf("releases: %+v", releases)
	}
	if n := len(w.deploymentsOf("testing")); n != deployments {
		t.Errorf("testing on hold got %d new deployments", n-deployments)
	}
	if web, worker := w.versionOn("t", "web"), w.versionOn("t", "worker"); web != "1" || worker != "1-hotfix" {
		t.Errorf("testing on hold changed: web %s, worker %s", web, worker)
	}

	code, out, errs := w.run("", "resume", "shop", "testing")
	if code != 2 {
		t.Errorf("resume without --yes and without a terminal: %d\n%s%s", code, out, errs)
	}
	if w.envStatus("testing").Hold == nil {
		t.Fatal("resume without --yes cleared hold")
	}
	mustContain(t, "resume --yes", w.ok("resume", "shop", "testing", "--yes"), "automation of shop/testing resumed")
	w.waitSynced("testing", "release 2")
	d := w.waitDeployment("testing", "release 2")
	st := w.waitVerified("testing", 2)
	if d.By != "automation" || d.Status != "applied" || st.Hold != nil || st.VerifiedRelease != 2 {
		t.Errorf("release 2 after resume: by %s, %s, hold %v, verified %d", d.By, d.Status, st.Hold, st.VerifiedRelease)
	}
	if web, worker := w.versionOn("t", "web"), w.versionOn("t", "worker"); web != "2" || worker != "1" {
		t.Errorf("after resume: web %s, worker %s", web, worker)
	}
	// Nothing ran on testing while it was on hold: the resume made the only
	// deployment since the manual apply.
	if list := w.deploymentsOf("testing"); len(list) != deployments+1 || countSource(list, "release 2") != 1 {
		t.Errorf("testing has %d deployments, %d before the hold; %d of release 2", len(list), deployments,
			countSource(list, "release 2"))
	}
	w.waitReadyPlan("production", "release 2")
}

// autoFailedRelease: release 3 fails on testing; automation does not try
// it again and production gets no plan of it.
func (w *world) autoFailedRelease() {
	t := w.t
	doc := autoReleaseDoc(commit(3), "3", "1", "fail: release")
	w.waitPass("testing", passFailedBefore, func() {
		mustContain(t, "push 3", w.push(doc), "release 3 of shop accepted")
		if d := w.waitDeployment("testing", "release 3"); d.Status != "failed" || d.By != "automation" {
			t.Fatalf("deployment of release 3: by %s, %s", d.By, d.Status)
		}
	})
	deployments := len(w.deploymentsOf("testing"))

	// Automation gets more passes on testing, by means that leave its
	// target as it is: the same release again (already known: the master
	// takes it as no new release and triggers nothing), a hold and a
	// resume, and the pins and unpins of waitPass.
	w.waitPass("testing", passFailedBefore, func() {
		mustContain(t, "push 3 again", w.push(doc), "already known as release 3")
	})
	w.waitPass("testing", passFailedBefore, func() {
		w.ok("hold", "shop", "testing")
		w.ok("resume", "shop", "testing", "--yes")
	})

	list := w.deploymentsOf("testing")
	if n := countSource(list, "release 3"); n != 1 || len(list) != deployments {
		t.Errorf("release 3 was deployed %d times; %d deployments, %d before", n, len(list), deployments)
	}
	if v := w.versionOn("t", "web"); v != "2" {
		t.Errorf("web on t after the failed release: %s", v)
	}
	st := w.envStatus("testing")
	if a := st.Automation; a == nil || a.Outcome != "deploy-failed" || a.TargetRelease != 3 || st.VerifiedRelease != 2 {
		t.Errorf("testing after the failed release: automation %+v, verified %d", a, st.VerifiedRelease)
	}
	mustContain(t, "status of testing", w.ok("status", "shop", "testing"),
		"automation: deploy-failed: release 3 failed on this environment; automation waits for a new release, a rollback or a retry")

	// Production: its plan is still that of release 2, the verified one.
	for _, p := range w.plansOf("production") {
		if p.Source == "release 3" {
			t.Errorf("production got plan %d of the failed release (%s)", p.ID, p.Status)
		}
	}
	w.waitReadyPlan("production", "release 2")
	if a := w.envStatus("production").Automation; a == nil || a.Outcome != "waiting" || a.TargetRelease != 2 {
		t.Errorf("automation of production: %+v", a)
	}
}

// autoNextRelease: release 4, which works, goes to testing by itself; the
// plan of production moves to it, never to the failed release 3.
func (w *world) autoNextRelease() {
	t := w.t
	mustContain(t, "push 4", w.push(autoReleaseDoc(commit(4), "4", "1", "")), "release 4 of shop accepted")
	w.waitSynced("testing", "release 4")
	st := w.waitVerified("testing", 4)
	if d := w.waitDeployment("testing", "release 4"); d.By != "automation" || d.Status != "applied" || st.VerifiedRelease != 4 {
		t.Errorf("release 4 on testing: by %s, %s, verified %d", d.By, d.Status, st.VerifiedRelease)
	}
	if v := w.versionOn("t", "web"); v != "4" {
		t.Errorf("web on t: %s", v)
	}
	plan := w.waitReadyPlan("production", "release 4")
	for _, p := range w.plansOf("production") {
		switch {
		case p.Source == "release 3":
			t.Errorf("production got plan %d of the failed release (%s)", p.ID, p.Status)
		case p.Source == "release 2" && p.Status != "superseded":
			t.Errorf("the plan of release 2 is %s, want superseded", p.Status)
		case p.Status == "ready" && p.ID != plan.ID:
			t.Errorf("plan %d (%s) is ready beside plan %d", p.ID, p.Source, plan.ID)
		}
	}
	if n := len(w.deploymentsOf("production")); n != 1 {
		t.Errorf("production has %d deployments, want 1", n)
	}
	// Release 3 was still never tried again, up to the end.
	if n := countSource(w.deploymentsOf("testing"), "release 3"); n != 1 {
		t.Errorf("release 3 has %d deployments on testing, want 1", n)
	}
}

// autoProductionOnly: release 5 changes production only (a param of
// worker there); testing has nothing to change, verifies it without a
// plan or a deployment, and production gets its plan.
func (w *world) autoProductionOnly() {
	t := w.t
	doc := strings.Replace(autoReleaseDoc(commit(5), "4", "1", ""), "    worker:\n      artifact: { ref: shop/worker }\n      environments:\n        testing: {}\n        production: {}\n",
		"    worker:\n      artifact: { ref: shop/worker }\n      environments:\n        testing: {}\n        production:\n          params: { release_timeout_ms: 5000 }\n", 1)
	testingPlans, testingDeployments := len(w.plansOf("testing")), len(w.deploymentsOf("testing"))
	mustContain(t, "push 5", w.push(doc), "release 5 of shop accepted")
	w.waitVerified("testing", 5)
	// The attempt is noted right after the verification.
	var st api.EnvironmentStatus
	w.waitFor("the attempt of release 5 on testing", func() bool {
		st = w.envStatus("testing")
		return st.Automation != nil && st.Automation.TargetRelease == 5
	})
	if st.Source != "release 4" || st.Automation == nil || st.Automation.TargetRelease != 5 || !st.Automation.AtTarget {
		t.Errorf("testing after release 5: source %s, automation %+v", st.Source, st.Automation)
	}
	mustContain(t, "status of testing", w.ok("status", "shop", "testing"),
		"automation: applied: release 5 changes nothing here; revision ")
	w.waitReadyPlan("production", "release 5")
	if n, m := len(w.plansOf("testing")), len(w.deploymentsOf("testing")); n != testingPlans || m != testingDeployments {
		t.Errorf("testing got %d plans and %d deployments for a release that changes nothing there", n-testingPlans, m-testingDeployments)
	}
}

// The repositories of shop in the fake registry: the description image
// and the images its services follow.
const (
	descRepo   = "shop/deploy-config"
	webRepo    = "shop/web"
	workerRepo = "shop/worker"
)

// registryWait is registry.wait of TestE2EReleasesFromRegistry (the
// least the config allows), pingFloor the least time between the end of a
// look and the look a ping asks for, lowered from the master's 2 s for
// the test (intake.SetPingFloor), and lookFloor that floor with a margin.
const (
	registryWait = 5 * time.Second
	pingFloor    = 200 * time.Millisecond
	lookFloor    = pingFloor + 300*time.Millisecond
)

// hexCommit is a commit whose first 7 characters differ for every n.
func hexCommit(n int) string { return fmt.Sprintf("%07x%033x", 0xc0ffee0+n, n) }

// shortCommit is the first 7 characters of hexCommit(n).
func shortCommit(n int) string { return hexCommit(n)[:7] }

// shopFile is the product file of shop whose services web and worker
// follow their images in reg, in testing and production; extra, when not
// empty, is one more service (its lines indented by two spaces).
func shopFile(reg *registrytest.Registry, extra string) string {
	return fmt.Sprintf(`product: shop
defaults:
  module: fake
services:
  web:
    artifact: { ref: %s }
    environments: { testing: {}, production: {} }
  worker:
    artifact: { ref: %s }
    environments: { testing: {}, production: {} }
%s`, reg.RefOf(webRepo), reg.RefOf(workerRepo), extra)
}

// publish pushes to repo an image of the version, built from the commit
// (none when empty), from a modified tree when modified, as <version> and
// as latest, as the builder does.
func publish(reg *registrytest.Registry, repo, version, commit string, modified bool, files ...registrytest.File) {
	labels := map[string]string{intake.LabelVersion: version}
	if commit != "" {
		labels[intake.LabelRevision] = commit
	}
	if modified {
		labels[intake.LabelModified] = "true"
	}
	d := reg.PushLabelled(repo, intake.Tag, labels, files...)
	reg.TagAs(repo, version, d)
}

// describe publishes the description image of the version holding the
// product file.
func describe(reg *registrytest.Registry, version, productFile string) {
	publish(reg, descRepo, version, "", false, registrytest.File{Name: intake.DescriptionFile, Body: []byte(productFile)})
}

// built and failed are builds of a report in the builder's shape.
func built(name, version, commit string, modified bool) string {
	return fmt.Sprintf(`{"config":"shop","build":%q,"module":"docker","status":"built","version":%q,"revision":%q,"ref":"shop/%s:%s","duration_ms":1200,"modified":%t}`,
		name, version, commit, name, version, modified)
}

func failed(name string) string {
	return fmt.Sprintf(`{"config":"shop","build":%q,"module":"docker","status":"failed","stage":"test","error":"exit code 1","attempt":1,"attempts":3,"duration_ms":300}`, name)
}

// reportOf is a report of the builder of a run on the commit: complete
// for a run from the repository, else a manual run from a directory.
func reportOf(commit string, complete bool, builds ...string) string {
	source := "directory"
	if complete {
		source = "repository"
	}
	return fmt.Sprintf(`{"format":1,"config":"shop","revision":%q,"subject":"run %s","source":%q,"complete":%t,"builds":[%s]}`,
		commit, commit[:7], source, complete, strings.Join(builds, ","))
}

// call sends a request to the master with the token and returns the
// status and the body.
func (w *world) call(method, path, token, body string) (int, string) {
	w.t.Helper()
	req, err := http.NewRequest(method, w.url+path, strings.NewReader(body))
	if err != nil {
		w.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		w.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		w.t.Fatal(err)
	}
	return resp.StatusCode, string(data)
}

// report sends the builder's report of shop with the token, as the
// builder does (the CLI has no command for it), and expects it taken.
func (w *world) report(token, report string) string {
	w.t.Helper()
	code, body := w.call(http.MethodPost, "/api/v1/products/shop/builds/report", token, report)
	if code != http.StatusAccepted {
		w.t.Fatalf("report: %d %s", code, body)
	}
	return body
}

// lookedAt is when the master's last look at shop that read a set ended,
// by what it remembers (the registry is not asked); zero before one.
func (w *world) lookedAt() time.Time {
	w.t.Helper()
	code, body := w.call(http.MethodGet, "/api/v1/products/shop/releases/next?remembered=true", w.user, "")
	var n api.NextRelease
	if code != http.StatusOK || json.Unmarshal([]byte(body), &n) != nil {
		w.t.Fatalf("the next release, remembered: %d %s", code, body)
	}
	if n.Looked == nil {
		return time.Time{}
	}
	return *n.Looked
}

// settle waits until the master's last look at shop ended more than the
// ping floor ago, so that the look a report asks for runs at once rather
// than at the floor. It waits on real time, the only clock of the master;
// not at all when the last look is old enough.
func (w *world) settle() {
	w.t.Helper()
	for {
		d := time.Until(w.lookedAt().Add(lookFloor))
		if d <= 0 {
			return
		}
		time.Sleep(d)
	}
}

// ping runs "release check shop" and waits until the master looked after
// it. No look may be running when it is called: one that ends after the
// ping would satisfy it (see reportAndWait).
func (w *world) ping() {
	w.t.Helper()
	before := w.lookedAt()
	mustContain(w.t, "release check", w.ok("release", "check", "shop"), "asked the master to check")
	w.waitFor("a look after the ping", func() bool { return w.lookedAt().After(before) })
}

// reportAndWait sends a report that changes something and waits for the
// end of the look it asks for, so that nothing published afterwards is
// read by that look.
func (w *world) reportAndWait(token, report string) {
	w.t.Helper()
	before := w.lookedAt()
	w.report(token, report)
	w.waitFor("the look the report asked for", func() bool { return w.lookedAt().After(before) })
}

// releaseCount is how many releases shop has.
func (w *world) releaseCount() int {
	w.t.Helper()
	var list []api.Release
	w.jsonOf(&list, "releases", "shop")
	return len(list)
}

// waitRelease waits for release n of shop and returns "release show".
func (w *world) waitRelease(n int) string {
	w.t.Helper()
	var out string
	w.waitFor(fmt.Sprintf("release %d of shop", n), func() bool {
		code, o, _ := w.run("", "release", "show", "shop", fmt.Sprint(n))
		out = o
		return code == 0
	})
	return out
}

// TestE2EReleasesFromRegistry: with release: auto the master makes the
// releases of shop itself from the images in a fake registry and the
// builder's reports; automation deploys them. A report without a failed
// build releases at once, versions nobody reported are released after
// registry.wait, a failed build holds every release until a person makes
// one, and a set that cannot make a release takes no number and is told
// of once. It waits on real time (the master has no other clock): about
// 30 s, most of it registry.wait; the floor between looks is lowered.
func TestE2EReleasesFromRegistry(t *testing.T) {
	// Registered first, so it runs after the master stopped.
	t.Cleanup(intake.SetPingFloor(pingFloor))
	reg := registrytest.New(t, descRepo)
	w := newMasterWith(t, "info", "testing: { deploy: auto }", fmt.Sprintf(
		"    release: auto\n    registry: { description: %s, interval: 1h, wait: %s }\n", reg.RefOf(descRepo), registryWait))
	pub := w.token("--kind", "publisher", "--name", "shop")
	w.startAgent("t", "shop/testing")
	w.startAgent("p", "shop/production")
	w.waitFor("agents t and p online", func() bool {
		ag := w.listAgents()
		return ag["t"].Online && ag["p"].Online
	})
	w.registryReport(reg, pub)
	w.registryModified(reg, pub)
	w.registryUnreported(reg)
	w.registryFailedBuild(reg, pub)
	w.registryUnusable(reg)
}

// registryReport: the images and the description appear, a clean complete
// report arrives, and release 1 is made and deployed with no command.
func (w *world) registryReport(reg *registrytest.Registry, pub string) {
	t := w.t
	// The first look of the master reads an empty registry: a set that waits.
	w.waitFor("the first look", func() bool { return !w.lookedAt().IsZero() })
	describe(reg, "1", shopFile(reg, ""))
	publish(reg, webRepo, "1", hexCommit(1), false)
	publish(reg, workerRepo, "1", hexCommit(1), false)
	w.settle()
	w.report(pub, reportOf(hexCommit(1), true, built("web", "1", hexCommit(1), false), built("worker", "1", hexCommit(1), false)))
	show := w.waitRelease(1)
	if !strings.HasPrefix(show, "release 1 of shop  made by automation from the report of "+shortCommit(1)) {
		t.Errorf("release show 1:\n%s", show)
	}
	mustContain(t, "release show 1", show, reg.RefOf(webRepo)+"  1 ("+shortCommit(1)+")", reg.RefOf(descRepo)+"  1")
	w.waitSynced("testing", "release 1")
	if v := w.versionOn("t", "web"); v != "1" {
		t.Errorf("web on t: %s", v)
	}
	w.waitReadyPlan("production", "release 1")
}

// registryModified: web 2 from a modified tree and a clean partial report
// naming only web make release 2; the mark shows wherever its commit does.
func (w *world) registryModified(reg *registrytest.Registry, pub string) {
	t := w.t
	publish(reg, webRepo, "2", hexCommit(2), true)
	w.settle()
	w.report(pub, reportOf(hexCommit(2), false, built("web", "2", hexCommit(2), true)))
	show := w.waitRelease(2)
	if !strings.HasPrefix(show, "release 2 of shop  made by automation from the report of "+shortCommit(2)) {
		t.Errorf("release show 2:\n%s", show)
	}
	mark := "2 (" + shortCommit(2) + ", modified tree)"
	mustContain(t, "release show 2", show, reg.RefOf(webRepo)+"  "+mark)
	w.waitSynced("testing", "release 2")
	plan := w.waitReadyPlan("production", "release 2")
	mustContain(t, "the plan of production", w.ok("plans", "show", fmt.Sprint(plan.ID)), mark)
	mustContain(t, "status of testing", w.ok("status", "shop", "testing"), mark)
	mustContain(t, "history of testing", w.ok("history", "shop", "testing"), mark)
}

// registryUnreported: worker 2, pushed with no report, waits for its
// report for registry.wait and is then released by the master itself.
func (w *world) registryUnreported(reg *registrytest.Registry) {
	t := w.t
	publish(reg, workerRepo, "2", hexCommit(3), false)
	w.ping()
	// The report of release 2 was used: nothing is made at once.
	mustContain(t, "release next with worker 2", w.ok("release", "next", "shop"), "waiting for the report of the build until")
	if n := w.releaseCount(); n != 2 {
		t.Fatalf("%d releases right after worker 2, want 2", n)
	}
	// The set has been the same since a look before now; once wait has
	// passed the next look releases it.
	time.Sleep(registryWait + 100*time.Millisecond)
	w.ping()
	show := w.waitRelease(3)
	if !strings.HasPrefix(show, "release 3 of shop  made by automation from the versions in the registry") {
		t.Errorf("release show 3:\n%s", show)
	}
	mustContain(t, "release show 3", show, reg.RefOf(workerRepo)+"  2 ("+shortCommit(3)+")")
	w.waitSynced("testing", "release 3")
}

// registryFailedBuild: a report with worker failed holds web 3 however
// long the master waits and looks; a person makes release 4 around it.
func (w *world) registryFailedBuild(reg *registrytest.Registry, pub string) {
	t := w.t
	w.reportAndWait(pub, reportOf(hexCommit(4), true, built("web", "2", hexCommit(4), false), failed("worker")))
	publish(reg, webRepo, "3", hexCommit(4), false)
	w.ping()
	held := "waiting: worker failed at " + shortCommit(4)
	mustContain(t, "release next with worker failed", w.ok("release", "next", "shop"), held)
	since := time.Now()
	// Two pings and a last look, all after wait, spread over three times wait.
	for i := 1; i <= 2; i++ {
		time.Sleep(time.Until(since.Add(time.Duration(i) * (registryWait + 100*time.Millisecond))))
		w.ping()
	}
	time.Sleep(time.Until(since.Add(3*registryWait + 100*time.Millisecond)))
	mustContain(t, "release next after three times wait", w.ok("release", "next", "shop"), held)
	if n := w.releaseCount(); n != 3 {
		t.Fatalf("%d releases while worker failed, want 3", n)
	}
	code, out, errs := w.run("", "status", "shop")
	if code != 0 {
		t.Fatalf("status shop: %d\n%s%s", code, out, errs)
	}
	mustContain(t, "the hint of status shop", errs, "shop: the registry holds versions newer than release 3: onedeploy release next shop")
	mustContain(t, "release create --yes", w.ok("release", "create", "shop", "--yes"),
		"automation would not make this release: "+held, "release 4 of shop made")
	if show := w.ok("release", "show", "shop", "4"); !strings.HasPrefix(show, `release 4 of shop  made by alice with "onedeploy release create"`) {
		t.Errorf("release show 4:\n%s", show)
	}
	w.waitSynced("testing", "release 4")
}

// registryUnusable: a description whose product file is invalid takes no
// number; it is logged once however many times it is read.
func (w *world) registryUnusable(reg *registrytest.Registry) {
	t := w.t
	describe(reg, "2", shopFile(reg, "  extra:\n    environments: { testing: {} }\n"))
	w.ping()
	mustContain(t, "release next of an invalid description", w.ok("release", "next", "shop"), "cannot be made: description:")
	w.ping()
	w.ping()
	// create looks under the lock of shop: the looks above have acted.
	code, out, errs := w.run("", "release", "create", "shop", "--yes")
	if code != 1 || !strings.Contains(errs, "no release made: cannot be made: description:") {
		t.Errorf("release create of an invalid description: %d\n%s%s", code, out, errs)
	}
	if n := w.releaseCount(); n != 4 {
		t.Errorf("%d releases after an invalid description, want 4", n)
	}
	if n := strings.Count(w.master.log.String(), `msg="a release cannot be made"`); n != 1 {
		t.Errorf("the master logged %d times that a release cannot be made, want 1:\n%s", n, w.master.log.String())
	}
}

// TestE2EReleaseApprove: with release: approve images and a clean report
// make no release; release next shows the set and release create makes
// it, once.
func TestE2EReleaseApprove(t *testing.T) {
	reg := registrytest.New(t, descRepo)
	// The images are there before the master: every look reads them (a
	// look within 2 s of the last is not made again).
	describe(reg, "1", shopFile(reg, ""))
	publish(reg, webRepo, "1", hexCommit(1), false)
	publish(reg, workerRepo, "1", hexCommit(1), false)
	w := newMasterWith(t, "info", "testing: { deploy: approve }", fmt.Sprintf(
		"    release: approve\n    registry: { description: %s, interval: 1h, wait: 1h }\n", reg.RefOf(descRepo)))
	pub := w.token("--kind", "publisher", "--name", "shop")
	w.report(pub, reportOf(hexCommit(1), true, built("web", "1", hexCommit(1), false), built("worker", "1", hexCommit(1), false)))
	next := w.ok("release", "next", "shop")
	mustContain(t, "release next", next, "NO RELEASE", "ready: every build of "+shortCommit(1)+" is done",
		"create it:  onedeploy release create shop")
	for _, row := range []string{"web", "worker", "deploy-config"} {
		if !regexp.MustCompile(`(?m)^` + row + ` .* new$`).MatchString(next) {
			t.Errorf("release next lacks a new row of %s:\n%s", row, next)
		}
	}
	if n := w.releaseCount(); n != 0 {
		t.Fatalf("release: approve made %d releases", n)
	}
	code, out, errs := w.run("", "release", "create", "shop")
	if code != 2 || w.releaseCount() != 0 {
		t.Errorf("release create without --yes and without a terminal: %d\n%s%s", code, out, errs)
	}
	mustContain(t, "release create --yes", w.ok("release", "create", "shop", "--yes"), "release 1 of shop made")
	if show := w.ok("release", "show", "shop", "1"); !strings.HasPrefix(show, `release 1 of shop  made by alice with "onedeploy release create"`) {
		t.Errorf("release show 1:\n%s", show)
	}
	code, out, errs = w.run("", "release", "create", "shop", "--yes")
	if code != 1 || !strings.Contains(out+errs, "nothing new") || w.releaseCount() != 1 {
		t.Errorf("release create again: %d\n%s%s", code, out, errs)
	}
}

// TestE2EPublisherToken: the publisher token of shop sends reports and
// nothing else.
func TestE2EPublisherToken(t *testing.T) {
	reg := registrytest.New(t, descRepo)
	w := newMasterWith(t, "info", "testing: { deploy: approve }", fmt.Sprintf(
		"    registry: { description: %s, interval: 1h }\n", reg.RefOf(descRepo)))
	pub := w.token("--kind", "publisher", "--name", "shop")
	doc := w.write("release.yaml", releaseDoc(commit(1), "1", "1", ""))
	for _, args := range [][]string{{"release", "push", "-f", doc}, {"release", "check", "shop"}} {
		code, out, errs := w.run("", append([]string{"--token", pub}, args...)...)
		if code != 1 || !strings.Contains(errs, "a publisher token may not call") {
			t.Errorf("%v with the publisher token: %d\n%s%s", args, code, out, errs)
		}
	}
	mustContain(t, "the answer to a report", w.report(pub, reportOf(hexCommit(1), true, failed("web"))),
		`"clean":false`, `"not_done":["web failed"]`)
	audit := w.ok("audit", "shop")
	if !regexp.MustCompile(`shop \(publisher\)\s+build\.report\s+shop\s+ok\s+report of ` + shortCommit(1) + `: 1 build, not done: web failed`).MatchString(audit) {
		t.Errorf("the audit log lacks the report:\n%s", audit)
	}
	if n := w.releaseCount(); n != 0 {
		t.Errorf("%d releases after the refused push", n)
	}
}
