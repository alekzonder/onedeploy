package spec

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

func example(t *testing.T) *File {
	t.Helper()
	data, err := os.ReadFile("../../examples/onedeploy.yaml")
	if err != nil {
		t.Fatal(err)
	}
	f, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestExampleFile(t *testing.T) {
	f := example(t)
	if f.Product != "crafter" || len(f.Services) != 4 {
		t.Fatalf("product %q, %d services", f.Product, len(f.Services))
	}
	if a := f.Services["dev"].Artifact; a == nil || *a != (Artifact{Ref: "registry.example.internal/crafter/dev"}) {
		t.Fatalf("dev artifact: %+v", a)
	}
	if s := f.Services["dev-static"]; s.KeepVersions != 2 || *s.Environments["production"].KeepVersions != 3 {
		t.Fatalf("dev-static: %+v", s)
	}
	want := []string{"registry.example.internal/crafter/dev", "registry.example.internal/crafter/probe"}
	if got := f.Followed(); !reflect.DeepEqual(got, want) {
		t.Fatalf("followed: %v", got)
	}
}

func TestParseErrors(t *testing.T) {
	cases := []struct{ name, doc, want string }{
		{"build", "product: p\ndefaults:\n  module: docker\nservices:\n  web:\n    artifact: {ref: shop/web}\n    environments:\n      e: {}\n    build: web\n",
			`.onedeploy.yaml: line 9: unknown key "build"`},
		{"no artifact", "product: p\nservices:\n  web:\n    module: docker\n    environments:\n      e: {}\n",
			`.onedeploy.yaml: service "web": artifact is required: the service is in an environment`},
		{"artifact without ref", "product: p\nservices:\n  web:\n    module: docker\n    artifact: {version: \"1\"}\n",
			`.onedeploy.yaml: service "web": artifact needs ref`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Parse([]byte(c.doc))
			if err == nil || err.Error() != c.want {
				t.Fatalf("got %v, want %q", err, c.want)
			}
		})
	}
}

func TestArtifactNotRequiredOutsideEnvironments(t *testing.T) {
	f, err := Parse([]byte(`product: p
defaults: {module: docker}
services:
  idle: {}
  off:
    environments:
      e: {enabled: false}
  web:
    artifact: {ref: shop/web}
    environments:
      e: {}
`))
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Followed(); !reflect.DeepEqual(got, []string{"shop/web"}) {
		t.Fatalf("followed: %v", got)
	}
	if f.Services["idle"].InAnEnvironment() || f.Services["off"].InAnEnvironment() || !f.Services["web"].InAnEnvironment() {
		t.Fatal("InAnEnvironment")
	}
}

func TestFollowedListsASharedImageOnce(t *testing.T) {
	f, err := Parse([]byte(`product: p
defaults: {module: docker}
services:
  web:
    artifact: {ref: shop/web}
    environments: {e: {}}
  worker:
    artifact: {ref: shop/web}
    environments: {e: {}}
  api:
    artifact: {ref: shop/api}
    environments: {e: {}}
  redis:
    artifact: {ref: redis, version: "7.4"}
    environments: {e: {}}
  later:
    artifact: {ref: shop/later}
`))
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Followed(); !reflect.DeepEqual(got, []string{"shop/api", "shop/web"}) {
		t.Fatalf("followed: %v", got)
	}
}

func TestParseUnknownKeyNamesIt(t *testing.T) {
	_, err := Parse([]byte("product: p\nservices: {dev: {imge: x}}\n"))
	if err == nil || !strings.Contains(err.Error(), "imge") {
		t.Fatalf("got %v", err)
	}
	_, err = Parse([]byte("product: p\nservices: {dev: {artifact: {ref: a, version: \"1\", tag: x}}}\n"))
	if err == nil || !strings.Contains(err.Error(), "tag") {
		t.Fatalf("got %v", err)
	}
}

func TestParseUnquotedVersionIsError(t *testing.T) {
	_, err := Parse([]byte("product: p\nservices:\n  r:\n    module: docker\n    artifact: {ref: redis, version: 7.4}\n"))
	if err == nil || !strings.Contains(err.Error(), "version must be a quoted string") {
		t.Fatalf("got %v", err)
	}
}

func TestValidate(t *testing.T) {
	cases := []struct{ name, doc, want string }{
		{"empty product", "services: {a: {module: m}}", "product"},
		{"service name", "product: p\nservices: {a.b: {module: m}}", "a.b"},
		{"environment name", "product: p\nservices: {a: {module: m, environments: {Prod: {}}}}", `service "a"`},
		{"secret name", "product: p\nservices: {a: {module: m, secrets: [DB]}}", `service "a"`},
		{"environment secret name", "product: p\nservices: {a: {module: m, environments: {e: {secrets: [DB]}}}}", `service "a"`},
		{"no module", "product: p\nservices: {a: {}}", `service "a"`},
		{"artifact without ref", "product: p\nservices: {a: {module: m, artifact: {version: \"1\"}}}", `service "a"`},
		{"version empty", "product: p\nservices: {a: {module: m, artifact: {ref: r, version: \"\"}}}", `line 2: artifact.version must not be empty`},
		{"module path", "product: p\nservices: {a: {module: x/../../tool}}", `module name "x/../../tool"`},
		{"defaults module path", "product: p\ndefaults: {module: ../tool}\nservices: {a: {}}", `module name "../tool"`},
		{"ref flag", "product: p\nservices: {a: {module: m, artifact: {ref: --help, version: \"1\"}}}", `artifact.ref "--help"`},
		{"version space", "product: p\nservices: {a: {module: m, artifact: {ref: r, version: \"1 2\"}}}", `artifact.version "1 2"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Parse([]byte(c.doc))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want error containing %q, got %v", c.want, err)
			}
		})
	}
}

func TestResolve(t *testing.T) {
	f := example(t)
	testing_, err := f.Resolve("testing")
	if err != nil {
		t.Fatal(err)
	}
	if len(testing_) != 4 {
		t.Fatalf("testing: %v", testing_)
	}
	prod, err := f.Resolve("production")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := prod["dev"]; len(prod) != 2 || !ok || prod["dev-static"].KeepVersions != 3 {
		t.Fatalf("production: %v", prod)
	}

	dev := testing_["dev"]
	if dev.Module != "docker" || dev.Artifact != (Artifact{Ref: "registry.example.internal/crafter/dev"}) {
		t.Fatalf("dev: %+v", dev)
	}
	if dev.Params["port"] != json.Number("3000") || dev.Params["replicas"] != json.Number("1") ||
		!reflect.DeepEqual(dev.Params["networks"], []any{"crafter"}) {
		t.Fatalf("dev params: %v", dev.Params)
	}
	if !reflect.DeepEqual(dev.Secrets, []string{"db_password"}) || !reflect.DeepEqual(dev.Where, map[string]string{"role": "web"}) {
		t.Fatalf("dev secrets/where: %+v", dev)
	}
	if p := testing_["probe"]; p.Artifact.Ref != "registry.example.internal/crafter/probe" || p.Module != "docker" {
		t.Fatalf("probe: %+v", p)
	}
	if r := testing_["redis"]; r.Artifact != (Artifact{Ref: "redis", Version: "7.4"}) {
		t.Fatalf("redis: %+v", r)
	}
}

func TestResolveEnabledAndSecretsOverride(t *testing.T) {
	f, err := Parse([]byte(`product: p
defaults: {module: docker}
services:
  off:
    environments:
      e: {enabled: false}
  none:
    artifact: {ref: shop/none}
    secrets: [db_password]
    environments:
      e: {secrets: []}
`))
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.Resolve("e")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got["off"]; ok || len(got) != 1 {
		t.Fatalf("got %v", got)
	}
	if len(got["none"].Secrets) != 0 {
		t.Fatalf("secrets: %v", got["none"].Secrets)
	}
}

func TestParseRejectsNonFiniteParams(t *testing.T) {
	for _, v := range []string{".inf", "-.inf", ".nan"} {
		for name, params := range map[string]string{
			"top":    "{x: " + v + "}",
			"map":    "{a: {x: " + v + "}}",
			"list":   "{a: [1, " + v + "]}",
			"nested": "{a: [{x: " + v + "}]}",
		} {
			docs := map[string]string{
				"defaults":    "product: p\ndefaults: {module: m, params: " + params + "}\nservices: {s: {}}\n",
				"service":     "product: p\nservices: {s: {module: m, params: " + params + "}}\n",
				"environment": "product: p\nservices: {s: {module: m, environments: {e: {params: " + params + "}}}}\n",
			}
			for where, doc := range docs {
				_, err := Parse([]byte(doc))
				if err == nil || !strings.Contains(err.Error(), "params.") ||
					!strings.Contains(err.Error(), ".inf and .nan are not allowed") {
					t.Fatalf("%s %s %s: got %v", where, v, name, err)
				}
			}
		}
	}
	_, err := Parse([]byte("product: p\nservices: {dev: {module: m, params: {x: .inf}}}\n"))
	if err == nil || !strings.Contains(err.Error(), `line 2: params.x: .inf and .nan are not allowed`) {
		t.Fatalf("got %v", err)
	}
}

func TestUnknownKeyErrorHasNoGoTypes(t *testing.T) {
	_, err := Parse([]byte("product: shop\nservices:\n  web:\n    module: docker\n    colour: red\n"))
	if err == nil || !strings.Contains(err.Error(), `line 5: unknown key "colour"`) ||
		!strings.HasPrefix(err.Error(), ".onedeploy.yaml: ") || strings.Contains(err.Error(), "type ") {
		t.Errorf("err = %v", err)
	}
}

func TestParamsKeepTheirText(t *testing.T) {
	f, err := Parse([]byte("product: p\ndefaults: {module: m, params: {env: {VERSION: 1.10, RATIO: 0.50}}}\nservices:\n  s:\n    artifact: {ref: shop/s}\n    environments:\n      e: {params: {env: {RATIO: 0.250}}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := f.Resolve("e")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(r["s"].Params)
	if string(b) != `{"env":{"RATIO":0.250,"VERSION":1.10}}` {
		t.Fatalf("got %s", b)
	}
	_, err = Parse([]byte("product: p\nservices:\n  s:\n    module: m\n    params:\n      env: {PORT: 0x10}\n"))
	if err == nil || !strings.Contains(err.Error(), `line 6: params.env.PORT: write "0x10" in quotes`) {
		t.Fatalf("got %v", err)
	}
}

func TestParseRejectsSecondDocument(t *testing.T) {
	_, err := Parse([]byte("product: p\nservices: {s: {module: m}}\n---\nproduct: q\n"))
	if err == nil || !strings.Contains(err.Error(), "holds more than one YAML document") {
		t.Fatalf("got %v", err)
	}
}

const keepDoc = "product: p\ndefaults: {module: docker}\nservices:\n  web:\n    artifact: {ref: shop/web}\n    keep_versions: 2\n" +
	"    environments:\n      testing: {}\n      production: {keep_versions: 3}\n      staging: {keep_versions: 0}\n"

func TestKeepVersionsOfAnEnvironmentReplacesTheServices(t *testing.T) {
	f, err := Parse([]byte(keepDoc))
	if err != nil {
		t.Fatal(err)
	}
	for env, want := range map[string]int{"testing": 2, "production": 3, "staging": 0} {
		r, _ := f.Resolve(env)
		if r["web"].KeepVersions != want {
			t.Errorf("%s: %d, want %d", env, r["web"].KeepVersions, want)
		}
	}
}

func TestKeepVersionsRange(t *testing.T) {
	cases := map[string]string{
		strings.Replace(keepDoc, "keep_versions: 2", "keep_versions: 21", 1):       `.onedeploy.yaml: service "web": keep_versions must be between 0 and 20, got 21`,
		strings.Replace(keepDoc, "testing: {}", "testing: {keep_versions: -1}", 1): `.onedeploy.yaml: service "web": environment "testing": keep_versions must be between 0 and 20, got -1`,
	}
	for doc, want := range cases {
		_, err := Parse([]byte(doc))
		if err == nil || err.Error() != want {
			t.Errorf("got %v, want %q", err, want)
		}
	}
}
