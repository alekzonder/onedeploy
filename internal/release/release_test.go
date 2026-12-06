package release

import (
	"os"
	"strings"
	"testing"
)

func exampleBytes(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile("../../examples/release.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return data
}

const (
	devRef   = "registry.example.internal/crafter/dev"
	probeRef = "registry.example.internal/crafter/probe"
)

func TestExampleRelease(t *testing.T) {
	r, err := Parse(exampleBytes(t))
	if err != nil {
		t.Fatal(err)
	}
	if r.Product != "crafter" || r.Revision != "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678" || r.Subject != "fix login redirect" || r.Created.IsZero() {
		t.Fatalf("head: %+v", r)
	}
	if r.Artifacts[devRef] != (Artifact{Version: "14", Revision: "9f8e7d6c5b4a39281706f5e4d3c2b1a098765432"}) {
		t.Fatalf("dev: %+v", r.Artifacts[devRef])
	}
	if r.Artifacts[probeRef] != (Artifact{Version: "5", Revision: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", Modified: true}) {
		t.Fatalf("probe: %+v", r.Artifacts[probeRef])
	}
	want := Description{Ref: "registry.example.internal/crafter/deploy-config", Version: "4", Revision: "77aa0015c0ffee0077aa0015c0ffee0077aa0015"}
	if r.Description == nil || *r.Description != want {
		t.Fatalf("description: %+v", r.Description)
	}
	if a := r.Spec.Services["dev"].Artifact; a == nil || a.Ref != devRef {
		t.Fatalf("spec dev: %+v", a)
	}
}

func TestParseReleaseRejects(t *testing.T) {
	ex := string(exampleBytes(t))
	cases := []struct{ name, doc, want string }{
		{"format", strings.Replace(ex, "format: 1", "format: 2", 1), "unsupported release format 2"},
		{"product mismatch", strings.Replace(ex, "\n  product: crafter", "\n  product: other", 1), "other"},
		{"unknown key", ex + "extra: 1\n", "extra"},
		{"invalid spec", strings.Replace(ex, "defaults:\n    module: docker\n", "defaults:\n", 1), "spec: "},
		{"unquoted version", strings.Replace(ex, `version: "14"`, "version: 14", 1), "quoted"},
		{"non-finite param", strings.Replace(ex, "      port: 3000\n      networks", "      port: .inf\n      networks", 1), "params.port: .inf and .nan are not allowed"},
		{"no created", strings.Replace(ex, "created: 2026-12-03T10:00:00Z", "", 1), "release: created is required"},
		{"two documents", ex + "---\nformat: 1\n", "release holds more than one YAML document"},
		{"hex param", strings.Replace(ex, "      port: 3000\n      networks", "      port: 0x10\n      networks", 1), `params.port: write "0x10" in quotes`},
		{"no spec", ex[:strings.Index(ex, "spec:")] + ex[strings.Index(ex, "description:"):], "spec"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Parse([]byte(c.doc))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want it to contain %q", err, c.want)
			}
			if c.name == "invalid spec" && !strings.HasPrefix(err.Error(), "spec: ") {
				t.Fatalf("error %q does not start with %q", err, "spec: ")
			}
		})
	}
}

// TestParseErrors: the exact errors of the artifacts and the description.
func TestParseErrors(t *testing.T) {
	ex := string(exampleBytes(t))
	devLine := devRef + `:   { version: "14", revision: 9f8e7d6c5b4a39281706f5e4d3c2b1a098765432 }`
	probeLine := probeRef + `: { version: "5",  revision: a1b2c3d4e5f60718293a4b5c6d7e8f9012345678, modified: true }`
	descLine := `description: { ref: registry.example.internal/crafter/deploy-config, version: "4", revision: 77aa0015c0ffee0077aa0015c0ffee0077aa0015 }`
	cases := []struct{ name, doc, want string }{
		{"module", strings.Replace(ex, devLine, devRef+`: { module: docker, version: "14" }`, 1),
			`release: line 55: artifact: unknown key "module"`},
		{"no version", strings.Replace(ex, devLine, devRef+`: { revision: abc }`, 1),
			`release: artifact "registry.example.internal/crafter/dev" needs version`},
		{"modified not a boolean", strings.Replace(ex, "modified: true", "modified: yes", 1),
			`release: line 56: artifact modified must be true or false, got "yes"`},
		{"key not a ref", strings.Replace(ex, devLine, `--help: { version: "14" }`, 1),
			`release: artifact --help: artifact.ref "--help"`},
		{"artifact version", strings.Replace(ex, `version: "14"`, `version: "1 4"`, 1),
			`release: artifact ` + devRef + `: artifact.version "1 4"`},
		{"description without version", strings.Replace(ex, descLine, `description: { ref: shop/config }`, 1),
			`release: description needs ref and version`},
		{"description without ref", strings.Replace(ex, descLine, `description: { version: "4" }`, 1),
			`release: description needs ref and version`},
		{"description ref", strings.Replace(ex, descLine, `description: { ref: --help, version: "4" }`, 1),
			`release: description: artifact.ref "--help"`},
		{"no artifact of an image", strings.Replace(ex, "  "+probeLine+"\n", "", 1),
			`release: service probe: the release has no artifact of registry.example.internal/crafter/probe`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.doc == ex {
				t.Fatal("the case did not change the example")
			}
			_, err := Parse([]byte(c.doc))
			if err == nil || !strings.HasPrefix(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
		})
	}
}

func TestRevisionIsOptional(t *testing.T) {
	ex := string(exampleBytes(t))
	r, err := Parse([]byte(strings.Replace(ex, "revision: a1b2c3d4e5f60718293a4b5c6d7e8f9012345678   #", "#", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if r.Revision != "" {
		t.Fatalf("revision %q", r.Revision)
	}
}

func TestDescriptionIsOptional(t *testing.T) {
	r, err := Parse(withoutDescription(t))
	if err != nil {
		t.Fatal(err)
	}
	if r.Description != nil {
		t.Fatalf("description %+v", r.Description)
	}
}

// withoutDescription is the example without its description and revision.
func withoutDescription(t *testing.T) []byte {
	t.Helper()
	ex := string(exampleBytes(t))
	ex = strings.Replace(ex, "revision: a1b2c3d4e5f60718293a4b5c6d7e8f9012345678   #", "#", 1)
	i := strings.Index(ex, "description:")
	j := strings.Index(ex, "artifacts:")
	return []byte(ex[:i] + ex[j:])
}

func TestYAMLRoundTrip(t *testing.T) {
	for name, doc := range map[string][]byte{"example": exampleBytes(t), "without revision and description": withoutDescription(t)} {
		t.Run(name, func(t *testing.T) {
			r, err := Parse(doc)
			if err != nil {
				t.Fatal(err)
			}
			out, err := r.YAML()
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(out), `version: "14"`) || !strings.Contains(string(out), "\n  product: crafter\n") {
				t.Fatalf("output:\n%s", out)
			}
			back, err := Parse(out)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if back.Digest() != r.Digest() {
				t.Fatalf("digests differ:\n%s", out)
			}
		})
	}
}

func TestDigestIsStable(t *testing.T) {
	a, err := Parse(exampleBytes(t))
	if err != nil {
		t.Fatal(err)
	}
	reordered := `artifacts:
    registry.example.internal/crafter/probe: {modified: true, revision: a1b2c3d4e5f60718293a4b5c6d7e8f9012345678, version: "5"}
    registry.example.internal/crafter/dev:
      revision: 9f8e7d6c5b4a39281706f5e4d3c2b1a098765432
      version: "14"
`
	ex := string(exampleBytes(t))
	body := ex[strings.Index(ex, "format:"):strings.Index(ex, "artifacts:")]
	b, err := Parse([]byte(reordered + body))
	if err != nil {
		t.Fatal(err)
	}
	if a.Digest() != b.Digest() {
		t.Fatalf("digests differ: %s %s", a.Digest(), b.Digest())
	}
	changed := strings.Replace(ex, `version: "14"`, `version: "15"`, 1)
	c, err := Parse([]byte(changed))
	if err != nil {
		t.Fatal(err)
	}
	if a.Digest() == c.Digest() {
		t.Fatal("digest did not change with the artifact version")
	}
}

func TestDigestUsesUTCAndParamText(t *testing.T) {
	ex := string(exampleBytes(t))
	a, err := Parse([]byte(ex))
	if err != nil {
		t.Fatal(err)
	}
	zone, err := Parse([]byte(strings.Replace(ex, "created: 2026-12-03T10:00:00Z", "created: 2026-12-03T13:00:00+03:00", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if a.Digest() != zone.Digest() {
		t.Fatal("the same moment in another zone must give the same digest")
	}
	text, err := Parse([]byte(strings.Replace(ex, "      port: 3000\n      networks", "      port: 3000.0\n      networks", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if a.Digest() == text.Digest() {
		t.Fatal("3000 and 3000.0 are different texts and must change the digest")
	}
}

func TestUnknownKeyErrorHasNoGoTypes(t *testing.T) {
	data, err := os.ReadFile("../../examples/release.yaml")
	if err != nil {
		t.Fatal(err)
	}
	_, err = Parse(append(data, []byte("colour: red\n")...))
	if err == nil || !strings.Contains(err.Error(), `unknown key "colour"`) || strings.Contains(err.Error(), "type ") ||
		!strings.HasPrefix(err.Error(), "release: ") {
		t.Errorf("err = %v", err)
	}
}

// TestParseErrorsNameNoGoType: what a release document got wrong is said
// in plain words, without Go types.
func TestParseErrorsNameNoGoType(t *testing.T) {
	for _, c := range []struct{ doc, want string }{
		{"garbage\n", "release: line 1: wrong kind of value: a mapping is expected"},
		{"format: x\n", "release: line 1: wrong kind of value: an integer is expected"},
		{"format: 1\ncreated: [a]\n", "release: line 2: wrong kind of value: a time such as 2026-12-03T10:00:00Z is expected"},
		{"format: 1\ncolour: red\n", `release: line 2: unknown key "colour"`},
	} {
		_, err := Parse([]byte(c.doc))
		if err == nil || err.Error() != c.want {
			t.Errorf("%q: %v, want %q", c.doc, err, c.want)
		}
	}
}
