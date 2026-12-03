package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/server/config"
	"github.com/alekzonder/onedeploy/internal/server/tasks"
	"github.com/alekzonder/onedeploy/internal/store"
)

// fakeClock is the clock of the task queue in tests: it moves only when told.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// env is a server over a store in a temporary directory, with a token of
// each kind.
type env struct {
	t         *testing.T
	cfg       *config.Config
	s         *Server
	st        *store.Store
	ts        *httptest.Server
	clock     *fakeClock
	logs      *bytes.Buffer
	user      string // user "alice"
	publisher string // publisher of crafter
	agent     string // agent "web1" for crafter/testing
}

func testConfig() *config.Config {
	return &config.Config{
		Listen:       "127.0.0.1:0",
		TLS:          config.TLS{Off: true},
		AgentTimeout: 3 * time.Second,
		Products: map[string]config.Product{
			"crafter": {Environments: map[string]config.Environment{
				"testing":    {Deploy: config.DeployAuto},
				"production": {Deploy: config.DeployApprove, After: "testing"},
			}},
			"flat683": {Environments: map[string]config.Environment{"production": {Deploy: config.DeployApprove}}},
		},
	}
}

func newEnv(t *testing.T) *env {
	t.Helper()
	return newEnvWith(t, testConfig())
}

func newEnvWith(t *testing.T, cfg *config.Config) *env {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "onedeploy.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	e := &env{t: t, cfg: cfg, st: st, logs: &bytes.Buffer{}}
	e.clock = &fakeClock{t: time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)}
	log := slog.New(slog.NewTextHandler(&lockedWriter{w: e.logs}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	e.s = New(cfg, st, log)
	e.s.queue = tasks.New(st, cfg.AgentTimeout, e.clock.Now)
	e.s.queue.SetTick(5 * time.Millisecond)
	e.ts = httptest.NewServer(e.s.Handler())
	t.Cleanup(e.ts.Close)
	e.user = e.token(store.KindUser, "alice", nil)
	e.publisher = e.token(store.KindPublisher, "crafter", nil)
	e.agent = e.token(store.KindAgent, "web1", []api.Pair{{Product: "crafter", Environment: "testing"}})
	return e
}

type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func (e *env) token(kind store.TokenKind, name string, pairs []api.Pair) string {
	e.t.Helper()
	plain, _, err := e.st.CreateToken(kind, name, pairs)
	if err != nil {
		e.t.Fatal(err)
	}
	return plain
}

// do calls the server: a []byte body is sent as is, any other non-nil body
// as JSON.
func (e *env) do(method, path, token string, body any) (int, []byte) {
	e.t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case []byte:
		rd = bytes.NewReader(b)
	default:
		data, err := json.Marshal(b)
		if err != nil {
			e.t.Fatal(err)
		}
		rd = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, e.ts.URL+path, rd)
	if err != nil {
		e.t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := e.ts.Client().Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	return resp.StatusCode, data
}

// errorOf decodes an error answer; it fails the test when the body is not
// one.
func errorOf(t *testing.T, body []byte) api.Error {
	t.Helper()
	var e api.Error
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&e); err != nil || e.Error == "" {
		t.Fatalf("not an error answer: %s (%v)", body, err)
	}
	return e
}

func decode(t *testing.T, body []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(body, v); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
}

func TestAuthRequired(t *testing.T) {
	e := newEnv(t)
	cases := []struct {
		name, method, path, token string
		want                      int
	}{
		{"no token", "GET", "/api/v1/products/crafter/releases", "", 401},
		{"unknown token", "GET", "/api/v1/products/crafter/releases", "od_nope", 401},
		{"agent token on a user route", "GET", "/api/v1/products/crafter/releases", e.agent, 403},
		{"user token on an agent route", "POST", "/api/v1/agent/hello", e.user, 403},
		{"publisher token on a listing", "GET", "/api/v1/products/crafter/releases", e.publisher, 403},
	}
	for _, c := range cases {
		code, body := e.do(c.method, c.path, c.token, nil)
		if code != c.want {
			t.Errorf("%s: %d %s, want %d", c.name, code, body, c.want)
			continue
		}
		errorOf(t, body)
	}
	revoked := e.token(store.KindUser, "bob", nil)
	toks, _ := e.st.ListTokens()
	if err := e.st.RevokeToken(toks[len(toks)-1].ID); err != nil {
		t.Fatal(err)
	}
	if code, _ := e.do("GET", "/api/v1/products/crafter/releases", revoked, nil); code != 401 {
		t.Errorf("revoked token: %d", code)
	}
	if strings.Contains(e.logs.String(), e.user) || strings.Contains(e.logs.String(), e.agent) {
		t.Error("a token appears in the log")
	}
}

func TestUnknownRouteAndMethod(t *testing.T) {
	e := newEnv(t)
	code, body := e.do("GET", "/api/v1/nothing", e.user, nil)
	if code != 404 {
		t.Fatalf("unknown route: %d %s", code, body)
	}
	errorOf(t, body)
	code, body = e.do("DELETE", "/api/v1/agent/hello", e.agent, nil)
	if code != 405 {
		t.Fatalf("wrong method: %d %s", code, body)
	}
	errorOf(t, body)
}

func TestPanicIsInternalError(t *testing.T) {
	e := newEnv(t)
	h := e.s.wrap(route{pattern: "GET /boom", kinds: []store.TokenKind{store.KindUser}, handle: func(*call) (any, error) {
		panic("secret detail")
	}})
	req := httptest.NewRequest("GET", "/boom", nil)
	req.Header.Set("Authorization", "Bearer "+e.user)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 500 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if msg := errorOf(t, rec.Body.Bytes()).Error; strings.Contains(msg, "secret detail") {
		t.Errorf("the answer holds the detail: %q", msg)
	}
	if !strings.Contains(e.logs.String(), "secret detail") {
		t.Error("the panic is not logged")
	}
}

func TestAuditWritten(t *testing.T) {
	e := newEnv(t)
	if code, body := e.do("POST", "/api/v1/products/crafter/releases", e.user, exampleRelease(t, "crafter", "a")); code != 201 {
		t.Fatalf("push: %d %s", code, body)
	}
	if code, body := e.do("POST", "/api/v1/products/flat683/releases", e.publisher, exampleRelease(t, "flat683", "a")); code != 403 {
		t.Fatalf("foreign push: %d %s", code, body)
	}
	e.hello()
	if code, _ := e.do("GET", "/api/v1/agent/tasks?wait=10ms", e.agent, nil); code != 204 {
		t.Fatalf("poll: %d", code)
	}
	if code, _ := e.do("GET", "/api/v1/products/crafter/releases", e.user, nil); code != 200 {
		t.Fatalf("list: %d", code)
	}
	entries, err := e.st.AuditEntries("", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Fatalf("entries: %+v", entries)
	}
	hello, foreign, push := entries[0], entries[1], entries[2]
	if push.Token != "alice" || push.Action != "release.push" || push.Product != "crafter" || !push.OK || !strings.Contains(push.Detail, "release 1") {
		t.Errorf("push: %+v", push)
	}
	if foreign.Token != "crafter" || foreign.Action != "release.push" || foreign.Product != "flat683" || foreign.OK {
		t.Errorf("foreign push: %+v", foreign)
	}
	if hello.Token != "web1" || hello.Action != "agent.hello" || !hello.OK {
		t.Errorf("hello: %+v", hello)
	}
}

func TestRequestLogLine(t *testing.T) {
	e := newEnv(t)
	e.do("GET", "/api/v1/products/crafter/releases", e.user, nil)
	out := e.logs.String()
	for _, want := range []string{"method=GET", "path=/api/v1/products/crafter/releases", "status=200", "token=alice", "duration="} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q:\n%s", want, out)
		}
	}
}

func TestServerStartExpiresOrphanTasks(t *testing.T) {
	cfg := testConfig()
	cfg.AgentTimeout = 30 * time.Second // heartbeat 10s: the poll below waits until the shutdown
	e := newEnvWith(t, cfg)
	e.hello()
	orphan, err := e.st.AddTask("web1", api.Task{Kind: "check", Product: "crafter", Environment: "testing", Service: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	addr := make(chan net.Addr, 1)
	e.s.onListen = func(a net.Addr) { addr <- a }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopped := make(chan error, 1)
	go func() { stopped <- e.s.Run(ctx) }()
	var base string
	select {
	case a := <-addr:
		base = "http://" + a.String()
	case err := <-stopped:
		t.Fatalf("Run: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("the server did not listen")
	}
	res, status, err := e.st.TaskResult(orphan)
	if err != nil || status != store.TaskFailed || res == nil || res.Error != "the master restarted" {
		t.Fatalf("orphan: %+v %q %v", res, status, err)
	}

	polled := make(chan int, 1)
	go func() {
		req, _ := http.NewRequest("GET", base+"/api/v1/agent/tasks?wait=10s", nil)
		req.Header.Set("Authorization", "Bearer "+e.agent)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			polled <- -1
			return
		}
		_ = resp.Body.Close()
		polled <- resp.StatusCode
	}()
	time.Sleep(100 * time.Millisecond) // the poll is in flight
	cancel()
	select {
	case code := <-polled:
		if code != 204 {
			t.Errorf("poll during shutdown: %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the poll did not end")
	}
	if err := <-stopped; err != nil {
		t.Errorf("Run: %v", err)
	}
}

func TestServerRunTLS(t *testing.T) {
	cfg := testConfig()
	cfg.TLS = config.TLS{Cert: filepath.Join(t.TempDir(), "missing.crt"), Key: filepath.Join(t.TempDir(), "missing.key")}
	e := newEnvWith(t, cfg)
	err := e.s.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "missing.crt") {
		t.Fatalf("Run with missing TLS files: %v", err)
	}
}
