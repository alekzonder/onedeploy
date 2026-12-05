package cli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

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

func fakeModulesDir(t *testing.T) string {
	t.Helper()
	dir, err := testmods.BuildFake()
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestVersionCommand(t *testing.T) {
	var out, errb bytes.Buffer
	code := Execute([]string{"version"}, strings.NewReader(""), &out, &errb)
	if code != 0 || out.String() != "onedeploy dev\nmodule protocol 1\n" || errb.Len() != 0 {
		t.Errorf("code=%d out=%q err=%q", code, out.String(), errb.String())
	}
}

func TestUnknownCommandIsUsageError(t *testing.T) {
	var out, errb bytes.Buffer
	code := Execute([]string{"nope"}, strings.NewReader(""), &out, &errb)
	if code != 2 || !strings.Contains(errb.String(), "unknown command") || !strings.Contains(errb.String(), "Usage:") {
		t.Errorf("code=%d err=%q", code, errb.String())
	}
	if out.Len() != 0 {
		t.Errorf("stdout=%q", out.String())
	}
}

func TestModuleListCommand(t *testing.T) {
	dir := fakeModulesDir(t)
	var out, errb bytes.Buffer
	code := Execute([]string{"module", "list", "--modules", dir}, strings.NewReader(""), &out, &errb)
	if code != 0 || errb.Len() != 0 {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 || strings.Fields(lines[0])[0] != "NAME" ||
		strings.Join(strings.Fields(lines[1]), " ") != "fake 0.0.1 1 a module for tests" {
		t.Errorf("out = %q", out.String())
	}
}

func TestModuleListBrokenModuleFails(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "onedeploy-bad"), []byte("#!/bin/sh\necho nope\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	code := Execute([]string{"module", "list", "--modules", dir}, strings.NewReader(""), &out, &errb)
	if code != 1 || !strings.Contains(errb.String(), "onedeploy-bad") {
		t.Errorf("code=%d err=%q", code, errb.String())
	}
}

func TestPlainErrorAfterStartExitsOne(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "missing")
	var out, errb bytes.Buffer
	code := Execute([]string{"module", "list", "--modules", dir}, strings.NewReader(""), &out, &errb)
	if code != 1 || !strings.Contains(errb.String(), dir) || strings.Contains(errb.String(), "Usage:") {
		t.Errorf("code=%d err=%q", code, errb.String())
	}
}

func TestServerValidateCommand(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.yaml")
	bad := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(good, []byte("tls: off\nproducts:\n  p:\n    environments:\n      b: {}\n      a: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bad, []byte("tls: off\nlistn: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		code := Execute(args, strings.NewReader(""), &out, &errb)
		return code, out.String(), errb.String()
	}
	code, out, errs := run("server", "validate", "-c", good)
	if want := "OK " + good + "\n  product p: a, b\n    release: approve\n  secrets: none\n"; code != 0 || out != want || errs != "" {
		t.Errorf("good: code=%d out=%q err=%q", code, out, errs)
	}
	code, out, errs = run("server", "validate", "--config", bad)
	if code != 2 || out != "" || !strings.Contains(errs, `unknown key "listn"`) {
		t.Errorf("bad: code=%d out=%q err=%q", code, out, errs)
	}
	code, _, errs = run("server", "validate", "-c", filepath.Join(dir, "missing.yaml"))
	if code != 2 || errs == "" {
		t.Errorf("missing: code=%d err=%q", code, errs)
	}
	code, out, _ = run("server", "--help")
	if code != 0 || !strings.Contains(out, "validate") {
		t.Errorf("server --help: code=%d out=%q", code, out)
	}
	// Without a subcommand, server runs the master; a configuration that
	// cannot be read keeps it from starting: a configuration error, 2.
	code, out, errs = run("server", "-c", filepath.Join(dir, "missing.yaml"))
	if code != 2 || out != "" || !strings.Contains(errs, "missing.yaml") {
		t.Errorf("server without its configuration: code=%d out=%q err=%q", code, out, errs)
	}
}

func TestServerValidatePrintsTheRegistry(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "server.yaml")
	body := "tls: off\nproducts:\n  p:\n    environments: {e: {}}\n    release: auto\n" +
		"    registry: {description: registry.example.org/p/deploy-config, username: pull, password_file: registry.password}\n"
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func() (int, string, string) {
		var out, errb bytes.Buffer
		code := Execute([]string{"server", "validate", "-c", cfg}, strings.NewReader(""), &out, &errb)
		return code, out.String(), errb.String()
	}
	code, out, errs := run()
	if code != 2 || out != "" || !strings.Contains(errs, `product p: registry.password_file: `) || !strings.Contains(errs, "registry.password") {
		t.Errorf("missing password file: code=%d out=%q err=%q", code, out, errs)
	}
	pw := filepath.Join(dir, "registry.password")
	if err := os.WriteFile(pw, []byte("the-secret-password\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errs = run()
	want := "OK " + cfg + "\n  product p: e\n    release: auto\n" +
		"    registry: registry.example.org/p/deploy-config:latest every 30s, wait 10m0s\n  secrets: none\n" +
		"  warning: product p: registry.password_file " + pw + " holds the password of the registry and can be read by others than its owner: chmod 600 " + pw + "\n"
	if code != 0 || out != want || errs != "" {
		t.Errorf("readable password file: code=%d out=%q err=%q", code, out, errs)
	}
	if strings.Contains(out+errs, "the-secret-password") {
		t.Error("the password is printed")
	}
}

func TestServerValidateSecrets(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "server.yaml")
	body := "tls: off\nsecrets:\n  provider: openbao\n  params: { addr: https://bao.example.org:8200, token_file: openbao.token }\n"
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func() (int, string, string) {
		var out, errb bytes.Buffer
		code := Execute([]string{"server", "validate", "-c", cfg}, strings.NewReader(""), &out, &errb)
		return code, out.String(), errb.String()
	}
	code, out, errs := run()
	if code != 2 || out != "" || !strings.Contains(errs, "secrets: token_file: ") || !strings.Contains(errs, "openbao.token") {
		t.Errorf("missing token file: code=%d out=%q err=%q", code, out, errs)
	}
	tok := filepath.Join(dir, "openbao.token")
	if err := os.WriteFile(tok, []byte("s.the-secret-token\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errs = run()
	want := "OK " + cfg + "\n  secrets: openbao\n  secrets path: onedeploy/{product}/{environment}/{service}/{name}\n" +
		"  warning: " + tok + " holds the token and can be read by others than its owner: chmod 600 " + tok + "\n"
	if code != 0 || out != want || errs != "" {
		t.Errorf("readable token file: code=%d out=%q err=%q", code, out, errs)
	}
	if strings.Contains(out+errs, "the-secret-token") {
		t.Error("the token is printed")
	}
}

// TestServerValidateNotify: an enabled notify whose command is not found
// is a warning; the configuration is valid.
func TestServerValidateNotify(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	path := filepath.Join(dir, "server.yaml")
	if err := os.WriteFile(path, []byte("tls: off\nnotify: {enabled: true}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	code := Execute([]string{"server", "validate", "-c", path}, strings.NewReader(""), &out, &errb)
	want := `  warning: notify.command "onenotify": not found in PATH; notifications will fail until it is installed` + "\n"
	if code != 0 || !strings.HasSuffix(out.String(), want) {
		t.Errorf("code=%d out=%q err=%q", code, out.String(), errb.String())
	}
}
