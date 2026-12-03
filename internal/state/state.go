// Package state reads and writes the desired state of one environment.
package state

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"sort"

	"gopkg.in/yaml.v3"

	"github.com/alekzonder/onedeploy/internal/names"
	"github.com/alekzonder/onedeploy/internal/spec"
)

// Format is the only supported version of the state document.
const Format = 1

// Artifact is what a service runs.
type Artifact struct {
	Ref      string `yaml:"ref" json:"ref"`
	Version  string `yaml:"version" json:"version"`
	Revision string `yaml:"revision,omitempty" json:"revision,omitempty"` // the commit it was built from
}

// UnmarshalYAML reads an artifact, rejecting unknown keys and a version that
// is not a quoted string (7.4 would silently become a float).
func (a *Artifact) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: artifact must be a mapping", n.Line)
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		var dst *string
		switch k.Value {
		case "ref":
			dst = &a.Ref
		case "revision":
			dst = &a.Revision
		case "version":
			if v.Tag != "!!str" {
				return fmt.Errorf("line %d: artifact version must be a quoted string, got %q", v.Line, v.Value)
			}
			dst = &a.Version
		default:
			return fmt.Errorf("line %d: artifact: unknown key %q", k.Line, k.Value)
		}
		if err := v.Decode(dst); err != nil {
			return err
		}
	}
	return nil
}

// Secrets maps a secret name to its version; 0 means "the latest at plan time".
type Secrets map[string]int

// UnmarshalYAML accepts a list of names or a map name -> version (null = 0).
func (s *Secrets) UnmarshalYAML(n *yaml.Node) error {
	out := Secrets{}
	switch n.Kind {
	case yaml.SequenceNode:
		for _, item := range n.Content {
			if item.Kind != yaml.ScalarNode {
				return fmt.Errorf("line %d: a secret name must be a string", item.Line)
			}
			out[item.Value] = 0
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			if v.Tag == "!!null" {
				out[k.Value] = 0
				continue
			}
			var ver int
			if err := v.Decode(&ver); err != nil || ver < 0 {
				return fmt.Errorf("line %d: version of secret %q must be a non-negative integer", v.Line, k.Value)
			}
			out[k.Value] = ver
		}
	default:
		return fmt.Errorf("line %d: secrets must be a list of names or a map name -> version", n.Line)
	}
	*s = out
	return nil
}

// Service is one service in the environment.
type Service struct {
	Module   string            `yaml:"module" json:"module"`
	Artifact Artifact          `yaml:"artifact" json:"artifact"`
	Where    map[string]string `yaml:"where,omitempty" json:"where,omitempty"`
	Secrets  Secrets           `yaml:"secrets,omitempty" json:"secrets,omitempty"`
	Params   map[string]any    `yaml:"params" json:"params"`
}

// State is the desired state of one product in one environment.
type State struct {
	Format      int                `yaml:"format" json:"format"`
	Product     string             `yaml:"product" json:"product"`
	Environment string             `yaml:"environment" json:"environment"`
	Revision    int                `yaml:"revision,omitempty" json:"revision,omitempty"`
	Source      string             `yaml:"source,omitempty" json:"source,omitempty"` // "release 118" | "manual" | "rollback to 40"
	Services    map[string]Service `yaml:"services" json:"services"`
}

// Parse reads and validates a state document; unknown keys are errors.
func Parse(data []byte) (*State, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var s State
	if err := dec.Decode(&s); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("state is empty")
		}
		return nil, fmt.Errorf("state: %w", spec.YAMLError(err))
	}
	if s.Format != Format {
		return nil, fmt.Errorf("unsupported state format %d", s.Format)
	}
	if err := s.validate(); err != nil {
		return nil, fmt.Errorf("state: %w", err)
	}
	for name, svc := range s.Services {
		svc.Params = normalizeMap(svc.Params)
		if len(svc.Params) == 0 {
			svc.Params = nil
		}
		if len(svc.Where) == 0 {
			svc.Where = nil
		}
		if len(svc.Secrets) == 0 {
			svc.Secrets = nil
		}
		s.Services[name] = svc
	}
	return &s, nil
}

func (s *State) validate() error {
	if err := names.Check("product", s.Product); err != nil {
		return err
	}
	if err := names.Check("environment", s.Environment); err != nil {
		return err
	}
	for _, name := range sortedKeys(s.Services) {
		if err := names.Check("service", name); err != nil {
			return err
		}
		svc := s.Services[name]
		if svc.Module == "" || svc.Artifact.Ref == "" || svc.Artifact.Version == "" {
			return fmt.Errorf("service %q needs module, artifact.ref and artifact.version", name)
		}
		if err := spec.CheckFinite(svc.Params); err != nil {
			return fmt.Errorf("service %q: %w", name, err)
		}
		for secret := range svc.Secrets {
			if err := names.CheckSecret(secret); err != nil {
				return fmt.Errorf("service %q: %w", name, err)
			}
		}
	}
	return nil
}

// YAML renders the state deterministically: keys are sorted, secrets are
// always a map name -> version.
func (s *State) YAML() ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(s); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ContentHash is the sha256 (hex) of the canonical JSON of the services only;
// Revision, Source and the artifact revisions do not count.
func (s *State) ContentHash() string {
	m := make(map[string]any, len(s.Services))
	for name, svc := range s.Services {
		m[name] = svc.content()
	}
	return hashOf(m)
}

// Equal reports whether two services describe the same desired content:
// module, artifact ref and version, where, secrets and params.
func (s Service) Equal(o Service) bool {
	return reflect.DeepEqual(s.content(), o.content())
}

// content is the JSON-normalised form that equality and the hash are based on.
func (s Service) content() any {
	m := map[string]any{
		"module":   s.Module,
		"artifact": map[string]any{"ref": s.Artifact.Ref, "version": s.Artifact.Version},
	}
	if len(s.Where) > 0 {
		m["where"] = s.Where
	}
	if len(s.Secrets) > 0 {
		m["secrets"] = s.Secrets
	}
	if len(s.Params) > 0 {
		m["params"] = s.Params
	}
	return roundTrip(m)
}

// roundTrip passes a value through JSON, so that 3 and 3.0 or different map
// types become the same value.
func roundTrip(v any) any {
	b, err := json.Marshal(normalizeValue(v))
	if err != nil {
		panic(err) // params come from a YAML document: always encodable
	}
	var out any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		panic(err)
	}
	return normalizeNumbers(out)
}

// normalizeNumbers makes 3 and 3.0 equal: json.Number keeps the text, so it
// is rewritten to its float64 value.
func normalizeNumbers(v any) any {
	switch t := v.(type) {
	case json.Number:
		f, _ := t.Float64()
		return f
	case map[string]any:
		for k, e := range t {
			t[k] = normalizeNumbers(e)
		}
	case []any:
		for i, e := range t {
			t[i] = normalizeNumbers(e)
		}
	}
	return v
}

func hashOf(v any) string {
	b, err := json.Marshal(roundTrip(v)) // maps are encoded with sorted keys
	if err != nil {
		panic(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func normalizeMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = normalizeValue(v)
	}
	return out
}

// normalizeValue turns nested map[any]any into map[string]any.
func normalizeValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		return normalizeMap(t)
	case map[any]any:
		m := make(map[string]any, len(t))
		for k, e := range t {
			m[fmt.Sprint(k)] = normalizeValue(e)
		}
		return m
	case []any:
		l := make([]any, len(t))
		for i, e := range t {
			l[i] = normalizeValue(e)
		}
		return l
	default:
		return v
	}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
