package params

import (
	"encoding/json"
	"math/rand"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func parse(t *testing.T, src string) (Map, error) {
	t.Helper()
	var doc struct {
		Params Map `yaml:"params"`
	}
	err := yaml.Unmarshal([]byte("params:\n"+indent(src)), &doc)
	return doc.Params, err
}

func indent(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = "  " + l
	}
	return strings.Join(lines, "\n") + "\n"
}

func mustParse(t *testing.T, src string) Map {
	t.Helper()
	m, err := parse(t, src)
	if err != nil {
		t.Fatalf("%s: %v", src, err)
	}
	return m
}

func TestYAMLKeepsNumberText(t *testing.T) {
	m := mustParse(t, "{a: 0.50, b: 1.10, c: 1e3, d: 1147161170000000001, e: -0, f: 3, g: 3.0}")
	want := map[string]string{"a": "0.50", "b": "1.10", "c": "1e3", "d": "1147161170000000001", "e": "-0", "f": "3", "g": "3.0"}
	for k, text := range want {
		if n, ok := m[k].(json.Number); !ok || string(n) != text {
			t.Errorf("%s: got %#v, want json.Number(%q)", k, m[k], text)
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	const wantJSON = `{"a":0.50,"b":1.10,"c":1e3,"d":1147161170000000001,"e":-0,"f":3,"g":3.0}`
	if string(b) != wantJSON {
		t.Fatalf("json: %s", b)
	}
}

func TestYAMLRefusesOtherNumbers(t *testing.T) {
	for _, text := range []string{"0x10", "0o17", "010", "1_000", "+5", ".5", "5."} {
		_, err := parse(t, "PORT: "+text)
		if err == nil || !strings.Contains(err.Error(), "in quotes") || !strings.Contains(err.Error(), `"`+text+`"`) ||
			!strings.Contains(err.Error(), "line 2: params.PORT") {
			t.Errorf("%s: error %v", text, err)
		}
	}
	for _, text := range []string{".inf", "-.inf", ".NaN"} {
		_, err := parse(t, "x: "+text)
		if err == nil || !strings.Contains(err.Error(), ".inf and .nan are not allowed") || !strings.Contains(err.Error(), "params.x") {
			t.Errorf("%s: error %v", text, err)
		}
	}
}

func TestYAMLScalars(t *testing.T) {
	m := mustParse(t, "{q: \"0.50\", y: yes, o: on, n: no, t: true, f: false, nul: ~, empty: , d: 2026-01-01}")
	want := Map{"q": "0.50", "y": "yes", "o": "on", "n": "no", "t": true, "f": false, "nul": nil, "empty": nil, "d": "2026-01-01"}
	if !reflect.DeepEqual(m, want) {
		t.Fatalf("got %#v", m)
	}
	for _, src := range []string{"x: True", "x: TRUE", "x: !!binary aGk=", "x: !custom 5", "x: !!set {a}"} {
		if _, err := parse(t, src); err == nil {
			t.Errorf("%s: want an error", src)
		}
	}
	_, err := parse(t, "x: True")
	if err == nil || !strings.Contains(err.Error(), `write "True" in quotes`) {
		t.Errorf("True: %v", err)
	}
	_, err = parse(t, "x: !!binary aGk=")
	if err == nil || !strings.Contains(err.Error(), "!!binary") {
		t.Errorf("binary: %v", err)
	}
}

func TestYAMLStructure(t *testing.T) {
	m := mustParse(t, "env: {A: x, nested: {b: [1, {c: d}]}}\nlist: [a, 2]\n")
	want := Map{
		"env":  map[string]any{"A": "x", "nested": map[string]any{"b": []any{json.Number("1"), map[string]any{"c": "d"}}}},
		"list": []any{"a", json.Number("2")},
	}
	if !reflect.DeepEqual(m, want) {
		t.Fatalf("got %#v", m)
	}
	cases := []struct{ src, want string }{
		{"1: x", "keys must be strings"},
		{"a: 1\na: 2", "repeated"},
		{"base: &b {x: 1}\nd:\n  <<: *b", "merge keys are not supported"},
		{"env: {KEY: 0x10}", "params.env.KEY"},
		{"list: [a, b, 0x10]", "params.list[2]"},
	}
	for _, c := range cases {
		if _, err := parse(t, c.src); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want %q", c.src, err, c.want)
		}
	}
	al := mustParse(t, "a: &s \"0.50\"\nb: *s\nc: &m {x: 1}\nd: *m\n")
	if al["b"] != "0.50" || !reflect.DeepEqual(al["d"], map[string]any{"x": json.Number("1")}) {
		t.Fatalf("aliases: %#v", al)
	}
	var top struct {
		P Map `yaml:"p"`
	}
	if err := yaml.Unmarshal([]byte("p: [1]"), &top); err == nil || !strings.Contains(err.Error(), "must be a mapping") {
		t.Fatalf("a list as params: %v", err)
	}
}

func TestYAMLAliasBombIsRefused(t *testing.T) {
	src := "l0: &l0 [x, x, x, x, x, x, x, x, x, x]\n"
	for i := 1; i <= 8; i++ {
		src += "l" + string(rune('0'+i)) + ": &l" + string(rune('0'+i)) + " [" + strings.Repeat("*l"+string(rune('0'+i-1))+", ", 10) + "]\n"
	}
	if _, err := parse(t, src); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("error %v", err)
	}
}

func TestRoundTripYAML(t *testing.T) {
	m := mustParse(t, "a: 0.50\ns: \"0.50\"\nb: \"true\"\nn: \"null\"\nbig: 99999999999999999999\ne: 1e3\nl: [1, \"2\", {z: 1, y: ~}]\nempty: {}\nel: []\nnl: \"a\\nb\"\n")
	out, err := yaml.Marshal(struct {
		Params Map `yaml:"params"`
	}{m})
	if err != nil {
		t.Fatal(err)
	}
	text := string(out)
	for _, want := range []string{"a: 0.50\n", `s: "0.50"`, `b: "true"`, `"n": "null"`, "e: 1e3\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("output lacks %q:\n%s", want, text)
		}
	}
	var back struct {
		Params Map `yaml:"params"`
	}
	if err := yaml.Unmarshal(out, &back); err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	if !Equal(m, back.Params) {
		t.Fatalf("not equal after the round trip:\n%s\n%#v\n%#v", text, m, back.Params)
	}
}

func TestMarshalYAMLRefusesUnknownTypes(t *testing.T) {
	if _, err := (Map{"a": 3}).MarshalYAML(); err == nil {
		t.Fatal("a Go int is not a params value")
	}
}

func TestJSONKeepsNumberText(t *testing.T) {
	var m Map
	if err := json.Unmarshal([]byte(`{"a":0.50,"big":1147161170000000001,"n":{"x":[1.0]}}`), &m); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"a":0.50,"big":1147161170000000001,"n":{"x":[1.0]}}` {
		t.Fatalf("got %s", b)
	}
	var null Map
	if err := json.Unmarshal([]byte(`null`), &null); err != nil || null != nil {
		t.Fatalf("null: %v %v", null, err)
	}
	if err := json.Unmarshal([]byte(`[1]`), &m); err == nil {
		t.Fatal("a list is not params")
	}
}

func TestEqualAndCanonical(t *testing.T) {
	a := mustParse(t, "{x: 3, y: {p: 1, q: [a, b]}}")
	b := mustParse(t, "{y: {q: [a, b], p: 1}, x: 3}")
	c := mustParse(t, "{x: 3.0, y: {p: 1, q: [a, b]}}")
	if !Equal(a, b) || string(Canonical(a)) != string(Canonical(b)) {
		t.Fatal("key order must not matter")
	}
	if Equal(a, c) || string(Canonical(a)) == string(Canonical(c)) {
		t.Fatal("3 and 3.0 are different texts")
	}
	if !Equal(nil, Map{}) || string(Canonical(nil)) != "{}" || string(Canonical(Map{})) != "{}" {
		t.Fatal("nil and empty are equal")
	}
	if Equal(Map{"k": nil}, Map{}) {
		t.Fatal("a nil value is not a missing key")
	}
	if Equal(Map{"k": "3"}, Map{"k": json.Number("3")}) {
		t.Fatal("string 3 and number 3 differ")
	}
	got := string(Canonical(Map{"b": json.Number("1.0"), "a": []any{"<&>", true, nil}}))
	if got != `{"a":["<&>",true,null],"b":1.0}` {
		t.Fatalf("canonical: %s", got)
	}
}

func TestMergeAndClone(t *testing.T) {
	base := Map{"a": json.Number("1"), "m": map[string]any{"x": "1", "y": "2"}, "l": []any{"a"}}
	over := Map{"m": map[string]any{"y": "3", "z": "4"}, "l": []any{"b"}, "s": "new"}
	got := Merge(base, over)
	want := Map{"a": json.Number("1"), "m": map[string]any{"x": "1", "y": "3", "z": "4"}, "l": []any{"b"}, "s": "new"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v", got)
	}
	if !Equal(base, Map{"a": json.Number("1"), "m": map[string]any{"x": "1", "y": "2"}, "l": []any{"a"}}) {
		t.Fatal("base was modified")
	}
	// a scalar replaces a map and a map replaces a scalar
	if g := Merge(Map{"k": map[string]any{"x": "1"}}, Map{"k": "s"}); g["k"] != "s" {
		t.Fatalf("scalar over map: %#v", g)
	}
	if g := Merge(Map{"k": "s"}, Map{"k": map[string]any{"x": "1"}}); !reflect.DeepEqual(g["k"], map[string]any{"x": "1"}) {
		t.Fatalf("map over scalar: %#v", g)
	}
	// no shared memory
	got["m"].(map[string]any)["x"] = "changed"
	got["l"].([]any)[0] = "changed"
	over["m"].(map[string]any)["z"] = "changed"
	if base["m"].(map[string]any)["x"] != "1" || over["l"].([]any)[0] != "b" || got["m"].(map[string]any)["z"] != "4" {
		t.Fatal("the result shares memory with the inputs")
	}
	if Merge(nil, nil) == nil {
		t.Fatal("the result is not nil")
	}
	cl := base.Clone()
	cl["m"].(map[string]any)["x"] = "changed"
	if base["m"].(map[string]any)["x"] != "1" || !Equal(base.Clone(), base) || Map(nil).Clone() != nil {
		t.Fatal("clone")
	}
}

func roundTrip(t *testing.T, m Map) Map {
	t.Helper()
	out, err := yaml.Marshal(struct {
		Params Map `yaml:"params"`
	}{m})
	if err != nil {
		t.Fatal(err)
	}
	var back struct {
		Params Map `yaml:"params"`
	}
	if err := yaml.Unmarshal(out, &back); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !Equal(m, back.Params) || string(Canonical(m)) != string(Canonical(back.Params)) {
		t.Fatalf("round trip changed %#v\nyaml:\n%s\nback: %#v", m, out, back.Params)
	}
	return back.Params
}

func TestOutOfRangeNumbersKeepTheirText(t *testing.T) {
	for _, text := range []string{"1e400", "1e999999999", strings.Repeat("9", 310)} {
		m := mustParse(t, "x: "+text+"\ns: \""+text+"\"\n")
		if m["x"] != json.Number(text) || m["s"] != text {
			t.Fatalf("%s: got %#v", text, m)
		}
		b, _ := json.Marshal(m)
		if !strings.Contains(string(b), `"x":`+text+`}`) {
			t.Fatalf("json: %s", b)
		}
		back := roundTrip(t, m)
		if back["x"] != json.Number(text) || back["s"] != text {
			t.Fatalf("back: %#v", back)
		}
		var fromJSON Map
		if err := json.Unmarshal([]byte(`{"x":`+text+`}`), &fromJSON); err != nil {
			t.Fatal(err)
		}
		if got := roundTrip(t, fromJSON); got["x"] != json.Number(text) {
			t.Fatalf("json origin: %#v", got)
		}
	}
}

func TestKeysRoundTrip(t *testing.T) {
	m := Map{}
	for _, k := range []string{"<<", "1", "true", "null", "~", "a b", "1.5", "", "crafter.route.path", "yes", "k-1"} {
		m[k] = "v"
	}
	roundTrip(t, m)
	got := mustParse(t, "\"<<\": x\n")
	if got["<<"] != "x" {
		t.Fatalf("quoted << is an ordinary key: %#v", got)
	}
}

func TestAwkwardStringsRoundTrip(t *testing.T) {
	list := []string{"", " ", "\n", "a\n", "a\nb", "\ta", " a ", "#x", "a: b", "- a", "'", "\"", "\\", "é",
		"\u0000", "yes", "null", "~", "true", "1.10", "0x10", "2026-01-01", "<<", "1e400", "a\r\nb", "\n\n x\n", "@a", "%a", "*a", "&a", "! a", "[a]", "{a}", "a #b", "---", "..."}
	for _, s := range list {
		roundTrip(t, Map{"k": s, "l": []any{s}, "n": map[string]any{"k": s}})
	}
	rnd := rand.New(rand.NewSource(1))
	alphabet := []rune(" \n\t\r#:-'\"\\é01.e+-~<>&*!%@[]{},?|a")
	for i := 0; i < 500; i++ {
		var b strings.Builder
		for j := rnd.Intn(8); j > 0; j-- {
			b.WriteRune(alphabet[rnd.Intn(len(alphabet))])
		}
		roundTrip(t, Map{"k": b.String()})
	}
}

func TestExplicitTagsAreWrittenOrRefused(t *testing.T) {
	for _, src := range []string{"x: !!null foo", "x: !!int abc", "x: !!bool maybe", "x: !!float 0x1"} {
		if _, err := parse(t, src); err == nil {
			t.Errorf("%s: want an error", src)
		}
	}
	m := mustParse(t, "a: !!str 1.10\nb: !!null ~\nc: !!int 5\nd: !!float 1.50")
	want := Map{"a": "1.10", "b": nil, "c": json.Number("5"), "d": json.Number("1.50")}
	if !reflect.DeepEqual(m, want) {
		t.Fatalf("got %#v", m)
	}
}
