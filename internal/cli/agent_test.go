package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/server"
	"github.com/alekzonder/onedeploy/internal/server/config"
	"github.com/alekzonder/onedeploy/internal/store"
)

// agentConfig writes agent.yaml with a token file and a state directory
// below a temporary directory and returns the config's path.
func agentConfig(t *testing.T, modules string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "agent.token"), []byte("tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	body := "name: web1\nmaster: http://127.0.0.1:1\ntoken_file: agent.token\n" +
		"serves:\n  - { product: crafter, environment: testing }\n  - { product: flat683, environment: production }\n" +
		"paths: { state: state, modules: " + modules + " }\n"
	p := filepath.Join(dir, "agent.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestHistoryCommand(t *testing.T) {
	cfg := agentConfig(t, t.TempDir())
	state := filepath.Join(filepath.Dir(cfg), "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	journal := `{"time":"2026-12-03T10:00:00Z","product":"crafter","environment":"testing","service":"web","action":"release","from":null,"to":{"version":"1","revision":"aaaaaaaaaaaa1111"},"ok":true,"deployment":3}
{"time":"2026-12-03T11:00:00Z","product":"crafter","environment":"testing","service":"web","action":"release","from":{"version":"1","revision":"aaaaaaaaaaaa1111"},"to":{"version":"2"},"ok":false,"error":"release failed as scripted","deployment":4}
{"time":"2026-12-03T12:00:00Z","product":"crafter","environment":"testing","service":"web","action":"remove","from":{"version":"1"},"to":null,"ok":true,"deployment":5}
`
	if err := os.WriteFile(filepath.Join(state, "journal.log"), []byte(journal), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errs := run("agent", "history", "-c", cfg)
	if code != 0 || errs != "" {
		t.Fatalf("code=%d err=%q", code, errs)
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[0], "TIME") {
		t.Fatalf("out:\n%s", out)
	}
	if f := strings.Fields(lines[1]); f[1] != "crafter/testing/web" || f[2] != "remove" || f[len(f)-1] != "5" {
		t.Errorf("newest line: %q", lines[1])
	}
	if !strings.Contains(lines[2], "failed: release failed as scripted") || !strings.Contains(lines[2], "1 (aaaaaaaaaaaa)") {
		t.Errorf("failed line: %q", lines[2])
	}

	code, out, _ = run("agent", "history", "-c", cfg, "--limit", "1", "--output", "json")
	var got []map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &got) != nil || len(got) != 1 || got[0]["action"] != "remove" {
		t.Errorf("json: code=%d %s", code, out)
	}
	if code, _, errs := run("agent", "history", "-c", cfg, "--output", "xml"); code != 2 || !strings.Contains(errs, "--output") {
		t.Errorf("bad output: code=%d %q", code, errs)
	}
	if code, _, errs := run("agent", "history", "-c", cfg, "--limit", "-1"); code != 2 || !strings.Contains(errs, "--limit") {
		t.Errorf("bad limit: code=%d %q", code, errs)
	}
}

func TestAgentValidateCommand(t *testing.T) {
	mods := fakeModulesDir(t)
	cfg := agentConfig(t, mods)
	code, out, errs := run("agent", "validate", "-c", cfg)
	if code != 0 || errs != "" {
		t.Fatalf("code=%d out=%q err=%q", code, out, errs)
	}
	for _, want := range []string{"OK " + cfg + "\n", "name: web1", "serves: crafter/testing, flat683/production", "module fake 0.0.1"} {
		if !strings.Contains(out, want) {
			t.Errorf("out lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "tok") {
		t.Errorf("the token is printed:\n%s", out)
	}
}

func TestAgentValidateWarnsAboutUnusableModules(t *testing.T) {
	mods := t.TempDir()
	if err := os.WriteFile(filepath.Join(mods, "onedeploy-broken"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	code, out, _ := run("agent", "validate", "-c", agentConfig(t, mods))
	if code != 0 || !strings.Contains(out, "warning: ") || !strings.Contains(out, "onedeploy-broken") {
		t.Errorf("code=%d out=%q", code, out)
	}
}

func TestAgentConfigErrorExits2(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "agent.yaml")
	if err := os.WriteFile(cfg, []byte("name: web1\ncolour: red\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"agent", "-c", cfg}, {"agent", "validate", "-c", cfg}, {"agent", "history", "-c", cfg}} {
		code, _, errs := run(args...)
		if code != 2 || !strings.Contains(errs, `unknown key "colour"`) {
			t.Errorf("%v: code=%d err=%q", args, code, errs)
		}
	}
}

func TestAgentValidateCountsRefusedResults(t *testing.T) {
	cfg := agentConfig(t, t.TempDir())
	tasks := filepath.Join(filepath.Dir(cfg), "state", "tasks")
	if err := os.MkdirAll(tasks, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"4.refused", "9.refused", "10.json"} {
		if err := os.WriteFile(filepath.Join(tasks, f), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	code, out, _ := run("agent", "validate", "-c", cfg)
	if code != 0 || !strings.Contains(out, "warning: 2 results the master refused are kept in "+tasks) {
		t.Errorf("code=%d out=%q", code, out)
	}
}

func TestAgentStopsCleanly(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "onedeploy.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	scfg := &config.Config{TLS: config.TLS{Off: true}, AgentTimeout: 3 * time.Second, Products: map[string]config.Product{
		"crafter": {Environments: map[string]config.Environment{"testing": {Deploy: config.DeployAuto}}},
	}}
	ts := httptest.NewServer(server.New(scfg, st, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler())
	t.Cleanup(ts.Close)
	tok, _, err := st.CreateToken(store.KindAgent, "web1", []api.Pair{{Product: "crafter", Environment: "testing"}})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "agent.token"), []byte(tok+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "agent.yaml")
	body := "name: web1\nmaster: " + ts.URL + "\ntoken_file: agent.token\nserves:\n  - { product: crafter, environment: testing }\n" +
		"paths: { state: state, modules: " + fakeModulesDir(t) + " }\nlog: { dir: logs }\n"
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out, errb bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- executeContext(ctx, []string{"agent", "-c", cfg}, strings.NewReader(""), &out, &lockedBuffer{b: &errb})
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := st.Agent("web1"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the agent did not register")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("exit code %d: %s", code, errb.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the agent did not stop")
	}
	logged, err := os.ReadFile(filepath.Join(dir, "logs", "onedeploy-agent.log"))
	if err != nil || !strings.Contains(string(logged), "the agent stopped") || strings.Contains(string(logged), tok) {
		t.Errorf("log file: %s %v", logged, err)
	}
}

// lockedBuffer is a buffer written by the agent's goroutines.
type lockedBuffer struct {
	mu sync.Mutex
	b  *bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func TestAgentValidateWarnsAboutAReadableToken(t *testing.T) {
	cfg := agentConfig(t, t.TempDir())
	tok := filepath.Join(filepath.Dir(cfg), "agent.token")
	if err := os.Chmod(tok, 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, _ := run("agent", "validate", "-c", cfg)
	if code != 0 || !strings.Contains(out, "  warning: "+tok+" holds the token and can be read by others than its owner: chmod 600 "+tok+"\n") {
		t.Errorf("code=%d out=%q", code, out)
	}
}

func TestAgentValidateSecrets(t *testing.T) {
	cfg := agentConfig(t, t.TempDir())
	data, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, "secrets: { provider: openbao, params: { addr: https://bao:8200, token_file: bao.token } }\n"...)
	if err := os.WriteFile(cfg, data, 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errs := run("agent", "validate", "-c", cfg)
	if code != 2 || !strings.Contains(errs, "secrets: token_file: ") {
		t.Errorf("missing token file: code=%d out=%q err=%q", code, out, errs)
	}
	bao := filepath.Join(filepath.Dir(cfg), "bao.token")
	if err := os.WriteFile(bao, []byte("s.bao-token\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, _ = run("agent", "validate", "-c", cfg)
	if code != 0 || !strings.Contains(out, "  secrets: openbao\n") ||
		!strings.Contains(out, "warning: "+bao+" holds the token and can be read by others than its owner") ||
		strings.Contains(out, "s.bao-token") {
		t.Errorf("code=%d out=%q", code, out)
	}
}

func TestAgentHistoryShowsTheMark(t *testing.T) {
	cfg := agentConfig(t, t.TempDir())
	state := filepath.Join(filepath.Dir(cfg), "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	journal := `{"time":"2026-12-03T10:00:00Z","product":"crafter","environment":"testing","service":"web","action":"release","from":null,"to":{"version":"16","revision":"a1b2c3d4e5f60718","modified":true},"ok":true,"deployment":3}
`
	if err := os.WriteFile(filepath.Join(state, "journal.log"), []byte(journal), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errs := run("agent", "history", "-c", cfg)
	if code != 0 || errs != "" || !strings.Contains(out, "16 (a1b2c3d4e5f6, modified tree)") {
		t.Errorf("code=%d err=%q\n%s", code, errs, out)
	}
}

func TestAgentHistoryNamesTheSlot(t *testing.T) {
	cfg := agentConfig(t, t.TempDir())
	state := filepath.Join(filepath.Dir(cfg), "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	journal := `{"time":"2026-12-03T10:00:00Z","product":"crafter","environment":"testing","service":"web","slot":"7","action":"release","from":null,"to":{"version":"7"},"ok":true,"deployment":3}
`
	if err := os.WriteFile(filepath.Join(state, "journal.log"), []byte(journal), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errs := run("agent", "history", "-c", cfg)
	if code != 0 || errs != "" || !strings.Contains(out, "crafter/testing/web@7") {
		t.Errorf("code=%d err=%q\n%s", code, errs, out)
	}
}
