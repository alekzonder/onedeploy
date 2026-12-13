package server

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/state"
	"github.com/alekzonder/onedeploy/internal/store"
	"github.com/alekzonder/onedeploy/pkg/module"
)

func helloOf(name string, serves ...api.Pair) api.Hello {
	return api.Hello{
		Name: name, Version: "1.2.3", Protocol: api.ProtocolVersion, Instance: "host-of-" + name,
		Serves: serves, Labels: map[string]string{"role": "web"},
		Modules: []module.Description{{Protocol: 1, Name: "docker", Version: "1"}},
	}
}

var crafterTesting = api.Pair{Product: "crafter", Environment: "testing"}

// hello registers the agent web1 at the fake clock's time.
func (e *env) hello() {
	e.t.Helper()
	code, body := e.do("POST", "/api/v1/agent/hello", e.agent, helloOf("web1", crafterTesting))
	if code != 200 {
		e.t.Fatalf("hello: %d %s", code, body)
	}
}

type runOutcome struct {
	res api.TaskResult
	err error
}

// run starts Queue.Run for web1 in a goroutine; the log lines it gets are
// collected.
type running struct {
	done  chan runOutcome
	mu    sync.Mutex
	lines []api.LogLine
}

func (e *env) run(t api.Task) *running {
	r := &running{done: make(chan runOutcome, 1)}
	go func() {
		res, err := e.s.Tasks().Run(context.Background(), "web1", t, func(l []api.LogLine) {
			r.mu.Lock()
			r.lines = append(r.lines, l...)
			r.mu.Unlock()
		})
		r.done <- runOutcome{res, err}
	}()
	return r
}

func (r *running) wait(t *testing.T) runOutcome {
	t.Helper()
	select {
	case o := <-r.done:
		return o
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
		return runOutcome{}
	}
}

// poll takes the next task as web1; it fails the test when there is none.
func (e *env) poll() api.Task {
	e.t.Helper()
	code, body := e.do("GET", "/api/v1/agent/tasks?wait=2s", e.agent, nil)
	if code != 200 {
		e.t.Fatalf("poll: %d %s", code, body)
	}
	var task api.Task
	decode(e.t, body, &task)
	return task
}

var checkTask = api.Task{Kind: "check", Product: "crafter", Environment: "testing", Service: "dev", TimeoutMS: 1000}

func TestHelloAnswersHeartbeat(t *testing.T) {
	e := newEnv(t)
	code, body := e.do("POST", "/api/v1/agent/hello", e.agent, helloOf("web1", crafterTesting))
	var res api.HelloResult
	decode(t, body, &res)
	if code != 200 || res.Heartbeat != "1s" {
		t.Fatalf("%d %s", code, body)
	}
	a, err := e.st.Agent("web1")
	if err != nil || a.Version != "1.2.3" || len(a.Serves) != 1 || len(a.Modules) != 1 || a.Modules[0].Name != "docker" ||
		!a.LastSeen.Equal(e.clock.Now()) {
		t.Fatalf("stored: %+v %v", a, err)
	}
}

func TestHelloScope(t *testing.T) {
	e := newEnv(t)
	stray := e.token(store.KindAgent, "web2", []api.Pair{{Product: "crafter", Environment: "staging"}})
	cases := []struct {
		name, token string
		hello       api.Hello
		want        string
	}{
		{"pair outside the token", e.agent, helloOf("web1", crafterTesting, api.Pair{Product: "flat683", Environment: "production"}), "flat683/production"},
		{"pair outside the config", stray, helloOf("web2", api.Pair{Product: "crafter", Environment: "staging"}), "crafter/staging"},
		{"another name", e.agent, helloOf("web9", crafterTesting), "web9"},
	}
	for _, c := range cases {
		code, body := e.do("POST", "/api/v1/agent/hello", c.token, c.hello)
		if code != 403 || !strings.Contains(errorOf(t, body).Error, c.want) {
			t.Errorf("%s: %d %s", c.name, code, body)
		}
	}
	if agents, _ := e.st.Agents(); len(agents) != 0 {
		t.Fatalf("registered: %+v", agents)
	}
}

// The body of an agent route may carry fields the master does not know (a
// newer agent's optional ones); a user route refuses them.
func TestAgentBodiesAreLenientUserBodiesStrict(t *testing.T) {
	e := newEnv(t)
	code, body := e.do("POST", "/api/v1/agent/hello", e.agent,
		[]byte(`{"name":"web1","version":"1","protocol":1,"instance":"i1","modules":[],"color":"red"}`))
	if code != 200 {
		t.Errorf("unknown field in a hello: %d %s", code, body)
	}
	report := []byte(`{"services":[],"weather":"fine"}`)
	if code, body := e.do("POST", "/api/v1/agent/status", e.agent, report); code != 200 {
		t.Errorf("unknown field in a status report: %d %s", code, body)
	}
	code, body = e.do("POST", plansPath, e.user, []byte(`{"source":"latest","color":"red"}`))
	if code != 400 || !strings.Contains(errorOf(t, body).Error, "color") {
		t.Errorf("unknown field in a plan request: %d %s", code, body)
	}
}

func TestHelloProtocolMismatch(t *testing.T) {
	e := newEnv(t)
	for _, c := range []struct {
		protocol int
		want     string
	}{
		{0, "agent web1 speaks protocol 0, this master speaks 1: upgrade the agent"},
		{2, "agent web1 speaks protocol 2, this master speaks 1: upgrade the master"},
	} {
		h := helloOf("web1", crafterTesting)
		h.Protocol = c.protocol
		code, body := e.do("POST", "/api/v1/agent/hello", e.agent, h)
		if code != 409 || errorOf(t, body).Error != c.want {
			t.Errorf("protocol %d: %d %s", c.protocol, code, body)
		}
	}
	if agents, _ := e.st.Agents(); len(agents) != 0 {
		t.Fatalf("registered: %+v", agents)
	}
	code, body := e.do("POST", "/api/v1/agent/hello", e.agent, helloOf("web1", crafterTesting))
	var res api.HelloResult
	decode(t, body, &res)
	if code != 200 || res.Protocol != api.ProtocolVersion || len(res.Session) < 16 {
		t.Fatalf("hello: %d %s", code, body)
	}
}

// TestASupersededSessionIsRefused: after another hello of the same agent,
// the old session can neither poll nor post a log, a result or a status.
func TestASupersededSessionIsRefused(t *testing.T) {
	e := newEnv(t)
	e.hello()
	old := e.session(e.agent)
	r := e.run(checkTask)
	task := e.poll()
	e.hello()
	if e.session(e.agent) == old {
		t.Fatal("the second hello kept the session")
	}
	path := fmt.Sprintf("/api/v1/agent/tasks/%d/", task.ID)
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/v1/agent/tasks?wait=10ms", nil},
		{"POST", path + "log", api.LogBatch{Lines: []api.LogLine{{Text: "x"}}}},
		{"POST", path + "result", api.TaskResult{OK: true}},
		{"POST", "/api/v1/agent/status", api.StatusReport{Services: []api.ServiceStatus{}}},
	} {
		for _, session := range []string{old, ""} {
			code, body := e.doSession(c.method, c.path, e.agent, session, c.body)
			if code != 409 || !strings.Contains(errorOf(t, body).Error, "send hello first") {
				t.Errorf("%s %s with session %q: %d %s", c.method, c.path, session, code, body)
			}
		}
	}
	if res, _, _ := e.st.TaskResult(task.ID); res != nil {
		t.Errorf("a result was stored: %+v", res)
	}
	if code, body := e.do("POST", path+"result", e.agent, api.TaskResult{OK: true}); code != 200 {
		t.Fatalf("result with the current session: %d %s", code, body)
	}
	r.wait(t)
}

const replacedLive = "the session of agent web1 was replaced while it was live"

// TestSameProcessReconnectDoesNotWarn: an agent that says hello again
// sends the session it had (its client keeps the header): an ordinary
// reconnect of the same process, not worth a WARN.
func TestSameProcessReconnectDoesNotWarn(t *testing.T) {
	e := newEnv(t)
	e.hello()
	e.hello() // with the session of the first hello
	if strings.Contains(e.logText(), replacedLive) || strings.Contains(e.logText(), "level=WARN") {
		t.Errorf("a warning in the log:\n%s", e.logText())
	}
}

// TestAnotherProcessWithTheSameInstanceWarns: a hello of the same instance
// without the live session it replaces comes from another process (a
// cloned state directory, or the agent restarted): WARN, once per hello.
func TestAnotherProcessWithTheSameInstanceWarns(t *testing.T) {
	e := newEnv(t)
	e.hello()
	code, body := e.doSession("POST", "/api/v1/agent/hello", e.agent, "", helloOf("web1", crafterTesting))
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if n := strings.Count(e.logText(), replacedLive); n != 1 || !strings.Contains(e.logText(), "level=WARN") {
		t.Errorf("the warning %d times, want 1:\n%s", n, e.logText())
	}
	// A stale session is not the live one either.
	code, body = e.doSession("POST", "/api/v1/agent/hello", e.agent, "0123456789abcdef", helloOf("web1", crafterTesting))
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if n := strings.Count(e.logText(), replacedLive); n != 2 {
		t.Errorf("the warning %d times, want 2:\n%s", n, e.logText())
	}
}

// TestInstanceRefusalSaysHowLongToWait: the refusal of another host names
// the agent timeout after which a replacing host is accepted.
func TestInstanceRefusalSaysHowLongToWait(t *testing.T) {
	cfg := testConfig()
	cfg.AgentTimeout = 90 * time.Second
	e := newEnvWith(t, cfg)
	e.hello()
	other := helloOf("web1", crafterTesting)
	other.Instance = "a-replacing-host"
	code, body := e.doSession("POST", "/api/v1/agent/hello", e.agent, "", other)
	want := "agent web1 is already connected from another host; give every host its own name and token " +
		"(a host that replaces it is accepted once the old one has been silent for 1m30s)"
	if code != 409 || errorOf(t, body).Error != want {
		t.Fatalf("%d %s\nwant %s", code, body, want)
	}
}

// TestTwoHostsWithOneToken (the review's repro-05): a second host started
// with a copy of the agent's name and token is refused while the first is
// online, and takes over once the first is offline.
func TestTwoHostsWithOneToken(t *testing.T) {
	e := newEnv(t)
	e.hello() // host-of-web1
	other := helloOf("web1", crafterTesting)
	other.Instance = "a-cloned-host"
	code, body := e.doSession("POST", "/api/v1/agent/hello", e.agent, "", other)
	want := "agent web1 is already connected from another host; give every host its own name and token " +
		"(a host that replaces it is accepted once the old one has been silent for 3s)"
	if code != 409 || errorOf(t, body).Error != want {
		t.Fatalf("second host: %d %s", code, body)
	}
	if code, body := e.do("GET", "/api/v1/agent/tasks?wait=10ms", e.agent, nil); code != 204 {
		t.Errorf("the first host lost its session: %d %s", code, body)
	}
	if !strings.Contains(e.logText(), "level=WARN") || !strings.Contains(e.logText(), "a-cloned-host") {
		t.Errorf("no warning in the log:\n%s", e.logText())
	}
	e.clock.Advance(e.cfg.AgentTimeout + time.Second) // the first host is gone
	code, body = e.doSession("POST", "/api/v1/agent/hello", e.agent, "", other)
	if code != 200 {
		t.Fatalf("the replacing host: %d %s", code, body)
	}
	if code, body := e.do("GET", "/api/v1/agent/tasks?wait=10ms", e.agent, nil); code != 409 {
		t.Errorf("the first host's session after the take-over: %d %s", code, body)
	}
	entries, _ := e.st.AuditEntries("", "", 0)
	var details []string
	for _, a := range entries {
		if a.Action == "agent.hello" {
			details = append(details, fmt.Sprintf("%v %s", a.OK, a.Detail))
		}
	}
	if len(details) != 3 || !strings.HasPrefix(details[0], "true ") || !strings.HasSuffix(details[0], ", instance changed") ||
		details[1] != "false "+want || !strings.HasPrefix(details[2], "true ") {
		t.Errorf("audit %q", details)
	}
}

func TestPollBeforeHello(t *testing.T) {
	e := newEnv(t)
	code, body := e.do("GET", "/api/v1/agent/tasks?wait=10ms", e.agent, nil)
	if code != 409 {
		t.Fatalf("%d %s", code, body)
	}
	errorOf(t, body)
}

func TestTaskRoundTrip(t *testing.T) {
	e := newEnv(t)
	e.hello()
	r := e.run(checkTask)
	task := e.poll()
	if task.ID == 0 || task.Kind != "check" || task.Service != "dev" || task.TimeoutMS != 1000 {
		t.Fatalf("task: %+v", task)
	}
	line := api.LogLine{Time: e.clock.Now(), Text: "pulling"}
	path := fmt.Sprintf("/api/v1/agent/tasks/%d/", task.ID)
	if code, body := e.do("POST", path+"log", e.agent, api.LogBatch{Lines: []api.LogLine{line}}); code != 200 {
		t.Fatalf("log: %d %s", code, body)
	}
	if code, body := e.do("POST", path+"result", e.agent, api.TaskResult{OK: true, Changed: true}); code != 200 {
		t.Fatalf("result: %d %s", code, body)
	}
	o := r.wait(t)
	if o.err != nil || !o.res.OK || !o.res.Changed {
		t.Fatalf("Run: %+v %v", o.res, o.err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.lines) != 1 || r.lines[0].Text != "pulling" {
		t.Fatalf("onLog saw %+v", r.lines)
	}
}

func TestLongPollReturns204(t *testing.T) {
	e := newEnv(t)
	e.hello()
	start := time.Now()
	code, body := e.do("GET", "/api/v1/agent/tasks?wait=100ms", e.agent, nil)
	if code != 204 || len(body) != 0 {
		t.Fatalf("%d %s", code, body)
	}
	if d := time.Since(start); d < 100*time.Millisecond {
		t.Fatalf("returned after %s", d)
	}
	if code, body := e.do("GET", "/api/v1/agent/tasks?wait=soon", e.agent, nil); code != 400 {
		t.Fatalf("bad wait: %d %s", code, body)
	}
}

func TestResultIsIdempotent(t *testing.T) {
	e := newEnv(t)
	e.hello()
	r := e.run(checkTask)
	task := e.poll()
	path := fmt.Sprintf("/api/v1/agent/tasks/%d/result", task.ID)
	if code, body := e.do("POST", path, e.agent, api.TaskResult{OK: true, Changed: true}); code != 200 {
		t.Fatalf("first: %d %s", code, body)
	}
	if o := r.wait(t); o.err != nil || !o.res.OK {
		t.Fatalf("Run: %+v %v", o.res, o.err)
	}
	if code, body := e.do("POST", path, e.agent, api.TaskResult{OK: false, Error: "again"}); code != 200 {
		t.Fatalf("second: %d %s", code, body)
	}
	res, status, err := e.st.TaskResult(task.ID)
	if err != nil || status != store.TaskDone || !res.OK || res.Error != "" {
		t.Fatalf("stored: %+v %q %v", res, status, err)
	}
}

func TestTaskOwnership(t *testing.T) {
	e := newEnv(t)
	e.hello()
	other := e.token(store.KindAgent, "web2", []api.Pair{crafterTesting})
	if code, body := e.do("POST", "/api/v1/agent/hello", other, helloOf("web2", crafterTesting)); code != 200 {
		t.Fatalf("hello web2: %d %s", code, body)
	}
	r := e.run(checkTask)
	task := e.poll()
	path := fmt.Sprintf("/api/v1/agent/tasks/%d/", task.ID)
	if code, body := e.do("POST", path+"log", other, api.LogBatch{}); code != 403 {
		t.Errorf("log of another agent: %d %s", code, body)
	}
	if code, body := e.do("POST", path+"result", other, api.TaskResult{OK: true}); code != 403 {
		t.Errorf("result of another agent: %d %s", code, body)
	}
	if code, body := e.do("POST", "/api/v1/agent/tasks/999/result", e.agent, api.TaskResult{OK: true}); code != 404 {
		t.Errorf("unknown task: %d %s", code, body)
	}
	if code, body := e.do("POST", "/api/v1/agent/tasks/x/log", e.agent, api.LogBatch{}); code != 400 {
		t.Errorf("bad id: %d %s", code, body)
	}
	e.do("POST", path+"result", e.agent, api.TaskResult{OK: true})
	r.wait(t)
}

func TestLogBatchKeepsTheAgentOnline(t *testing.T) {
	e := newEnv(t) // agent_timeout 3s, heartbeat 1s
	e.hello()
	r := e.run(checkTask)
	task := e.poll()
	path := fmt.Sprintf("/api/v1/agent/tasks/%d/", task.ID)
	for i := 0; i < 9; i++ { // three timeouts
		e.clock.Advance(time.Second)
		if code, body := e.do("POST", path+"log", e.agent, api.LogBatch{Lines: []api.LogLine{}}); code != 200 {
			t.Fatalf("log: %d %s", code, body)
		}
		time.Sleep(15 * time.Millisecond) // a few ticks of the queue
	}
	select {
	case o := <-r.done:
		t.Fatalf("Run returned while the agent was online: %+v %v", o.res, o.err)
	default:
	}
	if code, body := e.do("POST", path+"result", e.agent, api.TaskResult{OK: true}); code != 200 {
		t.Fatalf("result: %d %s", code, body)
	}
	if o := r.wait(t); o.err != nil || !o.res.OK {
		t.Fatalf("Run: %+v %v", o.res, o.err)
	}
}

func TestStatusReplacesServices(t *testing.T) {
	e := newEnv(t)
	e.hello()
	svc := func(product, env, name string) api.ServiceStatus {
		return api.ServiceStatus{Product: product, Environment: env, Service: name, Module: "docker", At: e.clock.Now()}
	}
	report := api.StatusReport{Services: []api.ServiceStatus{svc("crafter", "testing", "dev")}}
	if code, body := e.do("POST", "/api/v1/agent/status", e.agent, report); code != 200 {
		t.Fatalf("status: %d %s", code, body)
	}
	got, err := e.st.AgentServices("crafter", "testing")
	if err != nil || len(got["web1"]) != 1 || got["web1"][0].Service != "dev" {
		t.Fatalf("stored: %+v %v", got, err)
	}
	report.Services = []api.ServiceStatus{svc("crafter", "testing", "home"), svc("flat683", "production", "api")}
	code, body := e.do("POST", "/api/v1/agent/status", e.agent, report)
	if code != 403 || !strings.Contains(errorOf(t, body).Error, "flat683/production/api") {
		t.Fatalf("foreign service: %d %s", code, body)
	}
	if got, _ := e.st.AgentServices("crafter", "testing"); len(got["web1"]) != 1 || got["web1"][0].Service != "dev" {
		t.Fatalf("replaced: %+v", got)
	}
}

// TestLogBatchesAreNumbered: a retried batch is not stored twice, and the
// lines of a task that has ended are refused.
func TestLogBatchesAreNumbered(t *testing.T) {
	e := newEnv(t)
	e.hello()
	d := &api.Deployment{PlanID: 1, Product: "crafter", Environment: "testing", Status: "running", Stage: "release",
		Started: e.clock.Now(), By: "alice"}
	if _, err := e.st.AddDeployment(d); err != nil {
		t.Fatal(err)
	}
	dt := checkTask
	dt.Kind, dt.DeploymentID = "release", d.ID
	r := e.run(dt)
	task := e.poll()
	path := fmt.Sprintf("/api/v1/agent/tasks/%d/", task.ID)
	batch := api.LogBatch{First: 1, Lines: []api.LogLine{{Time: e.clock.Now(), Text: "one"}, {Time: e.clock.Now(), Text: "two"}}}
	for range 2 {
		if code, body := e.do("POST", path+"log", e.agent, batch); code != 200 {
			t.Fatalf("log: %d %s", code, body)
		}
	}
	if code, body := e.do("POST", path+"result", e.agent, api.TaskResult{OK: true}); code != 200 {
		t.Fatalf("result: %d %s", code, body)
	}
	r.wait(t)
	r.mu.Lock()
	if len(r.lines) != 2 {
		t.Errorf("onLog saw %+v", r.lines)
	}
	r.mu.Unlock()
	if rows, _ := e.st.Log(d.ID, 0, 0); len(rows) != 2 {
		t.Errorf("stored %+v", rows)
	}
	late := api.LogBatch{First: 3, Lines: []api.LogLine{{Time: e.clock.Now(), Text: "late"}}}
	code, body := e.do("POST", path+"log", e.agent, late)
	if got := errorOf(t, body); code != 409 || got.Reason != "task_ended" || got.Error != fmt.Sprintf("task %d has ended: its log is closed", task.ID) {
		t.Errorf("late lines: %d %+v", code, got)
	}
	if rows, _ := e.st.Log(d.ID, 0, 0); len(rows) != 2 {
		t.Errorf("stored after the end %+v", rows)
	}
}

// TestStatusReportIsChecked: a report with a service twice, a bad name, or
// a pair the agent's hello did not declare is refused whole.
func TestStatusReportIsChecked(t *testing.T) {
	e := newEnv(t)
	crafterProduction := api.Pair{Product: "crafter", Environment: "production"}
	tok := e.token(store.KindAgent, "web2", []api.Pair{crafterTesting, crafterProduction})
	if code, body := e.do("POST", "/api/v1/agent/hello", tok, helloOf("web2", crafterTesting)); code != 200 {
		t.Fatalf("hello: %d %s", code, body)
	}
	svc := func(p api.Pair, name, mod string) api.ServiceStatus {
		return api.ServiceStatus{Product: p.Product, Environment: p.Environment, Service: name, Module: mod, At: e.clock.Now()}
	}
	for _, c := range []struct {
		services []api.ServiceStatus
		want     string
	}{
		{[]api.ServiceStatus{svc(crafterTesting, "dev", "docker"), svc(crafterTesting, "dev", "docker")},
			"service crafter/testing/dev is in the report twice"},
		{[]api.ServiceStatus{svc(crafterTesting, "Dev", "docker")},
			`service name "Dev": must match`},
		{[]api.ServiceStatus{svc(crafterTesting, "dev", "Docker_1")},
			`service crafter/testing/dev: module name "Docker_1": must match`},
		{[]api.ServiceStatus{svc(crafterTesting, "dev", "docker"), svc(crafterProduction, "dev", "docker")},
			"service crafter/production/dev: agent web2 did not declare crafter/production in its hello"},
	} {
		code, body := e.do("POST", "/api/v1/agent/status", tok, api.StatusReport{Services: c.services})
		if got := errorOf(t, body); code != 400 || !strings.HasPrefix(got.Error, c.want) {
			t.Errorf("%d %q, want 400 %q", code, got.Error, c.want)
		}
	}
	for _, p := range []api.Pair{crafterTesting, crafterProduction} {
		if got, _ := e.st.AgentServices(p.Product, p.Environment); len(got) != 0 {
			t.Errorf("stored %+v", got)
		}
	}
	// No module: the agent could not read the service's file.
	if code, body := e.do("POST", "/api/v1/agent/status", tok, api.StatusReport{Services: []api.ServiceStatus{svc(crafterTesting, "dev", "")}}); code != 200 {
		t.Errorf("no module: %d %s", code, body)
	}
}

// TestRefusedHellosAreAuditedOncePerReason: an agent that retries a
// refused hello adds an audit entry when the reason changes, not per try.
func TestRefusedHellosAreAuditedOncePerReason(t *testing.T) {
	e := newEnv(t)
	hello := func(protocol int) {
		h := helloOf("web1", crafterTesting)
		h.Protocol = protocol
		e.do("POST", "/api/v1/agent/hello", e.agent, h)
	}
	for _, p := range []int{0, 0, 0, 2, 2, 1, 0, 0} {
		hello(p)
	}
	entries, _ := e.st.AuditEntries("", "", 0)
	var got []string
	for i := len(entries) - 1; i >= 0; i-- {
		a := entries[i]
		got = append(got, fmt.Sprintf("%v %s", a.OK, strings.SplitN(a.Detail, ",", 2)[0]))
	}
	want := []string{
		"false agent web1 speaks protocol 0", "false agent web1 speaks protocol 2",
		"true version 1.2.3", "false agent web1 speaks protocol 0",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("audit\n%q\nwant\n%q", got, want)
	}
}

func TestStatusReportWithSlots(t *testing.T) {
	e := newEnv(t)
	tok := e.token(store.KindAgent, "web2", []api.Pair{crafterTesting})
	if code, body := e.do("POST", "/api/v1/agent/hello", tok, helloOf("web2", crafterTesting)); code != 200 {
		t.Fatalf("hello: %d %s", code, body)
	}
	svc := func(slot string) api.ServiceStatus {
		return api.ServiceStatus{Product: "crafter", Environment: "testing", Service: "web", Slot: slot, Module: "docker", At: e.clock.Now()}
	}
	if code, body := e.do("POST", "/api/v1/agent/status", tok, api.StatusReport{Services: []api.ServiceStatus{svc(""), svc("7")}}); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if got, _ := e.st.AgentServices("crafter", "testing"); len(got["web2"]) != 2 || got["web2"][1].Slot != "7" {
		t.Errorf("stored %+v", got)
	}
	for _, c := range []struct {
		services []api.ServiceStatus
		want     string
	}{
		{[]api.ServiceStatus{svc("7"), svc("7")}, "service crafter/testing/web@7 is in the report twice"},
		{[]api.ServiceStatus{svc("A_b")}, `slot name "A_b"`},
	} {
		code, body := e.do("POST", "/api/v1/agent/status", tok, api.StatusReport{Services: c.services})
		if got := errorOf(t, body); code != 400 || !strings.Contains(got.Error, c.want) {
			t.Errorf("%d %q, want 400 %q", code, got.Error, c.want)
		}
	}
}

func TestDigestTaskRequiresNewAgent(t *testing.T) {
	e := newEnv(t)
	e.hello()
	task := checkTask
	task.Spec = &state.Service{Module: "docker", Artifact: state.Artifact{Ref: "example.com/shop/dev", Version: "1", Digest: "sha256:" + strings.Repeat("a", 64)}}
	if _, err := e.s.queue.Add("web1", task); err != nil {
		t.Fatal(err)
	}
	if got := e.poll(); got.Kind != "digest-check" || got.Spec.Artifact.Digest != task.Spec.Artifact.Digest {
		t.Fatalf("task: %+v", got)
	}
}
