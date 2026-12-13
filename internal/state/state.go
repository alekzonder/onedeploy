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
	"regexp"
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
	Digest   string `yaml:"digest,omitempty" json:"digest,omitempty"`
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
		case "digest":
			dst = &a.Digest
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

// Kept is an earlier version of a service with keep_versions that runs
// beside the current one.
type Kept struct {
	Version  string `yaml:"version" json:"version"`
	Digest   string `yaml:"digest,omitempty" json:"digest,omitempty"`
	Revision string `yaml:"revision,omitempty" json:"revision,omitempty"` // the commit it was built from
	Modified bool   `yaml:"modified,omitempty" json:"modified,omitempty"` // built from a tree with uncommitted changes
}

// UnmarshalYAML reads an entry of kept, rejecting unknown keys and a
// version that is not a quoted string.
func (k *Kept) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: an entry of kept must be a mapping", n.Line)
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		key, v := n.Content[i], n.Content[i+1]
		switch key.Value {
		case "version":
			if v.Tag != "!!str" {
				return fmt.Errorf("line %d: kept version must be a quoted string, got %q", v.Line, v.Value)
			}
			k.Version = v.Value
		case "digest":
			k.Digest = v.Value
		case "revision":
			if err := v.Decode(&k.Revision); err != nil {
				return err
			}
		case "modified":
			if v.Tag != "!!bool" {
				return fmt.Errorf("line %d: kept modified must be true or false, got %q", v.Line, v.Value)
			}
			if err := v.Decode(&k.Modified); err != nil {
				return err
			}
		default:
			return fmt.Errorf("line %d: kept: unknown key %q", key.Line, key.Value)
		}
	}
	return nil
}

// MarshalYAML writes an entry of kept as one flow mapping, the version
// quoted.
func (k Kept) MarshalYAML() (any, error) {
	n := &yaml.Node{Kind: yaml.MappingNode, Style: yaml.FlowStyle}
	n.Content = append(n.Content, spec.PlainNode("version"), spec.QuotedNode(k.Version))
	if k.Digest != "" {
		n.Content = append(n.Content, spec.PlainNode("digest"), spec.PlainNode(k.Digest))
	}
	if k.Revision != "" {
		n.Content = append(n.Content, spec.PlainNode("revision"), spec.PlainNode(k.Revision))
	}
	if k.Modified {
		n.Content = append(n.Content, spec.PlainNode("modified"), &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"})
	}
	return n, nil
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
	Module   string   `yaml:"module" json:"module"`
	Artifact Artifact `yaml:"artifact" json:"artifact"`

	KeepVersions int    `yaml:"keep_versions,omitempty" json:"keep_versions,omitempty"`
	Kept         []Kept `yaml:"kept,omitempty" json:"kept,omitempty"` // newest first; nil: the key is absent

	Where   map[string]string `yaml:"where,omitempty" json:"where,omitempty"`
	Secrets Secrets           `yaml:"secrets,omitempty" json:"secrets,omitempty"`
	Params  params.Map        `yaml:"params" json:"params"`
}

// State is the desired state of one product in one environment.
type State struct {
	VerifiedRelease int                `yaml:"-" json:"verified_release,omitempty"` // master provenance, never read from a state file
	Format          int                `yaml:"format" json:"format"`
	Product         string             `yaml:"product" json:"product"`
	Environment     string             `yaml:"environment" json:"environment"`
	Revision        int                `yaml:"revision,omitempty" json:"revision,omitempty"`
	Source          string             `yaml:"source,omitempty" json:"source,omitempty"` // "release 118" | "manual" | "rollback to 40"
	Services        map[string]Service `yaml:"services" json:"services"`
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
	if err := nullKeptIsEmpty(data, &s); err != nil {
		return nil, err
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

// nullKeptIsEmpty makes the key kept written without a value (kept: left
// behind after its last entry was deleted) the empty list, as kept: [];
// the decoder reads it as nil, which means the key is absent.
func nullKeptIsEmpty(data []byte, s *State) error {
	var nodes struct {
		Services map[string]struct {
			Kept yaml.Node `yaml:"kept"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(data, &nodes); err != nil {
		return fmt.Errorf("state: %w", spec.YAMLError(err))
	}
	for name, n := range nodes.Services {
		svc, ok := s.Services[name]
		if ok && svc.Kept == nil && n.Kept.Kind == yaml.ScalarNode && n.Kept.Tag == "!!null" {
			svc.Kept = []Kept{}
			s.Services[name] = svc
		}
	}
	return nil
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
		if err := svc.validate(); err != nil {
			return fmt.Errorf("service %q: %w", name, err)
		}
	}
	return nil
}

var digestRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

func (s Service) validate() error {
	if d := s.Artifact.Digest; d != "" && !digestRE.MatchString(d) {
		return errors.New("invalid artifact digest")
	}
	if err := names.Check("module", s.Module); err != nil {
		return err
	}
	if err := spec.CheckArtifact(s.Artifact.Ref, s.Artifact.Version); err != nil {
		return err
	}
	for secret := range s.Secrets {
		if err := names.CheckSecret(secret); err != nil {
			return err
		}
	}
	return s.validateKept()
}

// validateKept checks keep_versions and kept.
func (s Service) validateKept() error {
	if err := spec.CheckKeepVersions(s.KeepVersions); err != nil {
		return err
	}
	switch {
	case len(s.Kept) == 0:
		return nil
	case s.KeepVersions == 0:
		return errors.New("kept needs keep_versions")
	case len(s.Kept) > s.KeepVersions:
		return fmt.Errorf("kept lists %d versions, keep_versions is %d", len(s.Kept), s.KeepVersions)
	}
	seen := map[string]bool{}
	for _, k := range s.Kept {
		if seen[k.Version] {
			return fmt.Errorf("kept version %q is repeated", k.Version)
		}
		seen[k.Version] = true
	}
	for _, k := range s.Kept {
		if k.Digest != "" && !digestRE.MatchString(k.Digest) {
			return errors.New("invalid kept digest")
		}
		if k.Version == s.Artifact.Version {
			return fmt.Errorf("kept version %q is the version of the artifact", k.Version)
		}
		if err := names.CheckArtifact("kept.version", k.Version); err != nil {
			return err
		}
	}
	return s.CheckSlots()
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
	return s.hash(false)
}

// ContentHashWithoutKept is ContentHash with every kept left out.
func (s *State) ContentHashWithoutKept() string {
	return s.hash(true)
}

func (s *State) hash(withoutKept bool) string {
	m := make(params.Map, len(s.Services))
	for name, svc := range s.Services {
		if withoutKept {
			svc.Kept = nil
		}
		m[name] = svc.content()
	}
	sum := sha256.Sum256(params.Canonical(m))
	return hex.EncodeToString(sum[:])
}

// Equal reports whether two services describe the same desired content:
// module, artifact ref and version, keep_versions, the versions of kept,
// where, secrets and params. Params are compared by the text of their
// values, so 3 and 3.0 differ.
func (s Service) Equal(o Service) bool {
	return s.Module == o.Module &&
		s.Artifact.Ref == o.Artifact.Ref && s.Artifact.Version == o.Artifact.Version &&
		s.Artifact.Digest == o.Artifact.Digest && s.KeepVersions == o.KeepVersions && sameKept(s.Kept, o.Kept) &&
		mapsEqual(s.Where, o.Where) && mapsEqual(s.Secrets, o.Secrets) &&
		params.Equal(s.Params, o.Params)
}

func sameKept(a, b []Kept) bool {
	return slices.EqualFunc(a, b, func(x, y Kept) bool { return x.Version == y.Version && x.Digest == y.Digest })
}

// SameRelease reports whether two services are the same release on a host:
// the same module, artifact ref and version, secrets and params, which is
// everything a module is given. Where is placement, not part of a release,
// and does not count, nor do keep_versions and kept (a module is given one
// unit); like Equal, the artifact's revision does not count either. A
// recorded release is compared with a desired service by SameRelease,
// while Equal and ContentHash keep covering where (a change of where alone
// is a new revision of the desired state).
func (s Service) SameRelease(o Service) bool {
	// A new digest constraint is verified live, without forcing a restart.
	s.Artifact.Digest, o.Artifact.Digest = "", ""
	s.Where, o.Where = nil, nil
	s.KeepVersions, o.KeepVersions = 0, 0
	s.Kept, o.Kept = nil, nil
	return s.Equal(o)
}

// ReleaseFields names the fields of a release that differ between two
// services, as Diff names them, without where, keep_versions and kept;
// empty when SameRelease.
func ReleaseFields(name string, from, to Service) []string {
	from.Artifact.Digest, to.Artifact.Digest = "", ""
	from.Where, to.Where = nil, nil
	from.KeepVersions, to.KeepVersions = 0, 0
	from.Kept, to.Kept = nil, nil
	return Diff(map[string]Service{name: from}, map[string]Service{name: to})[0].Fields
}

// KeptVersions are the versions of kept, in its order; nil when kept is
// empty.
func (s Service) KeptVersions() []string {
	var out []string
	for _, k := range s.Kept {
		out = append(out, k.Version)
	}
	return out
}

func mapsEqual[V comparable](a, b map[string]V) bool {
	return len(a) == 0 && len(b) == 0 || reflect.DeepEqual(a, b)
}

// content is the form that equality and the hash are based on, built of the
// value types params.Canonical accepts.
func (s Service) content() map[string]any {
	artifact := map[string]any{"ref": s.Artifact.Ref, "version": s.Artifact.Version}
	if s.Artifact.Digest != "" {
		artifact["digest"] = s.Artifact.Digest
	}
	m := map[string]any{
		"module":   s.Module,
		"artifact": artifact,
	}
	if s.KeepVersions > 0 {
		m["keep_versions"] = json.Number(strconv.Itoa(s.KeepVersions))
	}
	if len(s.Kept) > 0 {
		kept := make([]any, len(s.Kept))
		for i, k := range s.Kept {
			kept[i] = k.Version
			if k.Digest != "" {
				kept[i] = map[string]any{"version": k.Version, "digest": k.Digest}
			}
		}
		m["kept"] = kept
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
