// Package release reads the release document onebuilder publishes.
package release

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/alekzonder/onedeploy/internal/names"
	"github.com/alekzonder/onedeploy/internal/spec"
)

// Format is the only supported version of the release document.
const Format = 1

// Artifact is the published artifact of one onebuilder build.
type Artifact struct {
	Module   string `yaml:"module" json:"module"`
	Ref      string `yaml:"ref" json:"ref"`
	Version  string `yaml:"version" json:"version"`
	Revision string `yaml:"revision" json:"revision"`
}

// UnmarshalYAML reads an artifact, rejecting unknown keys and a version that
// is not a quoted string.
func (a *Artifact) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: artifact must be a mapping", n.Line)
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		var dst *string
		switch k.Value {
		case "module":
			dst = &a.Module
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

// Release is the whole set of artifacts at one commit.
type Release struct {
	Format    int                 `yaml:"format" json:"format"`
	Product   string              `yaml:"product" json:"product"`
	Revision  string              `yaml:"revision,omitempty" json:"revision,omitempty"` // the full commit
	Subject   string              `yaml:"subject,omitempty" json:"subject,omitempty"`
	Created   time.Time           `yaml:"created" json:"created"`
	Spec      *spec.File          `yaml:"spec" json:"spec"`
	Artifacts map[string]Artifact `yaml:"artifacts" json:"artifacts"` // by onebuilder build name
}

// Parse reads and validates a release document; unknown keys are errors.
func Parse(data []byte) (*Release, error) {
	var raw struct {
		Format    int                 `yaml:"format"`
		Product   string              `yaml:"product"`
		Revision  string              `yaml:"revision"`
		Subject   string              `yaml:"subject"`
		Created   time.Time           `yaml:"created"`
		Spec      yaml.Node           `yaml:"spec"`
		Artifacts map[string]Artifact `yaml:"artifacts"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&raw); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("release is empty")
		}
		return nil, fmt.Errorf("release: %w", spec.YAMLError(err))
	}
	if err := spec.NoMoreDocuments(dec, "release"); err != nil {
		return nil, err
	}
	if raw.Format != Format {
		return nil, fmt.Errorf("unsupported release format %d", raw.Format)
	}
	r := &Release{
		Format: raw.Format, Product: raw.Product, Revision: raw.Revision,
		Subject: raw.Subject, Created: raw.Created, Artifacts: raw.Artifacts,
	}
	if err := names.Check("product", r.Product); err != nil {
		return nil, fmt.Errorf("release: %w", err)
	}
	if r.Revision == "" {
		return nil, errors.New("release: revision is required")
	}
	if r.Created.IsZero() {
		return nil, errors.New("release: created is required")
	}
	if raw.Spec.Kind == 0 {
		return nil, errors.New("release: spec is required")
	}
	f, err := parseSpec(&raw.Spec)
	if err != nil {
		return nil, err
	}
	r.Spec = f
	if f.Product != r.Product {
		return nil, fmt.Errorf("release: spec.product %q differs from product %q", f.Product, r.Product)
	}
	for _, name := range sortedKeys(r.Artifacts) {
		a := r.Artifacts[name]
		if a.Module == "" || a.Ref == "" || a.Version == "" {
			return nil, fmt.Errorf("release: artifact %q needs module, ref and version", name)
		}
	}
	return r, nil
}

// parseSpec decodes the embedded spec as strictly as .onedeploy.yaml itself.
func parseSpec(n *yaml.Node) (*spec.File, error) {
	b, err := yaml.Marshal(n)
	if err != nil {
		return nil, fmt.Errorf("spec: %w", err)
	}
	f, err := spec.Parse(b)
	if err != nil {
		return nil, fmt.Errorf("spec: %s", strings.TrimPrefix(err.Error(), ".onedeploy.yaml: "))
	}
	return f, nil
}

// Digest is the sha256 (hex) of the canonical JSON encoding of the document:
// it does not depend on key order or whitespace of the source.
func (r *Release) Digest() string {
	c := *r
	c.Created = c.Created.UTC() // the same moment in another zone is the same release
	b, err := json.Marshal(&c)
	if err != nil {
		panic(err) // the document holds only JSON-encodable values
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		panic(err)
	}
	canonical, err := json.Marshal(v) // maps are encoded with sorted keys
	if err != nil {
		panic(err)
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
