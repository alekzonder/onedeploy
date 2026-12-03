package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
)

// writeConfig writes agent.yaml and a token file beside it into a new
// temporary directory and returns the path of the config.
func writeConfig(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "agent.token"), []byte("s3cr3t-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "agent.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const minimalConfig = `name: web1
master: http://127.0.0.1:8443
token_file: agent.token
serves:
  - { product: crafter, environment: testing }
`

func TestLoadExampleConfig(t *testing.T) {
	data, err := os.ReadFile("../../examples/agent.yaml")
	if err != nil {
		t.Fatal(err)
	}
	// The example names the token file of a real host; point it at one here.
	body := strings.Replace(string(data), "/etc/onedeploy/agent.token", "agent.token", 1)
	c, err := LoadConfig(writeConfig(t, body))
	if err != nil {
		t.Fatal(err)
	}
	if c.Name == "" || c.Master == "" || len(c.Serves) == 0 || c.Token() != "s3cr3t-token" {
		t.Errorf("config: %+v", c)
	}
	if !filepath.IsAbs(c.Paths.State) || !filepath.IsAbs(c.Paths.Modules) {
		t.Errorf("paths: %+v", c.Paths)
	}
	if s := c.Secrets; s.Provider != "openbao" || s.Params["addr"] != "https://openbao.example.org:8200" || s.Params["mount"] != "kv" {
		t.Errorf("secrets: %+v", s)
	}
}

func TestConfigDefaults(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ONEDEPLOY_MODULES", "")
	p := writeConfig(t, minimalConfig)
	c, err := LoadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	wantState := "/var/lib/onedeploy-agent"
	wantPath := "/etc/onedeploy/agent.yaml"
	if os.Geteuid() != 0 {
		wantState = filepath.Join(home, ".local", "state", "onedeploy-agent")
		wantPath = filepath.Join(home, ".config", "onedeploy", "agent.yaml")
	}
	if c.Name != "web1" || c.Master != "http://127.0.0.1:8443" || c.Paths.State != wantState ||
		c.StatusInterval != 30*time.Second || c.PollWait != 30*time.Second ||
		c.Log != (Log{Level: "info", Format: "text"}) || c.TokenFile != filepath.Join(filepath.Dir(p), "agent.token") {
		t.Errorf("defaults: %+v", c)
	}
	if len(c.Serves) != 1 || c.Serves[0] != (api.Pair{Product: "crafter", Environment: "testing"}) {
		t.Errorf("serves: %+v", c.Serves)
	}
	if DefaultConfigPath() != wantPath {
		t.Errorf("DefaultConfigPath = %q", DefaultConfigPath())
	}
}

func TestConfigResolvesPaths(t *testing.T) {
	p := writeConfig(t, minimalConfig+"paths: { state: st, modules: mods }\nlog: { dir: logs }\nca_file: ca.pem\n"+
		"status_interval: 5s\npoll_wait: 10s\nlabels: { role: web }\n"+
		"secrets: { provider: openbao, params: { addr: https://bao:8200, token_file: bao.token, ca_file: bao.pem } }\n")
	c, err := LoadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(p)
	if c.Paths.State != filepath.Join(dir, "st") || c.Paths.Modules != filepath.Join(dir, "mods") ||
		c.Log.Dir != filepath.Join(dir, "logs") || c.CAFile != filepath.Join(dir, "ca.pem") {
		t.Errorf("paths: %+v %+v %q", c.Paths, c.Log, c.CAFile)
	}
	if c.StatusInterval != 5*time.Second || c.PollWait != 10*time.Second || c.Labels["role"] != "web" ||
		c.Secrets.Provider != "openbao" || c.Secrets.Params["token_file"] != filepath.Join(dir, "bao.token") ||
		c.Secrets.Params["ca_file"] != filepath.Join(dir, "bao.pem") || c.Secrets.Params["addr"] != "https://bao:8200" {
		t.Errorf("config: %+v", c)
	}
}

func TestConfigRejects(t *testing.T) {
	serves := "serves:\n  - { product: crafter, environment: testing }\n"
	head := "name: web1\nmaster: http://127.0.0.1:8443\ntoken_file: agent.token\n"
	for _, tc := range []struct{ name, body, want string }{
		{"unknown key", minimalConfig + "colour: red\n", `line 6: unknown key "colour"`},
		{"unknown key in a pair", "name: web1\nmaster: http://x\ntoken_file: agent.token\nserves:\n  - { product: a, environment: b, x: 1 }\n", `line 5: unknown key "x"`},
		{"no name", "master: http://127.0.0.1:8443\ntoken_file: agent.token\n" + serves, "name is required"},
		{"bad name", "name: Web_1\nmaster: http://x\ntoken_file: agent.token\n" + serves, `agent name "Web_1"`},
		{"no master", "name: web1\ntoken_file: agent.token\n" + serves, "master is required"},
		{"bad master", "name: web1\nmaster: ftp://x\ntoken_file: agent.token\n" + serves, `master "ftp://x": must be an http or https URL`},
		{"no serves", head, "serves: at least one"},
		{"bad pair", head + "serves:\n  - { product: Crab, environment: testing }\n", `product name "Crab"`},
		{"repeated pair", head + "serves:\n  - { product: a, environment: b }\n  - { product: a, environment: b }\n", "serves: a/b is repeated"},
		{"missing token file", "name: web1\nmaster: http://x\ntoken_file: nope.token\n" + serves, "token_file"},
		{"no token file", "name: web1\nmaster: http://x\n" + serves, "token_file is required"},
		{"bad duration", minimalConfig + "poll_wait: soon\n", `poll_wait "soon": must be a duration`},
		{"negative duration", minimalConfig + "status_interval: -1s\n", `status_interval "-1s": must be positive`},
		{"bad level", minimalConfig + "log: { level: loud }\n", `log.level "loud"`},
		{"wrong kind", minimalConfig + "labels: [a, b]\n", "line 6: wrong kind of value: a mapping is expected"},
		{"serves not a list", head + "serves: crafter\n", "line 4: wrong kind of value: a list is expected"},
		{"two documents", minimalConfig + "---\nname: x\n", "more than one YAML document"},
		{"empty", "", "empty"},
		{"secrets: unknown key", minimalConfig + "secrets: { provider: openbao, interval: 60s }\n", `unknown key "interval"`},
		{"secrets: unknown provider", minimalConfig + "secrets: { provider: vault }\n", `secrets.provider "vault": unknown provider`},
		{"secrets: path", minimalConfig + "secrets: { provider: openbao, params: { addr: https://x, token_file: t, path: a } }\n", `secrets.params: unknown key "path"`},
		{"secrets: no token file", minimalConfig + "secrets: { provider: openbao, params: { addr: https://x } }\n", "secrets.params: token_file is required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadConfig(writeConfig(t, tc.body))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			_, msg, _ := strings.Cut(err.Error(), "agent.yaml: ")
			if strings.Contains(msg, "yaml: ") || strings.Contains(msg, "unmarshal") || strings.Contains(msg, "agent.raw") {
				t.Errorf("error shows the library: %v", err)
			}
		})
	}
}

func TestConfigTokenFile(t *testing.T) {
	for _, tc := range []struct{ name, content, want string }{
		{"empty", "\n\n", "is empty"},
		{"two lines", "a\nb\n", "must hold the token on one line"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := writeConfig(t, minimalConfig)
			if err := os.WriteFile(filepath.Join(filepath.Dir(p), "agent.token"), []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := LoadConfig(p)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v", err)
			}
		})
	}
	t.Run("a directory", func(t *testing.T) {
		p := writeConfig(t, strings.Replace(minimalConfig, "agent.token", "tokdir", 1))
		if err := os.Mkdir(filepath.Join(filepath.Dir(p), "tokdir"), 0o700); err != nil {
			t.Fatal(err)
		}
		_, err := LoadConfig(p)
		if err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("the token is never in an error", func(t *testing.T) {
		p := writeConfig(t, minimalConfig)
		if err := os.WriteFile(filepath.Join(filepath.Dir(p), "agent.token"), []byte("tok-a\ntok-b\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := LoadConfig(p)
		if err == nil || strings.Contains(err.Error(), "tok-a") {
			t.Fatalf("err = %v", err)
		}
	})
}

// TestConfigWarnsAboutAReadableToken: a token file that its group or
// anybody can read is a warning, as for the client.
func TestConfigWarnsAboutAReadableToken(t *testing.T) {
	p := writeConfig(t, minimalConfig)
	c, err := LoadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if w := c.Warnings(); len(w) != 0 {
		t.Errorf("mode 0600: %q", w)
	}
	if err := os.Chmod(c.TokenFile, 0o640); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("%s holds the token and can be read by others than its owner: chmod 600 %s", c.TokenFile, c.TokenFile)
	if w := c.Warnings(); len(w) != 1 || w[0] != want {
		t.Errorf("mode 0640: %q", w)
	}
}

func TestConfigWarnsAboutAReadableProviderToken(t *testing.T) {
	p := writeConfig(t, minimalConfig+"secrets: { provider: openbao, params: { addr: https://bao:8200, token_file: bao.token } }\n")
	bao := filepath.Join(filepath.Dir(p), "bao.token")
	if err := os.WriteFile(bao, []byte("s.bao\n"), 0o604); err != nil {
		t.Fatal(err)
	}
	c, err := LoadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("%s holds the token and can be read by others than its owner: chmod 600 %s", bao, bao)
	if w := c.Warnings(); len(w) != 1 || w[0] != want {
		t.Errorf("warnings %q", w)
	}
}

func TestConfigWarnsAboutAPlainHTTPProvider(t *testing.T) {
	c, err := LoadConfig(writeConfig(t, minimalConfig+"secrets: { provider: openbao, params: { addr: \"http://bao.example.org:8200\", token_file: agent.token } }\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := "secrets.params.addr http://bao.example.org:8200: the token of the secrets provider and the secret values are sent without TLS to bao.example.org; use https://"
	if w := c.Warnings(); len(w) != 1 || w[0] != want {
		t.Errorf("warnings %q", w)
	}
}
