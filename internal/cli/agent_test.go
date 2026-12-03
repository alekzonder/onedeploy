package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
