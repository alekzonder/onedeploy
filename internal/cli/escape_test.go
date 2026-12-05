package cli

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
)

func TestSafe(t *testing.T) {
	cases := map[string]string{
		"plain text, ünïcode":      "plain text, ünïcode",
		"a\x1b[2Jb":                `a\x1b[2Jb`,
		"line\rover":               `line\rover`,
		"tab\tnew\nline":           `tab\tnew\nline`,
		"del\x7f c1\u0085 nul\x00": `del\x7f c1\u0085 nul\x00`,
		"bad \xff byte":            `bad \xff byte`,
	}
	for in, want := range cases {
		if got := safe(in); got != want {
			t.Errorf("safe(%q) = %q, want %q", in, got, want)
		}
	}
	if got := safeText("one\x1b]0;title\x07\ntwo\n"); got != "one\\x1b]0;title\\x07\ntwo\n" {
		t.Errorf("safeText = %q", got)
	}
}

// noControl fails when the output holds a control character other than a
// line break.
func noControl(t *testing.T, what, out string) {
	t.Helper()
	for _, r := range out {
		if r != '\n' && (r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0)) {
			t.Errorf("%s: control character %q in output:\n%q", what, r, out)
			return
		}
	}
}

func TestCLIEscapesWhatTheServerSends(t *testing.T) {
	e := newCLIEnv(t)
	e.agent("host-a", map[string]string{"role": "web", "host": "a"})
	e.run.warnings = map[string][]string{"host-a/dev": {"evil\x1b[2J\rwarning"}}
	e.run.checkError = map[string]string{"host-a/probe": "gone\x1b[2J\rdetail"}
	code, out, _ := e.exec(planTarget, "plan", "crafter", "testing", "-f", "-")
	noControl(t, "plan", out)
	if code != 1 || !strings.Contains(out, `warning: service dev on host-a: evil\x1b[2J\rwarning`) ||
		!strings.Contains(out, `service probe on host-a: gone\x1b[2J\rdetail`) {
		t.Errorf("plan: %d\n%s", code, out)
	}

	doc, err := os.ReadFile("../../examples/release.yaml")
	if err != nil {
		t.Fatal(err)
	}
	evil := strings.Replace(string(doc), `subject: "fix login redirect"`, `subject: "\e[2Jfix\r\tlogin\nredirect"`, 1)
	if code, _, errs := e.exec(evil, "release", "push", "-f", "-"); code != 0 {
		t.Fatalf("push: %d %s", code, errs)
	}
	code, out, _ = e.exec("", "releases", "crafter")
	noControl(t, "releases", out)
	if lines := strings.Split(strings.TrimSpace(out), "\n"); code != 0 || len(lines) != 2 ||
		!strings.HasSuffix(lines[1], `\x1b[2Jfix\r\tlogin\nredirect`) {
		t.Errorf("releases: %d\n%s", code, out)
	}
	code, out, _ = e.exec("", "release", "show", "crafter", "1", "--document")
	noControl(t, "release show", strings.ReplaceAll(out, "\t", " "))
	if code != 0 || !strings.Contains(out, `subject      \x1b[2Jfix\r\tlogin\nredirect`) {
		t.Errorf("release show: %d\n%s", code, out)
	}

	e.revision(devAt14)
	if err := e.st.ReplaceAgentServices("host-a", []api.ServiceStatus{{Product: "crafter", Environment: "testing",
		Service: "dev", Module: "docker", Released: ptr(serviceOf(t, devAt14, "dev")), StatusError: "docker\x1b[2J\rdown",
		At: time.Now().UTC()}}); err != nil {
		t.Fatal(err)
	}
	code, out, _ = e.exec("", "status", "crafter", "testing")
	noControl(t, "status", out)
	if code != 0 || !strings.Contains(out, `status unknown: docker\x1b[2J\rdown`) {
		t.Errorf("status: %d\n%s", code, out)
	}
}

func ptr[T any](v T) *T { return &v }

func TestCLIEscapesTheServersErrors(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"\u001b[2Jno such plan\r"}`))
	}))
	t.Cleanup(ts.Close)
	t.Setenv("ONEDEPLOY_SERVER", ts.URL)
	t.Setenv("ONEDEPLOY_TOKEN", "od_test")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	var out, errb bytes.Buffer
	code := Execute([]string{"plans", "show", "1"}, strings.NewReader(""), &out, &errb)
	noControl(t, "error", errb.String())
	if code != 1 || errb.String() != "onedeploy: \\x1b[2Jno such plan\\r\n" {
		t.Errorf("code=%d err=%q", code, errb.String())
	}
}

func TestPlainHTTPWarning(t *testing.T) {
	cases := map[string]string{
		"http://127.0.0.1:8443":        "",
		"http://localhost:8443":        "",
		"http://[::1]:8443":            "",
		"https://deploy.example.org":   "",
		"http://deploy.example.org:80": "warning: the token is sent without TLS to deploy.example.org",
		"http://10.0.0.5":              "warning: the token is sent without TLS to 10.0.0.5",
	}
	for server, want := range cases {
		if got := plainHTTPWarning(server); got != want {
			t.Errorf("%s: %q, want %q", server, got, want)
		}
	}
}

func TestCLIClientFilePermissions(t *testing.T) {
	e := newCLIEnv(t)
	t.Setenv("ONEDEPLOY_TOKEN", "")
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	dir := filepath.Join(xdg, "onedeploy")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "client.yaml")
	if err := os.WriteFile(cfg, []byte("token: "+e.token+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errs := e.exec("", "plans")
	if code != 0 || !strings.Contains(errs, cfg) || !strings.Contains(errs, "chmod 600") || strings.Contains(errs, e.token) {
		t.Errorf("token in a readable file: %d %q", code, errs)
	}
	tok := filepath.Join(dir, "token")
	if err := os.WriteFile(tok, []byte(e.token), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg, []byte("token_file: token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, errs = e.exec("", "plans")
	if code != 0 || !strings.Contains(errs, tok) || !strings.Contains(errs, "chmod 600") || strings.Contains(errs, cfg+" ") {
		t.Errorf("readable token file: %d %q", code, errs)
	}
	if err := os.Chmod(tok, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, errs = e.exec("", "plans"); code != 0 || errs != "" {
		t.Errorf("private files: %d %q", code, errs)
	}
}

func TestCLIClientFileNotReadWhenNotNeeded(t *testing.T) {
	e := newCLIEnv(t)
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	if err := os.MkdirAll(filepath.Join(xdg, "onedeploy"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(xdg, "onedeploy", "client.yaml"), []byte("not: [valid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, errs := e.exec("", "plans"); code != 0 || out != "no plans\n" {
		t.Errorf("code=%d out=%q err=%q", code, out, errs)
	}
}

func TestCLIListingArguments(t *testing.T) {
	e := newCLIEnv(t)
	for _, args := range [][]string{
		{"history", "crafter", "testing", "--service", "Bad_name"},
		{"history", "crafter", "testing", "--limit", "1001"},
		{"plans", "--limit", "0"},
		{"releases", "crafter", "--limit", "5000"},
		{"release", "show", "crafter", "-1"},
	} {
		if code, _, errs := e.exec("", args...); code != 2 {
			t.Errorf("%v: code=%d err=%q", args, code, errs)
		}
	}
	doc, err := os.ReadFile("../../examples/release.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if code, _, errs := e.exec(string(doc), "release", "push", "-f", "-"); code != 0 {
		t.Fatalf("push: %d %s", code, errs)
	}
	if code, out, errs := e.exec("", "release", "show", "crafter", "+1"); code != 0 || !strings.HasPrefix(out, "release 1 of crafter") {
		t.Errorf("+1: %d %q %q", code, out, errs)
	}
}
