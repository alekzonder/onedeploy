// Package spec reads .onedeploy.yaml, the file a product keeps in its repository.
package spec

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"sort"

	"gopkg.in/yaml.v3"

	"github.com/alekzonder/onedeploy/internal/names"
)

// File is the content of .onedeploy.yaml.
type File struct {
	Product  string             `yaml:"product" json:"product"`
	Defaults Defaults           `yaml:"defaults,omitempty" json:"defaults,omitempty"`
	Services map[string]Service `yaml:"services" json:"services"`
}

// Defaults apply to every service that does not set its own.
type Defaults struct {
	Module string         `yaml:"module,omitempty" json:"module,omitempty"`
	Params map[string]any `yaml:"params,omitempty" json:"params,omitempty"`
}

// Artifact is a third-party artifact whose version is set in the file.
type Artifact struct {
	Ref     string `yaml:"ref" json:"ref"`
	Version string `yaml:"version" json:"version"`
}

// UnmarshalYAML reads an artifact, rejecting unknown keys and a version that
// is not a quoted string (7.4 would silently become a float).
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
			a.Version = v.Value
		default:
			return fmt.Errorf("line %d: artifact: unknown key %q", k.Line, k.Value)
		}
	}
	return nil
}

// Service is one service of the product.
type Service struct {
	Module       string                 `yaml:"module,omitempty" json:"module,omitempty"`
	Build        string                 `yaml:"build,omitempty" json:"build,omitempty"`
	Artifact     *Artifact              `yaml:"artifact,omitempty" json:"artifact,omitempty"`
	Params       map[string]any         `yaml:"params,omitempty" json:"params,omitempty"`
	Secrets      []string               `yaml:"secrets,omitempty" json:"secrets,omitempty"`
	Where        map[string]string      `yaml:"where,omitempty" json:"where,omitempty"`
	Environments map[string]Environment `yaml:"environments,omitempty" json:"environments,omitempty"`
}

// Environment is the part of a service specific to one environment.
type Environment struct {
	Enabled *bool              `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Params  map[string]any     `yaml:"params,omitempty" json:"params,omitempty"`
	Secrets *[]string          `yaml:"secrets,omitempty" json:"secrets,omitempty"` // present replaces the service's list
	Where   *map[string]string `yaml:"where,omitempty" json:"where,omitempty"`     // present replaces the service's map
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
	f.Defaults.Params = normalize(f.Defaults.Params)
	for name, s := range f.Services {
		s.Params = normalize(s.Params)
		for en, e := range s.Environments {
			e.Params = normalize(e.Params)
			s.Environments[en] = e
		}
		f.Services[name] = s
	}
	if err := f.Validate(); err != nil {
		return nil, fmt.Errorf(".onedeploy.yaml: %w", err)
	}
	return &f, nil
}

var unknownFieldRe = regexp.MustCompile(`^(line \d+: )?field (\S+) not found in type .*$`)

// YAMLError rewrites the messages of a yaml.v3 decoding error that name Go
// types ("field colour not found in type spec.Service") into
// "line 7: unknown key "colour"". Other errors are returned as they are.
func YAMLError(err error) error {
	var te *yaml.TypeError
	if !errors.As(err, &te) {
		return err
	}
	out := &yaml.TypeError{Errors: make([]string, len(te.Errors))}
	for i, m := range te.Errors {
		out.Errors[i] = unknownFieldRe.ReplaceAllString(m, `${1}unknown key "${2}"`)
	}
	return out
}

// normalize turns nested map[any]any into map[string]any so that the values
// can be encoded as JSON.
func normalize(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = normalizeValue(v)
	}
	return out
}

func normalizeValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		return normalize(t)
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

// Validate checks names and the consistency of services.
func (f *File) Validate() error {
	if err := names.Check("product", f.Product); err != nil {
		return err
	}
	if err := CheckFinite(f.Defaults.Params); err != nil {
		return fmt.Errorf("defaults: %w", err)
	}
	if len(f.Services) == 0 {
		return errors.New("no services")
	}
	for _, name := range sortedKeys(f.Services) {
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
	if s.Artifact != nil {
		if s.Build != "" {
			return errors.New("build and artifact are mutually exclusive")
		}
		if s.Artifact.Ref == "" || s.Artifact.Version == "" {
			return errors.New("artifact needs both ref and version")
		}
	}
	if err := CheckFinite(s.Params); err != nil {
		return err
	}
	if err := checkSecrets(s.Secrets); err != nil {
		return err
	}
	for _, en := range sortedKeys(s.Environments) {
		if err := names.Check("environment", en); err != nil {
			return err
		}
		if err := CheckFinite(s.Environments[en].Params); err != nil {
			return fmt.Errorf("environment %q: %w", en, err)
		}
		if sec := s.Environments[en].Secrets; sec != nil {
			if err := checkSecrets(*sec); err != nil {
				return fmt.Errorf("environment %q: %w", en, err)
			}
		}
	}
	return nil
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
	Build    string    // "" when Artifact is set
	Artifact *Artifact // the service's own artifact, or nil
	Params   map[string]any
	Secrets  []string // sorted
	Where    map[string]string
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
		out[name] = f.resolveService(name, s, env)
	}
	return out, nil
}

func (f *File) resolveService(name string, s Service, env Environment) Resolved {
	r := Resolved{
		Module: s.Module,
		Build:  s.Build,
		Params: Merge(Merge(f.Defaults.Params, s.Params), env.Params),
	}
	if r.Module == "" {
		r.Module = f.Defaults.Module
	}
	if s.Artifact != nil {
		a := *s.Artifact
		r.Artifact = &a
		r.Build = ""
	} else if r.Build == "" {
		r.Build = name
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

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// CheckFinite rejects .inf and .nan anywhere in params: JSON cannot carry
// them. The error names the path, e.g. "params.x: .inf and .nan are not allowed".
func CheckFinite(params map[string]any) error {
	return checkFinite("params", params)
}

func checkFinite(path string, v any) error {
	switch t := v.(type) {
	case float64:
		if math.IsInf(t, 0) || math.IsNaN(t) {
			return fmt.Errorf("%s: .inf and .nan are not allowed", path)
		}
	case map[string]any:
		for _, k := range sortedKeys(t) {
			if err := checkFinite(path+"."+k, t[k]); err != nil {
				return err
			}
		}
	case map[any]any:
		for k, e := range t {
			if err := checkFinite(fmt.Sprintf("%s.%v", path, k), e); err != nil {
				return err
			}
		}
	case []any:
		for i, e := range t {
			if err := checkFinite(fmt.Sprintf("%s[%d]", path, i), e); err != nil {
				return err
			}
		}
	}
	return nil
}
