package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/alekzonder/onedeploy/internal/schema"
	"github.com/alekzonder/onedeploy/internal/spec"
	"github.com/alekzonder/onedeploy/pkg/module"
)

var update = flag.Bool("update", false, "rewrite golden files")

func testRequest() module.Request {
	return module.Request{
		Product:     "crafter",
		Environment: "testing",
		Service:     "dev",
		Artifact:    module.Artifact{Ref: "registry.example/crafter/dev", Version: "1.4.0", Revision: "abc123"},
		Dir:         "/var/lib/onedeploy/crafter/testing/dev",
		SecretsDir:  "/var/lib/onedeploy/crafter/testing/dev/secrets",
		Secrets:     map[string]int{"db_password": 3, "api_key": 1},
	}
}

func mustParams(t *testing.T, raw string) Params {
	t.Helper()
	p, err := decodeParams(json.RawMessage(raw))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

const fullParams = `{
  "port": 3000,
  "replicas": 2,
  "env": {"BASE_URL": "https://test.crafter.example", "WORKERS": 4, "DEBUG": false},
  "volumes": ["/srv/crafter/data/dev:/data:ro"],
  "networks": ["crafter", "edge"],
  "labels": {"crafter.route.path": "/dev"},
  "healthcheck": {"test": ["CMD", "wget", "-qO-", "http://127.0.0.1:3000/health"], "interval": "5s", "timeout": "3s", "retries": 3, "start_period": "20s"},
  "stop_grace": "15s",
  "extra": {"cap_drop": ["ALL"], "read_only": true}
}`

func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != got {
		t.Errorf("%s differs from the golden file; run with -update\n--- got ---\n%s", name, got)
	}
}

func TestRenderGolden(t *testing.T) {
	r, err := render(testRequest(), mustParams(t, fullParams))
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "golden-compose.yaml", r.Compose)
	golden(t, "golden-app.env", r.Env)
	for _, bad := range []string{"container_name", "ports:"} {
		if strings.Contains(r.Compose, bad) {
			t.Errorf("compose contains %s", bad)
		}
	}
	if len(r.Hash) != 16 {
		t.Errorf("hash %q", r.Hash)
	}
}

func TestRenderEnvScalars(t *testing.T) {
	req := testRequest()
	req.Secrets = nil
	r, err := render(req, mustParams(t, `{"env": {"A": 114716117, "B": true, "C": "x y", "D": 1147161170000000001, "E": 0.50, "F": 1e3}}`))
	if err != nil {
		t.Fatal(err)
	}
	if r.Env != "A=114716117\nB=true\nC=x y\nD=1147161170000000001\nE=0.50\nF=1e3\n" {
		t.Errorf("env:\n%s", r.Env)
	}
}

func TestRenderEscapesDollar(t *testing.T) {
	r, err := render(testRequest(), mustParams(t, `{"labels": {"x": "a$b"}, "env": {"PW": "p$ss#1 \"q\""}}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.Compose, "a$$b") {
		t.Errorf("compose:\n%s", r.Compose)
	}
	if !strings.Contains(r.Env, "PW=p$ss#1 \"q\"\n") {
		t.Errorf("env:\n%s", r.Env)
	}
}

func TestRenderRejectsBadEnv(t *testing.T) {
	_, err := render(testRequest(), mustParams(t, `{"env": {"KEY": "a\nb"}}`))
	if err == nil || !strings.Contains(err.Error(), "env.KEY") {
		t.Errorf("newline: %v", err)
	}
	_, err = render(testRequest(), mustParams(t, `{"env": {"1BAD": "a"}}`))
	if err == nil || !strings.Contains(err.Error(), "env.1BAD") {
		t.Errorf("name: %v", err)
	}
	_, err = render(testRequest(), mustParams(t, `{"env": {"API_KEY_FILE": "a"}}`))
	if err == nil || !strings.Contains(err.Error(), "API_KEY_FILE") {
		t.Errorf("collision: %v", err)
	}
}

func TestRenderSecrets(t *testing.T) {
	req := testRequest()
	r, err := render(req, mustParams(t, `{}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.Env, "DB_PASSWORD_FILE=/run/secrets/db_password\n") {
		t.Errorf("env:\n%s", r.Env)
	}
	if !strings.Contains(r.Compose, "file: "+req.SecretsDir+"/db_password/3\n") || !strings.Contains(r.Compose, "file: "+req.SecretsDir+"/api_key/1\n") {
		t.Errorf("compose:\n%s", r.Compose)
	}
}

func TestHashStability(t *testing.T) {
	base := func() (module.Request, Params) { return testRequest(), mustParams(t, fullParams) }
	hash := func(req module.Request, p Params) string {
		r, err := render(req, p)
		if err != nil {
			t.Fatal(err)
		}
		return r.Hash
	}
	req, p := base()
	h := hash(req, p)
	if h != hash(base()) {
		t.Error("hash is not stable")
	}
	p2 := mustParams(t, strings.Replace(fullParams, `"replicas": 2`, `"replicas": 5`, 1))
	if hash(req, p2) != h {
		t.Error("replicas changed the hash")
	}
	req2 := req
	req2.Artifact.Revision = "other"
	if hash(req2, p) != h {
		t.Error("revision changed the hash")
	}
	p3 := mustParams(t, strings.Replace(fullParams, "https://test.crafter.example", "https://x.ru", 1))
	if hash(req, p3) == h {
		t.Error("env did not change the hash")
	}
	req3 := req
	req3.Artifact.Version = "1.5.0"
	if hash(req3, p) == h {
		t.Error("version did not change the hash")
	}
	req4 := req
	req4.Secrets = map[string]int{"db_password": 4, "api_key": 1}
	if hash(req4, p) == h {
		t.Error("secret version did not change the hash")
	}
}

func TestProjectName(t *testing.T) {
	if got := project(testRequest()); got != "crafter_testing_dev" {
		t.Errorf("project %q", got)
	}
	// Names have no underscore, so different services never share a project.
	a := module.Request{Product: "a-b", Environment: "c", Service: "d"}
	b := module.Request{Product: "a", Environment: "b-c", Service: "d"}
	if project(a) == project(b) {
		t.Errorf("%q and %q share a project", project(a), project(b))
	}
}

func TestRenderRejectsNonScalarEnv(t *testing.T) {
	for _, v := range []string{`null`, `[1]`, `{"a": 1}`} {
		_, err := render(testRequest(), mustParams(t, `{"env": {"KEY": `+v+`}}`))
		if err == nil || !strings.Contains(err.Error(), "env.KEY") {
			t.Errorf("%s: %v", v, err)
		}
	}
}

func TestRenderDollarEverywhere(t *testing.T) {
	r, err := render(testRequest(), mustParams(t, `{"volumes": ["/a$b:/c"], "labels": {"k$x": "v"}, "extra": {"command": ["echo", "$HOME"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"/a$$b:/c", "k$$x:", "$$HOME"} {
		if !strings.Contains(r.Compose, want) {
			t.Errorf("missing %q in\n%s", want, r.Compose)
		}
	}
}

func TestRenderExtraOverridesModuleKey(t *testing.T) {
	r, err := render(testRequest(), mustParams(t, `{"extra": {"restart": "no"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.Compose, "restart: \"no\"") && !strings.Contains(r.Compose, "restart: 'no'") || strings.Contains(r.Compose, "unless-stopped") {
		t.Errorf("compose:\n%s", r.Compose)
	}
}

func TestRenderOmitsOptional(t *testing.T) {
	r, err := render(testRequest(), mustParams(t, `{"healthcheck": {"test": ["CMD", "true"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(r.Compose, "networks") {
		t.Errorf("networks present:\n%s", r.Compose)
	}
	if strings.Contains(r.Compose, "start_interval") {
		t.Errorf("start_interval present:\n%s", r.Compose)
	}
}

func TestRenderEnvFileIsContentAddressed(t *testing.T) {
	r, err := render(testRequest(), mustParams(t, fullParams))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(r.Env))
	want := "app." + hex.EncodeToString(sum[:])[:12] + ".env"
	if r.EnvFile != want || !strings.Contains(r.Compose, "path: ./"+want+"\n") {
		t.Fatalf("env file %q, want %q, in\n%s", r.EnvFile, want, r.Compose)
	}
	other, err := render(testRequest(), mustParams(t, `{"env": {"A": "b"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if other.EnvFile == r.EnvFile {
		t.Fatal("another env, the same file name")
	}
}

func TestEnvFromYAMLArrivesVerbatim(t *testing.T) {
	productFile := func(params string) []byte {
		return []byte("product: crafter\ndefaults: {module: docker}\nservices:\n  dev:\n    artifact: {ref: crafter/dev}\n    environments:\n      testing:\n        params: " + params + "\n")
	}
	resolve := func(params string) []byte {
		t.Helper()
		f, err := spec.Parse(productFile(params))
		if err != nil {
			t.Fatal(err)
		}
		r, err := f.Resolve("testing")
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(r["dev"].Params)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	raw := resolve(`{replicas: 2, env: {RATIO: 0.50, VERSION: 1.10, BIG: 1147161170000000001, EXP: 1e3, FLAG: true, NAME: "a b"}}`)
	if err := schema.Validate(paramsSchema, json.RawMessage(raw)); err != nil {
		t.Fatalf("schema: %v", err)
	}
	p, err := decodeParams(raw)
	if err != nil {
		t.Fatal(err)
	}
	req := testRequest()
	req.Secrets = nil
	r, err := render(req, p)
	if err != nil {
		t.Fatal(err)
	}
	want := "BIG=1147161170000000001\nEXP=1e3\nFLAG=true\nNAME=a b\nRATIO=0.50\nVERSION=1.10\n"
	if r.Env != want {
		t.Errorf("env:\n%s\nwant:\n%s", r.Env, want)
	}
	if err := schema.Validate(paramsSchema, json.RawMessage(resolve(`{replicas: "2"}`))); err == nil {
		t.Error("a string where a number is required must be rejected")
	}
	if err := schema.Validate(paramsSchema, json.RawMessage(resolve(`{replicas: 2}`))); err != nil {
		t.Errorf("replicas: 2: %v", err)
	}
}

// I1: numbers in extra reach compose as written.
func TestRenderExtraNumbersAsWritten(t *testing.T) {
	r, err := render(testRequest(), mustParams(t, `{"extra": {"mem_limit": 1073741824,
		"ulimits": {"nofile": {"soft": 1048576, "hard": 1048576}}, "cpus": 0.50, "big": 9007199254740993}}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"mem_limit: 1073741824\n", "soft: 1048576\n", "hard: 1048576\n", "cpus: 0.50\n", "big: 9007199254740993\n"} {
		if !strings.Contains(r.Compose, want) {
			t.Errorf("missing %q in\n%s", want, r.Compose)
		}
	}
}

// The ports reach the app service as they were written, and they are a
// part of the config hash.
func TestRenderPorts(t *testing.T) {
	const recreate = `, "rollout": {"strategy": "recreate"}}`
	ports := []string{"0.0.0.0:443:443", "127.0.0.1:8080:80", "53:53/udp", "22:22", "9090"}
	raw, err := json.Marshal(map[string]any{"ports": ports})
	if err != nil {
		t.Fatal(err)
	}
	withPorts := strings.TrimSuffix(string(raw), "}") + recreate
	r, err := render(testRequest(), mustParams(t, withPorts))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Services struct {
			App struct {
				Ports []string `yaml:"ports"`
			} `yaml:"app"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal([]byte(r.Compose), &doc); err != nil {
		t.Fatal(err)
	}
	if strings.Join(doc.Services.App.Ports, " ") != strings.Join(ports, " ") {
		t.Errorf("ports %q in\n%s", doc.Services.App.Ports, r.Compose)
	}
	if !strings.Contains(r.Compose, "        ports:\n            - 0.0.0.0:443:443\n            - 127.0.0.1:8080:80\n") {
		t.Errorf("compose:\n%s", r.Compose)
	}

	hash := func(params string) string {
		t.Helper()
		r, err := render(testRequest(), mustParams(t, params))
		if err != nil {
			t.Fatal(err)
		}
		return r.Hash
	}
	none := hash(`{"rollout": {"strategy": "recreate"}}`)
	one := hash(`{"ports": ["127.0.0.1:8080:80"]` + recreate)
	if one == none {
		t.Error("ports did not change the hash")
	}
	if hash(`{"ports": ["127.0.0.1:8081:80"]`+recreate) == one {
		t.Error("another port did not change the hash")
	}
	if hash(`{"ports": []`+recreate) != none || hash(`{"ports": []}`) != none {
		t.Error("an empty list of ports changed the hash")
	}

	// A slot is refused where the request is known: here.
	req := testRequest()
	req.Slot = "7"
	_, err = render(req, mustParams(t, `{"ports": ["127.0.0.1:8080:80"]`+recreate))
	if want := "invalid params: ports needs a request without a slot: the versions of a keep_versions service run side by side"; err == nil || err.Error() != want {
		t.Errorf("slot: %v", err)
	}
	if _, err := render(req, mustParams(t, `{"ports": []}`)); err != nil {
		t.Errorf("a slot without ports: %v", err)
	}
}

func TestProjectNameOfASlot(t *testing.T) {
	req := testRequest()
	if got := project(req); got != "crafter_testing_dev" {
		t.Errorf("project %q", got)
	}
	req.Slot = "7"
	if got := project(req); got != "crafter_testing_dev_7" {
		t.Errorf("project %q", got)
	}
}

func TestRenderOfASlot(t *testing.T) {
	params := mustParams(t, `{"networks": ["crafter"]}`)
	plain, err := render(testRequest(), params)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plain.Compose, "io.onedeploy.slot") || !strings.Contains(plain.Compose, "- dev\n") {
		t.Errorf("plain compose:\n%s", plain.Compose)
	}
	req := testRequest()
	req.Slot = "7"
	r, err := render(req, params)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.Compose, `io.onedeploy.slot: "7"`) {
		t.Errorf("no slot label:\n%s", r.Compose)
	}
	if !strings.Contains(r.Compose, "- dev-7\n") || strings.Contains(r.Compose, "- dev\n") {
		t.Errorf("alias:\n%s", r.Compose)
	}
	if r.Hash == plain.Hash {
		t.Errorf("the hash of a slot is the plain one: %s", r.Hash)
	}
}
