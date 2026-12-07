//go:build e2e

// The rollout on a real docker: make e2e. The module runs as a process,
// as the core runs it, against the local docker. Every object the test
// creates is named onedeploy-e2e…; nothing else on the host is touched.
// Nothing is pulled: the images are built on busybox:1.37 when it is
// present, else on a base built FROM scratch from the host's busybox.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"debug/elf"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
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
	e2eBusybox   = "busybox:1.37"             // the base when it is present
	e2eBuiltBase = "onedeploy-e2e-base:local" // else this, built from the host's busybox
	e2eSecret    = "api_token"
	e2eSecretVal = "top $ecret #1 value"
	e2eEnvVal    = "a $HOME b #not-a-comment"
	e2eCall      = 2 * time.Minute

	// proxyEvery is how often the proxy reads the containers; a real proxy
	// reloads no faster.
	proxyEvery = 500 * time.Millisecond
	// proxyFailFor is how long the proxy may fail to read the containers.
	proxyFailFor = 5 * time.Second
)

// e2eVersions are the images the tests build: the target of the
// Dockerfile for each version.
var e2eVersions = map[string]string{"1": "app", "2": "app", "3": "unhealthy", "4": "app"}

var (
	e2eBaseOnce  sync.Once
	e2eBase      string // the image the test images are built on
	e2eBaseSkip  string // why there is none
	e2eBaseErr   error  // the build of e2eBuiltBase failed: a failure, not a skip
	e2eBaseBuilt bool   // the test built e2eBuiltBase
	e2eBuildOnce sync.Once
	e2eBuildErr  error
	e2eBuilt     bool
	e2eModOnce   sync.Once
	e2eModInfo   *modules.Info
	e2eModErr    error
)

func TestMain(m *testing.M) {
	code := m.Run()
	if err := testmods.Cleanup(); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	if e2eBuilt {
		for v := range e2eVersions {
			_ = exec.Command("docker", "image", "rm", "-f", e2eRef+":"+v).Run()
		}
	}
	if e2eBaseBuilt {
		_ = exec.Command("docker", "image", "rm", "-f", e2eBuiltBase).Run()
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

// e2eNoBase is the message of a machine with neither base.
const e2eNoBase = "nothing is pulled: make the image " + e2eBusybox + " present, or install a statically linked busybox " +
	"(Debian and Ubuntu: busybox-static) in PATH to build " + e2eBuiltBase + " from"

// e2eApplets are the applets of busybox the images use (the base's
// Dockerfile, the service, its healthchecks, the tests' docker exec).
var e2eApplets = []string{"sh", "mkdir", "chmod", "httpd", "wget", "sleep", "test", "touch", "cat", "printf", "echo", "false"}

// usableBusybox checks that bin is a statically linked BusyBox with every
// applet of e2eApplets.
func usableBusybox(ctx context.Context, bin string) error {
	f, err := elf.Open(bin)
	if err != nil {
		return fmt.Errorf("not an ELF executable: %w", err)
	}
	defer func() { _ = f.Close() }()
	for _, p := range f.Progs {
		if p.Type == elf.PT_INTERP {
			return errors.New("it is dynamically linked; it must be statically linked")
		}
	}
	out, err := exec.CommandContext(ctx, bin, "--list").Output()
	if err != nil {
		return fmt.Errorf("it is not BusyBox (%s --list: %w)", bin, err)
	}
	have := map[string]bool{}
	for _, a := range strings.Fields(string(out)) {
		have[a] = true
	}
	for _, a := range e2eApplets {
		if !have[a] {
			return fmt.Errorf("it has no applet %s", a)
		}
	}
	return nil
}

// chooseBase sets e2eBase: busybox:1.37 when it is present, else
// onedeploy-e2e-base:local built FROM scratch from the busybox in PATH,
// which must be a statically linked BusyBox with the applets the images
// use. Without either it sets e2eBaseSkip; a build of the base that fails
// sets e2eBaseErr.
func chooseBase(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if _, err := docker(ctx, "image", "inspect", e2eBusybox); err == nil {
		e2eBase = e2eBusybox
		t.Logf("base image: %s", e2eBase)
		return
	}
	bin, err := exec.LookPath("busybox")
	if err != nil {
		e2eBaseSkip = fmt.Sprintf("no base image: %s is not present and there is no busybox in PATH; %s", e2eBusybox, e2eNoBase)
		return
	}
	if bin, err = filepath.Abs(bin); err != nil {
		e2eBaseSkip = err.Error()
		return
	}
	if err := usableBusybox(ctx, bin); err != nil {
		e2eBaseSkip = fmt.Sprintf("no base image: %s is not present and %s cannot be the base: %v; %s", e2eBusybox, bin, err, e2eNoBase)
		return
	}
	version, _ := exec.CommandContext(ctx, bin).Output() // busybox prints its usage, the version first
	describe := fmt.Sprintf("built from %s (%s)", bin, strings.TrimSpace(strings.SplitN(string(version), "\n", 2)[0]))
	if err := buildBase(ctx, bin); err != nil {
		e2eBaseErr = fmt.Errorf("build the base image %s from %s: %w", e2eBuiltBase, bin, err)
		return
	}
	e2eBase = e2eBuiltBase
	t.Logf("base image: %s", describe)
}

// buildBase builds onedeploy-e2e-base:local from testdata/base with a copy
// of the busybox, and checks that it runs in the image.
func buildBase(ctx context.Context, bin string) error {
	data, err := os.ReadFile(bin)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "onedeploy-e2e-base")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := os.WriteFile(filepath.Join(dir, "busybox"), data, 0o755); err != nil {
		return err
	}
	e2eBaseBuilt = true
	if _, err := docker(ctx, "build", "-q", "--pull=false", "-f", "testdata/base/Dockerfile", "-t", e2eBuiltBase, dir); err != nil {
		return err
	}
	if _, err := docker(ctx, "run", "--rm", "--pull=never", e2eBuiltBase, "/bin/busybox", "true"); err != nil {
		return fmt.Errorf("it does not run in an image FROM scratch (not statically linked?): %w", err)
	}
	return nil
}

// e2eSetup skips without docker or without a base image (the build must
// not pull), fails when the base it may build cannot be built, and builds the images and the module once.
func e2eSetup(t *testing.T) *modules.Info {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := docker(ctx, "info"); err != nil {
		t.Skipf("no docker: %v", err)
	}
	e2eBaseOnce.Do(func() { chooseBase(t) })
	if e2eBaseErr != nil {
		t.Fatal(e2eBaseErr)
	}
	if e2eBase == "" {
		t.Skip(e2eBaseSkip)
	}
	e2eBuildOnce.Do(func() {
		e2eBuilt = true
		for v, target := range e2eVersions {
			if _, err := docker(context.Background(), "build", "-q", "--pull=false", "--target", target,
				"--build-arg", "BASE="+e2eBase, "--build-arg", "VERSION="+v, "-t", e2eRef+":"+v, "testdata/e2e"); err != nil {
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

// e2eService is one service of a product of its own on a network of its own,
// or one slot of it (see withSlot).
type e2eService struct {
	info             *modules.Info
	product, service string
	slot             string // "" for the service itself
	network          string
	dir, secretsDir  string
	project          string
	params           map[string]any
}

func newE2EService(t *testing.T, service string, params func(network string) map[string]any) *e2eService {
	info := e2eSetup(t)
	suffix := randomHex(t)
	tmp := t.TempDir()
	s := &e2eService{
		info:       info,
		product:    "onedeploy-e2e-" + suffix,
		service:    service,
		network:    "onedeploy-e2e-" + suffix,
		dir:        filepath.Join(tmp, "service"),
		secretsDir: filepath.Join(tmp, "secrets"),
	}
	s.project = s.product + "_test_" + service
	s.params = params(s.network)
	// As the core writes a secret: <secrets_dir>/<name>/<version>, the
	// directory 0700, the file 0444 for a non-root process in the container.
	if err := os.MkdirAll(filepath.Join(s.secretsDir, e2eSecret), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.secretsDir, e2eSecret, "1"), []byte(e2eSecretVal), 0o444); err != nil {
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
	t.Cleanup(func() { s.cleanup(t) })
	return s
}

// withSlot is the slot of the service: the same product, network and
// secrets, a directory and a compose project of its own. Its cleanup runs
// before the network of the service is removed.
func (s *e2eService) withSlot(t *testing.T, slot string) *e2eService {
	c := *s
	c.slot = slot
	c.dir = s.dir + "@" + slot
	c.project = s.project + "_" + slot
	t.Cleanup(func() { c.cleanup(t) })
	return &c
}

// cleanup removes the service with the module, then any container of its
// project the remove left.
func (s *e2eService) cleanup(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if resp, err := modules.Remove(ctx, s.info, s.request(t, "1", nil), s.call(t, time.Minute)); err != nil {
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
}

// request is the request of a version with s.params, overridden by extra.
func (s *e2eService) request(t *testing.T, version string, extra map[string]any) module.Request {
	params := map[string]any{}
	for k, v := range s.params {
		params[k] = v
	}
	for k, v := range extra {
		params[k] = v
	}
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	return module.Request{
		Product:     s.product,
		Environment: "test",
		Service:     s.service,
		Slot:        s.slot,
		Artifact:    module.Artifact{Ref: e2eRef, Version: version, Revision: "e2e"},
		Params:      raw,
		Dir:         s.dir,
		SecretsDir:  s.secretsDir,
		Secrets:     map[string]int{e2eSecret: 1},
	}
}

func (s *e2eService) call(t *testing.T, timeout time.Duration) modules.Call {
	return modules.Call{Log: &lineLog{t: t, prefix: s.unit() + ": "}, Timeout: timeout}
}

// unit is the service, or service@slot for a slot.
func (s *e2eService) unit() string {
	if s.slot == "" {
		return s.service
	}
	return s.service + "@" + s.slot
}

// release releases the version and returns the module's error, if any.
func (s *e2eService) release(t *testing.T, version string, extra map[string]any) error {
	t.Helper()
	t.Logf("release %s", version)
	resp, err := modules.Release(context.Background(), s.info, s.request(t, version, extra), s.call(t, e2eCall))
	switch {
	case err != nil:
		return err
	case resp.Error != nil:
		return errors.New(resp.Error.Message)
	}
	return nil
}

func (s *e2eService) mustRelease(t *testing.T, version string) {
	t.Helper()
	if err := s.release(t, version, nil); err != nil {
		t.Fatalf("release %s: %v", version, err)
	}
}

// running is a release call running in the background.
type running struct {
	log    *lineLog
	cancel context.CancelFunc
	done   chan struct{}
	err    error
}

// startRelease starts a release call that the test kills with kill.
func (s *e2eService) startRelease(t *testing.T, version string, extra map[string]any) *running {
	t.Logf("release %s in the background", version)
	ctx, cancel := context.WithCancel(context.Background())
	r := &running{log: &lineLog{t: t, prefix: s.service + ": "}, cancel: cancel, done: make(chan struct{})}
	req := s.request(t, version, extra)
	go func() {
		defer close(r.done)
		resp, err := modules.Release(ctx, s.info, req, modules.Call{Log: r.log, Timeout: e2eCall})
		switch {
		case err != nil:
			r.err = err
		case resp.Error != nil:
			r.err = errors.New(resp.Error.Message)
		}
	}()
	t.Cleanup(func() { cancel(); <-r.done })
	return r
}

// kill cancels the call, which makes internal/modules kill the module's
// process group with SIGKILL, and waits until the call has returned.
func (r *running) kill(t *testing.T) error {
	t.Helper()
	r.cancel()
	<-r.done
	return r.err
}

func (r *running) finished() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

func (s *e2eService) status(t *testing.T) *module.StatusResponse {
	t.Helper()
	resp, err := modules.Status(context.Background(), s.info, s.request(t, "1", nil), s.call(t, time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if resp.Error != nil {
		t.Fatalf("status: %s", resp.Error.Message)
	}
	return resp
}

// wantStatus asserts the service runs exactly n healthy instances of the
// version and nothing else.
func (s *e2eService) wantStatus(t *testing.T, version string, n int) {
	t.Helper()
	st := s.status(t)
	var b strings.Builder
	healthy := 0
	for _, in := range st.Instances {
		fmt.Fprintf(&b, "\n  %s version %s %s %s", in.Name, in.Version, in.State, in.Health)
		if in.Version == version && in.State == "running" && in.Health == "healthy" && in.Serving {
			healthy++
		}
	}
	if st.Version != version || healthy != n || len(st.Instances) != n || st.Serving != n || st.InProgress {
		t.Fatalf("status: version %q, want exactly %d healthy instances of version %s:%s", st.Version, n, version, b.String())
	}
}

// ctr is one container of the project as docker inspect shows it.
type ctr struct {
	ID, Name, Version, Slot, State, Health, IP string
}

func (c ctr) healthy() bool { return c.State == "running" && c.Health == "healthy" }

func (c ctr) String() string {
	return fmt.Sprintf("%s version %s %s %s", c.Name, c.Version, c.State, c.Health)
}

// snapshot is the project's containers, also stopped ones.
func (s *e2eService) snapshot(ctx context.Context) ([]ctr, error) {
	ids, err := docker(ctx, "ps", "-a", "-q", "--filter", "label=com.docker.compose.project="+s.project)
	if err != nil {
		return nil, err
	}
	fields := strings.Fields(ids)
	if len(fields) == 0 {
		return nil, nil
	}
	// A container removed since ps makes inspect fail; the others are
	// still on stdout.
	out, err := docker(ctx, append([]string{"inspect"}, fields...)...)
	var raw []struct {
		ID    string `json:"Id"`
		Name  string
		State struct {
			Status string
			Health *struct{ Status string }
		}
		Config          struct{ Labels map[string]string }
		NetworkSettings struct {
			Networks map[string]struct{ IPAddress string }
		}
	}
	if jerr := json.Unmarshal([]byte(out), &raw); jerr != nil {
		if err != nil {
			return nil, err
		}
		return nil, jerr
	}
	cs := make([]ctr, 0, len(raw))
	for _, r := range raw {
		c := ctr{
			ID:      r.ID,
			Name:    strings.TrimPrefix(r.Name, "/"),
			Version: r.Config.Labels[labelPrefix+"version"],
			Slot:    r.Config.Labels[labelPrefix+"slot"],
			State:   r.State.Status,
			Health:  "none",
			IP:      r.NetworkSettings.Networks[s.network].IPAddress,
		}
		if r.State.Health != nil {
			c.Health = r.State.Health.Status
		}
		cs = append(cs, c)
	}
	return cs, nil
}

func mustSnapshot(t *testing.T, s *e2eService) []ctr {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cs, err := s.snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return cs
}

// countCtr is the containers of the version (any version with "") that
// satisfy ok (any with nil).
func countCtr(cs []ctr, version string, ok func(ctr) bool) int {
	n := 0
	for _, c := range cs {
		if (version == "" || c.Version == version) && (ok == nil || ok(c)) {
			n++
		}
	}
	return n
}

func describeCtrs(cs []ctr) string {
	var b strings.Builder
	for _, c := range cs {
		b.WriteString("\n  " + c.String())
	}
	return b.String()
}

// lineLog writes the module's log into the test log, a line at a time,
// and keeps the lines.
type lineLog struct {
	t      *testing.T
	prefix string
	mu     sync.Mutex
	buf    []byte
	lines  []string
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
		line := string(l.buf[:i])
		l.lines = append(l.lines, line)
		l.t.Log(l.prefix + line)
		l.buf = l.buf[i+1:]
	}
}

// seen reports whether the module logged a line that starts with prefix.
func (l *lineLog) seen(prefix string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, line := range l.lines {
		if strings.HasPrefix(line, prefix) {
			return true
		}
	}
	return false
}

// proxy follows the health of the project's containers as a proxy would:
// a container is a backend while it runs and is healthy. It also records
// a backend that stopped or went away without turning unhealthy first (it
// was not drained), and the fewest backends while a watch is on.
type proxy struct {
	s         *e2eService
	refreshMu sync.Mutex // one refresh at a time

	mu           sync.Mutex
	backends     map[string]string // container ID: host:port
	undrained    []string
	watching     bool
	fewest       int
	failingSince time.Time
	err          error // the refresh failed for longer than proxyFailFor
}

func (p *proxy) refresh(ctx context.Context) error {
	p.refreshMu.Lock()
	defer p.refreshMu.Unlock()
	cs, err := p.s.snapshot(ctx)
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		if p.failingSince.IsZero() {
			p.failingSince = time.Now()
		} else if time.Since(p.failingSince) > proxyFailFor && p.err == nil {
			p.err = fmt.Errorf("the proxy could not read the containers for %s: %w", proxyFailFor, err)
		}
		return err
	}
	p.failingSince = time.Time{}
	byID := map[string]ctr{}
	backends := map[string]string{}
	for _, c := range cs {
		byID[c.ID] = c
		if c.healthy() && c.IP != "" {
			backends[c.ID] = c.IP + ":3000"
		}
	}
	for id := range p.backends {
		if _, still := backends[id]; still {
			continue
		}
		if c, ok := byID[id]; !ok || c.State != "running" {
			name := id[:12]
			if ok {
				name = c.String()
			}
			p.undrained = append(p.undrained, time.Now().Format("15:04:05.000")+" "+name+": stopped while a backend")
		}
	}
	p.backends = backends
	if p.watching {
		p.fewest = min(p.fewest, len(backends))
	}
	return nil
}

func (p *proxy) current() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, 0, len(p.backends))
	for _, addr := range p.backends {
		out = append(out, addr)
	}
	return out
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

// traffic is the proxy and the client.
type traffic struct {
	p      *proxy
	c      *client
	cancel context.CancelFunc
	wg     sync.WaitGroup
	once   sync.Once
}

func startTraffic(t *testing.T, s *e2eService, wantBackends int) *traffic {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	tr := &traffic{p: &proxy{s: s}, c: &client{versions: map[string]int{}}, cancel: cancel}
	t.Cleanup(tr.stop)
	deadline := time.Now().Add(30 * time.Second)
	for {
		if err := tr.p.refresh(ctx); err != nil {
			t.Fatal(err)
		}
		if len(tr.p.current()) >= wantBackends {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the proxy found %d backends, want %d", len(tr.p.current()), wantBackends)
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
	tick := time.NewTicker(proxyEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		_ = tr.p.refresh(ctx)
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

// capacity runs fn and asserts that the proxy had at least want backends
// all the time, from a refresh before fn to one after it.
func (tr *traffic) capacity(t *testing.T, want int, fn func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := tr.p.refresh(ctx); err != nil {
		t.Fatal(err)
	}
	tr.p.mu.Lock()
	tr.p.watching, tr.p.fewest = true, len(tr.p.backends)
	tr.p.mu.Unlock()
	fn()
	if err := tr.p.refresh(ctx); err != nil {
		t.Fatal(err)
	}
	tr.p.mu.Lock()
	fewest := tr.p.fewest
	tr.p.watching = false
	tr.p.mu.Unlock()
	t.Logf("fewest healthy backends: %d", fewest)
	if fewest < want {
		t.Errorf("the proxy had %d healthy backends at one time, want at least %d", fewest, want)
	}
}

// check asserts that requests were sent, none failed, no backend was
// stopped without being drained and the proxy could read the containers.
func (tr *traffic) check(t *testing.T) {
	t.Helper()
	tr.p.mu.Lock()
	perr, undrained := tr.p.err, append([]string(nil), tr.p.undrained...)
	tr.p.mu.Unlock()
	tr.c.mu.Lock()
	defer tr.c.mu.Unlock()
	t.Logf("requests: %d sent, %d failed, by version %v", tr.c.sent, len(tr.c.failures), tr.c.versions)
	if perr != nil {
		t.Error(perr)
	}
	if len(undrained) > 0 {
		t.Errorf("backends stopped without a drain:\n%s", strings.Join(undrained, "\n"))
	}
	if tr.c.sent == 0 {
		t.Error("the client sent no request")
	}
	if len(tr.c.failures) > 0 {
		t.Errorf("%d of %d requests failed:\n%s", len(tr.c.failures), tr.c.sent, strings.Join(tr.c.failures, "\n"))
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

// waitFor polls cond every 100 ms up to timeout.
func waitFor(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("not within %s: %s", timeout, what)
		}
		time.Sleep(100 * time.Millisecond)
	}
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
// request and never fewer than 2 healthy backends, then v3 that never
// becomes healthy (TestE2ERollout/unhealthy), then removes the service.
func TestE2ERollout(t *testing.T) {
	s := newE2EService(t, "app", e2eRollingParams)

	s.mustRelease(t, "1")
	s.wantStatus(t, "1", 2)
	t.Run("secret and env arrive verbatim", func(t *testing.T) {
		id := mustSnapshot(t, s)[0].ID
		got := mustDocker(t, "exec", id, "sh", "-c", "cat /run/secrets/"+e2eSecret+`; printf '|'; printf '%s\n' "$E2E_VALUE" "$API_TOKEN_FILE"`)
		want := e2eSecretVal + "|" + e2eEnvVal + "\n/run/secrets/" + e2eSecret + "\n"
		if got != want {
			t.Fatalf("in the container:\n%q\nwant\n%q", got, want)
		}
	})

	tr := startTraffic(t, s, 2)
	t.Run("rolling", func(t *testing.T) {
		tr.capacity(t, 2, func() { s.mustRelease(t, "2") })
		time.Sleep(time.Second) // let the client hit the new containers only
		tr.check(t)
		if tr.seen("1") == 0 || tr.seen("2") == 0 {
			t.Errorf("responses by version: 1: %d, 2: %d; want both", tr.seen("1"), tr.seen("2"))
		}
		if last := tr.last(); last != "2" {
			t.Errorf("the last response is version %q, want 2", last)
		}
		s.wantStatus(t, "2", 2)
	})
	if t.Failed() {
		return
	}

	t.Run("unhealthy", func(t *testing.T) {
		var err error
		tr.capacity(t, 2, func() {
			err = s.release(t, "3", map[string]any{"rollout": map[string]any{"timeout": "15s", "settle": "2s"}})
		})
		if err == nil {
			t.Fatal("release of an unhealthy version succeeded")
		}
		t.Logf("release 3: %v", err)
		if !strings.Contains(err.Error(), "the previous version keeps serving") {
			t.Errorf("the error does not say the previous version keeps serving: %v", err)
		}
		tr.check(t)
		s.wantStatus(t, "2", 2)
		st, err := readState(s.dir)
		if err != nil {
			t.Fatal(err)
		}
		if st.Completed == nil || st.Completed.Version != "2" || st.Target != nil {
			t.Errorf("state.json: completed %+v, target %+v; want version 2 completed and no target", st.Completed, st.Target)
		}
	})
	tr.stop()

	t.Run("remove", func(t *testing.T) {
		resp, err := modules.Remove(context.Background(), s.info, s.request(t, "2", nil), s.call(t, time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if resp.Error != nil {
			t.Fatalf("remove: %s", resp.Error.Message)
		}
		if cs := mustSnapshot(t, s); len(cs) > 0 {
			t.Fatalf("containers left after remove:%s", describeCtrs(cs))
		}
		if st := s.status(t); st.Present {
			t.Fatalf("status after remove: present with %d instances", len(st.Instances))
		}
	})
}

// killPoint is a state of a rollout from 2 to 4 at which the module is
// killed.
type killPoint struct {
	name  string
	extra map[string]any // params of the killed call
	// ready says the rollout has reached the state.
	ready func(r *running, cs []ctr) bool
	// after asserts the state left by the kill.
	after func(t *testing.T, cs []ctr)
}

var killPoints = []killPoint{
	{
		name: "starting",
		ready: func(_ *running, cs []ctr) bool {
			return len(cs) == 4 && countCtr(cs, "4", nil) == 2 && countCtr(cs, "4", ctr.healthy) == 0
		},
		after: func(t *testing.T, cs []ctr) {
			if len(cs) != 4 || countCtr(cs, "2", ctr.healthy) != 2 || countCtr(cs, "4", nil) != 2 {
				t.Fatalf("want 2 healthy of version 2 and 2 new of version 4:%s", describeCtrs(cs))
			}
		},
	},
	{
		name:  "settling",
		extra: map[string]any{"rollout": map[string]any{"timeout": "60s", "settle": "10s"}},
		ready: func(r *running, cs []ctr) bool {
			return r.log.seen("settle 10s") && countCtr(cs, "2", ctr.healthy) == 2 && countCtr(cs, "4", ctr.healthy) == 2
		},
		after: func(t *testing.T, cs []ctr) {
			if len(cs) != 4 || countCtr(cs, "2", ctr.healthy) != 2 || countCtr(cs, "4", ctr.healthy) != 2 {
				t.Fatalf("want 2 healthy of each version:%s", describeCtrs(cs))
			}
		},
	},
	{
		name:  "draining",
		extra: map[string]any{"drain": map[string]any{"command": "touch /tmp/drain", "wait": "10s"}},
		ready: func(r *running, cs []ctr) bool {
			drained := func(c ctr) bool { return c.State == "running" && c.Health == "unhealthy" }
			return r.log.seen("wait 10s for the drain") && countCtr(cs, "2", drained) == 2 && countCtr(cs, "4", ctr.healthy) == 2
		},
		after: func(t *testing.T, cs []ctr) {
			drained := func(c ctr) bool { return c.State == "running" && c.Health == "unhealthy" }
			if len(cs) != 4 || countCtr(cs, "2", drained) != 2 || countCtr(cs, "4", ctr.healthy) != 2 {
				t.Fatalf("want 2 drained of version 2 and 2 healthy of version 4:%s", describeCtrs(cs))
			}
		},
	},
}

// TestE2EResume kills the module (SIGKILL) at three points of a rollout
// and makes the call again: it converges, no request fails and never fewer
// than 2 backends serve.
func TestE2EResume(t *testing.T) {
	for _, kp := range killPoints {
		t.Run(kp.name, func(t *testing.T) {
			s := newE2EService(t, "app", e2eRollingParams)
			s.mustRelease(t, "2")
			s.wantStatus(t, "2", 2)
			tr := startTraffic(t, s, 2)
			tr.capacity(t, 2, func() {
				r := s.startRelease(t, "4", kp.extra)
				waitFor(t, time.Minute, "the rollout reaches "+kp.name, func() bool {
					if r.finished() {
						t.Fatalf("the release finished before it was killed: %v", r.err)
					}
					return kp.ready(r, mustSnapshot(t, s))
				})
				err := r.kill(t)
				t.Logf("killed: %v", err)
				if !errors.Is(err, modules.ErrInterrupted) {
					t.Fatalf("the killed call returned %v, want %v", err, modules.ErrInterrupted)
				}
				// The docker commands the module ran die with it: nothing
				// changes the containers after the kill.
				killed := idsOf(mustSnapshot(t, s))
				for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(250 * time.Millisecond) {
					if now := idsOf(mustSnapshot(t, s)); now != killed {
						t.Fatalf("the containers changed after the kill: %s, then %s", killed, now)
					}
				}
				kp.after(t, mustSnapshot(t, s))
				s.mustRelease(t, "4")
			})
			time.Sleep(time.Second)
			tr.stop()
			tr.check(t)
			if last := tr.last(); last != "4" {
				t.Errorf("the last response is version %q, want 4", last)
			}
			s.wantStatus(t, "4", 2)
		})
	}
}

// TestE2ERecreate replaces a single container: never two at a time.
func TestE2ERecreate(t *testing.T) {
	s := newE2EService(t, "single", func(network string) map[string]any {
		return map[string]any{
			"replicas":    1,
			"networks":    []string{network},
			"drain":       map[string]any{"command": "touch /tmp/drain", "wait": "1s"},
			"stop_grace":  "5s",
			"rollout":     map[string]any{"strategy": "recreate", "timeout": "60s", "settle": "1s"},
			"keep_images": 10,
			"extra":       map[string]any{"init": true},
		}
	})
	s.mustRelease(t, "1")
	s.wantStatus(t, "1", 1)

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
	err := s.release(t, "2", nil)
	cancel()
	wg.Wait()
	if err != nil {
		t.Fatalf("release 2: %v", err)
	}
	t.Logf("%d samples, at most %d containers", samples, most)
	if most > 1 {
		t.Errorf("%d containers of the project at a time, want at most 1", most)
	}
	s.wantStatus(t, "2", 1)
}

// freeLoopbackPort is a port of 127.0.0.1 that nothing listens on, as
// "127.0.0.1:<port>".
func freeLoopbackPort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

// TestE2EPorts publishes a port of the host (ports, with recreate and one
// replica): a new version takes the port over, a version that never becomes
// healthy gives it back to the previous one, a second replica is refused
// and remove frees the port.
func TestE2EPorts(t *testing.T) {
	addr := freeLoopbackPort(t)
	recreate := func(timeout string) map[string]any {
		return map[string]any{"strategy": "recreate", "timeout": timeout, "settle": "1s"}
	}
	s := newE2EService(t, "published", func(network string) map[string]any {
		return map[string]any{
			"ports":       []string{addr + ":3000"},
			"networks":    []string{network},
			"drain":       map[string]any{"command": "touch /tmp/drain", "wait": "1s"},
			"stop_grace":  "5s",
			"rollout":     recreate("60s"),
			"keep_images": 10,
			"extra":       map[string]any{"init": true},
		}
	})
	// Every request is a connection of its own: a kept one would belong to
	// a container that is gone.
	hc := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	wantAnswer := func(version string) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
			got, err := get(hc, addr)
			if err == nil && got == version {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s answers %q (%v), want version %s", addr, got, err, version)
			}
		}
	}

	s.mustRelease(t, "1")
	s.wantStatus(t, "1", 1)
	wantAnswer("1")

	s.mustRelease(t, "2")
	s.wantStatus(t, "2", 1)
	wantAnswer("2")

	t.Run("unhealthy", func(t *testing.T) {
		err := s.release(t, "3", map[string]any{"rollout": recreate("15s")})
		if err == nil {
			t.Fatal("release of an unhealthy version succeeded")
		}
		t.Logf("release 3: %v", err)
		if !strings.Contains(err.Error(), "the previous version was started again") {
			t.Errorf("the error does not say the previous version was started again: %v", err)
		}
		s.wantStatus(t, "2", 1)
		wantAnswer("2")
		st, err := readState(s.dir)
		if err != nil {
			t.Fatal(err)
		}
		if st.Completed == nil || st.Completed.Version != "2" || st.Target != nil {
			t.Errorf("state.json: completed %+v, target %+v; want version 2 completed and no target", st.Completed, st.Target)
		}
	})

	t.Run("a second replica is refused", func(t *testing.T) {
		before := idsOf(mustSnapshot(t, s))
		err := s.release(t, "2", map[string]any{"replicas": 2})
		if err == nil || !strings.Contains(err.Error(), "invalid params: ports needs replicas 1") {
			t.Fatalf("release with 2 replicas: %v", err)
		}
		if after := idsOf(mustSnapshot(t, s)); after != before {
			t.Errorf("the container was touched: %s, was %s", after, before)
		}
		wantAnswer("2")
	})

	t.Run("remove", func(t *testing.T) {
		resp, err := modules.Remove(context.Background(), s.info, s.request(t, "2", nil), s.call(t, time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if resp.Error != nil {
			t.Fatalf("remove: %s", resp.Error.Message)
		}
		if cs := mustSnapshot(t, s); len(cs) > 0 {
			t.Fatalf("containers left after remove:%s", describeCtrs(cs))
		}
		l, err := net.Listen("tcp", addr)
		if err != nil {
			t.Fatalf("the port is not free after remove: %v", err)
		}
		_ = l.Close()
	})
}

// TestE2ECrashLoop releases, as the first release of a service without a
// healthcheck, a container that exits a second after its start and that
// docker restarts over and over: the release fails, says that nothing
// serves and leaves no container behind.
func TestE2ECrashLoop(t *testing.T) {
	for _, strategy := range []string{"rolling", "recreate"} {
		t.Run(strategy, func(t *testing.T) {
			s := newE2EService(t, "crashloop", func(network string) map[string]any {
				return map[string]any{
					"networks":    []string{network},
					"healthcheck": map[string]any{"test": []string{"NONE"}},
					"drain":       map[string]any{"command": "", "wait": "0s"},
					"stop_grace":  "10s",
					"rollout":     map[string]any{"strategy": strategy, "timeout": "60s", "settle": "3s"},
					"keep_images": 10,
					"extra":       map[string]any{"init": true, "command": []string{"sh", "-c", "sleep 1; exit 1"}},
				}
			})
			resp, err := modules.Release(context.Background(), s.info, s.request(t, "1", nil), s.call(t, e2eCall))
			if err != nil {
				t.Fatal(err)
			}
			if resp.Error == nil {
				t.Fatal("the release of a container that crashes succeeded")
			}
			t.Logf("release 1: serves %q: %s", resp.Serves, resp.Error.Message)
			if !strings.HasSuffix(resp.Error.Message, "; the service is degraded: no instance serves") || resp.Serves != module.ServesNone {
				t.Errorf("serves %q, error %q; want none and no instance serves", resp.Serves, resp.Error.Message)
			}
			if cs := mustSnapshot(t, s); len(cs) > 0 {
				t.Errorf("containers left by the failed first release:%s", describeCtrs(cs))
			}
			if st := s.status(t); st.Present || st.InProgress {
				t.Errorf("status after the failed first release: present %v, in progress %v", st.Present, st.InProgress)
			}
		})
	}
}

// idsOf is the sorted ids of the containers.
func idsOf(cs []ctr) string {
	ids := make([]string, 0, len(cs))
	for _, c := range cs {
		ids = append(ids, c.ID)
	}
	sort.Strings(ids)
	return strings.Join(ids, " ")
}

// TestE2ESlots runs two versions of one service side by side, each in a
// slot of its own (keep_versions): the release of slot 2 leaves the
// container of slot 1 as it was, each version answers through its own
// alias, and the remove of slot 1 leaves slot 2 serving.
func TestE2ESlots(t *testing.T) {
	s := newE2EService(t, "static", func(network string) map[string]any {
		return map[string]any{
			"replicas":    1,
			"networks":    []string{network},
			"stop_grace":  "5s",
			"rollout":     map[string]any{"timeout": "60s", "settle": "1s"},
			"keep_images": 10,
			"extra":       map[string]any{"init": true},
		}
	})
	one, two := s.withSlot(t, "1"), s.withSlot(t, "2")

	one.mustRelease(t, "1")
	one.wantStatus(t, "1", 1)
	before := wantSlotContainer(t, one, "1")
	two.mustRelease(t, "2")
	two.wantStatus(t, "2", 1)
	one.wantStatus(t, "1", 1)
	if after := wantSlotContainer(t, one, "1"); after != before {
		t.Errorf("the container of slot 1 changed with the release of slot 2: %s, then %s", before, after)
	}
	in := wantSlotContainer(t, two, "2")
	for slot, version := range map[string]string{"1": "1", "2": "2"} {
		if got := answerOf(t, in, "static-"+slot); got != version {
			t.Errorf("static-%s answers %q, want %q", slot, got, version)
		}
	}

	resp, err := modules.Remove(context.Background(), one.info, one.request(t, "1", nil), one.call(t, time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if resp.Error != nil {
		t.Fatalf("remove slot 1: %s", resp.Error.Message)
	}
	if cs := mustSnapshot(t, one); len(cs) > 0 {
		t.Errorf("containers of slot 1 left after remove:%s", describeCtrs(cs))
	}
	if nets := mustDocker(t, "network", "ls", "-q", "--filter", "name=^"+one.project); strings.TrimSpace(nets) != "" {
		t.Errorf("networks of slot 1 left after remove: %s", nets)
	}
	if files, err := os.ReadDir(one.dir); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	} else {
		// .lock is the lock of pkg/module, held while a command runs; the
		// agent removes the directory after a remove.
		var names []string
		for _, f := range files {
			if f.Name() != ".lock" {
				names = append(names, f.Name())
			}
		}
		if len(names) > 0 {
			t.Errorf("files of slot 1 left after remove: %v", names)
		}
	}
	two.wantStatus(t, "2", 1)
	if got := answerOf(t, in, "static-2"); got != "2" {
		t.Errorf("static-2 answers %q after the remove of slot 1, want 2", got)
	}
}

// wantSlotContainer asserts that the project of the slot has exactly one
// healthy container of the version, labelled with the slot, and returns
// its id.
func wantSlotContainer(t *testing.T, s *e2eService, version string) string {
	t.Helper()
	cs := mustSnapshot(t, s)
	if len(cs) != 1 || !cs[0].healthy() || cs[0].Version != version || cs[0].Slot != s.slot {
		t.Fatalf("project %s: want one healthy container of version %s in slot %s:%s", s.project, version, s.slot,
			describeCtrs(cs))
	}
	return cs[0].ID
}

// answerOf is what http://<alias>:3000/ answers inside the container.
func answerOf(t *testing.T, id, alias string) string {
	t.Helper()
	return strings.TrimSpace(mustDocker(t, "exec", id, "wget", "-qO-", "http://"+alias+":3000/"))
}
