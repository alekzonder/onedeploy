// Package params holds the free-form parameters of a service.
//
// Params are written in YAML and travel as JSON to a module. A scalar is
// delivered exactly as written or refused with an error that asks for quotes:
// a number keeps its text (1.10 stays 1.10), a string stays a string, and
// the spellings yaml would silently convert (0x10, True, 010) are errors.
package params

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Map is a params mapping. Its values are only: string, bool, nil,
// json.Number, []any and map[string]any (a Map is accepted where a nested
// map is expected).
type Map map[string]any

// maxValues bounds the number of values one params mapping may expand to,
// so that a document of nested aliases cannot exhaust memory.
const maxValues = 100000

var jsonNumberRe = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)

// UnmarshalYAML reads params by the rules in the package comment. Errors
// read "line N: params.env.KEY: ...".
func (m *Map) UnmarshalYAML(n *yaml.Node) error {
	d := &decoder{}
	line := n.Line
	for n.Kind == yaml.AliasNode {
		line = n.Line
		n = n.Alias
	}
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: params must be a mapping", line)
	}
	v, err := d.value(n, line, "params", map[*yaml.Node]bool{})
	if err != nil {
		return err
	}
	*m = Map(v.(map[string]any))
	return nil
}

type decoder struct{ count int }

func (d *decoder) value(n *yaml.Node, line int, path string, aliases map[*yaml.Node]bool) (any, error) {
	if d.count++; d.count > maxValues {
		return nil, fmt.Errorf("line %d: %s: params are too large (check the aliases)", line, path)
	}
	switch n.Kind {
	case yaml.AliasNode:
		if aliases[n.Alias] {
			return nil, fmt.Errorf("line %d: %s: an alias refers to itself", n.Line, path)
		}
		aliases[n.Alias] = true
		defer delete(aliases, n.Alias)
		return d.value(n.Alias, n.Line, path, aliases)
	case yaml.MappingNode:
		if t := n.ShortTag(); t != "!!map" {
			return nil, fmt.Errorf("line %d: %s: unsupported tag %q", n.Line, path, t)
		}
		return d.mapping(n, path, aliases)
	case yaml.SequenceNode:
		if t := n.ShortTag(); t != "!!seq" {
			return nil, fmt.Errorf("line %d: %s: unsupported tag %q", n.Line, path, t)
		}
		out := make([]any, 0, len(n.Content))
		for i, item := range n.Content {
			v, err := d.value(item, item.Line, fmt.Sprintf("%s[%d]", path, i), aliases)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case yaml.ScalarNode:
		return scalar(n, path)
	}
	return nil, fmt.Errorf("line %d: %s: unsupported value", line, path)
}

func (d *decoder) mapping(n *yaml.Node, path string, aliases map[*yaml.Node]bool) (any, error) {
	out := make(map[string]any, len(n.Content)/2)
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if k.ShortTag() == "!!merge" {
			return nil, fmt.Errorf("line %d: %s: merge keys are not supported in params", k.Line, path)
		}
		for k.Kind == yaml.AliasNode {
			k = k.Alias
		}
		if k.Kind != yaml.ScalarNode || k.ShortTag() != "!!str" {
			return nil, fmt.Errorf("line %d: %s: keys must be strings, got %q (write it in quotes)", k.Line, path, k.Value)
		}
		if _, dup := out[k.Value]; dup {
			return nil, fmt.Errorf("line %d: %s: key %q is repeated", k.Line, path, k.Value)
		}
		val, err := d.value(v, v.Line, path+"."+k.Value, aliases)
		if err != nil {
			return nil, err
		}
		out[k.Value] = val
	}
	return out, nil
}

// plainUntagged reports whether a scalar was written without quotes, block
// style or an explicit tag.
func plainUntagged(n *yaml.Node) bool {
	return n.Style&(yaml.TaggedStyle|yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) == 0
}

func scalar(n *yaml.Node, path string) (any, error) {
	// The rule is by text, not by what yaml.v3 can parse: a plain number
	// literal is a number even when it is out of the float64 range (1e400,
	// which yaml.v3 resolves as a string).
	if plainUntagged(n) && jsonNumberRe.MatchString(n.Value) {
		return json.Number(n.Value), nil
	}
	switch tag := n.ShortTag(); tag {
	case "!!str", "!!timestamp":
		return n.Value, nil
	case "!!null":
		switch n.Value {
		case "", "~", "null", "Null", "NULL":
			return nil, nil
		}
		return nil, fmt.Errorf("line %d: %s: write %q in quotes (only null, Null, NULL, ~ and nothing are null)", n.Line, path, n.Value)
	case "!!bool":
		switch n.Value {
		case "true":
			return true, nil
		case "false":
			return false, nil
		}
		return nil, fmt.Errorf("line %d: %s: write %q in quotes (only true and false are booleans)", n.Line, path, n.Value)
	case "!!int", "!!float":
		if jsonNumberRe.MatchString(n.Value) {
			return json.Number(n.Value), nil
		}
		switch strings.TrimLeft(strings.ToLower(n.Value), "+-") {
		case ".inf", ".nan":
			return nil, fmt.Errorf("line %d: %s: .inf and .nan are not allowed", n.Line, path)
		}
		return nil, fmt.Errorf("line %d: %s: write %q in quotes (only plain decimal numbers are delivered as written)", n.Line, path, n.Value)
	default:
		return nil, fmt.Errorf("line %d: %s: unsupported tag %q", n.Line, path, tag)
	}
}

// MarshalYAML renders the mapping with sorted keys. A number is written
// plain with its text; a string that would read back as a number, a boolean
// or null is quoted by the yaml encoder.
func (m Map) MarshalYAML() (any, error) {
	return mappingNode(m)
}

func mappingNode(m map[string]any) (*yaml.Node, error) {
	n := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	if len(m) == 0 {
		n.Style = yaml.FlowStyle
		return n, nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v, err := valueNode(m[k])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", k, err)
		}
		n.Content = append(n.Content, keyNode(k), v)
	}
	return n, nil
}

var plainKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)

// keyNode writes a key plain only when it is a simple word that yaml reads
// back as the same string; every other key (<<, 1, true, ~, "a b", "") is
// double-quoted.
func keyNode(k string) *yaml.Node {
	n := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k}
	switch strings.ToLower(k) {
	case "true", "false", "null", "yes", "no", "on", "off", "y", "n":
		n.Style = yaml.DoubleQuotedStyle
	default:
		if !plainKeyRe.MatchString(k) {
			n.Style = yaml.DoubleQuotedStyle
		}
	}
	return n
}

// stringNode double-quotes what must not be left to the encoder's choice:
// an empty string, text that reads as a number, and anything with a control
// character, a newline, a tab or a space at either end.
func stringNode(s string) *yaml.Node {
	n := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s}
	if s == "" || s == "<<" || jsonNumberRe.MatchString(s) || strings.TrimSpace(s) != s ||
		strings.IndexFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f || r == 0x85 || r == 0x2028 || r == 0x2029 }) >= 0 {
		n.Style = yaml.DoubleQuotedStyle
	}
	return n
}

func valueNode(v any) (*yaml.Node, error) {
	if m, ok := asMap(v); ok {
		return mappingNode(m)
	}
	switch t := v.(type) {
	case nil:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}, nil
	case string:
		return stringNode(t), nil
	case bool:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: fmt.Sprint(t)}, nil
	case json.Number:
		// No tag and plain: a plain number literal reads back as the same number (see scalar).
		return &yaml.Node{Kind: yaml.ScalarNode, Value: string(t)}, nil
	case []any:
		n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		if len(t) == 0 {
			n.Style = yaml.FlowStyle
		}
		for i, e := range t {
			c, err := valueNode(e)
			if err != nil {
				return nil, fmt.Errorf("[%d]: %w", i, err)
			}
			n.Content = append(n.Content, c)
		}
		return n, nil
	}
	return nil, fmt.Errorf("unsupported value of type %T", v)
}

// UnmarshalJSON reads params keeping numbers as json.Number, text intact.
func (m *Map) UnmarshalJSON(b []byte) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("params: unexpected data after the JSON value")
	}
	*m = Map(out)
	return nil
}

func asMap(v any) (map[string]any, bool) {
	switch t := v.(type) {
	case map[string]any:
		return t, true
	case Map:
		return t, true
	}
	return nil, false
}

// Clone returns a deep copy.
func (m Map) Clone() Map {
	if m == nil {
		return nil
	}
	return Map(cloneMap(m))
}

func cloneMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = cloneValue(v)
	}
	return out
}

func cloneValue(v any) any {
	if m, ok := asMap(v); ok {
		return cloneMap(m)
	}
	if l, ok := v.([]any); ok {
		out := make([]any, len(l))
		for i, e := range l {
			out[i] = cloneValue(e)
		}
		return out
	}
	return v
}

// Merge returns base overlaid with over: maps merge by key, any other value
// (scalars, lists) is replaced. The inputs are not modified and the result
// shares no memory with them. The result is never nil.
func Merge(base, over Map) Map {
	return Map(mergeMaps(base, over))
}

func mergeMaps(base, over map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(over))
	for k, v := range base {
		out[k] = cloneValue(v)
	}
	for k, v := range over {
		bm, bok := asMap(out[k])
		om, ook := asMap(v)
		if bok && ook {
			out[k] = mergeMaps(bm, om)
			continue
		}
		out[k] = cloneValue(v)
	}
	return out
}

// Equal compares by content. Numbers are compared by their text, so 3 and
// 3.0 differ. A nil map equals an empty one; a nil value is not a missing key.
func Equal(a, b Map) bool {
	return equalValue(map[string]any(a), map[string]any(b))
}

func equalValue(a, b any) bool {
	if am, ok := asMap(a); ok {
		bm, ok := asMap(b)
		if !ok || len(am) != len(bm) {
			return false
		}
		for k, av := range am {
			bv, present := bm[k]
			if !present || !equalValue(av, bv) {
				return false
			}
		}
		return true
	}
	if al, ok := a.([]any); ok {
		bl, ok := b.([]any)
		if !ok || len(al) != len(bl) {
			return false
		}
		for i := range al {
			if !equalValue(al[i], bl[i]) {
				return false
			}
		}
		return true
	}
	return reflect.DeepEqual(a, b)
}

// Canonical is deterministic JSON for hashing: keys sorted at every depth, no
// insignificant whitespace, numbers by text, no HTML escaping. Equal maps
// have the same Canonical form.
func Canonical(m Map) []byte {
	var buf bytes.Buffer
	writeCanonical(&buf, map[string]any(m))
	return buf.Bytes()
}

func writeCanonical(buf *bytes.Buffer, v any) {
	if m, ok := asMap(v); ok {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		buf.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			writeJSON(buf, k)
			buf.WriteByte(':')
			writeCanonical(buf, m[k])
		}
		buf.WriteByte('}')
		return
	}
	if l, ok := v.([]any); ok {
		buf.WriteByte('[')
		for i, e := range l {
			if i > 0 {
				buf.WriteByte(',')
			}
			writeCanonical(buf, e)
		}
		buf.WriteByte(']')
		return
	}
	writeJSON(buf, v)
}

// writeJSON writes a scalar; json.Number is written by its text.
func writeJSON(buf *bytes.Buffer, v any) {
	var tmp bytes.Buffer
	enc := json.NewEncoder(&tmp)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		panic(err) // params hold only JSON-encodable values
	}
	buf.Write(bytes.TrimRight(tmp.Bytes(), "\n"))
}
