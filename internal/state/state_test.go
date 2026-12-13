package state

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func exampleBytes(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile("../../examples/state.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestParseStateExample(t *testing.T) {
	s, err := Parse(exampleBytes(t))
	if err != nil {
		t.Fatal(err)
	}
	dev := s.Services["dev"]
	if s.Product != "crafter" || s.Environment != "testing" || s.Revision != 41 || s.Source != "release 118" {
		t.Fatalf("header: %+v", s)
	}
	if dev.Artifact.Version != "14" || dev.Secrets["db_password"] != 3 || dev.Where["role"] != "web" {
		t.Fatalf("dev: %+v", dev)
	}
	if len(s.Services) != 4 {
		t.Fatalf("%d services", len(s.Services))
	}
	ds := s.Services["dev-static"]
	if want := []Kept{{Version: "13", Revision: ds.Kept[0].Revision}, {Version: "12"}}; ds.KeepVersions != 2 ||
		ds.Kept[0].Revision == "" || !reflect.DeepEqual(ds.Kept, want) {
		t.Fatalf("dev-static: %+v", ds)
	}
}

const head = "format: 1\nproduct: p\nenvironment: e\nservices:\n  s:\n    module: docker\n    artifact: {ref: r, version: \"1\"}\n"

func TestSecretsListAndMap(t *testing.T) {
	s, err := Parse([]byte(head + "    secrets: [a, b]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if want := (Secrets{"a": 0, "b": 0}); !reflect.DeepEqual(s.Services["s"].Secrets, want) {
		t.Fatalf("list: %v", s.Services["s"].Secrets)
	}
	s, err = Parse([]byte(head + "    secrets: {a: 3, b: }\n"))
	if err != nil {
		t.Fatal(err)
	}
	if want := (Secrets{"a": 3, "b": 0}); !reflect.DeepEqual(s.Services["s"].Secrets, want) {
		t.Fatalf("map: %v", s.Services["s"].Secrets)
	}
	out, err := s.YAML()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "secrets:\n      a: 3\n      b: 0\n") {
		t.Fatalf("secrets are not a block map:\n%s", out)
	}
}

func TestYAMLRoundTrip(t *testing.T) {
	s, err := Parse(exampleBytes(t))
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.YAML()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := s.YAML()
	if !bytes.Equal(a, b) {
		t.Fatal("two calls differ")
	}
	back, err := Parse(a)
	if err != nil {
		t.Fatalf("%v\n%s", err, a)
	}
	if !reflect.DeepEqual(s, back) {
		t.Fatalf("round trip differs:\n%s", a)
	}
}

func TestContentHashIgnoresRevisionAndSource(t *testing.T) {
	a, err := Parse(exampleBytes(t))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := Parse(exampleBytes(t))
	b.Revision, b.Source = 99, "manual"
	dev := b.Services["dev"]
	dev.Artifact.Revision = "other"
	b.Services["dev"] = dev
	if a.ContentHash() != b.ContentHash() {
		t.Fatal("hash depends on revision, source or artifact revision")
	}
	if !a.Services["dev"].Equal(b.Services["dev"]) {
		t.Fatal("services differ only in artifact revision")
	}
	dev.Artifact.Version = "15"
	b.Services["dev"] = dev
	if a.ContentHash() == b.ContentHash() || a.Services["dev"].Equal(dev) {
		t.Fatal("a changed version must change hash and equality")
	}
}

func TestEqualComparesParamsByText(t *testing.T) {
	a := Service{Module: "m", Params: map[string]any{"n": json.Number("3"), "m": map[string]any{"x": json.Number("1")}}}
	b := Service{Module: "m", Params: map[string]any{"m": map[string]any{"x": json.Number("1")}, "n": json.Number("3")}}
	if !a.Equal(b) {
		t.Fatal("key order must not matter")
	}
	b.Params["n"] = json.Number("3.0")
	if a.Equal(b) {
		t.Fatal("3 and 3.0 are different texts in the container")
	}
	hashA := (&State{Services: map[string]Service{"s": a}}).ContentHash()
	hashB := (&State{Services: map[string]Service{"s": b}}).ContentHash()
	if hashA == hashB {
		t.Fatal("3 and 3.0 must hash differently")
	}
	if !(Service{Module: "m"}).Equal(Service{Module: "m", Params: map[string]any{}, Where: map[string]string{}, Secrets: Secrets{}}) {
		t.Fatal("nil and empty are equal")
	}
}

func TestYAMLRoundTripKeepsParamsAndHash(t *testing.T) {
	doc := head + "    params: {VERSION: \"1.10\", ratio: 0.50, n: 3.0, big: 1147161170000000001, s: \"true\", env: {A: \"0.50\"}}\n"
	s, err := Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.YAML()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`VERSION: "1.10"`, "ratio: 0.50\n", `"n": 3.0`, `s: "true"`, `A: "0.50"`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	back, err := Parse(out)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !back.Services["s"].Equal(s.Services["s"]) || back.ContentHash() != s.ContentHash() {
		t.Fatalf("round trip changed the state:\n%s", out)
	}
}

func TestParseRejectsSecondDocumentAndNegativeRevision(t *testing.T) {
	_, err := Parse([]byte(head + "---\nformat: 1\n"))
	if err == nil || !strings.Contains(err.Error(), "state holds more than one YAML document") {
		t.Fatalf("got %v", err)
	}
	_, err = Parse([]byte(strings.Replace(head, "format: 1", "format: 1\nrevision: -1", 1)))
	if err == nil || !strings.Contains(err.Error(), "revision") {
		t.Fatalf("got %v", err)
	}
}

func TestParseStateRejects(t *testing.T) {
	cases := []struct{ name, doc, want string }{
		{"unknown key", head + "    bogus: 1\n", "bogus"},
		{"format", strings.Replace(head, "format: 1", "format: 2", 1), "unsupported state format 2"},
		{"no module", strings.Replace(head, "    module: docker\n", "", 1), "module"},
		{"no ref", strings.Replace(head, "ref: r, ", "", 1), "ref"},
		{"unquoted version", strings.Replace(head, `"1"`, "1", 1), "quoted"},
		{"bad product", strings.Replace(head, "product: p", "product: P", 1), "product"},
		{"bad environment", strings.Replace(head, "environment: e", "environment: _e", 1), "environment"},
		{"bad service", strings.Replace(head, "  s:", "  S:", 1), "service"},
		{"bad secret", head + "    secrets: [DB]\n", "DB"},
		{"bad secret map", head + "    secrets: {DB: 1}\n", "DB"},
		{"secret version", head + "    secrets: {db: x}\n", "db"},
		{"repeated secret", head + "    secrets: {db: 1, db: 2}\n", `secret "db" is repeated`},
		{"module path", strings.Replace(head, "module: docker", "module: ../tool", 1), `module name "../tool"`},
		{"ref flag", strings.Replace(head, "ref: r,", "ref: -r,", 1), `artifact.ref "-r"`},
		{"version newline", strings.Replace(head, `"1"`, `"1\n2"`, 1), `artifact.version "1\n2"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Parse([]byte(c.doc))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want it to contain %q", err, c.want)
			}
		})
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
			_, err := Parse([]byte(head + "    params: " + params + "\n"))
			if err == nil || !strings.Contains(err.Error(), `params.`) ||
				!strings.Contains(err.Error(), ".inf and .nan are not allowed") {
				t.Fatalf("%s %s: got %v", v, name, err)
			}
		}
	}
}

func TestUnknownKeyErrorHasNoGoTypes(t *testing.T) {
	data, err := os.ReadFile("../../examples/state.yaml")
	if err != nil {
		t.Fatal(err)
	}
	_, err = Parse(append(data, []byte("colour: red\n")...))
	if err == nil || !strings.Contains(err.Error(), `unknown key "colour"`) || strings.Contains(err.Error(), "type ") ||
		!strings.HasPrefix(err.Error(), "state: ") {
		t.Errorf("err = %v", err)
	}
}

func TestSameReleaseIgnoresWhereOnly(t *testing.T) {
	a := Service{Module: "m", Artifact: Artifact{Ref: "img/web", Version: "1", Revision: "abc"},
		Where: map[string]string{"role": "web"}, Secrets: Secrets{"db": 2}, Params: map[string]any{"port": json.Number("80")}}
	b := a
	b.Where = map[string]string{"role": "edge"}
	b.Artifact.Revision = "def"
	if !a.SameRelease(b) {
		t.Fatal("where and the artifact revision are not part of a release")
	}
	if a.Equal(b) {
		t.Fatal("Equal still compares where")
	}
	for name, change := range map[string]func(*Service){
		"module":  func(s *Service) { s.Module = "other" },
		"ref":     func(s *Service) { s.Artifact.Ref = "img/other" },
		"version": func(s *Service) { s.Artifact.Version = "2" },
		"secrets": func(s *Service) { s.Secrets = Secrets{"db": 3} },
		"params":  func(s *Service) { s.Params = map[string]any{"port": json.Number("81")} },
	} {
		c := a
		change(&c)
		if a.SameRelease(c) {
			t.Errorf("%s: a change of what the module is given is another release", name)
		}
	}
}

func TestArtifactText(t *testing.T) {
	cases := []struct {
		a    Artifact
		want string
	}{
		{Artifact{Version: "14"}, "14"},
		{Artifact{Version: "14", Revision: "9f8e7d6c5b4a"}, "14 (9f8e7d6)"},
		{Artifact{Version: "16", Revision: "a1b2c3d4e5f6", Modified: true}, "16 (a1b2c3d, modified tree)"},
		{Artifact{Version: "16", Modified: true}, "16 (modified tree)"},
	}
	for _, tc := range cases {
		if got := tc.a.Text(); got != tc.want {
			t.Errorf("got %q want %q", got, tc.want)
		}
	}
}

func TestParseReadsModified(t *testing.T) {
	doc := "format: 1\nproduct: p\nenvironment: e\nservices:\n  s:\n    module: docker\n" +
		"    artifact: { ref: r, version: \"16\", revision: a1b2c3d4, modified: true }\n"
	s, err := Parse([]byte(doc))
	if err != nil || !s.Services["s"].Artifact.Modified {
		t.Fatalf("%+v %v", s, err)
	}
	out, err := s.YAML()
	if err != nil || !strings.Contains(string(out), "modified: true") {
		t.Errorf("yaml: %s %v", out, err)
	}
	plain, err := Parse([]byte(head))
	if err != nil {
		t.Fatal(err)
	}
	out, err = plain.YAML()
	if err != nil || strings.Contains(string(out), "modified") {
		t.Errorf("yaml without the mark: %s %v", out, err)
	}
}

func TestParseRejectsModifiedThatIsNotABoolean(t *testing.T) {
	doc := "format: 1\nproduct: p\nenvironment: e\nservices:\n  s:\n    module: docker\n" +
		"    artifact: { ref: r, version: \"1\", modified: yes-please }\n"
	_, err := Parse([]byte(doc))
	if err == nil || !strings.Contains(err.Error(), `artifact modified must be true or false, got "yes-please"`) {
		t.Errorf("err = %v", err)
	}
}

func TestModifiedDoesNotCount(t *testing.T) {
	a, b := svc("1"), svc("1")
	b.Artifact.Modified = true
	if !a.Equal(b) || !a.SameRelease(b) {
		t.Error("Equal or SameRelease looks at modified")
	}
	sa := &State{Format: Format, Product: "p", Environment: "e", Services: map[string]Service{"s": a}}
	sb := &State{Format: Format, Product: "p", Environment: "e", Services: map[string]Service{"s": b}}
	if sa.ContentHash() != sb.ContentHash() {
		t.Error("ContentHash looks at modified")
	}
	if c := Diff(map[string]Service{"x": a}, map[string]Service{"x": b})[0]; c.Action != None {
		t.Errorf("diff: %+v", c)
	}
}

func TestShortCommit(t *testing.T) {
	for in, want := range map[string]string{
		"":         "",
		"a1b2c3d":  "a1b2c3d",
		"a1b2c3d4": "a1b2c3d",
		"жжжжжжжж": "жжжжжжж",
		"abcdefж":  "abcdefж",
		"abcdefжx": "abcdefж",
	} {
		if got := ShortCommit(in); got != want {
			t.Errorf("ShortCommit(%q) = %q, want %q", in, got, want)
		}
	}
	if got := CommitText("жжжжжжжж", true); got != "жжжжжжж, modified tree" {
		t.Errorf("CommitText %q", got)
	}
}

func TestParseKeptRejects(t *testing.T) {
	const prefix = "state: service \"s\": "
	cases := []struct{ name, doc, want string }{
		{"kept without keep_versions", head + "    kept: [{version: \"7\"}]\n", prefix + "kept needs keep_versions"},
		{"too many", head + "    keep_versions: 2\n    kept: [{version: \"7\"}, {version: \"6\"}, {version: \"5\"}]\n",
			prefix + "kept lists 3 versions, keep_versions is 2"},
		{"repeated", head + "    keep_versions: 2\n    kept: [{version: \"7\"}, {version: \"7\"}]\n", prefix + `kept version "7" is repeated`},
		{"current", head + "    keep_versions: 2\n    kept: [{version: \"1\"}]\n", prefix + `kept version "1" is the version of the artifact`},
		{"range", head + "    keep_versions: 21\n", prefix + "keep_versions must be between 0 and 20, got 21"},
		{"empty version", head + "    keep_versions: 2\n    kept: [{revision: abc}]\n", prefix + "kept.version must not be empty"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Parse([]byte(c.doc))
			if err == nil || err.Error() != c.want {
				t.Fatalf("got %v, want %q", err, c.want)
			}
		})
	}
	for doc, want := range map[string]string{
		head + "    keep_versions: 2\n    kept:\n      - { version: 7 }\n":                  `^state: line \d+: kept version must be a quoted string, got "7"$`,
		head + "    keep_versions: 2\n    kept:\n      - { version: \"7\", colour: red }\n": `^state: line \d+: kept: unknown key "colour"$`,
		head + "    keep_versions: 2\n    kept:\n      - \"7\"\n":                           `^state: line \d+: an entry of kept must be a mapping$`,
	} {
		_, err := Parse([]byte(doc))
		if err == nil || !regexp.MustCompile(want).MatchString(err.Error()) {
			t.Errorf("got %v, want %s", err, want)
		}
	}
}

func TestKeptEmptyIsNotAbsent(t *testing.T) {
	with, err1 := Parse([]byte(head + "    keep_versions: 2\n    kept: []\n"))
	without, err2 := Parse([]byte(head + "    keep_versions: 2\n"))
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	if k := with.Services["s"].Kept; k == nil || len(k) != 0 {
		t.Errorf("kept: [] reads as %#v", k)
	}
	if k := without.Services["s"].Kept; k != nil {
		t.Errorf("no key reads as %#v", k)
	}
	// kept: with no value (left behind after its last entry was deleted)
	// is the empty list too.
	for _, doc := range []string{head + "    keep_versions: 2\n    kept:\n", head + "    keep_versions: 2\n    kept: ~\n"} {
		null, err := Parse([]byte(doc))
		if err != nil {
			t.Fatal(err)
		}
		if k := null.Services["s"].Kept; k == nil || len(k) != 0 {
			t.Errorf("%q reads as %#v", doc, k)
		}
	}
}

func TestSameReleaseIgnoresKeepVersionsAndKept(t *testing.T) {
	a := Service{Module: "m", Artifact: Artifact{Ref: "r", Version: "8"}}
	b := a
	b.KeepVersions, b.Kept = 2, []Kept{{Version: "7"}}
	if !a.SameRelease(b) || !b.SameRelease(a) {
		t.Error("keep_versions and kept count in SameRelease")
	}
	if f := ReleaseFields("s", a, b); len(f) != 0 {
		t.Errorf("release fields %q", f)
	}
	if a.Equal(b) {
		t.Error("keep_versions and kept do not count in Equal")
	}
	b.Artifact.Version = "9"
	if a.SameRelease(b) {
		t.Error("another version is the same release")
	}
}

func TestStateWithKeptRoundTrips(t *testing.T) {
	s, err := Parse([]byte(head))
	if err != nil {
		t.Fatal(err)
	}
	svc := s.Services["s"]
	svc.KeepVersions = 2
	svc.Kept = []Kept{{Version: "7", Revision: "1a2b3c4d5e6f"}, {Version: "6"}}
	s.Services["s"] = svc
	out, err := s.YAML()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"keep_versions: 2\n", `version: "7"`, `version: "6"`, "revision: 1a2b3c4d5e6f"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	back, err := Parse(out)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !reflect.DeepEqual(s, back) {
		t.Fatalf("round trip differs:\n%s", out)
	}
}

func TestKeptCountsInEqualAndHash(t *testing.T) {
	one := func(s Service) *State { return &State{Services: map[string]Service{"s": s}} }
	base := svc("8")
	base.KeepVersions = 2
	base.Kept = []Kept{{Version: "7", Revision: "r7"}, {Version: "6"}}
	differ := map[string]func(*Service){
		"keep_versions": func(s *Service) { s.KeepVersions = 3 },
		"kept versions": func(s *Service) { s.Kept = []Kept{{Version: "7", Revision: "r7"}} },
		"kept order":    func(s *Service) { s.Kept = []Kept{{Version: "6"}, {Version: "7", Revision: "r7"}} },
	}
	for name, change := range differ {
		c := base
		change(&c)
		if base.Equal(c) || one(base).ContentHash() == one(c).ContentHash() {
			t.Errorf("%s: a change must change equality and the hash", name)
		}
	}
	info := base
	info.Kept = []Kept{{Version: "7", Revision: "other", Modified: true}, {Version: "6", Revision: "r6"}}
	if !base.Equal(info) || one(base).ContentHash() != one(info).ContentHash() {
		t.Error("the revision and the mark of kept must not count")
	}
	shorter := base
	shorter.Kept = []Kept{{Version: "6"}}
	if one(base).ContentHashWithoutKept() != one(shorter).ContentHashWithoutKept() {
		t.Error("ContentHashWithoutKept looks at kept")
	}
	plain, err := Parse([]byte(head + "    params: {port: 80}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := plain.ContentHash(); got != "2aae6a57a66282112efb3c272b222ef671c3b5305a3ced707f1de80132e2ca4c" {
		t.Errorf("the hash of a service without keep_versions changed: %s", got)
	}
	if plain.ContentHashWithoutKept() != plain.ContentHash() {
		t.Error("without kept the two hashes differ")
	}
}

func TestDigestIdentity(t *testing.T) {
	s := State{Format: Format, Product: "shop", Environment: "prod", VerifiedRelease: 2, Services: map[string]Service{
		"web": {Module: "docker", Artifact: Artifact{Ref: "app", Version: "2", Digest: "sha256:" + strings.Repeat("a", 64)}, KeepVersions: 1, Kept: []Kept{{Version: "1", Digest: "sha256:" + strings.Repeat("b", 64)}}},
	}}
	data, err := s.YAML()
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	svc := parsed.Services["web"]
	if parsed.VerifiedRelease != 0 || !svc.Equal(s.Services["web"]) || svc.Units("web")[1].Spec.Artifact.Digest != s.Services["web"].Kept[0].Digest {
		t.Fatalf("round trip: %s", data)
	}
	svc.Kept[0].Digest = ""
	if parsed.ContentHash() == s.ContentHash() || svc.Equal(s.Services["web"]) {
		t.Fatal("kept digest ignored")
	}
	if _, err := Parse(bytes.ReplaceAll(data, []byte("sha256:"), []byte("sha1:"))); err == nil {
		t.Fatal("invalid digest accepted")
	}
}
