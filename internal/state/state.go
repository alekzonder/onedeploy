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
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/alekzonder/onedeploy/internal/names"
	"github.com/alekzonder/onedeploy/internal/params"
	"github.com/alekzonder/onedeploy/internal/spec"
)

// Format is the only supported version of the state document.
const Format = 1

// Artifact is what a service runs.
type Artifact struct {
	Ref      string `yaml:"ref" json:"ref"`
	Version  string `yaml:"version" json:"version"`
	Revision string `yaml:"revision,omitempty" json:"revision,omitempty"` // the commit it was built from
	Modified bool   `yaml:"modified,omitempty" json:"modified,omitempty"` // built from a tree with uncommitted changes
}

// ShortCommit is a commit as it is shown: its first 7 characters, cut at
// a character boundary.
func ShortCommit(commit string) string {
	n := 0
	for i := range commit {
		if n == 7 {
			return commit[:i]
		}
		n++
	}
	return commit
}

// CommitText is what stands in brackets after a version: the first 7
// characters of the commit, "modified tree", both joined by ", ", or "".
func CommitText(revision string, modified bool) string {
	var parts []string
	if revision != "" {
		parts = append(parts, ShortCommit(revision))
	}
	if modified {
		parts = append(parts, "modified tree")
	}
	return strings.Join(parts, ", ")
}

// Text is "14", "14 (9f8e7d6)", "16 (a1b2c3d, modified tree)" or
// "16 (modified tree)".
func (a Artifact) Text() string {
	if c := CommitText(a.Revision, a.Modified); c != "" {
		return a.Version + " (" + c + ")"
	}
	return a.Version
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
		case "modified":
			if v.Tag != "!!bool" {
				return fmt.Errorf("line %d: artifact modified must be true or false, got %q", v.Line, v.Value)
			}
			if err := v.Decode(&a.Modified); err != nil {
				return err
			}
			continue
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
			if _, dup := out[k.Value]; dup {
				return fmt.Errorf("line %d: secret %q is repeated", k.Line, k.Value)
			}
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
	Params   params.Map        `yaml:"params" json:"params"`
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
	if err := spec.NoMoreDocuments(dec, "state"); err != nil {
		return nil, err
	}
	if s.Format != Format {
		return nil, fmt.Errorf("unsupported state format %d", s.Format)
	}
	if err := s.validate(); err != nil {
		return nil, fmt.Errorf("state: %w", err)
	}
	for name, svc := range s.Services {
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
	if s.Revision < 0 {
		return fmt.Errorf("revision must not be negative, got %d", s.Revision)
	}
	for _, name := range slices.Sorted(maps.Keys(s.Services)) {
		if err := names.Check("service", name); err != nil {
			return err
		}
		svc := s.Services[name]
		if svc.Module == "" || svc.Artifact.Ref == "" || svc.Artifact.Version == "" {
			return fmt.Errorf("service %q needs module, artifact.ref and artifact.version", name)
		}
		if err := names.Check("module", svc.Module); err != nil {
			return fmt.Errorf("service %q: %w", name, err)
		}
		if err := spec.CheckArtifact(svc.Artifact.Ref, svc.Artifact.Version); err != nil {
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
	m := make(params.Map, len(s.Services))
	for name, svc := range s.Services {
		m[name] = svc.content()
	}
	sum := sha256.Sum256(params.Canonical(m))
	return hex.EncodeToString(sum[:])
}

// Equal reports whether two services describe the same desired content:
// module, artifact ref and version, where, secrets and params. Params are
// compared by the text of their values, so 3 and 3.0 differ.
func (s Service) Equal(o Service) bool {
	return s.Module == o.Module &&
		s.Artifact.Ref == o.Artifact.Ref && s.Artifact.Version == o.Artifact.Version &&
		mapsEqual(s.Where, o.Where) && mapsEqual(s.Secrets, o.Secrets) &&
		params.Equal(s.Params, o.Params)
}

// SameRelease reports whether two services are the same release on a host:
// the same module, artifact ref and version, secrets and params, which is
// everything a module is given. Where is placement, not part of a release,
// and does not count; like Equal, the artifact's revision does not count
// either. A recorded release is compared with a desired service by
// SameRelease, while Equal and ContentHash keep covering where (a change of
// where alone is a new revision of the desired state).
func (s Service) SameRelease(o Service) bool {
	s.Where, o.Where = nil, nil
	return s.Equal(o)
}

// ReleaseFields names the fields of a release that differ between two
// services, as Diff names them, without where; empty when SameRelease.
func ReleaseFields(name string, from, to Service) []string {
	from.Where, to.Where = nil, nil
	return Diff(map[string]Service{name: from}, map[string]Service{name: to})[0].Fields
}

func mapsEqual[V comparable](a, b map[string]V) bool {
	return len(a) == 0 && len(b) == 0 || reflect.DeepEqual(a, b)
}

// content is the form that equality and the hash are based on, built of the
// value types params.Canonical accepts.
func (s Service) content() map[string]any {
	m := map[string]any{
		"module":   s.Module,
		"artifact": map[string]any{"ref": s.Artifact.Ref, "version": s.Artifact.Version},
	}
	if len(s.Where) > 0 {
		w := make(map[string]any, len(s.Where))
		for k, v := range s.Where {
			w[k] = v
		}
		m["where"] = w
	}
	if len(s.Secrets) > 0 {
		sec := make(map[string]any, len(s.Secrets))
		for k, v := range s.Secrets {
			sec[k] = json.Number(strconv.Itoa(v))
		}
		m["secrets"] = sec
	}
	if len(s.Params) > 0 {
		m["params"] = map[string]any(s.Params)
	}
	return m
}
