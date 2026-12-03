//go:build e2e

// The rollout on a real docker: make e2e. The module runs as a process,
// as the core runs it, against the local docker. Every object the test
// creates is named onedeploy-e2e…; nothing else on the host is touched.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/modules"
	"github.com/alekzonder/onedeploy/internal/testmods"
	"github.com/alekzonder/onedeploy/pkg/module"
)

const (
	e2eRef       = "onedeploy-e2e/app"
	e2eSecret    = "api_token"
	e2eSecretVal = "top $ecret #1 value"
	e2eEnvVal    = "a $HOME b #not-a-comment"
	e2eCall      = 2 * time.Minute
)

// e2eVersions are the images the tests build: the target of the
// Dockerfile for each version.
var e2eVersions = map[string]string{"1": "app", "2": "app", "3": "unhealthy", "4": "app"}

var (
	e2eBuildOnce sync.Once
	e2eBuildErr  error
	e2eBuilt     bool
	e2eModOnce   sync.Once
	e2eModInfo   *modules.Info
	e2eModErr    error
)

func TestMain(m *testing.M) {
	code := m.Run()
	if e2eBuilt {
		for v := range e2eVersions {
			_ = exec.Command("docker", "image", "rm", "-f", e2eRef+":"+v).Run()
		}
	}
	os.Exit(code)
}

// docker runs the docker CLI and returns its stdout.
func docker(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), fmt.Errorf("docker %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

func mustDocker(t *testing.T, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, err := docker(ctx, args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// e2eSetup skips without docker, builds the images and the module once.
func e2eSetup(t *testing.T) *modules.Info {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := docker(ctx, "info"); err != nil {
		t.Skipf("no docker: %v", err)
	}
	e2eBuildOnce.Do(func() {
		e2eBuilt = true
		for v, target := range e2eVersions {
			if _, err := docker(context.Background(), "build", "-q", "--target", target,
				"--build-arg", "VERSION="+v, "-t", e2eRef+":"+v, "testdata/e2e"); err != nil {
				e2eBuildErr = err
				return
			}
		}
	})
	if e2eBuildErr != nil {
		t.Fatal(e2eBuildErr)
	}
	e2eModOnce.Do(func() {
		dir, err := testmods.Build("docker")
		if err != nil {
			e2eModErr = err
			return
		}
		e2eModInfo, e2eModErr = modules.Load(context.Background(), dir, "docker")
	})
	if e2eModErr != nil {
		t.Fatal(e2eModErr)
	}
	return e2eModInfo
}

func randomHex(t *testing.T) string {
	t.Helper()
	b := make([]byte, 3)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// e2eService is one service of a product of its own on a network of its own.
type e2eService struct {
	t                *testing.T
	info             *modules.Info
	product, service string
	network          string
	dir, secretsDir  string
	project          string
	params           map[string]any
}

func newE2EService(t *testing.T, service string) *e2eService {
	info := e2eSetup(t)
	suffix := randomHex(t)
	tmp := t.TempDir()
	s := &e2eService{
		t:          t,
		info:       info,
		product:    "onedeploy-e2e-" + suffix,
		service:    service,
		network:    "onedeploy-e2e-" + suffix,
		dir:        filepath.Join(tmp, "service"),
		secretsDir: filepath.Join(tmp, "secrets"),
	}
	s.project = s.product + "_test_" + service
	if err := os.MkdirAll(s.secretsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.secretsDir, e2eSecret), []byte(e2eSecretVal), 0o600); err != nil {
		t.Fatal(err)
	}
	mustDocker(t, "network", "create", s.network)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if _, err := docker(ctx, "network", "rm", s.network); err != nil {
			t.Logf("cleanup: %v", err)
		}
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if resp, err := modules.Remove(ctx, s.info, s.request("1", nil), s.call(time.Minute)); err != nil {
			t.Logf("cleanup: remove: %v", err)
		} else if resp.Error != nil {
			t.Logf("cleanup: remove: %s", resp.Error.Message)
		}
		ids, err := docker(ctx, "ps", "-a", "-q", "--filter", "label=com.docker.compose.project="+s.project)
		if err != nil {
			t.Logf("cleanup: %v", err)
		}
		if ids := strings.Fields(ids); len(ids) > 0 {
			t.Logf("cleanup: %d containers left after remove", len(ids))
			if _, err := docker(ctx, append([]string{"rm", "-f"}, ids...)...); err != nil {
				t.Logf("cleanup: %v", err)
			}
		}
	})
	return s
}

// request is the request of a version with s.params, overridden by extra.
func (s *e2eService) request(version string, extra map[string]any) module.Request {
	params := map[string]any{}
	for k, v := range s.params {
		params[k] = v
	}
	for k, v := range extra {
		params[k] = v
	}
	raw, err := json.Marshal(params)
	if err != nil {
		s.t.Fatal(err)
	}
	return module.Request{
		Product:     s.product,
		Environment: "test",
		Service:     s.service,
		Artifact:    module.Artifact{Ref: e2eRef, Version: version, Revision: "e2e"},
		Params:      raw,
		Dir:         s.dir,
		SecretsDir:  s.secretsDir,
		Secrets:     map[string]int{e2eSecret: 1},
	}
}

func (s *e2eService) call(timeout time.Duration) modules.Call {
	return modules.Call{Log: &lineLog{t: s.t, prefix: s.service + ": "}, Timeout: timeout}
}

// release releases the version and returns the module's error, if any.
func (s *e2eService) release(version string, extra map[string]any, timeout time.Duration) error {
	s.t.Helper()
	s.t.Logf("release %s", version)
	resp, err := modules.Release(context.Background(), s.info, s.request(version, extra), s.call(timeout))
	switch {
	case err != nil:
		return err
	case resp.Error != nil:
		return fmt.Errorf("%s", resp.Error.Message)
	}
	return nil
}

func (s *e2eService) mustRelease(version string) {
	s.t.Helper()
	if err := s.release(version, nil, e2eCall); err != nil {
		s.t.Fatalf("release %s: %v", version, err)
	}
}

func (s *e2eService) status() *module.StatusResponse {
	s.t.Helper()
	resp, err := modules.Status(context.Background(), s.info, s.request("1", nil), s.call(time.Minute))
	if err != nil {
		s.t.Fatal(err)
	}
	if resp.Error != nil {
		s.t.Fatalf("status: %s", resp.Error.Message)
	}
	return resp
}

// wantStatus asserts the service runs exactly n healthy instances of the
// version and nothing else.
func (s *e2eService) wantStatus(version string, n int) {
	s.t.Helper()
	st := s.status()
	var b strings.Builder
	healthy := 0
	for _, in := range st.Instances {
		fmt.Fprintf(&b, "\n  %s version %s %s %s", in.Name, in.Version, in.State, in.Health)
		if in.Version == version && in.State == "running" && in.Health == "healthy" {
			healthy++
		}
	}
	if st.Version != version || healthy != n || len(st.Instances) != n {
		s.t.Fatalf("status: version %q, want %d healthy instances of version %s:%s", st.Version, n, version, b.String())
	}
}

// containerIDs is the containers of the project, also stopped ones.
func (s *e2eService) containerIDs() []string {
	s.t.Helper()
	return strings.Fields(mustDocker(s.t, "ps", "-a", "-q", "--filter", "label=com.docker.compose.project="+s.project))
}

// lineLog writes the module's log into the test log, a line at a time.
type lineLog struct {
	t      *testing.T
	prefix string
	mu     sync.Mutex
	buf    []byte
}

func (l *lineLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf = append(l.buf, p...)
	for {
		i := bytes.IndexByte(l.buf, '\n')
		if i < 0 {
			return len(p), nil
		}
		l.t.Log(l.prefix + string(l.buf[:i]))
		l.buf = l.buf[i+1:]
	}
}

// inspected is the part of docker inspect the proxy reads.
type inspected struct {
	State struct {
		Status string
		Health *struct{ Status string }
	}
	NetworkSettings struct {
		Networks map[string]struct{ IPAddress string }
	}
}

// proxy follows the health of the project's containers as a proxy would:
// a container is a backend while it runs and is healthy.
type proxy struct {
	s        *e2eService
	mu       sync.Mutex
	backends []string // host:port
	err      error
}

func (p *proxy) refresh(ctx context.Context) error {
	ids, err := docker(ctx, "ps", "-a", "-q", "--filter", "label=com.docker.compose.project="+p.s.project)
	if err != nil {
		return err
	}
	var backends []string
	if fields := strings.Fields(ids); len(fields) > 0 {
		// A container removed since ps makes inspect fail; the others are
		// still on stdout.
		out, err := docker(ctx, append([]string{"inspect"}, fields...)...)
		var cs []inspected
		if jerr := json.Unmarshal([]byte(out), &cs); jerr != nil {
			if err != nil {
				return err
			}
			return jerr
		}
		for _, c := range cs {
			if c.State.Status != "running" || c.State.Health == nil || c.State.Health.Status != "healthy" {
				continue
			}
			if ip := c.NetworkSettings.Networks[p.s.network].IPAddress; ip != "" {
				backends = append(backends, ip+":3000")
			}
		}
	}
	p.mu.Lock()
	p.backends = backends
	p.mu.Unlock()
	return nil
}

func (p *proxy) current() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.backends...)
}

// client sends a request to a backend of the proxy every 20 ms.
type client struct {
	mu       sync.Mutex
	sent     int
	failures []string
	versions map[string]int
	last     string
}

func (c *client) result(version string, failure error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sent++
	if failure != nil {
		c.failures = append(c.failures, time.Now().Format("15:04:05.000")+" "+failure.Error())
		return
	}
	c.versions[version]++
	c.last = version
}

// traffic starts the proxy and the client; stop ends both and returns the
// client's record.
type traffic struct {
	p      *proxy
	c      *client
	cancel context.CancelFunc
	wg     sync.WaitGroup
	once   sync.Once
}

func startTraffic(s *e2eService, wantBackends int) *traffic {
	s.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	tr := &traffic{p: &proxy{s: s}, c: &client{versions: map[string]int{}}, cancel: cancel}
	s.t.Cleanup(func() { tr.stop() })
	deadline := time.Now().Add(30 * time.Second)
	for {
		if err := tr.p.refresh(ctx); err != nil {
			s.t.Fatal(err)
		}
		if len(tr.p.current()) >= wantBackends {
			break
		}
		if time.Now().After(deadline) {
			s.t.Fatalf("the proxy found %d backends, want %d", len(tr.p.current()), wantBackends)
		}
		time.Sleep(200 * time.Millisecond)
	}
	tr.wg.Add(2)
	go tr.proxyLoop(ctx)
	go tr.clientLoop(ctx)
	return tr
}

func (tr *traffic) proxyLoop(ctx context.Context) {
	defer tr.wg.Done()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if err := tr.p.refresh(ctx); err != nil && ctx.Err() == nil {
			tr.p.mu.Lock()
			tr.p.err = err
			tr.p.mu.Unlock()
		}
	}
}

func (tr *traffic) clientLoop(ctx context.Context) {
	defer tr.wg.Done()
	hc := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for n := 0; ; n++ {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		backends := tr.p.current()
		if len(backends) == 0 {
			tr.c.result("", fmt.Errorf("no backend"))
			continue
		}
		addr := backends[n%len(backends)]
		version, err := get(hc, addr)
		if ctx.Err() != nil {
			return
		}
		tr.c.result(version, err)
	}
}

func get(hc *http.Client, addr string) (string, error) {
	resp, err := hc.Get("http://" + addr + "/")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("%s: %w", addr, err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s: %s", addr, resp.Status)
	}
	return strings.TrimSpace(string(body)), nil
}

func (tr *traffic) stop() {
	tr.once.Do(func() {
		tr.cancel()
		tr.wg.Wait()
	})
}

// check asserts that no request failed and that requests were sent.
func (tr *traffic) check(t *testing.T) {
	t.Helper()
	tr.p.mu.Lock()
	perr := tr.p.err
	tr.p.mu.Unlock()
	tr.c.mu.Lock()
	defer tr.c.mu.Unlock()
	t.Logf("requests: %d sent, %d failed, by version %v", tr.c.sent, len(tr.c.failures), tr.c.versions)
	if perr != nil {
		t.Logf("proxy: %v", perr)
	}
	if tr.c.sent == 0 {
		t.Fatal("the client sent no request")
	}
	if len(tr.c.failures) > 0 {
		t.Fatalf("%d of %d requests failed:\n%s", len(tr.c.failures), tr.c.sent, strings.Join(tr.c.failures, "\n"))
	}
}

func (tr *traffic) last() string {
	tr.c.mu.Lock()
	defer tr.c.mu.Unlock()
	return tr.c.last
}

func (tr *traffic) seen(version string) int {
	tr.c.mu.Lock()
	defer tr.c.mu.Unlock()
	return tr.c.versions[version]
}

func e2eRollingParams(network string) map[string]any {
	return map[string]any{
		"replicas":    2,
		"networks":    []string{network},
		"env":         map[string]any{"E2E_VALUE": e2eEnvVal},
		"drain":       map[string]any{"command": "touch /tmp/drain", "wait": "3s"},
		"stop_grace":  "5s",
		"rollout":     map[string]any{"timeout": "60s", "settle": "2s"},
		"keep_images": 10, // the tests share the images; none may be pruned
		// httpd as PID 1 ignores SIGTERM; with an init docker stop is quick.
		"extra": map[string]any{"init": true},
	}
}

// TestE2ERollout releases v1, then v2 under traffic without one failed
// request, then v3 that never becomes healthy, then removes the service.
func TestE2ERollout(t *testing.T) {
	s := newE2EService(t, "app")
	s.params = e2eRollingParams(s.network)

	s.mustRelease("1")
	s.wantStatus("1", 2)
	t.Run("secret and env arrive verbatim", func(t *testing.T) {
		id := s.containerIDs()[0]
		got := mustDocker(t, "exec", id, "sh", "-c", "cat /run/secrets/"+e2eSecret+"; printf '|'; printenv E2E_VALUE; printenv API_TOKEN_FILE")
		want := e2eSecretVal + "|" + e2eEnvVal + "\n/run/secrets/" + e2eSecret + "\n"
		if got != want {
			t.Fatalf("in the container:\n%q\nwant\n%q", got, want)
		}
	})

	tr := startTraffic(s, 2)
	t.Run("rolling", func(t *testing.T) {
		s.mustRelease("2")
		time.Sleep(time.Second) // let the client hit the new containers only
		tr.check(t)
		if tr.seen("1") == 0 || tr.seen("2") == 0 {
			t.Errorf("responses by version: 1: %d, 2: %d; want both", tr.seen("1"), tr.seen("2"))
		}
		if last := tr.last(); last != "2" {
			t.Errorf("the last response is version %q, want 2", last)
		}
		s.wantStatus("2", 2)
	})
	if t.Failed() {
		return
	}

	t.Run("TestE2EUnhealthy", func(t *testing.T) {
		err := s.release("3", map[string]any{"rollout": map[string]any{"timeout": "15s", "settle": "2s"}}, e2eCall)
		if err == nil {
			t.Fatal("release of an unhealthy version succeeded")
		}
		t.Logf("release 3: %v", err)
		if !strings.Contains(err.Error(), "the previous version keeps serving") {
			t.Errorf("the error does not say the previous version keeps serving: %v", err)
		}
		tr.check(t)
		s.wantStatus("2", 2)
		compose, err := os.ReadFile(filepath.Join(s.dir, composeFile))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(compose), e2eRef+":2") {
			t.Errorf("compose.yaml is not that of version 2:\n%s", compose)
		}
	})
	tr.stop()

	t.Run("remove", func(t *testing.T) {
		resp, err := modules.Remove(context.Background(), s.info, s.request("2", nil), s.call(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if resp.Error != nil {
			t.Fatalf("remove: %s", resp.Error.Message)
		}
		if ids := s.containerIDs(); len(ids) > 0 {
			t.Fatalf("containers left after remove: %v", ids)
		}
		if st := s.status(); st.Present {
			t.Fatalf("status after remove: present with %d instances", len(st.Instances))
		}
	})
}

// TestE2EResume interrupts a rollout by the module's timeout and makes the
// call again: it converges, and no request fails meanwhile.
func TestE2EResume(t *testing.T) {
	s := newE2EService(t, "app")
	s.params = e2eRollingParams(s.network)
	s.mustRelease("2")
	s.wantStatus("2", 2)
	tr := startTraffic(s, 2)

	err := s.release("4", map[string]any{"rollout": map[string]any{"timeout": "60s", "settle": "5s"}}, 3*time.Second)
	if err == nil {
		t.Fatal("the release with a 3s timeout and a 5s settle succeeded")
	}
	t.Logf("release 4 with a 3s timeout: %v", err)
	for _, in := range s.status().Instances {
		t.Logf("after the interruption: %s version %s %s %s", in.Name, in.Version, in.State, in.Health)
	}

	s.mustRelease("4")
	time.Sleep(time.Second)
	tr.stop()
	tr.check(t)
	if last := tr.last(); last != "4" {
		t.Errorf("the last response is version %q, want 4", last)
	}
	s.wantStatus("4", 2)
}

// TestE2ERecreate replaces a single container: never two at a time.
func TestE2ERecreate(t *testing.T) {
	s := newE2EService(t, "single")
	s.params = map[string]any{
		"replicas":    1,
		"networks":    []string{s.network},
		"drain":       map[string]any{"command": "touch /tmp/drain", "wait": "1s"},
		"stop_grace":  "5s",
		"rollout":     map[string]any{"strategy": "recreate", "timeout": "60s", "settle": "1s"},
		"keep_images": 10,
		"extra":       map[string]any{"init": true},
	}
	s.mustRelease("1")
	s.wantStatus("1", 1)

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	most, samples := 0, 0
	wg.Add(1)
	go func() {
		defer wg.Done()
		for ctx.Err() == nil {
			out, err := docker(ctx, "ps", "-a", "-q", "--filter", "label=com.docker.compose.project="+s.project)
			if err == nil {
				samples++
				most = max(most, len(strings.Fields(out)))
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	err := s.release("2", nil, e2eCall)
	cancel()
	wg.Wait()
	if err != nil {
		t.Fatalf("release 2: %v", err)
	}
	t.Logf("%d samples, at most %d containers", samples, most)
	if most > 1 {
		t.Errorf("%d containers of the project at a time, want at most 1", most)
	}
	s.wantStatus("2", 1)
}
