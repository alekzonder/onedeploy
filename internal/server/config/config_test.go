package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "server.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadExample(t *testing.T) {
	c, err := Load("../../../examples/server.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != "0.0.0.0:8443" || c.TLS.Off || c.TLS.Cert == "" || c.AgentTimeout != 90*time.Second ||
		c.StepTimeout != 15*time.Minute || c.CheckTimeout != 2*time.Minute {
		t.Errorf("config: %+v", c)
	}
	if !c.HasEnvironment("crafter", "production") || c.HasEnvironment("crafter", "nope") || c.HasEnvironment("x", "testing") {
		t.Error("HasEnvironment")
	}
	if e := c.Products["crafter"].Environments["production"]; e.Deploy != "approve" || e.After != "testing" {
		t.Errorf("production: %+v", e)
	}
}

func TestDefaults(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	c, err := Load(write(t, "tls: off\nproducts:\n  p:\n    environments:\n      e: {}\n"))
	if err != nil {
		t.Fatal(err)
	}
	wantData, wantPath := "/var/lib/onedeploy", "/etc/onedeploy/server.yaml"
	if os.Geteuid() != 0 {
		wantData = filepath.Join(home, ".local", "state", "onedeploy")
		wantPath = filepath.Join(home, ".config", "onedeploy", "server.yaml")
	}
	if c.Listen != "127.0.0.1:8443" || !c.TLS.Off || c.Paths.Data != wantData || c.Log != (Log{Level: "info", Format: "text"}) ||
		c.AgentTimeout != 90*time.Second || c.StepTimeout != 15*time.Minute || c.CheckTimeout != 2*time.Minute {
		t.Errorf("defaults: %+v", c)
	}
	if c.Products["p"].Environments["e"].Deploy != "approve" {
		t.Errorf("deploy default: %+v", c.Products)
	}
	if DefaultPath() != wantPath {
		t.Errorf("DefaultPath = %q", DefaultPath())
	}
}

func TestRelativePathsAndRawKeys(t *testing.T) {
	p := write(t, `tls:
  cert: tls/c.pem
  key: /abs/k.pem
paths: {data: data}
log: {dir: logs}
notify: {anything: [1, 2]}
products:
  p:
    release: {ref: registry.example.org/p/onedeploy-release, username: pull, password_file: registry.password, ca_file: ca.pem}
    environments: {e: {}}
`)
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(p)
	if c.TLS.Cert != filepath.Join(dir, "tls/c.pem") || c.TLS.Key != "/abs/k.pem" ||
		c.Paths.Data != filepath.Join(dir, "data") || c.Log.Dir != filepath.Join(dir, "logs") {
		t.Errorf("paths: %+v", c)
	}
	if c.Notify == nil {
		t.Error("raw keys lost")
	}
	if r := c.Products["p"].Release; r.PasswordFile != filepath.Join(dir, "registry.password") || r.CAFile != filepath.Join(dir, "ca.pem") {
		t.Errorf("release paths: %+v", r)
	}
}

func TestLoadAllowsNoProducts(t *testing.T) {
	if _, err := Load(write(t, "tls: off\n")); err != nil {
		t.Error(err)
	}
}

func TestLoadRejects(t *testing.T) {
	const prod = "products:\n  p:\n    environments:\n"
	tests := []struct{ name, body, want string }{
		{"unknown key", "tls: off\nlistn: x\n", `line 2: unknown key "listn"`},
		{"unknown key in tls", "tls: {cert: a, key: b, ca: c}\n", `unknown key "ca"`},
		{"no tls", "listen: x\n", "tls must be given as off or with cert and key"},
		{"tls cert only", "tls: {cert: a}\n", "tls must be given as off or with cert and key"},
		{"tls other scalar", "tls: on\n", "tls must be given as off or with cert and key"},
		{"two documents", "tls: off\n---\ntls: off\n", "more than one YAML document"},
		{"empty", "", "empty"},
		{"product name", "tls: off\nproducts:\n  A:\n    environments: {e: {}}\n", `product name "A"`},
		{"environment name", "tls: off\n" + prod + "      E_1: {}\n", `environment name "E_1"`},
		{"no environments", "tls: off\nproducts:\n  p: {}\n", "at least one environment"},
		{"deploy", "tls: off\n" + prod + "      e: {deploy: maybe}\n", `deploy "maybe"`},
		{"after missing", "tls: off\n" + prod + "      e: {after: x}\n", `after "x"`},
		{"after itself", "tls: off\n" + prod + "      e: {after: e}\n", "itself"},
		{"after cycle", "tls: off\n" + prod + "      a: {after: b}\n      b: {after: a}\n", "cycle"},
		{"bad duration", "tls: off\nagent_timeout: soon\n", `agent_timeout "soon"`},
		{"zero duration", "tls: off\nstep_timeout: 0s\n", `step_timeout "0s"`},
		{"negative duration", "tls: off\ncheck_timeout: -1m\n", `check_timeout "-1m"`},
		{"log level", "tls: off\nlog: {level: loud}\n", `log.level "loud"`},
		{"log format", "tls: off\nlog: {format: xml}\n", `log.format "xml"`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(write(t, tc.body))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "config.") || strings.Contains(err.Error(), "rawConfig") {
				t.Errorf("Go type leaked: %v", err)
			}
		})
	}
}

func TestLoadMissingFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "nope.yaml")
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), p) {
		t.Errorf("err = %v, want the path", err)
	}
}

func TestLoadDurations(t *testing.T) {
	c, err := Load(write(t, "tls: off\nagent_timeout: 5s\nstep_timeout: 1h30m\ncheck_timeout: 250ms\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.AgentTimeout != 5*time.Second || c.StepTimeout != 90*time.Minute || c.CheckTimeout != 250*time.Millisecond {
		t.Errorf("durations: %v %v %v", c.AgentTimeout, c.StepTimeout, c.CheckTimeout)
	}
}

// TestErrorsCarryTheLineOfTheFile puts the offending key deep in the file:
// the line must be the file's, and no yaml library or Go type text may leak.
func TestErrorsCarryTheLineOfTheFile(t *testing.T) {
	tests := []struct{ name, body, want string }{
		{"top level", "# c\n\n\ntls: off\n\nlistn: x\n", `line 6: unknown key "listn"`},
		{"tls", "# c\n\nlisten: x\ntls:\n  cert: a\n  ca: c\n  key: b\n", `line 6: unknown key "ca"`},
		{"log", "# c\n\n\ntls: off\nlog:\n  level: info\n  colour: x\n", `line 7: unknown key "colour"`},
		{"paths", "# c\n\n\ntls: off\npaths:\n  data: x\n  tmp: y\n", `line 7: unknown key "tmp"`},
		{"product", "# c\n\ntls: off\nproducts:\n  p:\n    environments: {e: {}}\n    colour: x\n", `line 7: unknown key "colour"`},
		{"environment", "# c\n\ntls: off\nproducts:\n  p:\n    environments:\n      e:\n        deploy: auto\n        when: x\n", `line 9: unknown key "when"`},
		{"notify not a mapping", "# c\n\ntls: off\nnotify: 5\n", "line 4:"},
		{"secrets not a mapping", "# c\n\ntls: off\nsecrets: [a]\n", "line 4:"},
		{"release not a mapping", "# c\n\ntls: off\nproducts:\n  p:\n    release: 5\n    environments: {e: {}}\n", "line 6:"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := write(t, tc.body)
			_, err := Load(p)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			msg := strings.TrimPrefix(err.Error(), p+": ")
			for _, bad := range []string{"unmarshal errors", "yaml: ", "map[", "!!", "config.", "rawConfig", "interface {}"} {
				if strings.Contains(msg, bad) {
					t.Errorf("%q leaked: %v", bad, err)
				}
			}
		})
	}
}

func TestSecretsSection(t *testing.T) {
	c, err := Load(write(t, "tls: off\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Secrets.Provider != "" || c.Secrets.Path != "onedeploy/{product}/{environment}/{service}/{name}" ||
		c.Secrets.Interval != time.Minute {
		t.Errorf("no section: %+v", c.Secrets)
	}
	p := write(t, `tls: off
secrets:
  provider: openbao
  interval: 30s
  params:
    addr: https://bao.example.org:8200
    token_file: openbao.token
    mount: secret
    ca_file: /etc/ssl/bao.pem
    path: "apps/{product}/{environment}/{service}/{name}"
`)
	c, err = Load(p)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(p)
	s := c.Secrets
	if s.Provider != "openbao" || s.Interval != 30*time.Second || s.Path != "apps/{product}/{environment}/{service}/{name}" ||
		s.Params["addr"] != "https://bao.example.org:8200" || s.Params["token_file"] != filepath.Join(dir, "openbao.token") ||
		s.Params["mount"] != "secret" || s.Params["ca_file"] != "/etc/ssl/bao.pem" || s.Params["path"] != nil {
		t.Errorf("section: %+v", s)
	}
}

func TestSecretsSectionRejects(t *testing.T) {
	const head = "tls: off\nsecrets:\n"
	const params = "  params: { addr: https://x, token_file: t }\n"
	for _, tc := range []struct{ name, body, want string }{
		{"unknown key", head + "  provider: openbao\n" + params + "  colour: red\n", `line 5: unknown key "colour"`},
		{"no provider", head + params, "secrets.provider is required"},
		{"unknown provider", head + "  provider: vault\n" + params, `secrets.provider "vault": unknown provider`},
		{"bad interval", head + "  provider: openbao\n  interval: soon\n" + params, `secrets.interval "soon"`},
		{"unknown param", head + "  provider: openbao\n  params: { addr: https://x, token_file: t, colour: red }\n", `secrets.params: unknown key "colour"`},
		{"no addr", head + "  provider: openbao\n  params: { token_file: t }\n", "secrets.params: addr is required"},
		{"bad path", head + "  provider: openbao\n  params: { addr: https://x, token_file: t, path: \"a/{name}/{nope}\" }\n", `secrets.params: path`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(write(t, tc.body))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestSecretsTokenWarning(t *testing.T) {
	dir := t.TempDir()
	tok := filepath.Join(dir, "openbao.token")
	if err := os.WriteFile(tok, []byte("t\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "server.yaml")
	body := "tls: off\nsecrets:\n  provider: openbao\n  params: { addr: https://x, token_file: openbao.token }\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if w := c.Warnings(); len(w) != 1 || !strings.Contains(w[0], tok) || !strings.Contains(w[0], "chmod 600") {
		t.Errorf("warnings %q", w)
	}
	if err := os.Chmod(tok, 0o600); err != nil {
		t.Fatal(err)
	}
	if w := c.Warnings(); len(w) != 0 {
		t.Errorf("warnings %q", w)
	}
}

func TestSecretsPlainHTTPWarning(t *testing.T) {
	for addr, warn := range map[string]bool{"http://bao.example.org:8200": true, "https://bao.example.org:8200": false,
		"http://127.0.0.1:8200": false, "http://localhost:8200": false} {
		c, err := Load(write(t, "tls: off\nsecrets:\n  provider: openbao\n  params: { addr: \""+addr+"\", token_file: t }\n"))
		if err != nil {
			t.Fatal(err)
		}
		w := c.Warnings()
		if got := len(w) == 1 && strings.Contains(w[0], "without TLS to bao.example.org; use https://"); got != warn || (!warn && len(w) != 0) {
			t.Errorf("%s: warnings %q", addr, w)
		}
	}
}

func TestReleaseSection(t *testing.T) {
	c, err := Load(write(t, "tls: off\nproducts:\n  p:\n    environments: {e: {}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if r := c.Products["p"].Release; r != (Release{}) {
		t.Errorf("no section: %+v", r)
	}
	c, err = Load(write(t, "tls: off\nproducts:\n  p:\n    release: {ref: 127.0.0.1:5000/p/release}\n    environments: {e: {}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if r := c.Products["p"].Release; r.Ref != "127.0.0.1:5000/p/release" || r.Interval != DefaultReleaseInterval || r.Username != "" {
		t.Errorf("section: %+v", r)
	}
	c, err = Load(write(t, "tls: off\nproducts:\n  p:\n    release: {ref: r.example.org/p/release, interval: 5s, username: u, password_file: /pw}\n    environments: {e: {}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if r := c.Products["p"].Release; r.Interval != 5*time.Second || r.Username != "u" || r.PasswordFile != "/pw" {
		t.Errorf("section: %+v", r)
	}
}

func TestReleaseSectionRejects(t *testing.T) {
	const head = "tls: off\nproducts:\n  p:\n    environments: {e: {}}\n    release:\n"
	for _, tc := range []struct{ name, body, want string }{
		{"unknown key", head + "      ref: r.example.org/p/r\n      colour: red\n", `line 7: unknown key "colour"`},
		{"no ref", head + "      interval: 30s\n", "product \"p\": release.ref is required"},
		{"scheme", head + "      ref: https://r.example.org/p/r\n", "without a scheme"},
		{"tag", head + "      ref: r.example.org/p/r:latest\n", "without a tag"},
		{"digest", head + "      ref: r.example.org/p/r@sha256:00\n", "without a digest"},
		{"no path", head + "      ref: r.example.org\n", "must be host[:port]/path"},
		{"bad interval", head + "      ref: r.example.org/p/r\n      interval: soon\n", `release.interval "soon"`},
		{"short interval", head + "      ref: r.example.org/p/r\n      interval: 1s\n", `release.interval "1s": must be at least 5s`},
		{"username alone", head + "      ref: r.example.org/p/r\n      username: u\n", "release.username and release.password_file go together"},
		{"password alone", head + "      ref: r.example.org/p/r\n      password_file: pw\n", "release.username and release.password_file go together"},
		{"ca_file with http", head + "      ref: 127.0.0.1:5000/p/r\n      ca_file: ca.pem\n", "release.ca_file is only for https"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(write(t, tc.body))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestReleasePasswordWarning(t *testing.T) {
	dir := t.TempDir()
	pw := filepath.Join(dir, "registry.password")
	if err := os.WriteFile(pw, []byte("s3cret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "server.yaml")
	body := "tls: off\nproducts:\n  p:\n    environments: {e: {}}\n    release: {ref: r.example.org/p/r, username: u, password_file: registry.password}\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if w := c.Warnings(); len(w) != 1 || !strings.Contains(w[0], pw) || !strings.Contains(w[0], "password") || !strings.Contains(w[0], "chmod 600") {
		t.Errorf("warnings %q", w)
	}
	if err := os.Chmod(pw, 0o600); err != nil {
		t.Fatal(err)
	}
	if w := c.Warnings(); len(w) != 0 {
		t.Errorf("warnings %q", w)
	}
}
