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
secrets: {x: y}
products:
  p:
    release: {whatever: true}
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
	if c.Notify == nil || c.Secrets == nil || c.Products["p"].Release == nil {
		t.Error("raw keys lost")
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
	if _, err := Load(filepath.Join(t.TempDir(), "nope.yaml")); err == nil {
		t.Error("want an error")
	}
}
