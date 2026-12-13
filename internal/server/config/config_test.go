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

func TestExampleServerConfig(t *testing.T) {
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
	// The sections of automation: notifications, secrets, the registry.
	if n := c.Notify; !n.Enabled || n.Command != "onenotify" || len(n.Tags) != 1 || len(n.On) != len(NotifyKinds) {
		t.Errorf("notify: %+v", n)
	}
	if s := c.Secrets; s.Provider != "openbao" || s.Interval != time.Minute || s.Params["addr"] != "https://openbao.example.org:8200" ||
		s.Params["token_file"] != "/etc/onedeploy/openbao.token" {
		t.Errorf("secrets: %+v", s)
	}
	if p := c.Products["crafter"]; p.Release != ReleaseAuto {
		t.Errorf("release: %q", p.Release)
	}
	want := Registry{Description: "registry.example.internal/crafter/deploy-config", Interval: 30 * time.Second,
		Wait: 10 * time.Minute, Username: "crafter-pull", PasswordFile: "/etc/onedeploy/crafter-registry.password"}
	if r := c.Products["crafter"].Registry; r != want {
		t.Errorf("registry: %+v, want %+v", r, want)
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
	if c.Listen != "127.0.0.1:8443" || !c.TLS.Off || c.Paths.Data != wantData || c.Log != (Log{Level: "info", Format: "text", MaxAge: 90 * 24 * time.Hour}) ||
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

func TestRelativePaths(t *testing.T) {
	p := write(t, `tls:
  cert: tls/c.pem
  key: /abs/k.pem
paths: {data: data}
log: {dir: logs}
notify: {enabled: true, config: notify/onenotify.yaml}
products:
  p:
    registry: {description: registry.example.org/p/deploy-config, username: pull, password_file: registry.password, ca_file: ca.pem}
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
	if c.Notify.Config != filepath.Join(dir, "notify/onenotify.yaml") {
		t.Errorf("notify.config: %+v", c.Notify)
	}
	if r := c.Products["p"].Registry; r.PasswordFile != filepath.Join(dir, "registry.password") || r.CAFile != filepath.Join(dir, "ca.pem") {
		t.Errorf("registry paths: %+v", r)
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
		{"registry not a mapping", "# c\n\ntls: off\nproducts:\n  p:\n    registry: 5\n    environments: {e: {}}\n", "line 6:"},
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

func TestReleaseModeDefaultsToApprove(t *testing.T) {
	c, err := Load(write(t, "tls: off\nproducts:\n  p:\n    environments: {e: {}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if p := c.Products["p"]; p.Release != ReleaseApprove || p.Registry != (Registry{}) {
		t.Errorf("no keys: %+v", p)
	}
	c, err = Load(write(t, "tls: off\nproducts:\n  p:\n    release: approve\n    registry: {description: r.example.org/p/d}\n    environments: {e: {}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if p := c.Products["p"]; p.Release != ReleaseApprove {
		t.Errorf("approve: %+v", p)
	}
	c, err = Load(write(t, "tls: off\nproducts:\n  p:\n    release: auto\n    registry: {description: r.example.org/p/d}\n    environments: {e: {}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if p := c.Products["p"]; p.Release != ReleaseAuto {
		t.Errorf("auto: %+v", p)
	}
	// A null value is the key absent.
	for _, null := range []string{"", " ~", " null", " Null", " NULL"} {
		c, err = Load(write(t, "tls: off\nproducts:\n  p:\n    release:"+null+"\n    environments: {e: {}}\n"))
		if err != nil {
			t.Fatalf("release:%s: %v", null, err)
		}
		if p := c.Products["p"]; p.Release != ReleaseApprove {
			t.Errorf("release:%s: %+v", null, p)
		}
	}
	if _, err = Load(write(t, "tls: off\nproducts:\n  p:\n    release: \"~\"\n    environments: {e: {}}\n")); err == nil {
		t.Error(`release: "~" (a string) is taken`)
	}
}

func TestRegistryDefaults(t *testing.T) {
	c, err := Load(write(t, "tls: off\nproducts:\n  p:\n    registry: {description: 127.0.0.1:5000/p/deploy-config}\n    environments: {e: {}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := Registry{Description: "127.0.0.1:5000/p/deploy-config", Interval: DefaultRegistryInterval, Wait: DefaultRegistryWait}
	if r := c.Products["p"].Registry; r != want {
		t.Errorf("defaults: %+v, want %+v", r, want)
	}
	c, err = Load(write(t, "tls: off\nproducts:\n  p:\n    registry: {description: r.example.org/p/d, interval: 5s, wait: 5s, username: u, password_file: /pw}\n    environments: {e: {}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	want = Registry{Description: "r.example.org/p/d", Interval: 5 * time.Second, Wait: 5 * time.Second, Username: "u", PasswordFile: "/pw"}
	if r := c.Products["p"].Registry; r != want {
		t.Errorf("the least values: %+v, want %+v", r, want)
	}
}

func TestRegistrySectionErrors(t *testing.T) {
	const head = "tls: off\nproducts:\n  crafter:\n    environments: {e: {}}\n"
	const reg = head + "    registry:\n"
	const pre = `product "crafter": `
	for _, tc := range []struct{ name, body, want string }{
		{"release value", head + "    release: sometimes\n", pre + `release "sometimes": must be auto or approve`},
		{"release mapping", head + "    release: {ref: r.example.org/p/r}\n",
			pre + "release must be auto or approve; the registry is described by the registry section"},
		{"auto without registry", head + "    release: auto\n",
			pre + `release: auto needs the registry section: without it releases come only by "onedeploy release push"`},
		{"no description", reg + "      interval: 30s\n", pre + "registry.description is required"},
		{"scheme", reg + "      description: https://r.example.org/p/d\n",
			pre + `registry.description ref "https://r.example.org/p/d": must be host[:port]/path, such as registry.example.org/crafter/api, without a scheme`},
		{"tag", reg + "      description: r.example.org/p/d:latest\n",
			pre + `registry.description ref "r.example.org/p/d:latest": must be host[:port]/path, such as registry.example.org/crafter/api, without a tag: the master reads the tag latest`},
		{"bad interval", reg + "      description: r.example.org/p/d\n      interval: soon\n",
			pre + `registry.interval "soon": must be a duration such as 30s or 15m`},
		{"short interval", reg + "      description: r.example.org/p/d\n      interval: 1s\n", pre + `registry.interval "1s": must be at least 5s`},
		{"zero wait", reg + "      description: r.example.org/p/d\n      wait: 0s\n", pre + `registry.wait "0s": must be at least 5s`},
		{"short wait", reg + "      description: r.example.org/p/d\n      wait: 4s\n", pre + `registry.wait "4s": must be at least 5s`},
		{"username alone", reg + "      description: r.example.org/p/d\n      username: u\n",
			pre + "registry.username and registry.password_file go together: give both or neither"},
		{"password alone", reg + "      description: r.example.org/p/d\n      password_file: pw\n",
			pre + "registry.username and registry.password_file go together: give both or neither"},
		{"ca_file with http", reg + "      description: 127.0.0.1:5000/p/d\n      ca_file: ca.pem\n",
			pre + "registry.ca_file is only for https; 127.0.0.1:5000/p/d is on a loopback host, reached by http"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := write(t, tc.body)
			_, err := Load(path)
			if err == nil || err.Error() != path+": "+tc.want {
				t.Fatalf("err = %v,\nwant %s: %s", err, path, tc.want)
			}
		})
	}
	if _, err := Load(write(t, reg+"      description: r.example.org/p/d\n      colour: red\n")); err == nil ||
		!strings.Contains(err.Error(), `line 7: unknown key "colour"`) {
		t.Errorf("unknown key: %v", err)
	}
}

func TestRegistryPasswordWarning(t *testing.T) {
	dir := t.TempDir()
	pw := filepath.Join(dir, "registry.password")
	if err := os.WriteFile(pw, []byte("s3cret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "server.yaml")
	body := "tls: off\nproducts:\n  p:\n    environments: {e: {}}\n    registry: {description: r.example.org/p/d, username: u, password_file: registry.password}\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if w := c.Warnings(); len(w) != 1 || !strings.HasPrefix(w[0], "product p: registry.password_file "+pw) || !strings.Contains(w[0], "chmod 600") {
		t.Errorf("warnings %q", w)
	}
	if err := os.Chmod(pw, 0o600); err != nil {
		t.Fatal(err)
	}
	if w := c.Warnings(); len(w) != 0 {
		t.Errorf("warnings %q", w)
	}
}

// TestNotifySection: notify is off without the section; enabled, the
// command defaults to onenotify and on to every kind; an unknown kind,
// an empty tag or channel and an unknown key are errors that name them.
func TestNotifySection(t *testing.T) {
	c, err := Load(write(t, "tls: off\n"))
	if err != nil || c.Notify.Enabled {
		t.Fatalf("%+v %v", c.Notify, err)
	}
	c, err = Load(write(t, "tls: off\nnotify: {enabled: true}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if n := c.Notify; !n.Enabled || n.Command != "onenotify" || strings.Join(n.On, ",") != strings.Join(NotifyKinds, ",") ||
		n.Config != "" || len(n.Channels) != 0 || len(n.Tags) != 0 {
		t.Errorf("defaults: %+v", n)
	}
	c, err = Load(write(t, `tls: off
notify:
  enabled: true
  command: /usr/local/bin/onenotify
  config: /etc/onenotify/config.yaml
  channels: [ops-telegram]
  tags: [deploy]
  on: [apply-failed, plan-failed]
`))
	if err != nil {
		t.Fatal(err)
	}
	if n := c.Notify; n.Command != "/usr/local/bin/onenotify" || n.Config != "/etc/onenotify/config.yaml" ||
		strings.Join(n.Channels, ",") != "ops-telegram" || strings.Join(n.Tags, ",") != "deploy" || strings.Join(n.On, ",") != "apply-failed,plan-failed" {
		t.Errorf("%+v", n)
	}
	if c, err = Load(write(t, "tls: off\nnotify: {enabled: false, on: []}\n")); err != nil || c.Notify.Enabled {
		t.Errorf("%+v %v", c, err)
	}
	for _, tc := range []struct{ body, want string }{
		{"notify: {enabled: true, on: [plan-ready, deployed]}\n", `notify.on: unknown kind "deployed"`},
		{"notify: {enabled: true, tags: [\"\"]}\n", "notify.tags: a tag must not be empty"},
		{"notify: {enabled: true, channels: [\"a\\nb\"]}\n", "notify.channels: \"a\\nb\" must not contain control characters"},
		{"notify: {enabled: true, command: \"\"}\n", ""},
		{"notify: {enabled: true, colour: red}\n", `unknown key "colour"`},
	} {
		_, err := Load(write(t, "tls: off\n"+tc.body))
		if tc.want == "" {
			if err != nil {
				t.Errorf("%s: %v", tc.body, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", tc.body, err, tc.want)
		}
	}
}

// TestNotifyOnRefusesReleaseRejected: release-rejected is no kind of
// notification any more.
func TestNotifyOnRefusesReleaseRejected(t *testing.T) {
	_, err := Load(write(t, "tls: off\nnotify: {enabled: true, on: [release-rejected]}\n"))
	if err == nil || !strings.Contains(err.Error(), `notify.on: unknown kind "release-rejected"; the kinds are release-failed, plan-ready, plan-failed, apply-succeeded, apply-failed, apply-recovering, apply-superseded, agent-offline, agent-online`) {
		t.Errorf("err = %v", err)
	}
}

// TestNotifyCommandWarning: an enabled notify whose command is not found
// is a warning, not an error: a failed notification stops nothing.
func TestNotifyCommandWarning(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	c, err := Load(write(t, "tls: off\nnotify: {enabled: true}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if w := strings.Join(c.Warnings(), "\n"); !strings.Contains(w, `notify.command "onenotify": not found in PATH; notifications will fail until it is installed`) {
		t.Errorf("warnings %q", w)
	}
	c, err = Load(write(t, "tls: off\nnotify: {enabled: false}\n"))
	if err != nil || len(c.Warnings()) != 0 {
		t.Errorf("disabled: %q %v", c.Warnings(), err)
	}
}

// TestLogMaxAge: log.max_age is days or a Go duration, at least a day; 0
// keeps logs for ever.
func TestLogMaxAge(t *testing.T) {
	for _, tc := range []struct {
		text string
		want time.Duration
	}{{"30d", 30 * 24 * time.Hour}, {"36h", 36 * time.Hour}, {"0", 0}, {"1d", 24 * time.Hour}} {
		c, err := Load(write(t, "tls: off\nlog: {max_age: \""+tc.text+"\"}\n"))
		if err != nil || c.Log.MaxAge != tc.want {
			t.Errorf("%s: %+v %v", tc.text, c, err)
		}
	}
	for _, tc := range []struct{ text, want string }{
		{"12h", `log.max_age "12h": must be at least 1d, or 0 to keep the logs for ever`},
		{"soon", `log.max_age "soon": must be a number of days such as 90d, a duration such as 36h, or 0`},
		{"-3d", `log.max_age "-3d"`},
	} {
		_, err := Load(write(t, "tls: off\nlog: {max_age: \""+tc.text+"\"}\n"))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", tc.text, err, tc.want)
		}
	}
	if FormatAge(90*24*time.Hour) != "90d" || FormatAge(36*time.Hour) != "36h0m0s" {
		t.Errorf("FormatAge %s %s", FormatAge(90*24*time.Hour), FormatAge(36*time.Hour))
	}
}

func TestRequireDeployConfig(t *testing.T) {
	const env = "    environments:\n      testing: {require_deploy_config: true}\n      prod: {}\n"
	const head = "tls: off\nproducts:\n  p:\n"
	if _, err := Load(write(t, head+env)); err == nil || !strings.Contains(err.Error(), "registry.description") {
		t.Fatalf("want missing registry.description, got %v", err)
	}
	cfg, err := Load(write(t, head+"    registry: {description: registry.example.org/p/config}\n"+env))
	if err != nil {
		t.Fatal(err)
	}
	e := cfg.Products["p"].Environments
	if !e["testing"].RequireDeployConfig || e["prod"].RequireDeployConfig {
		t.Fatal(e)
	}
}
