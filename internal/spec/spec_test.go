package spec

import (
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

func TestParseExample(t *testing.T) {
	f := example(t)
	if f.Product != "crafter" || len(f.Services) != 3 {
		t.Fatalf("product %q, %d services", f.Product, len(f.Services))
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
		{"build and artifact", "product: p\nservices: {a: {module: m, build: b, artifact: {ref: r, version: \"1\"}}}", `service "a"`},
		{"artifact without ref", "product: p\nservices: {a: {module: m, artifact: {version: \"1\"}}}", `service "a"`},
		{"artifact without version", "product: p\nservices: {a: {module: m, artifact: {ref: r}}}", `service "a"`},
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

func TestMerge(t *testing.T) {
	base := map[string]any{"a": 1, "m": map[string]any{"x": 1, "y": 2}, "l": []any{1, 2}}
	over := map[string]any{"m": map[string]any{"y": 3, "z": 4}, "l": []any{9}}
	got := Merge(base, over)
	want := map[string]any{"a": 1, "m": map[string]any{"x": 1, "y": 3, "z": 4}, "l": []any{9}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
	if !reflect.DeepEqual(base, map[string]any{"a": 1, "m": map[string]any{"x": 1, "y": 2}, "l": []any{1, 2}}) {
		t.Fatalf("base modified: %v", base)
	}
	if !reflect.DeepEqual(over, map[string]any{"m": map[string]any{"y": 3, "z": 4}, "l": []any{9}}) {
		t.Fatalf("over modified: %v", over)
	}
}

func TestResolve(t *testing.T) {
	f := example(t)
	testing_, err := f.Resolve("testing")
	if err != nil {
		t.Fatal(err)
	}
	if len(testing_) != 3 {
		t.Fatalf("testing: %v", testing_)
	}
	prod, err := f.Resolve("production")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := prod["dev"]; len(prod) != 1 || !ok {
		t.Fatalf("production: %v", prod)
	}

	dev := testing_["dev"]
	if dev.Module != "docker" || dev.Build != "dev" || dev.Artifact != nil {
		t.Fatalf("dev: %+v", dev)
	}
	if dev.Params["port"] != 3000 || dev.Params["replicas"] != 1 ||
		!reflect.DeepEqual(dev.Params["networks"], []any{"crafter"}) {
		t.Fatalf("dev params: %v", dev.Params)
	}
	if !reflect.DeepEqual(dev.Secrets, []string{"db_password"}) || !reflect.DeepEqual(dev.Where, map[string]string{"role": "web"}) {
		t.Fatalf("dev secrets/where: %+v", dev)
	}
	if p := testing_["probe"]; p.Build != "probe" || p.Module != "docker" {
		t.Fatalf("probe: %+v", p)
	}
	if r := testing_["redis"]; r.Artifact == nil || *r.Artifact != (Artifact{Ref: "redis", Version: "7.4"}) || r.Build != "" {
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
	if err == nil || !strings.Contains(err.Error(), `service "dev": params.x: .inf and .nan are not allowed`) {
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
