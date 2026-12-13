package intake

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/alekzonder/onedeploy/internal/release"
	"github.com/alekzonder/onedeploy/internal/spec"
	"github.com/alekzonder/onedeploy/internal/store"
)

// The contract with onebuilder: the file of the description image and the
// labels of every image.
const (
	DescriptionFile = ".onedeploy.yaml"
	LabelVersion    = "org.opencontainers.image.version"
	LabelRevision   = "org.opencontainers.image.revision"
	LabelModified   = "io.onebuilder.modified"
)

// The states of a set.
const (
	SetReady    = "ready"    // a release can be made of it
	SetWaiting  = "waiting"  // a tag is missing: it may come
	SetUnusable = "unusable" // what is published cannot make a release
)

// Image is one image of a set, as read from the labels of its tag latest.
type Image struct {
	Ref      string
	Version  string // "" when it was not read
	Revision string
	Modified bool
}

// Set is what one look at the registry read of a product: the description
// image and the images its services follow.
type Set struct {
	Proof       *store.Proof
	Product     string
	Description Image
	Images      []Image    // the followed images, sorted by Ref
	Spec        *spec.File // nil unless the description was read and is valid
	State       string     // SetReady: a release can be made of it
	Reason      string     // of SetWaiting and SetUnusable
}

// Key names the set by versions only: "description=<v>" and one line
// "<ref>=<v>" per image; commits and marks do not count.
func (s *Set) Key() string {
	lines := []string{"description=" + s.Description.Version}
	for _, im := range s.Images {
		lines = append(lines, im.Ref+"="+im.Version)
	}
	return strings.Join(lines, "\n")
}

// KeyOf is the key of the set a release was made of ("description=" for a
// release without description, which equals no set read from a registry).
func KeyOf(rel *release.Release) string {
	lines := []string{"description="}
	if rel.Description != nil {
		lines[0] += rel.Description.Version
	}
	for _, ref := range slices.Sorted(maps.Keys(rel.Artifacts)) {
		lines = append(lines, ref+"="+rel.Artifacts[ref].Version)
	}
	return strings.Join(lines, "\n")
}

// Release is the document of a ready set: format 1, created in UTC to the
// second, the description, the product file, one artifact per followed image.
func (s *Set) Release(created time.Time, revision, subject string) (*release.Release, error) {
	if s.State != SetReady || s.Spec == nil {
		return nil, errors.New("the set is not ready: " + s.State)
	}
	d := s.Description
	rel := &release.Release{
		Format: release.Format, Product: s.Product, Revision: revision, Subject: subject,
		Created:     created.UTC().Truncate(time.Second),
		Description: &release.Description{Ref: d.Ref, Version: d.Version, Revision: d.Revision, Modified: d.Modified},
		Spec:        s.Spec,
		Artifacts:   make(map[string]release.Artifact, len(s.Images)),
	}
	for _, im := range s.Images {
		rel.Artifacts[im.Ref] = release.Artifact{Version: im.Version, Revision: im.Revision, Modified: im.Modified}
	}
	return rel, nil
}
