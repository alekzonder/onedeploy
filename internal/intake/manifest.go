package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/alekzonder/onedeploy/internal/registry"
	"github.com/alekzonder/onedeploy/internal/release"
	"github.com/alekzonder/onedeploy/internal/server/config"
	"github.com/alekzonder/onedeploy/internal/store"
)

const manifestLabel = "io.onebuilder.release.v1"

var errDigestMismatch = errors.New("does not match the digest in deploy-config")

var gitID = regexp.MustCompile(`^[a-f0-9]{40}([a-f0-9]{24})?$`)
var sha256ID = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

type manifestImage struct {
	Ref     string `json:"ref"`
	Version string `json:"version"`
	Digest  string `json:"digest"`
}

type manifest struct {
	Revision string          `json:"revision"`
	Images   []manifestImage `json:"images"`
}

// The image list belongs to the description, never to the caller of release push.
func parseManifest(raw string, set *Set) ([]manifestImage, error) {
	var m manifest
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil || !json.Valid([]byte(raw)) || len(m.Images) == 0 {
		return nil, errors.New("invalid or empty " + manifestLabel)
	}
	if !gitID.MatchString(m.Revision) || m.Revision != set.Description.Revision || set.Description.Modified {
		return nil, errors.New("deploy-config must match the clean Git revision of the manifest")
	}
	if set.Description.Version == Tag {
		return nil, errors.New("deploy-config must have a separate version tag")
	}
	if err := validateImages(set, m.Images); err != nil {
		return nil, err
	}
	return m.Images, nil
}

func validateImages(set *Set, images []manifestImage) error {
	needed := map[string]string{}
	for _, svc := range set.Spec.Services {
		if !svc.InAnEnvironment() || svc.Artifact == nil {
			continue
		}
		a := svc.Artifact
		if old, ok := needed[a.Ref]; !ok || old == "" {
			needed[a.Ref] = a.Version
		} else if a.Version != "" && old != a.Version {
			return fmt.Errorf("conflicting versions of %s", a.Ref)
		}
	}
	for i, im := range images {
		fixed, ok := needed[im.Ref]
		if !ok || im.Ref == set.Description.Ref || registry.CheckRef(im.Ref) != nil || i > 0 && images[i-1].Ref >= im.Ref {
			return errors.New("manifest refs must be unique, sorted and match the product file")
		}
		if !registry.ValidTag(im.Version) || im.Version == Tag || fixed != "" && fixed != im.Version || !sha256ID.MatchString(im.Digest) {
			return fmt.Errorf("invalid manifest version or digest for %s", im.Ref)
		}
		delete(needed, im.Ref)
	}
	if len(needed) > 0 {
		return errors.New("manifest is missing images of the product file")
	}
	return nil
}

// readManifest checks immutable version tags. Service latest is diagnostic only.
func (r *Reader) readManifest(ctx context.Context, set *Set, s *seen, raw string, next map[string]*seen, p *problems) error {
	images, err := parseManifest(raw, set)
	if err != nil {
		p.unusable = append(p.unusable, err.Error())
		return nil
	}
	proof := &store.Proof{Version: set.Description.Version, DescriptionDigest: s.digest, Digests: map[string]string{}}
	for _, im := range images {
		c, err := r.client(im.Ref)
		if err != nil {
			return err
		}
		if err = checkDigest(ctx, c, im.Ref, im.Version, im.Digest); err != nil {
			if !errors.Is(err, registry.ErrNotFound) && !errors.Is(err, errDigestMismatch) {
				return err
			}
			p.waiting = append(p.waiting, err.Error())
			continue
		}
		img, err := r.look(ctx, c, im.Ref, im.Digest, false, next)
		if err != nil {
			return err
		}
		if img.labelsErr != nil || img.labels[LabelVersion] != im.Version || img.labels[LabelModified] == "true" {
			p.unusable = append(p.unusable, "invalid labels for "+im.Ref+":"+im.Version)
			continue
		}
		proof.Digests[im.Ref] = im.Digest
		set.Images = append(set.Images, Image{Ref: im.Ref, Version: im.Version, Revision: revisionOf(img.labels[LabelRevision])})
	}
	set.Proof = proof
	return nil
}

func checkDigest(ctx context.Context, c *registry.Client, ref, version, digest string) error {
	got, err := c.Digest(ctx, version)
	if err != nil {
		return fmt.Errorf("check %s:%s: %w", ref, version, err)
	}
	if got != digest {
		return fmt.Errorf("%s:%s %w", ref, version, errDigestMismatch)
	}
	return nil
}

// VerifyProof rechecks the exact published tags, including on an older approval.
func VerifyProof(ctx context.Context, reg config.Registry, row store.ReleaseRow) error {
	rel, err := release.Parse(row.Doc)
	if err != nil {
		return err
	}
	proof := row.Proof
	d := rel.Description
	if proof == nil || d == nil || d.Ref != reg.Description || d.Version != proof.Version || len(rel.Artifacts) != len(proof.Digests) || len(proof.Digests) == 0 {
		return errors.New("release has no matching deploy-config proof")
	}
	r := NewReader(SourceOf(row.Product, reg))
	c, err := r.client(d.Ref)
	if err != nil {
		return err
	}
	if err = checkDigest(ctx, c, d.Ref, d.Version, proof.DescriptionDigest); err != nil {
		return err
	}
	for ref, a := range rel.Artifacts {
		c, err = r.client(ref)
		if err != nil {
			return err
		}
		if err = checkDigest(ctx, c, ref, a.Version, proof.Digests[ref]); err != nil {
			return err
		}
	}
	return nil
}

// A shared registry can serve legacy environments until the first manifest.
func manifestPolicy(p config.Product) (anyStrict, allStrict bool) {
	allStrict = len(p.Environments) > 0
	for _, env := range p.Environments {
		anyStrict = anyStrict || env.RequireDeployConfig
		allStrict = allStrict && env.RequireDeployConfig
	}
	return anyStrict, allStrict
}

func (w *Watcher) requireManifest(p *watch, set *Set) error {
	if set.State != SetReady {
		return nil
	}
	if set.Proof == nil {
		last, err := w.st.LatestProvenRelease(p.product, 0)
		if err != nil {
			return err
		}
		_, all := manifestPolicy(w.cfg.Products[p.product])
		if all || last != nil {
			set.State, set.Reason = SetWaiting, "waiting for a complete deploy-config"
		}
		return nil
	}
	prior, err := w.st.ProvenRelease(p.product, set.Description.Version)
	if err != nil {
		return err
	}
	if prior != nil {
		if prior.Proof.DescriptionDigest != set.Proof.DescriptionDigest {
			set.State, set.Reason = SetUnusable, "deploy-config version was overwritten"
		}
		return nil
	}
	for _, im := range set.Images {
		changed, err := w.st.TagChanged(p.product, im.Ref, im.Version, set.Proof.Digests[im.Ref])
		if err != nil {
			return err
		}
		if changed {
			set.State, set.Reason = SetUnusable, im.Ref+":"+im.Version+" changed digest"
			break
		}
	}
	return nil
}

func changedPrefix(set *Set) string {
	return "waiting for a new deploy-config after " + set.Description.Version + ", changed images: "
}

// No service tag participates in release selection here. A changed latest only
// explains why the operator may be seeing a new build but no release.
func (r *Reader) newerImages(ctx context.Context, set *Set) (string, bool) {
	var changes []string
	complete := true
	for _, im := range set.Images {
		c, err := r.client(im.Ref)
		if err != nil {
			complete = false
			continue
		}
		d, err := c.Digest(ctx, Tag)
		if err != nil {
			complete = false
			continue
		}
		if d == set.Proof.Digests[im.Ref] {
			continue
		}
		lbl, err := c.Labels(ctx, d)
		if err == nil && registry.ValidTag(lbl[LabelVersion]) {
			changes = append(changes, im.Ref+":"+lbl[LabelVersion])
		} else {
			changes = append(changes, im.Ref)
		}
	}
	if len(changes) > 0 {
		return changedPrefix(set) + strings.Join(changes, ", "), complete
	}
	return "", complete
}

func (w *Watcher) waitReason(ctx context.Context, p *watch, set *Set, readErr error, old string) (string, error) {
	if readErr != nil {
		return "registry unavailable: " + readErr.Error(), nil
	}
	if set.State != SetReady {
		return set.Reason, nil
	}
	if set.Proof == nil {
		return "waiting for the first complete deploy-config", nil
	}
	reason, complete := p.reader.newerImages(ctx, set)
	if !complete && strings.HasPrefix(old, changedPrefix(set)) {
		return old, nil
	}
	if reason != "" {
		return reason, nil
	}
	last, err := w.st.LatestProvenRelease(p.product, 0)
	if err != nil || last == nil || last.Proof.Version != set.Proof.Version {
		return "", err
	}
	report, err := w.st.LastBuildReport(p.product)
	if err != nil {
		return "", err
	}
	if report != nil && report.Received.After(last.Received) && report.Revision != last.Revision && (!report.Complete || !report.Clean) {
		return "waiting for deploy-config after incomplete build " + short(report.Revision), nil
	}
	return "", nil
}

func (w *Watcher) recordWait(ctx context.Context, p *watch, set *Set, readErr error) error {
	old, err := w.st.ManifestWait(p.product)
	if err != nil {
		return err
	}
	reason, err := w.waitReason(ctx, p, set, readErr, old.Reason)
	if err != nil {
		return err
	}
	next := old
	now := w.now().UTC()
	if reason == "" {
		next = store.ManifestWait{}
	} else {
		next.Reason = reason
		if old.Since.IsZero() {
			next.Since = now
		}
		delay := p.reg.Wait
		if delay <= 0 {
			delay = config.DefaultRegistryWait
		}
		if now.Sub(next.Since) >= delay {
			next.Notified = reason
			if readErr != nil {
				next.Notified = "registry unavailable"
			}
		}
	}
	if old == next {
		return nil
	}
	if err = w.st.SaveManifestWait(p.product, next); err != nil {
		return err
	}
	if old.Notified != next.Notified && w.onManifestWait != nil {
		w.onManifestWait(p.product, next.Reason)
	}
	return nil
}

// OnManifestWait reports a delayed warning or, with an empty reason, recovery.
func (w *Watcher) OnManifestWait(f func(product, reason string)) { w.onManifestWait = f }
