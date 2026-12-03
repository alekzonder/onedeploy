package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/cli"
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
	pub     string // the publisher token of shop
	master  *process
	agents  map[string]*process
}

func newWorld(t *testing.T) *world {
	t.Helper()
	mods, err := testmods.BuildFake()
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, dir: t.TempDir(), modules: mods, agents: map[string]*process{}}
	// The client commands read no file of the person running the test.
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(w.dir, "xdg"))
	t.Setenv("ONEDEPLOY_CA_FILE", "")
	w.config = w.write("master/server.yaml", `listen: 127.0.0.1:0
tls: off
paths:
  data: data
log:
  level: info
agent_timeout: 2s
step_timeout: 30s
check_timeout: 20s
products:
  shop:
    environments:
      testing: { deploy: approve }
      production: { deploy: approve, after: testing }
`)
	w.user = w.token("--kind", "user", "--name", "alice")
	w.pub = w.token("--kind", "publisher", "--name", "shop")
	w.startMaster()
	t.Setenv("ONEDEPLOY_SERVER", w.url)
	t.Setenv("ONEDEPLOY_TOKEN", w.user)
	// The master runs automation; these tests plan and apply by hand, so
	// both environments are on hold from the start (automation is tested
	// in internal/reconciler) and the plans name their source (--release
	// latest), as a plan without a source is automation's.
	for _, env := range []string{"testing", "production"} {
		w.ok("hold", "shop", env, "--reason", "e2e plans by hand")
	}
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
`, name, w.url, strings.Join(lines, "\n"), w.modules))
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
      environments:
        testing:
          where: { role: web }
          params: { %s }
    worker:
      environments:
        testing: {}
artifacts:
  web:    { module: fake, ref: shop/web,    version: "%s" }
  worker: { module: fake, ref: shop/worker, version: "%s" }
`, commit, web, webParams, web, worker)
}

func commit(n int) string { return fmt.Sprintf("%040x", n) }

// push sends a release with the publisher token.
func (w *world) push(doc string) string {
	w.t.Helper()
	f := w.write(fmt.Sprintf("releases/%d.yaml", time.Now().UnixNano()), doc)
	return w.ok("--token", w.pub, "release", "push", "-f", f)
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
	w := newWorld(t)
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
		`shop \(publisher\)\s+release\.push\s+shop\s+ok\s+release 1 added`,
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
	if err := os.WriteFile(filepath.Join(svcDir, "worker.json"), old, 0o600); err != nil {
		t.Fatal(err)
	}
	before := w.hostFiles("a")
	mustContain(t, "status with the records lost", w.waitStatus("released 0, desired 1"), "OUT OF SYNC", "not released")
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
