package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestTokenCommands(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "server.yaml")
	body := "tls: off\npaths:\n  data: " + filepath.Join(dir, "data") +
		"\nproducts:\n  p:\n    environments:\n      e: {}\n"
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		code := Execute(append([]string{"server", "token"}, append(args, "-c", cfg)...), strings.NewReader(""), &out, &errb)
		return code, out.String(), errb.String()
	}
	code, out, errs := run("create", "--kind", "user", "--name", "alice")
	plain := strings.TrimSpace(out)
	if code != 0 || !regexp.MustCompile(`^od_[0-9a-f]{40}$`).MatchString(plain) || !strings.Contains(errs, "only once") {
		t.Fatalf("create: code=%d out=%q err=%q", code, out, errs)
	}
	code, out, errs = run("create", "--kind", "agent", "--name", "web-1", "--serve", "p/e")
	if code != 0 || !strings.HasPrefix(out, "od_") {
		t.Fatalf("create agent: code=%d out=%q err=%q", code, out, errs)
	}
	code, out, errs = run("list")
	if code != 0 || strings.Contains(out, plain) || !strings.Contains(out, "alice") || !strings.Contains(out, "p/e") {
		t.Errorf("list: code=%d out=%q err=%q", code, out, errs)
	}
	code, out, _ = run("list", "--output", "json")
	var rows []map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &rows) != nil || len(rows) != 2 || strings.Contains(out, plain) || strings.Contains(out, "hash") {
		t.Errorf("list json: code=%d out=%q", code, out)
	}
	for _, args := range [][]string{
		{"create", "--kind", "agent", "--name", "web-2"},
		{"create", "--kind", "user", "--name", "bob", "--serve", "p/e"},
		{"create", "--kind", "agent", "--name", "web-2", "--serve", "p/nope"},
		{"create", "--kind", "agent", "--name", "web-2", "--serve", "p"},
		{"create", "--kind", "publisher", "--name", "nope"},
		{"create", "--kind", "robot", "--name", "x"},
		{"create", "--kind", "user"},
		{"create", "--kind", "user", "--name", "automation"},
		{"create", "--kind", "user", "--name", "registry"},
		{"revoke"},
		{"revoke", "abc"},
		{"list", "--output", "xml"},
	} {
		if code, _, errs := run(args...); code != 2 || errs == "" {
			t.Errorf("%v: code=%d err=%q", args, code, errs)
		}
	}
	if code, _, errs := run("create", "--kind", "publisher", "--name", "p"); code != 0 {
		t.Errorf("publisher: code=%d err=%q", code, errs)
	}
	if code, _, errs := run("revoke", "99"); code != 1 || !strings.Contains(errs, "99") {
		t.Errorf("revoke unknown: code=%d err=%q", code, errs)
	}
	if code, out, errs := run("revoke", "1"); code != 0 {
		t.Errorf("revoke: code=%d out=%q err=%q", code, out, errs)
	}
	if _, out, _ := run("list"); !strings.Contains(out, "alice") {
		t.Errorf("revoked token still listed with its row: %q", out)
	}
}

// TestReservedTokenNames: automation and registry are refused as the name
// of a token of every kind, also as a publisher of a product of that name.
func TestReservedTokenNames(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "server.yaml")
	body := "tls: off\npaths:\n  data: " + filepath.Join(dir, "data") +
		"\nproducts:\n  automation:\n    environments:\n      e: {}\n  registry:\n    environments:\n      e: {}\n"
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, why string }{
		{"automation", "plans and deployments of automation carry it"},
		{"registry", "the audit log names the releases taken from the registry by it"},
	} {
		for _, args := range [][]string{
			{"--kind", "user"},
			{"--kind", "publisher"},
			{"--kind", "agent", "--serve", c.name + "/e"},
		} {
			var out, errb bytes.Buffer
			full := append([]string{"server", "token", "create", "--name", c.name, "-c", cfg}, args...)
			code := Execute(full, strings.NewReader(""), &out, &errb)
			want := "onedeploy: --name \"" + c.name + "\" is reserved: " + c.why + "\n"
			if code != 2 || out.Len() != 0 || errb.String() != want {
				t.Errorf("%v: code %d, out %q, err %q", args, code, out.String(), errb.String())
			}
		}
	}
}
