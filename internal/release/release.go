// Package release reads and writes the release document: the versions of
// the images a product follows, with its product file.
package release

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/alekzonder/onedeploy/internal/names"
	"github.com/alekzonder/onedeploy/internal/spec"
)

// Format is the only supported version of the release document.
const Format = 1

// Artifact is the version of one image the services follow, with the
// commit it was built from.
type Artifact struct {
	Version  string `yaml:"version" json:"version"`
	Revision string `yaml:"revision,omitempty" json:"revision,omitempty"`
	Modified bool   `yaml:"modified,omitempty" json:"modified,omitempty"`
}

// UnmarshalYAML reads an artifact, rejecting unknown keys, a version that
// is not a quoted string and a modified that is not a boolean.
func (a *Artifact) UnmarshalYAML(n *yaml.Node) error {
	return decodeMapping(n, "artifact", func(k, v *yaml.Node) (bool, error) {
		return a.field(k, v)
	})
}

// field reads one key of an artifact; known is false for a key it does not have.
func (a *Artifact) field(k, v *yaml.Node) (known bool, err error) {
	switch k.Value {
	case "version":
		if v.Tag != "!!str" {
			return true, fmt.Errorf("line %d: artifact version must be a quoted string, got %q", v.Line, v.Value)
		}
		return true, v.Decode(&a.Version)
	case "revision":
		return true, v.Decode(&a.Revision)
	case "modified":
		if v.Tag != "!!bool" {
			return true, fmt.Errorf("line %d: artifact modified must be true or false, got %q", v.Line, v.Value)
		}
		return true, v.Decode(&a.Modified)
	}
	return false, nil
}

// MarshalYAML writes the artifact as UnmarshalYAML reads it.
func (a Artifact) MarshalYAML() (any, error) {
	return a.node(nil), nil
}

// node is the artifact as a flow mapping, after the leading pairs.
func (a Artifact) node(lead []*yaml.Node) *yaml.Node {
	n := &yaml.Node{Kind: yaml.MappingNode, Style: yaml.FlowStyle, Content: lead}
	n.Content = append(n.Content, spec.PlainNode("version"), spec.QuotedNode(a.Version))
	if a.Revision != "" {
		n.Content = append(n.Content, spec.PlainNode("revision"), spec.PlainNode(a.Revision))
	}
	if a.Modified {
		n.Content = append(n.Content, spec.PlainNode("modified"), &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"})
	}
	return n
}

// Description is the image the product file of the release was read from.
type Description struct {
	Ref      string `yaml:"ref" json:"ref"`
	Version  string `yaml:"version" json:"version"`
	Revision string `yaml:"revision,omitempty" json:"revision,omitempty"`
	Modified bool   `yaml:"modified,omitempty" json:"modified,omitempty"`
}

// UnmarshalYAML reads the description as strictly as an artifact.
func (d *Description) UnmarshalYAML(n *yaml.Node) error {
	var a Artifact
	err := decodeMapping(n, "description", func(k, v *yaml.Node) (bool, error) {
		if k.Value == "ref" {
			return true, v.Decode(&d.Ref)
		}
		return a.field(k, v)
	})
	d.Version, d.Revision, d.Modified = a.Version, a.Revision, a.Modified
	return err
}

// MarshalYAML writes the description as UnmarshalYAML reads it.
func (d Description) MarshalYAML() (any, error) {
	a := Artifact{Version: d.Version, Revision: d.Revision, Modified: d.Modified}
	return a.node([]*yaml.Node{spec.PlainNode("ref"), spec.PlainNode(d.Ref)}), nil
}

// decodeMapping calls field for each pair of a mapping; a key field does
// not know is an error.
func decodeMapping(n *yaml.Node, what string, field func(k, v *yaml.Node) (bool, error)) error {
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: %s must be a mapping", n.Line, what)
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		known, err := field(k, v)
		if err != nil {
			return err
		}
		if !known {
			return fmt.Errorf("line %d: %s: unknown key %q", k.Line, what, k.Value)
		}
	}
	return nil
}

// Release is the set of the versions of the images a product follows,
// with the product file they are run by.
type Release struct {
	Format      int                 `yaml:"format" json:"format"`
	Product     string              `yaml:"product" json:"product"`
	Revision    string              `yaml:"revision,omitempty" json:"revision,omitempty"` // optional: the commit of the report the release was made by
	Subject     string              `yaml:"subject,omitempty" json:"subject,omitempty"`
	Created     time.Time           `yaml:"created" json:"created"`
	Description *Description        `yaml:"description,omitempty" json:"description,omitempty"` // absent in a document written by hand
	Spec        *spec.File          `yaml:"spec" json:"spec"`
	Artifacts   map[string]Artifact `yaml:"artifacts" json:"artifacts"` // by image ref
}

// Parse reads and validates a release document; unknown keys are errors.
func Parse(data []byte) (*Release, error) {
	var raw struct {
		Format      int                 `yaml:"format"`
		Product     string              `yaml:"product"`
		Revision    string              `yaml:"revision"`
		Subject     string              `yaml:"subject"`
		Created     time.Time           `yaml:"created"`
		Description *Description        `yaml:"description"`
		Spec        yaml.Node           `yaml:"spec"`
		Artifacts   map[string]Artifact `yaml:"artifacts"`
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
		Format: raw.Format, Product: raw.Product, Revision: raw.Revision, Subject: raw.Subject,
		Created: raw.Created, Description: raw.Description, Artifacts: raw.Artifacts,
	}
	if err := names.Check("product", r.Product); err != nil {
		return nil, fmt.Errorf("release: %w", err)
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
	if err := r.checkImages(); err != nil {
		return nil, fmt.Errorf("release: %w", err)
	}
	return r, nil
}

// checkImages checks the description, the artifacts, and that every
// followed image has an artifact, so that the state of every environment
// can be derived; the last error is that of state.Derive.
func (r *Release) checkImages() error {
	if d := r.Description; d != nil {
		if d.Ref == "" || d.Version == "" {
			return errors.New("description needs ref and version")
		}
		if err := spec.CheckArtifact(d.Ref, d.Version); err != nil {
			return fmt.Errorf("description: %w", err)
		}
	}
	for _, ref := range slices.Sorted(maps.Keys(r.Artifacts)) {
		a := r.Artifacts[ref]
		if a.Version == "" {
			return fmt.Errorf("artifact %q needs version", ref)
		}
		if err := spec.CheckArtifact(ref, a.Version); err != nil {
			return fmt.Errorf("artifact %s: %w", ref, err)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(r.Spec.Services)) {
		s := r.Spec.Services[name]
		if s.Artifact == nil || s.Artifact.Version != "" || !s.InAnEnvironment() {
			continue
		}
		if _, ok := r.Artifacts[s.Artifact.Ref]; !ok {
			return fmt.Errorf("service %s: the release has no artifact of %s", name, s.Artifact.Ref)
		}
	}
	return nil
}

// YAML writes the document as Parse reads it (2-space indent, versions quoted).
func (r *Release) YAML() ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(r); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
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
