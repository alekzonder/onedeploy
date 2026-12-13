package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/client"
	"github.com/alekzonder/onedeploy/internal/params"
	"github.com/alekzonder/onedeploy/internal/server"
	"github.com/alekzonder/onedeploy/internal/server/config"
	"github.com/alekzonder/onedeploy/internal/state"
	"github.com/alekzonder/onedeploy/internal/store"
	"github.com/alekzonder/onedeploy/internal/testmods"
)

// TestMain removes the fake module, which is built on first use.
func TestMain(m *testing.M) {
	code := m.Run()
	if err := testmods.Cleanup(); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(code)
}

// agentTimeout of the test master: its heartbeat (500 ms) is a third of
// it, so an agent seen every heartbeat has a second of slack, and the status
// report, bounded by two heartbeats, leaves half a second.
const agentTimeout = 1500 * time.Millisecond

// master is a real master over a store in a temporary directory, behind a
// handler that counts hellos and can refuse result posts.
type master struct {
	t     *testing.T
	cfg   *config.Config
	st    *store.Store
	s     *server.Server
	ts    *httptest.Server
	url   string
	token string // the token of agent web1 for crafter/testing

	hellos       atomic.Int32
	failResults  atomic.Int32 // result posts still to refuse with 500
	results      atomic.Int32 // result posts seen
	resultStatus atomic.Int32 // while not 0, every result post is answered with it
	statusStatus atomic.Int32 // while not 0, every status post is answered with it
	resetResults atomic.Bool  // while set, a result post loses its connection
	resetStatus  atomic.Bool  // while set, a status post loses its connection
	resetPolls   atomic.Bool  // while set, a poll loses its connection
	resetLogs    atomic.Bool  // while set, a log post loses its connection

	mu    sync.Mutex
	calls []string // "METHOD path" of every call, in order
}

// callLog is a copy of the calls seen so far.
func (m *master) callLog() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.calls)
}

// newMaster also makes the test parallel: every test has its own master
// and directories, and opening a store takes a while under -race.
func newMaster(t *testing.T) *master {
	t.Helper()
	t.Parallel()
	st, err := store.Open(filepath.Join(t.TempDir(), "onedeploy.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	m := &master{t: t, st: st, cfg: &config.Config{
		TLS: config.TLS{Off: true}, AgentTimeout: agentTimeout,
		Products: map[string]config.Product{
			"crafter": {Environments: map[string]config.Environment{"testing": {Deploy: config.DeployAuto}}},
		},
	}}
	m.token, _, err = st.CreateToken(store.KindAgent, "web1", []api.Pair{{Product: "crafter", Environment: "testing"}})
	if err != nil {
		t.Fatal(err)
	}
	// Deployment 1, so that the log of a task of a deployment can be stored.
	if _, err := st.AddDeployment(&api.Deployment{PlanID: 1, Product: "crafter", Environment: "testing",
		Status: "running", Stage: "release", Started: time.Now(), By: "alice"}); err != nil {
		t.Fatal(err)
	}
	m.ts = httptest.NewServer(m.handler())
	m.url = m.ts.URL
	t.Cleanup(func() { m.ts.Close() })
	return m
}

// handler is a new server over the store, wrapped.
func (m *master) handler() http.Handler {
	m.s = server.New(m.cfg, m.st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	m.s.Tasks().SetTick(5 * time.Millisecond)
	inner := m.s.Handler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.calls = append(m.calls, r.Method+" "+r.URL.Path)
		m.mu.Unlock()
		switch {
		case r.URL.Path == "/api/v1/agent/hello":
			m.hellos.Add(1)
		case r.URL.Path == "/api/v1/agent/status" && m.resetStatus.Load(),
			r.URL.Path == "/api/v1/agent/tasks" && m.resetPolls.Load(),
			strings.HasSuffix(r.URL.Path, "/log") && m.resetLogs.Load():
			resetConnection(w)
			return
		case r.URL.Path == "/api/v1/agent/status" && m.statusStatus.Load() != 0:
			http.Error(w, `{"error":"refused by the test"}`, int(m.statusStatus.Load()))
			return
		case strings.HasSuffix(r.URL.Path, "/result"):
			m.results.Add(1)
			if m.resetResults.Load() {
				resetConnection(w)
				return
			}
			if code := m.resultStatus.Load(); code != 0 {
				http.Error(w, `{"error":"refused by the test"}`, int(code))
				return
			}
			if m.failResults.Add(-1) >= 0 {
				http.Error(w, `{"error":"refused by the test"}`, http.StatusInternalServerError)
				return
			}
		}
		inner.ServeHTTP(w, r)
	})
}

// resetConnection closes the connection of a call without an answer.
func resetConnection(w http.ResponseWriter) {
	conn, _, err := http.NewResponseController(w).Hijack()
	if err == nil {
		_ = conn.Close()
	}
}

// restart stops the master, waits, and starts a new one over the same store
// on the same address.
func (m *master) restart(down time.Duration) {
	m.t.Helper()
	addr := m.ts.Listener.Addr().String()
	m.ts.Close()
	time.Sleep(down)
	l, err := net.Listen("tcp", addr)
	if err != nil {
		m.t.Fatal(err)
	}
	m.ts = httptest.NewUnstartedServer(m.handler())
	m.ts.Listener = l
	m.ts.Start()
}

func (m *master) online() {
	m.t.Helper()
	waitFor(m.t, "the agent registers", func() bool {
		a, err := m.st.Agent("web1")
		return err == nil && m.s.Tasks().Online(*a)
	})
}

// run queues a task for web1 and waits for its result.
func (m *master) run(t api.Task, onLog func([]api.LogLine)) api.TaskResult {
	m.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r, err := m.s.Tasks().Run(ctx, "web1", t, onLog)
	if err != nil {
		m.t.Fatalf("task %s: %v", t.Kind, err)
	}
	return r
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func fakeDir(t *testing.T) string {
	t.Helper()
	dir, err := testmods.BuildFake()
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// testAgent is an agent run as a goroutine.
type testAgent struct {
	a      *Agent
	cfg    *Config
	cancel context.CancelFunc
	done   chan error
	once   sync.Once
}

func testConfig(t *testing.T, stateDir string) *Config {
	return &Config{
		Name: "web1", Serves: []api.Pair{{Product: "crafter", Environment: "testing"}},
		Labels:         map[string]string{"role": "web"},
		Paths:          Paths{Modules: fakeDir(t), State: stateDir},
		StatusInterval: time.Second, PollWait: time.Second,
	}
}

// startAgent runs an agent of web1 on the state directory until the test ends.
func startAgent(t *testing.T, m *master, cfg *Config, opts ...func(*Agent)) *testAgent {
	t.Helper()
	c, err := client.New(m.url, m.token, "")
	if err != nil {
		t.Fatal(err)
	}
	a := New(cfg, c, slog.New(slog.NewTextHandler(io.Discard, nil)))
	a.backoffMin, a.backoffMax = 10*time.Millisecond, 50*time.Millisecond
	a.logFlush = 50 * time.Millisecond
	for _, o := range opts {
		o(a)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ta := &testAgent{a: a, cfg: cfg, cancel: cancel, done: make(chan error, 1)}
	go func() { ta.done <- a.Run(ctx) }()
	t.Cleanup(func() { ta.stop(t) })
	return ta
}

func (ta *testAgent) stop(t *testing.T) {
	t.Helper()
	ta.once.Do(func() {
		ta.cancel()
		select {
		case err := <-ta.done:
			if err != nil {
				t.Errorf("Run: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the agent did not stop")
		}
	})
}

func spec(version string, p params.Map) *state.Service {
	return &state.Service{Module: "fake", Artifact: state.Artifact{Ref: "reg/web", Version: version, Revision: "r" + version}, Params: p}
}

func releaseTask(version string, p params.Map) api.Task {
	return api.Task{Kind: "release", Product: "crafter", Environment: "testing", Service: "web",
		Spec: spec(version, p), TimeoutMS: 10000, DeploymentID: 1}
}

func (ta *testAgent) serviceDir() string {
	return filepath.Join(ta.cfg.Paths.State, "services", "crafter", "testing", "web")
}

func (ta *testAgent) serviceFile(t *testing.T) serviceFile {
	t.Helper()
	data, err := os.ReadFile(ta.serviceDir() + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var f serviceFile
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestAgentRegisters(t *testing.T) {
	m := newMaster(t)
	startAgent(t, m, testConfig(t, t.TempDir()))
	m.online()
	a, err := m.st.Agent("web1")
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Modules) != 1 || a.Modules[0].Name != "fake" || a.Labels["role"] != "web" ||
		len(a.Serves) != 1 || a.Serves[0].Product != "crafter" || a.Version == "" {
		t.Errorf("agent: %+v", a)
	}
}

func TestAgentRunsReleaseTask(t *testing.T) {
	m := newMaster(t)
	ta := startAgent(t, m, testConfig(t, t.TempDir()))
	m.online()
	r := m.run(releaseTask("1", params.Map{"release_timeout_ms": json.Number("80")}), nil)
	if !r.OK || !r.Changed || r.ConfigHash == "" || r.Error != "" {
		t.Fatalf("result: %+v", r)
	}
	released, err := os.ReadFile(filepath.Join(ta.serviceDir(), "released"))
	if err != nil || !strings.Contains(string(released), `"version":"1"`) || !strings.Contains(string(released), `"release_timeout_ms":80`) {
		t.Errorf("released = %s %v", released, err)
	}
	f := ta.serviceFile(t)
	if f.Module != "fake" || f.Released == nil || !f.Released.Equal(*spec("1", params.Map{"release_timeout_ms": json.Number("80")})) {
		t.Errorf("service file: %+v", f)
	}
	fi, err := os.Stat(ta.serviceDir())
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("service dir: %v %v", fi.Mode(), err)
	}
	entries, err := ReadJournal(ta.cfg.Paths.State, 0)
	if err != nil || len(entries) != 1 {
		t.Fatalf("journal: %+v %v", entries, err)
	}
	e := entries[0]
	if e.Action != "release" || !e.OK || e.Service != "web" || e.From != nil || e.To == nil ||
		*e.To != (Version{Version: "1", Revision: "r1"}) || e.Deployment != 1 {
		t.Errorf("journal entry: %+v", e)
	}
	waitFor(t, "the result file is removed", func() bool {
		left, _ := filepath.Glob(filepath.Join(ta.cfg.Paths.State, "tasks", "*"))
		return len(left) == 0
	})
}

func TestAgentStreamsLog(t *testing.T) {
	m := newMaster(t)
	startAgent(t, m, testConfig(t, t.TempDir()))
	m.online()
	var mu sync.Mutex
	var lines []api.LogLine
	var firstAt time.Time
	r := m.run(releaseTask("1", params.Map{"sleep_ms": json.Number("600")}), func(ls []api.LogLine) {
		mu.Lock()
		defer mu.Unlock()
		if len(ls) > 0 && firstAt.IsZero() {
			firstAt = time.Now()
		}
		lines = append(lines, ls...)
	})
	done := time.Now()
	if !r.OK {
		t.Fatalf("result: %+v", r)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(lines) == 0 || lines[0].Text != "fake: release web 1" || lines[0].Time.IsZero() {
		t.Fatalf("lines: %+v", lines)
	}
	if done.Sub(firstAt) < 200*time.Millisecond {
		t.Errorf("the line came %s before the result: not while the module ran", done.Sub(firstAt))
	}
}

func TestAgentReportsStatus(t *testing.T) {
	m := newMaster(t)
	startAgent(t, m, testConfig(t, t.TempDir()))
	m.online()
	if r := m.run(releaseTask("1", nil), nil); !r.OK {
		t.Fatalf("result: %+v", r)
	}
	var got api.ServiceStatus
	waitFor(t, "the status of web", func() bool {
		svcs, err := m.st.AgentServices("crafter", "testing")
		if err != nil || len(svcs["web1"]) != 1 {
			return false
		}
		got = svcs["web1"][0]
		return got.Released != nil && got.StatusError == ""
	})
	if got.Service != "web" || got.Module != "fake" || got.Released.Artifact.Version != "1" ||
		got.Status.Version != "1" || !got.Status.Converged || got.StatusError != "" || got.At.IsZero() {
		t.Errorf("status: %+v", got)
	}
}

func TestAgentReportsStatusPeriodically(t *testing.T) {
	m := newMaster(t)
	cfg := testConfig(t, t.TempDir())
	cfg.StatusInterval = 300 * time.Millisecond
	ta := startAgent(t, m, cfg)
	m.online()
	if r := m.run(releaseTask("1", nil), nil); !r.OK {
		t.Fatalf("result: %+v", r)
	}
	// The host changes behind the agent's back: the next periodic report says so.
	if err := os.WriteFile(filepath.Join(ta.serviceDir(), "broken"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a report of the broken service", func() bool {
		svcs, err := m.st.AgentServices("crafter", "testing")
		return err == nil && len(svcs["web1"]) == 1 && svcs["web1"][0].Released != nil &&
			!svcs["web1"][0].Status.Converged && svcs["web1"][0].Status.Serving == 0
	})
}

func TestAgentStatusTaskUsesTheTaskSpec(t *testing.T) {
	m := newMaster(t)
	startAgent(t, m, testConfig(t, t.TempDir()))
	m.online()
	if r := m.run(releaseTask("1", nil), nil); !r.OK {
		t.Fatalf("result: %+v", r)
	}
	st := api.Task{Kind: "status", Product: "crafter", Environment: "testing", Service: "web", Spec: spec("2", nil), TimeoutMS: 5000}
	r := m.run(st, nil)
	if !r.OK || r.Status == nil || r.Status.Converged || r.Status.Version != "1" || !r.Status.Present {
		t.Errorf("status of another version: %+v %+v", r, r.Status)
	}
	st.Spec = spec("1", nil)
	r = m.run(st, nil)
	if !r.OK || r.Status == nil || !r.Status.Converged {
		t.Errorf("status of the released version: %+v %+v", r, r.Status)
	}
}

func TestAgentStaysOnlineDuringLongTask(t *testing.T) {
	m := newMaster(t)
	cfg := testConfig(t, t.TempDir())
	// Only the heartbeat's empty batches keep it online.
	startAgent(t, m, cfg, func(a *Agent) { a.logFlush = time.Second })
	m.online()
	sleep := agentTimeout + agentTimeout/5
	r := m.run(releaseTask("1", params.Map{"sleep_ms": json.Number(fmt.Sprint(sleep.Milliseconds()))}), nil)
	if !r.OK {
		t.Fatalf("result: %+v", r)
	}
}

func TestAgentRedeliversResult(t *testing.T) {
	m := newMaster(t)
	ta := startAgent(t, m, testConfig(t, t.TempDir()))
	m.online()
	m.failResults.Store(1)
	r := m.run(releaseTask("1", nil), nil)
	if !r.OK {
		t.Fatalf("result: %+v", r)
	}
	if m.results.Load() < 2 {
		t.Errorf("result posts: %d", m.results.Load())
	}
	waitFor(t, "the result file is removed", func() bool {
		left, _ := filepath.Glob(filepath.Join(ta.cfg.Paths.State, "tasks", "*"))
		return len(left) == 0
	})
}

func TestAgentRestartMarksRunningTaskFailed(t *testing.T) {
	m := newMaster(t)
	stateDir := t.TempDir()
	first := startAgent(t, m, testConfig(t, stateDir))
	m.online()
	first.stop(t)

	// The agent died while it ran a task: the marker is there, no result.
	id, err := m.st.AddTask("web1", releaseTask("1", nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.st.NextTask("web1"); err != nil {
		t.Fatal(err)
	}
	tasks := filepath.Join(stateDir, "tasks")
	if err := os.MkdirAll(tasks, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tasks, fmt.Sprintf("%d.running", id)), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	startAgent(t, m, testConfig(t, stateDir))
	var res *api.TaskResult
	waitFor(t, "the result of the interrupted task", func() bool {
		res, _, err = m.st.TaskResult(id)
		return err == nil && res != nil
	})
	if res.OK || res.Error != "the agent restarted during the task" {
		t.Errorf("result: %+v", res)
	}
	waitFor(t, "the task files are removed", func() bool {
		left, _ := filepath.Glob(filepath.Join(tasks, "*"))
		return len(left) == 0
	})
}

func TestAgentStoppedDuringTask(t *testing.T) {
	m := newMaster(t)
	ta := startAgent(t, m, testConfig(t, t.TempDir()))
	m.online()
	id, err := m.st.AddTask("web1", releaseTask("1", params.Map{"sleep_ms": json.Number("5000")}))
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the task runs", func() bool {
		_, err := os.Stat(filepath.Join(ta.cfg.Paths.State, "tasks", fmt.Sprintf("%d.running", id)))
		return err == nil
	})
	ta.stop(t)
	res, _, err := m.st.TaskResult(id)
	if err != nil || res == nil || res.OK || res.Error != "the agent was stopped during the task" {
		t.Fatalf("result: %+v %v", res, err)
	}
	left, _ := filepath.Glob(filepath.Join(ta.cfg.Paths.State, "tasks", "*"))
	if len(left) != 0 {
		t.Errorf("task files left: %v", left)
	}
}

func TestAgentReconnects(t *testing.T) {
	m := newMaster(t)
	startAgent(t, m, testConfig(t, t.TempDir()))
	m.online()
	before := m.hellos.Load()
	m.restart(100 * time.Millisecond) // the agent's next poll finds the master gone
	waitFor(t, "a new hello", func() bool { return m.hellos.Load() > before })
	m.online()
	if r := m.run(releaseTask("1", nil), nil); !r.OK {
		t.Fatalf("result after the restart: %+v", r)
	}
}

func TestAgentHelloAgainOnConflict(t *testing.T) {
	m := newMaster(t)
	startAgent(t, m, testConfig(t, t.TempDir()))
	m.online()
	before := m.hellos.Load()
	// The master forgets the agent: its next poll is answered 409.
	if err := m.st.DeleteAgent("web1"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a new hello", func() bool { return m.hellos.Load() > before })
	m.online()
}

// writeResult stores a result for a task as an earlier run of the agent left it.
func writeResult(t *testing.T, stateDir string, id int64, r api.TaskResult) {
	t.Helper()
	dir := filepath.Join(stateDir, "tasks")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(r)
	if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.json", id)), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// sentTask adds a task for web1 and marks it sent, as if an agent had polled it.
func (m *master) sentTask(task api.Task) int64 {
	m.t.Helper()
	id, err := m.st.AddTask("web1", task)
	if err != nil {
		m.t.Fatal(err)
	}
	if _, err := m.st.NextTask("web1"); err != nil {
		m.t.Fatal(err)
	}
	return id
}

func (m *master) result(id int64) *api.TaskResult {
	r, _, err := m.st.TaskResult(id)
	if err != nil {
		m.t.Fatal(err)
	}
	return r
}

func TestAgentMovesARefusedResultAside(t *testing.T) {
	m := newMaster(t)
	ta := startAgent(t, m, testConfig(t, t.TempDir()))
	m.online()
	m.resultStatus.Store(http.StatusBadRequest)
	id, err := m.st.AddTask("web1", releaseTask("1", nil))
	if err != nil {
		t.Fatal(err)
	}
	refused := filepath.Join(ta.cfg.Paths.State, "tasks", fmt.Sprintf("%d.refused", id))
	waitFor(t, "the refused result is moved aside", func() bool {
		_, err := os.Stat(refused)
		return err == nil
	})
	m.resultStatus.Store(0)
	if r := m.run(releaseTask("2", nil), nil); !r.OK {
		t.Fatalf("the next task: %+v", r)
	}
	if _, err := os.Stat(strings.TrimSuffix(refused, ".refused") + ".json"); !os.IsNotExist(err) {
		t.Errorf("the refused result is still to be delivered: %v", err)
	}
}

func TestAgentPollsWhileAResultCannotBeDelivered(t *testing.T) {
	m := newMaster(t)
	startAgent(t, m, testConfig(t, t.TempDir()))
	m.online()
	m.resultStatus.Store(http.StatusInternalServerError)
	first, err := m.st.AddTask("web1", releaseTask("1", nil))
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "two refused deliveries", func() bool { return m.results.Load() >= 2 })
	second, err := m.st.AddTask("web1", releaseTask("2", nil))
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the second task is polled", func() bool {
		row, err := m.st.Task(second)
		return err == nil && row.Status != store.TaskQueued
	})
	m.resultStatus.Store(0)
	waitFor(t, "both results", func() bool { return m.result(first) != nil && m.result(second) != nil })
	if r := m.result(first); !r.OK {
		t.Errorf("first: %+v", r)
	}
}

func TestAgentDeliversStoredResultsBeforeThePoll(t *testing.T) {
	m := newMaster(t)
	stateDir := t.TempDir()
	first := startAgent(t, m, testConfig(t, stateDir))
	m.online()
	first.stop(t)
	a := m.sentTask(releaseTask("1", nil))
	b := m.sentTask(releaseTask("2", nil))
	writeResult(t, stateDir, a, api.TaskResult{OK: true})
	writeResult(t, stateDir, b, api.TaskResult{Error: "stored before"})
	before := len(m.callLog())
	startAgent(t, m, testConfig(t, stateDir))
	waitFor(t, "a poll", func() bool { return slices.Contains(m.callLog()[before:], "GET /api/v1/agent/tasks") })
	calls := m.callLog()[before:]
	poll := slices.Index(calls, "GET /api/v1/agent/tasks")
	for _, id := range []int64{a, b} {
		post := slices.Index(calls, fmt.Sprintf("POST /api/v1/agent/tasks/%d/result", id))
		if post < 0 || post > poll {
			t.Errorf("result of task %d posted at %d, the first poll at %d: %v", id, post, poll, calls)
		}
	}
	if r := m.result(b); r == nil || r.Error != "stored before" {
		t.Errorf("result: %+v", r)
	}
}

func TestAgentDoesNotRunATaskTwice(t *testing.T) {
	m := newMaster(t)
	stateDir := t.TempDir()
	first := startAgent(t, m, testConfig(t, stateDir))
	m.online()
	first.stop(t)
	// The result of the task is stored but the master did not take it yet,
	// and the master sends the task again.
	id, err := m.st.AddTask("web1", releaseTask("1", nil))
	if err != nil {
		t.Fatal(err)
	}
	writeResult(t, stateDir, id, api.TaskResult{Error: "stored before"})
	m.resultStatus.Store(http.StatusServiceUnavailable)
	ta := startAgent(t, m, testConfig(t, stateDir))
	waitFor(t, "the task is polled", func() bool {
		row, err := m.st.Task(id)
		return err == nil && row.Status != store.TaskQueued
	})
	m.resultStatus.Store(0)
	waitFor(t, "the result", func() bool { return m.result(id) != nil })
	if r := m.result(id); r.Error != "stored before" {
		t.Errorf("result: %+v", r)
	}
	if _, err := os.Stat(filepath.Join(ta.serviceDir(), "calls")); !os.IsNotExist(err) {
		t.Errorf("the task ran again: %v", err)
	}
}

func TestAgentRefusesATaskItCannotRecord(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into a read-only directory")
	}
	m := newMaster(t)
	ta := startAgent(t, m, testConfig(t, t.TempDir()))
	m.online()
	tasks := filepath.Join(ta.cfg.Paths.State, "tasks")
	if err := os.Chmod(tasks, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(tasks, 0o700) })
	m.failResults.Store(2) // the result is kept in memory and tried again
	r := m.run(releaseTask("1", nil), nil)
	if r.OK || !strings.HasPrefix(r.Error, "cannot record the task on this host: ") {
		t.Errorf("result: %+v", r)
	}
	if _, err := os.Stat(filepath.Join(ta.serviceDir(), "calls")); !os.IsNotExist(err) {
		t.Errorf("the task ran: %v", err)
	}
}

func TestStatusReportIsBounded(t *testing.T) {
	m := newMaster(t)
	stateDir := t.TempDir()
	// Two services whose module hangs on status.
	for _, svc := range []string{"a-slow", "b-slow"} {
		f := serviceFile{Module: "fake", Released: spec("1", params.Map{"sleep_ms": json.Number("5000")})}
		data, _ := json.Marshal(f)
		dir := filepath.Join(stateDir, "services", "crafter", "testing")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, svc+".json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := testConfig(t, stateDir)
	cfg.StatusInterval = time.Hour
	start := time.Now()
	startAgent(t, m, cfg)
	var got []api.ServiceStatus
	waitFor(t, "a report", func() bool {
		svcs, err := m.st.AgentServices("crafter", "testing")
		got = svcs["web1"]
		return err == nil && len(got) == 2
	})
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("the report took %s", took)
	}
	if got[0].StatusError == "" || got[1].StatusError != "not asked: the status report ran out of time" {
		t.Errorf("status errors: %q, %q", got[0].StatusError, got[1].StatusError)
	}
	// The agent stays usable.
	if r := m.run(releaseTask("1", nil), nil); !r.OK {
		t.Errorf("task: %+v", r)
	}
}

func TestAgentLeavesAPairItNoLongerServes(t *testing.T) {
	m := newMaster(t)
	stateDir := t.TempDir()
	old := filepath.Join(stateDir, "services", "flat683", "production")
	if err := os.MkdirAll(filepath.Join(old, "web"), 0o700); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(serviceFile{Module: "fake", Released: spec("1", nil)})
	if err := os.WriteFile(filepath.Join(old, "web.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	startAgent(t, m, testConfig(t, stateDir))
	m.online()
	if r := m.run(releaseTask("1", nil), nil); !r.OK {
		t.Fatalf("task: %+v", r)
	}
	waitFor(t, "a report of web", func() bool {
		svcs, err := m.st.AgentServices("crafter", "testing")
		return err == nil && len(svcs["web1"]) == 1
	})
	if svcs, _ := m.st.AgentServices("flat683", "production"); len(svcs) != 0 {
		t.Errorf("reported: %+v", svcs)
	}
	entries, err := os.ReadDir(filepath.Join(old, "web"))
	if err != nil || len(entries) != 0 {
		t.Errorf("the old service was touched: %v %v", entries, err)
	}
	if got, err := os.ReadFile(filepath.Join(old, "web.json")); err != nil || string(got) != string(data) {
		t.Errorf("the old service file changed: %s %v", got, err)
	}
}

func TestAgentPollsWhileTheResultRouteIsBroken(t *testing.T) {
	m := newMaster(t)
	ta := startAgent(t, m, testConfig(t, t.TempDir()))
	m.online()
	m.resetResults.Store(true)
	first, err := m.st.AddTask("web1", releaseTask("1", nil))
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a result post that lost its connection", func() bool { return m.results.Load() >= 1 })
	other := releaseTask("1", nil)
	other.Service = "api"
	second, err := m.st.AddTask("web1", other)
	if err != nil {
		t.Fatal(err)
	}
	api := filepath.Join(filepath.Dir(ta.serviceDir()), "api", "calls")
	waitFor(t, "the second task runs", func() bool {
		_, err := os.Stat(api)
		return err == nil
	})
	if n := m.hellos.Load(); n != 1 {
		t.Errorf("hellos: %d", n)
	}
	m.resetResults.Store(false)
	waitFor(t, "both results", func() bool { return m.result(first) != nil && m.result(second) != nil })
}

func TestAgentPollsWhenTheStatusPostFails(t *testing.T) {
	m := newMaster(t)
	startAgent(t, m, testConfig(t, t.TempDir()))
	m.online()
	m.resetStatus.Store(true)
	if r := m.run(releaseTask("1", nil), nil); !r.OK {
		t.Fatalf("task: %+v", r)
	}
	// The report after the task fails; the next task is still taken.
	if r := m.run(releaseTask("2", nil), nil); !r.OK {
		t.Fatalf("task: %+v", r)
	}
	m.resetStatus.Store(false)
	m.statusStatus.Store(http.StatusInternalServerError)
	if r := m.run(releaseTask("3", nil), nil); !r.OK {
		t.Fatalf("task: %+v", r)
	}
	if n := m.hellos.Load(); n != 1 {
		t.Errorf("hellos: %d", n)
	}
}

func TestAgentDoesNotSpinWhenPollsFail(t *testing.T) {
	m := newMaster(t)
	startAgent(t, m, testConfig(t, t.TempDir()), func(a *Agent) { a.backoffMin, a.backoffMax = 100*time.Millisecond, 200*time.Millisecond })
	m.online()
	m.resetPolls.Store(true)
	start := m.hellos.Load()
	time.Sleep(600 * time.Millisecond)
	if n := m.hellos.Load() - start; n > 6 {
		t.Errorf("%d hellos in 600ms while every poll fails", n)
	}
	m.resetPolls.Store(false)
	m.online()
	if r := m.run(releaseTask("1", nil), nil); !r.OK {
		t.Fatalf("task: %+v", r)
	}
}

// TestAgentInstanceAndSession: the agent makes its instance once (file
// instance, 0600), says hello with it and the protocol, and sends the
// session with every later call (the master refuses calls without it).
func TestAgentInstanceAndSession(t *testing.T) {
	m := newMaster(t)
	stateDir := t.TempDir()
	first := startAgent(t, m, testConfig(t, stateDir))
	m.online()
	path := filepath.Join(stateDir, "instance")
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("instance file: %v %v", fi, err)
	}
	data, _ := os.ReadFile(path)
	instance := strings.TrimSpace(string(data))
	if s, err := m.st.AgentSession("web1"); err != nil || s.Instance != instance || len(instance) < 16 || s.Session == "" {
		t.Fatalf("session %+v %v, instance %q", s, err, instance)
	}
	if r := m.run(releaseTask("1", nil), nil); !r.OK {
		t.Fatalf("result: %+v", r)
	}
	first.stop(t)
	startAgent(t, m, testConfig(t, stateDir))
	m.online()
	if data2, _ := os.ReadFile(path); string(data2) != string(data) {
		t.Errorf("the instance changed: %q -> %q", data, data2)
	}
}

// helloServer answers every hello with the result and counts them.
func helloServer(t *testing.T, res api.HelloResult) (*httptest.Server, *atomic.Int32) {
	var n atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		_ = json.NewEncoder(w).Encode(res)
	}))
	t.Cleanup(ts.Close)
	return ts, &n
}

// TestAgentRefusesAMasterOfAnotherProtocol: the hello fails with a message
// that says which side to upgrade; retried, it is logged once.
func TestAgentRefusesAMasterOfAnotherProtocol(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		protocol int
		want     string
	}{
		{2, "the master speaks protocol 2, this agent speaks 1: upgrade the agent"},
		{0, "the master speaks protocol 0, this agent speaks 1: upgrade the master"},
	} {
		ts, hellos := helloServer(t, api.HelloResult{Heartbeat: "1s", Protocol: c.protocol, Session: "s"})
		cl, err := client.New(ts.URL, "od_x", "")
		if err != nil {
			t.Fatal(err)
		}
		var logs lockedLog
		a := New(testConfig(t, t.TempDir()), cl, slog.New(slog.NewTextHandler(&logs, nil)))
		a.backoffMin, a.backoffMax = time.Millisecond, 2*time.Millisecond
		if err := a.local.init(); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan bool, 1)
		go func() { done <- a.helloRetrying(ctx) }()
		waitFor(t, "several hellos", func() bool { return hellos.Load() >= 5 })
		cancel()
		if <-done {
			t.Errorf("protocol %d: the hello was accepted", c.protocol)
		}
		if n := strings.Count(logs.String(), c.want); n != 1 {
			t.Errorf("protocol %d: logged %d times:\n%s", c.protocol, n, logs.String())
		}
	}
}

type lockedLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// TestAgentKeepsTheLogItCouldNotDeliver: the lines the master could not
// take while the task ran are kept with the result and sent before it,
// once.
func TestAgentKeepsTheLogItCouldNotDeliver(t *testing.T) {
	m := newMaster(t)
	ta := startAgent(t, m, testConfig(t, t.TempDir()), func(a *Agent) { a.stopWait = 100 * time.Millisecond })
	m.online()
	m.resetLogs.Store(true)
	id, err := m.s.Tasks().Add("web1", releaseTask("1", nil))
	if err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(ta.cfg.Paths.State, "tasks", fmt.Sprintf("%d.log", id))
	waitFor(t, "the kept log", func() bool { _, err := os.Stat(logFile); return err == nil })
	waitFor(t, "a try to deliver", func() bool { return m.results.Load() > 0 || len(m.callLog()) > 0 })
	if res := m.result(id); res != nil {
		t.Fatalf("the result came before the log: %+v", res)
	}
	m.resetLogs.Store(false)
	waitFor(t, "the result", func() bool { return m.result(id) != nil })
	rows, err := m.st.Log(1, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range rows {
		if r.Text == "fake: release web 1" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("the module's line is stored %d times: %+v", n, rows)
	}
	calls := m.callLog()
	lastLog, result := -1, slices.Index(calls, fmt.Sprintf("POST /api/v1/agent/tasks/%d/result", id))
	for i, c := range calls {
		if c == fmt.Sprintf("POST /api/v1/agent/tasks/%d/log", id) && i < result {
			lastLog = i
		}
	}
	if lastLog < 0 || result < 0 {
		t.Errorf("calls %q", calls)
	}
	waitFor(t, "the kept log is removed", func() bool { _, err := os.Stat(logFile); return os.IsNotExist(err) })
}

func TestDigestQueriesDoNotTriggerHostReports(t *testing.T) {
	m := newMaster(t)
	cfg := testConfig(t, t.TempDir())
	cfg.StatusInterval = time.Hour
	startAgent(t, m, cfg)
	m.online()
	task := releaseTask("1", nil)
	task.Spec.Artifact.Digest = "sha256:" + strings.Repeat("a", 64)
	task.DeploymentID = 0
	for _, kind := range []string{"check", "status", "check"} {
		task.Kind = kind
		if r := m.run(task, nil); r.OK || !strings.Contains(r.Error, "does not support image digests") {
			t.Fatal(r)
		}
	}
	reports := 0
	for _, call := range m.callLog() {
		if call == "POST /api/v1/agent/status" {
			reports++
		}
	}
	if reports != 1 {
		t.Fatalf("expected only the initial report, got %d", reports)
	}
}

func TestGuardedReleaseAndRemoval(t *testing.T) {
	m := newMaster(t)
	ta := startAgent(t, m, testConfig(t, t.TempDir()))
	m.online()
	duplicate := New(ta.cfg, nil, nil)
	if err := duplicate.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "cannot lock") {
		t.Fatalf("second executor: %v", err)
	}
	session, err := m.st.AgentSession("web1")
	if err != nil {
		t.Fatal(err)
	}
	task := releaseTask("1", nil)
	task.Instance = "different"
	if r := m.run(task, nil); r.OK {
		t.Fatal("release on a different agent")
	}
	task.Instance = session.Instance
	if r := m.run(task, nil); !r.OK {
		t.Fatal(r.Error)
	}
	task.Kind = "status"
	if r := m.run(task, nil); !r.OK || !r.Recorded || !matchesRecord(r.Released, task.Spec) || !r.Status.Converged {
		t.Fatalf("status %+v", r)
	}
	remove := task
	remove.Kind, remove.Spec, remove.Module, remove.From = "remove", nil, "fake", spec("2", nil)
	if r := m.run(remove, nil); r.OK {
		t.Fatal("removed a different release")
	}
	remove.From = task.Spec
	if r := m.run(remove, nil); !r.OK {
		t.Fatal(r.Error)
	}
	if r := m.run(task, nil); !r.OK || r.Recorded || r.Status.Present {
		t.Fatalf("removed %+v", r)
	}
}

func TestGuardedRemovalOfUnrecordedTarget(t *testing.T) {
	m := newMaster(t)
	ta := startAgent(t, m, testConfig(t, t.TempDir()))
	m.online()
	session, err := m.st.AgentSession("web1")
	if err != nil {
		t.Fatal(err)
	}
	task := releaseTask("1", nil)
	task.Instance = session.Instance
	if r := m.run(task, nil); !r.OK {
		t.Fatal(r.Error)
	}
	// The module succeeded but the agent never recorded the release.
	if err := ta.a.local.writeService(api.Pair{Product: task.Product, Environment: task.Environment}, task.Service, task.Slot, &serviceFile{Module: "fake"}); err != nil {
		t.Fatal(err)
	}
	task.Kind, task.Spec, task.Module = "remove", nil, "fake"
	if r := m.run(task, nil); r.OK {
		t.Fatal("removed an unrecorded live target")
	}
	if err := os.Remove(filepath.Join(ta.serviceDir(), "released")); err != nil {
		t.Fatal(err)
	}
	if r := m.run(task, nil); !r.OK {
		t.Fatalf("empty prepared service: %v", r.Error)
	}
}
