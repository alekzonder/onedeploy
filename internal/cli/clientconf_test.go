package cli

import (
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// clientFile writes client.yaml (and the extra files, relative to it) into
// a fresh XDG_CONFIG_HOME and returns its path.
func writeClientFile(t *testing.T, content string, mode os.FileMode, extra map[string]string) string {
	t.Helper()
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	dir := filepath.Join(xdg, "onedeploy")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, data := range extra {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p := filepath.Join(dir, "client.yaml")
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCLICAFileFromTheClientFile(t *testing.T) {
	e := newCLIEnvWith(t, true)
	ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: e.ts.Certificate().Raw}))
	writeClientFile(t, "ca_file: ca.pem\n", 0o600, map[string]string{"ca.pem": ca})
	if code, out, errs := e.exec("", "plans"); code != 0 || out != "no plans\n" || errs != "" {
		t.Errorf("ca_file from the file: code=%d out=%q err=%q", code, out, errs)
	}
	// Without the CA the certificate is not trusted: the file was what made it work.
	writeClientFile(t, "server: "+e.url+"\n", 0o600, nil)
	if code, _, errs := e.exec("", "plans"); code != 1 || !strings.Contains(errs, "certificate") {
		t.Errorf("without the CA: code=%d err=%q", code, errs)
	}
}

func TestCLIBrokenClientFileWhenOnlyTheCAIsMissing(t *testing.T) {
	e := newCLIEnv(t)
	p := writeClientFile(t, "not: [valid\n", 0o600, nil)
	code, out, errs := e.exec("", "plans")
	if code != 0 || out != "no plans\n" || !strings.HasPrefix(errs, "onedeploy: warning: "+p+": ") ||
		!strings.HasSuffix(errs, "; ca_file is not read from it\n") || strings.Count(errs, "\n") != 1 {
		t.Errorf("code=%d out=%q err=%q", code, out, errs)
	}
	// The token is needed from the file: the same file is an error.
	t.Setenv("ONEDEPLOY_TOKEN", "")
	if code, _, errs = e.exec("", "plans"); code != 2 || !strings.Contains(errs, p) {
		t.Errorf("token needed: code=%d err=%q", code, errs)
	}
}

func TestCLITokenFileReadOnlyWhenTheTokenComesFromIt(t *testing.T) {
	e := newCLIEnv(t)
	// The token comes from the environment: a missing token_file and a
	// readable file are not the token used.
	writeClientFile(t, "token_file: missing\n", 0o644, nil)
	if code, _, errs := e.exec("", "plans"); code != 0 || errs != "" {
		t.Errorf("token_file not needed: code=%d err=%q", code, errs)
	}
	writeClientFile(t, "token: od_other\n", 0o644, nil)
	if code, _, errs := e.exec("", "plans"); code != 0 || errs != "" {
		t.Errorf("token of the file not used: code=%d err=%q", code, errs)
	}
}

func TestSafeEscapesBidiAndInvisible(t *testing.T) {
	for _, r := range []rune{0x061c, 0x200b, 0x200e, 0x200f, 0x202a, 0x202e, 0x2028, 0x2029, 0x2060, 0x2066, 0x2069, 0xfeff} {
		in := "a" + string(r) + "b"
		if got, want := safe(in), fmt.Sprintf(`a\u%04xb`, r); got != want {
			t.Errorf("safe(%q) = %q, want %q", in, got, want)
		}
		if got := safeText(in); got != fmt.Sprintf(`a\u%04xb`, r) {
			t.Errorf("safeText(%q) = %q", in, got)
		}
	}
	if got := safe("é – ok"); got != "é – ok" {
		t.Errorf("printable text changed: %q", got)
	}
}

func TestLocalhostIsLoopback(t *testing.T) {
	for _, s := range []string{"http://LOCALHOST:8443", "http://localhost.:8443", "http://LocalHost./", "http://127.1.2.3"} {
		if w := plainHTTPWarning(s); w != "" {
			t.Errorf("%s: %q", s, w)
		}
	}
	if w := plainHTTPWarning("http://localhost.example.org"); w == "" {
		t.Error("localhost.example.org counted as loopback")
	}
}

type evilStringer struct{}

func (evilStringer) String() string { return "str\x1b[2J" }

type evilName string

type evilStruct struct{ A string }

func TestOutfEscapesEveryKind(t *testing.T) {
	cases := []struct {
		format string
		arg    any
		want   string
	}{
		{"%s", "s\x1b", `s\x1b`},
		{"%s", evilName("n\r"), `n\r`},
		{"%v", errors.New("e\x1b"), `e\x1b`},
		{"%s", evilStringer{}, `str\x1b[2J`},
		{"%v", []string{"a\x1b", "b\r"}, `[a\x1b b\r]`},
		{"%s", strings.Join([]string{"x\x1b"}, ""), `x\x1b`},
		{"%v", evilStruct{A: "c\x1b"}, `{c\x1b}`},
		{"%v", map[string]string{"k": "v\x1b"}, `map[k:v\x1b]`},
		{"%v", []any{"d\x1b", 1}, `[d\x1b 1]`},
		{"%d", 42, "42"},
		{"%5.1f", 2.5, "  2.5"},
		{"%t", true, "true"},
		{"%v", nil, "<nil>"},
	}
	for _, c := range cases {
		var b strings.Builder
		outf(&b, c.format, c.arg)
		if b.String() != c.want {
			t.Errorf("outf(%q, %#v) = %q, want %q", c.format, c.arg, b.String(), c.want)
		}
	}
}

func TestCLIPlainHTTPWarningOnce(t *testing.T) {
	newCLIEnv(t)
	t.Setenv("ONEDEPLOY_SERVER", "http://0.0.0.0:1") // not loopback by its address; nothing listens there
	var out, errb strings.Builder
	code := Execute([]string{"plans"}, strings.NewReader(""), &out, &errb)
	const w = "onedeploy: warning: the token is sent without TLS to 0.0.0.0\n"
	if code != 1 || out.String() != "" || strings.Count(errb.String(), w) != 1 || !strings.HasPrefix(errb.String(), w) {
		t.Errorf("code=%d out=%q err=%q", code, out.String(), errb.String())
	}
}
