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

func TestParseReleaseExample(t *testing.T) {
	r, err := Parse(exampleBytes(t))
	if err != nil {
		t.Fatal(err)
	}
	if r.Product != "crafter" || r.Artifacts["dev"].Version != "14" {
		t.Fatalf("product %q, dev %+v", r.Product, r.Artifacts["dev"])
	}
	if _, ok := r.Spec.Services["dev"]; !ok {
		t.Fatal("spec has no dev service")
	}
	if r.Created.IsZero() || r.Subject == "" {
		t.Fatal("created or subject not read")
	}
}

func TestParseReleaseRejects(t *testing.T) {
	ex := string(exampleBytes(t))
	cases := []struct{ name, doc, want string }{
		{"format", strings.Replace(ex, "format: 1", "format: 2", 1), "unsupported release format 2"},
		{"no revision", strings.Replace(ex, "revision: a1b2c3d4e5f60718293a4b5c6d7e8f9012345678   #", "#", 1), "revision"},
		{"product mismatch", strings.Replace(ex, "\n  product: crafter", "\n  product: other", 1), "other"},
		{"unknown key", ex + "extra: 1\n", "extra"},
		{"invalid spec", strings.Replace(ex, "defaults:\n    module: docker\n", "defaults:\n", 1), "spec: "},
		{"unquoted version", strings.Replace(ex, `version: "14"`, "version: 14", 1), "quoted"},
		{"artifact without ref", strings.Replace(ex, "ref: registry.example.internal/crafter/probe, ", "", 1), "ref"},
		{"non-finite param", strings.Replace(ex, "      port: 3000\n      networks", "      port: .inf\n      networks", 1), "params.port: .inf and .nan are not allowed"},
		{"no created", strings.Replace(ex, "created: 2026-12-03T10:00:00Z", "", 1), "release: created is required"},
		{"two documents", ex + "---\nformat: 1\n", "release holds more than one YAML document"},
		{"hex param", strings.Replace(ex, "      port: 3000\n      networks", "      port: 0x10\n      networks", 1), `params.port: write "0x10" in quotes`},
		{"no spec", ex[:strings.Index(ex, "spec:")] + ex[strings.Index(ex, "artifacts:"):], "spec"},
		{"module path", strings.Replace(ex, "{ module: docker, ref: registry.example.internal/crafter/probe", "{ module: ../tool, ref: registry.example.internal/crafter/probe", 1), `module name "../tool"`},
		{"ref flag", strings.Replace(ex, "ref: registry.example.internal/crafter/probe", "ref: --help", 1), `artifact probe: artifact.ref "--help"`},
		{"no artifact of a build", ex[:strings.LastIndex(ex, "  probe:")], `release: service probe: the release has no artifact of build "probe"`},
		{"artifact of another module", strings.Replace(ex, "module: docker\n      build: dev", "module: command\n      build: dev", 1), `release: service dev: module command, but the artifact of build "dev" is of module docker`},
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

func TestDigestIsStable(t *testing.T) {
	a, err := Parse(exampleBytes(t))
	if err != nil {
		t.Fatal(err)
	}
	reordered := `artifacts:
    probe: {revision: a1b2c3d4e5f60718293a4b5c6d7e8f9012345678, version: "5", ref: registry.example.internal/crafter/probe, module: docker}
    dev:
      version: "14"
      revision: 9f8e7d6c5b4a39281706f5e4d3c2b1a098765432
      ref: registry.example.internal/crafter/dev
      module: docker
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
