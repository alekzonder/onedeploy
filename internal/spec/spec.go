// Package spec reads .onedeploy.yaml, the file a product keeps in its repository.
package spec

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/alekzonder/onedeploy/internal/names"
	"github.com/alekzonder/onedeploy/internal/params"
)

// File is the content of .onedeploy.yaml.
type File struct {
	Product  string             `yaml:"product" json:"product"`
	Defaults Defaults           `yaml:"defaults,omitempty" json:"defaults,omitempty"`
	Services map[string]Service `yaml:"services" json:"services"`
}

// Defaults apply to every service that does not set its own.
type Defaults struct {
	Module string     `yaml:"module,omitempty" json:"module,omitempty"`
	Params params.Map `yaml:"params,omitempty" json:"params,omitempty"`
}

// Artifact is the image a service runs. Without a version the service
// follows the image: its version comes from the release.
type Artifact struct {
	Ref     string `yaml:"ref" json:"ref"`
	Version string `yaml:"version,omitempty" json:"version,omitempty"` // "" = follow the newest version in the registry
}

// UnmarshalYAML reads an artifact, rejecting unknown keys and a version that
// is not a quoted string (7.4 would silently become a float) or is empty.
func (a *Artifact) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: artifact must be a mapping", n.Line)
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		switch k.Value {
		case "ref":
			if err := v.Decode(&a.Ref); err != nil {
				return err
			}
		case "version":
			if v.Tag != "!!str" {
				return fmt.Errorf("line %d: artifact version must be a quoted string, got %q", v.Line, v.Value)
			}
			if v.Value == "" { // absent follows the registry; empty is a mistake
				return fmt.Errorf("line %d: %w", v.Line, names.CheckArtifact("artifact.version", ""))
			}
			a.Version = v.Value
		default:
			return fmt.Errorf("line %d: artifact: unknown key %q", k.Line, k.Value)
		}
	}
	return nil
}

// MarshalYAML writes the artifact as UnmarshalYAML reads it: the version
// quoted.
func (a Artifact) MarshalYAML() (any, error) {
	n := &yaml.Node{Kind: yaml.MappingNode, Style: yaml.FlowStyle}
	n.Content = append(n.Content, PlainNode("ref"), PlainNode(a.Ref))
	if a.Version != "" {
		n.Content = append(n.Content, PlainNode("version"), QuotedNode(a.Version))
	}
	return n, nil
}

// PlainNode is a string scalar written as the YAML encoder chooses.
func PlainNode(s string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s}
}

// QuotedNode is a string scalar written in double quotes.
func QuotedNode(s string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s, Style: yaml.DoubleQuotedStyle}
}

// MaxKeepVersions is the largest keep_versions: the number of earlier
// versions a service may run beside its current one.
const MaxKeepVersions = 20

// Service is one service of the product.
type Service struct {
	Module       string                 `yaml:"module,omitempty" json:"module,omitempty"`
	Artifact     *Artifact              `yaml:"artifact,omitempty" json:"artifact,omitempty"`
	KeepVersions int                    `yaml:"keep_versions,omitempty" json:"keep_versions,omitempty"`
	Params       params.Map             `yaml:"params,omitempty" json:"params,omitempty"`
	Secrets      []string               `yaml:"secrets,omitempty" json:"secrets,omitempty"`
	Where        map[string]string      `yaml:"where,omitempty" json:"where,omitempty"`
	Environments map[string]Environment `yaml:"environments,omitempty" json:"environments,omitempty"`
}

// Environment is the part of a service specific to one environment.
type Environment struct {
	Enabled *bool              `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Params  params.Map         `yaml:"params,omitempty" json:"params,omitempty"`
	Secrets *[]string          `yaml:"secrets,omitempty" json:"secrets,omitempty"` // present replaces the service's list
	Where   *map[string]string `yaml:"where,omitempty" json:"where,omitempty"`     // present replaces the service's map

	KeepVersions *int `yaml:"keep_versions,omitempty" json:"keep_versions,omitempty"` // present replaces the service's, 0 included
}

// Parse reads and validates .onedeploy.yaml; unknown keys are errors.
func Parse(data []byte) (*File, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var f File
	if err := dec.Decode(&f); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New(".onedeploy.yaml is empty")
		}
		return nil, fmt.Errorf(".onedeploy.yaml: %w", YAMLError(err))
	}
	if err := NoMoreDocuments(dec, ".onedeploy.yaml"); err != nil {
		return nil, err
	}
	if err := f.Validate(); err != nil {
		return nil, fmt.Errorf(".onedeploy.yaml: %w", err)
	}
	return &f, nil
}

var (
	unknownFieldRe = regexp.MustCompile(`^(line \d+: )?field (\S+) not found in type .*$`)
	wrongKindRe    = regexp.MustCompile("^(line \\d+: )?cannot unmarshal !!\\w+( `[^`]*`)? into (.*)$")
)

// YAMLLines returns the messages of a yaml.v3 decoding error in plain
// words, without Go types: "field colour not found in type spec.Service"
// becomes "unknown key "colour"", "cannot unmarshal !!str `x` into int"
// becomes "wrong kind of value: an integer is expected"; each keeps its
// "line N: ". ok is false for an error that is not such a decoding error.
func YAMLLines(err error) (lines []string, ok bool) {
	var te *yaml.TypeError
	if !errors.As(err, &te) {
		return nil, false
	}
	lines = make([]string, len(te.Errors))
	for i, m := range te.Errors {
		m = unknownFieldRe.ReplaceAllString(m, `${1}unknown key "${2}"`)
		if g := wrongKindRe.FindStringSubmatch(m); g != nil {
			m = g[1] + "wrong kind of value: " + expected(g[3]) + " is expected"
		}
		lines[i] = m
	}
	return lines, true
}

// YAMLError is the error of YAMLLines, its lines joined by "; ", without
// the yaml library's preamble. Other errors are returned as they are.
func YAMLError(err error) error {
	lines, ok := YAMLLines(err)
	if !ok {
		return err
	}
	return errors.New(strings.Join(lines, "; "))
}

// expected names what a Go type of a decoded document reads.
func expected(goType string) string {
	switch {
	case strings.HasPrefix(goType, "[]"):
		return "a list"
	case goType == "time.Time":
		return "a time such as 2026-12-03T10:00:00Z"
	case strings.HasPrefix(goType, "int"), strings.HasPrefix(goType, "uint"):
		return "an integer"
	case strings.HasPrefix(goType, "float"):
		return "a number"
	case goType == "bool":
		return "true or false"
	case strings.HasPrefix(goType, "map["), strings.HasPrefix(goType, "struct"), strings.Contains(goType, "."):
		return "a mapping"
	}
	return "a scalar"
}

// NoMoreDocuments fails when the decoder has another YAML document after
// the one that was read.
func NoMoreDocuments(dec *yaml.Decoder, what string) error {
	var extra yaml.Node
	err := dec.Decode(&extra)
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%s: %w", what, YAMLError(err))
	}
	return fmt.Errorf("%s holds more than one YAML document", what)
}

// Validate checks names and the consistency of services.
func (f *File) Validate() error {
	if err := names.Check("product", f.Product); err != nil {
		return err
	}
	if f.Defaults.Module != "" {
		if err := names.Check("module", f.Defaults.Module); err != nil {
			return fmt.Errorf("defaults: %w", err)
		}
	}
	if len(f.Services) == 0 {
		return errors.New("no services")
	}
	for _, name := range slices.Sorted(maps.Keys(f.Services)) {
		if err := names.Check("service", name); err != nil {
			return err
		}
		if err := f.validateService(f.Services[name]); err != nil {
			return fmt.Errorf("service %q: %w", name, err)
		}
	}
	return nil
}

func (f *File) validateService(s Service) error {
	if s.Module == "" && f.Defaults.Module == "" {
		return errors.New("module is not set and there is no defaults.module")
	}
	if s.Module != "" {
		if err := names.Check("module", s.Module); err != nil {
			return err
		}
	}
	if err := checkSecrets(s.Secrets); err != nil {
		return err
	}
	if err := CheckKeepVersions(s.KeepVersions); err != nil {
		return err
	}
	for _, en := range slices.Sorted(maps.Keys(s.Environments)) {
		if err := names.Check("environment", en); err != nil {
			return err
		}
		if k := s.Environments[en].KeepVersions; k != nil {
			if err := CheckKeepVersions(*k); err != nil {
				return fmt.Errorf("environment %q: %w", en, err)
			}
		}
		if sec := s.Environments[en].Secrets; sec != nil {
			if err := checkSecrets(*sec); err != nil {
				return fmt.Errorf("environment %q: %w", en, err)
			}
		}
	}
	return checkServiceArtifact(s)
}

// CheckKeepVersions checks that keep_versions is between 0 and
// MaxKeepVersions.
func CheckKeepVersions(n int) error {
	if n < 0 || n > MaxKeepVersions {
		return fmt.Errorf("keep_versions must be between 0 and %d, got %d", MaxKeepVersions, n)
	}
	return nil
}

// checkServiceArtifact requires an artifact with a ref of a service that
// is in an environment; a version, when given, is checked too.
func checkServiceArtifact(s Service) error {
	if s.Artifact == nil {
		if s.InAnEnvironment() {
			return errors.New("artifact is required: the service is in an environment")
		}
		return nil
	}
	if s.Artifact.Ref == "" {
		return errors.New("artifact needs ref")
	}
	if err := names.CheckArtifact("artifact.ref", s.Artifact.Ref); err != nil {
		return err
	}
	if s.Artifact.Version != "" {
		return names.CheckArtifact("artifact.version", s.Artifact.Version)
	}
	return nil
}

// InAnEnvironment reports whether the service is enabled in at least one
// environment.
func (s Service) InAnEnvironment() bool {
	for _, env := range s.Environments {
		if env.Enabled == nil || *env.Enabled {
			return true
		}
	}
	return false
}

// Followed are the refs of the images the product follows: artifact.ref of
// every service that is in an environment and has no version; sorted, each once.
func (f *File) Followed() []string {
	seen := map[string]bool{}
	for _, s := range f.Services {
		if s.Artifact != nil && s.Artifact.Version == "" && s.InAnEnvironment() {
			seen[s.Artifact.Ref] = true
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

// CheckArtifact checks the ref and the version of an artifact by
// names.CheckArtifact.
func CheckArtifact(ref, version string) error {
	if err := names.CheckArtifact("artifact.ref", ref); err != nil {
		return err
	}
	return names.CheckArtifact("artifact.version", version)
}

func checkSecrets(list []string) error {
	for _, s := range list {
		if err := names.CheckSecret(s); err != nil {
			return err
		}
	}
	return nil
}

// Resolved is one service in one environment after defaults and merging.
type Resolved struct {
	Module   string
	Artifact Artifact // Version "" = the version of the release's artifact of the image
	Params   params.Map
	Secrets  []string // sorted
	Where    map[string]string

	KeepVersions int // the environment's when it sets one, else the service's
}

// Resolve returns the services present and enabled in the environment.
func (f *File) Resolve(environment string) (map[string]Resolved, error) {
	if err := f.Validate(); err != nil {
		return nil, err
	}
	out := map[string]Resolved{}
	for name, s := range f.Services {
		env, ok := s.Environments[environment]
		if !ok || (env.Enabled != nil && !*env.Enabled) {
			continue
		}
		out[name] = f.resolveService(s, env)
	}
	return out, nil
}

func (f *File) resolveService(s Service, env Environment) Resolved {
	r := Resolved{
		Module:   s.Module,
		Artifact: *s.Artifact, // validated: a service in an environment has one
		Params:   params.Merge(params.Merge(f.Defaults.Params, s.Params), env.Params),
	}
	if r.Module == "" {
		r.Module = f.Defaults.Module
	}
	r.KeepVersions = s.KeepVersions
	if env.KeepVersions != nil {
		r.KeepVersions = *env.KeepVersions
	}
	secrets := s.Secrets
	if env.Secrets != nil {
		secrets = *env.Secrets
	}
	r.Secrets = append([]string{}, secrets...)
	sort.Strings(r.Secrets)
	where := s.Where
	if env.Where != nil {
		where = *env.Where
	}
	if len(where) > 0 {
		r.Where = make(map[string]string, len(where))
		for k, v := range where {
			r.Where[k] = v
		}
	}
	return r
}
