package server

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/store"
	"github.com/alekzonder/onedeploy/pkg/module"
)

func helloOf(name string, serves ...api.Pair) api.Hello {
	return api.Hello{
		Name: name, Version: "1.2.3", Serves: serves, Labels: map[string]string{"role": "web"},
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
	code, body := e.do("POST", "/api/v1/agent/hello", e.agent, []byte(`{"name":"web1","version":"1","modules":[],"color":"red"}`))
	if code != 400 || !strings.Contains(errorOf(t, body).Error, "color") {
		t.Errorf("unknown field: %d %s", code, body)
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
