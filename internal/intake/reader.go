package intake

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/alekzonder/onedeploy/internal/registry"
	"github.com/alekzonder/onedeploy/internal/spec"
)

// maxRevision bounds the revision label kept of an image.
const maxRevision = 200

// Source is where the set of a product is read: the description image and
// the credentials of its registry.
type Source struct {
	Manifest     bool
	Product      string
	Description  string // host[:port]/path of the description image
	Username     string
	PasswordFile string
	CAFile       string
}

// Reader reads the set of one product from the registry. It remembers
// what it read of an image while the tag latest keeps its digest. One Read
// at a time: it is not safe for concurrent use.
type Reader struct {
	src      Source
	password string                      // read from PasswordFile; "" until read
	clients  map[string]*registry.Client // by ref
	seen     map[string]*seen            // by ref: what the last Read read
}

// seen is what was read of the image of a digest of latest.
type seen struct {
	digest    string
	labels    map[string]string
	labelsErr error // an ErrBadImage of the labels
	withFile  bool  // the description file was read
	file      []byte
	fileErr   error // an ErrBadImage of the description file
}

// problems are what keeps a set from making a release, in the order found.
type problems struct {
	waiting, unusable []string
}

// NewReader makes the reader of a source; nothing is read yet.
func NewReader(src Source) *Reader {
	return &Reader{src: src, clients: map[string]*registry.Client{}, seen: map[string]*seen{}}
}

// Check makes the description's client (password file, CA file) without
// calling the registry.
func (r *Reader) Check() error {
	_, err := r.client(r.src.Description)
	return err
}

// client is the client of a ref, made once. The credentials and the CA
// file go only to the host of the description; the password is read when
// the first such client is made.
func (r *Reader) client(ref string) (*registry.Client, error) {
	if c := r.clients[ref]; c != nil {
		return c, nil
	}
	var user, password, ca string
	if registry.HostOf(ref) == registry.HostOf(r.src.Description) {
		if r.src.PasswordFile != "" && r.password == "" {
			pw, err := ReadPassword(r.src.PasswordFile)
			if err != nil {
				return nil, err
			}
			r.password = pw
		}
		user, password, ca = r.src.Username, r.password, r.src.CAFile
	}
	c, err := registry.New(ref, user, password, ca)
	if err != nil {
		return nil, err
	}
	r.clients[ref] = c
	return c, nil
}

// Read looks at the registry once. err is a registry that did not answer
// (transport, 5xx, 401, the password file): then there is no set. After a
// 401 the password is read again at the next Read.
func (r *Reader) Read(ctx context.Context) (*Set, error) {
	next := map[string]*seen{}
	set, err := r.read(ctx, next)
	if errors.Is(err, registry.ErrUnauthorized) {
		r.clients = map[string]*registry.Client{}
		r.password = ""
	}
	if err != nil {
		return nil, err
	}
	r.seen = next
	return set, nil
}

func (r *Reader) read(ctx context.Context, next map[string]*seen) (*Set, error) {
	var p problems
	set := &Set{Product: r.src.Product}
	desc, s, err := r.image(ctx, r.src.Description, true, next, &p)
	if err != nil {
		return nil, err
	}
	set.Description = desc
	if s != nil {
		refs := r.description(set, s, &p)
		if raw, ok := s.labels[manifestLabel]; ok && r.src.Manifest && set.Spec != nil {
			if err := r.readManifest(ctx, set, s, raw, next, &p); err != nil {
				return nil, err
			}
			set.State, set.Reason = p.verdict()
			return set, nil
		}
		for _, ref := range refs {
			im, _, err := r.image(ctx, ref, false, next, &p)
			if err != nil {
				return nil, err
			}
			set.Images = append(set.Images, im)
		}
	}
	set.State, set.Reason = p.verdict()
	return set, nil
}

// image reads the image of a ref: the digest of latest, its labels (and,
// withFile, the description file) and the digest of its version tag. s is
// what was read of latest; nil when latest does not exist.
func (r *Reader) image(ctx context.Context, ref string, withFile bool, next map[string]*seen, p *problems) (Image, *seen, error) {
	im := Image{Ref: ref}
	c, err := r.client(ref)
	if err != nil {
		return im, nil, err
	}
	digest, err := c.Digest(ctx, Tag)
	if errors.Is(err, registry.ErrNotFound) {
		p.waiting = append(p.waiting, ref+":"+Tag+" does not exist")
		return im, nil, nil
	}
	if err != nil {
		return im, nil, err
	}
	s, err := r.look(ctx, c, ref, digest, withFile, next)
	if err != nil {
		return im, nil, err
	}
	if s.labelsErr != nil {
		p.unusable = append(p.unusable, ref+":"+Tag+": "+s.labelsErr.Error())
		return im, s, nil
	}
	im.Revision = revisionOf(s.labels[LabelRevision])
	im.Modified = s.labels[LabelModified] == "true"
	err = r.version(ctx, c, &im, digest, s.labels[LabelVersion], p)
	return im, s, err
}

// look is what was read of the image of the digest of latest: remembered
// from the last Read while the digest is the same, else read now. Only an
// ErrBadImage is remembered as a result; other errors are returned.
func (r *Reader) look(ctx context.Context, c *registry.Client, ref, digest string, withFile bool, next map[string]*seen) (*seen, error) {
	if s := r.seen[ref]; s != nil && s.digest == digest && (s.withFile || !withFile) {
		next[ref] = s
		return s, nil
	}
	s := &seen{digest: digest, withFile: withFile}
	labels, err := c.Labels(ctx, digest)
	switch {
	case errors.Is(err, registry.ErrBadImage):
		s.labelsErr = err
	case err != nil:
		return nil, err
	}
	s.labels = labels
	if withFile {
		file, err := c.File(ctx, digest, DescriptionFile)
		switch {
		case errors.Is(err, registry.ErrBadImage):
			s.fileErr = err
		case err != nil:
			return nil, err
		}
		s.file = file
	}
	next[ref] = s
	return s, nil
}

// version checks the version label and that the tag of the version names
// the manifest latest names; im.Version is set when the label is a valid
// tag.
func (r *Reader) version(ctx context.Context, c *registry.Client, im *Image, digest, v string, p *problems) error {
	ref := im.Ref
	switch {
	case v == "":
		p.unusable = append(p.unusable, ref+":"+Tag+" has no label "+LabelVersion)
		return nil
	case !registry.ValidTag(v):
		p.unusable = append(p.unusable, fmt.Sprintf("%s:%s: version %q is not a valid tag", ref, Tag, v))
		return nil
	}
	im.Version = v
	vd, err := c.Digest(ctx, v)
	switch {
	case errors.Is(err, registry.ErrNotFound):
		p.waiting = append(p.waiting, fmt.Sprintf("%s:%s does not exist (latest is version %s)", ref, v, v))
	case err != nil:
		return err
	case vd != digest:
		p.unusable = append(p.unusable, fmt.Sprintf("%s:%s is not the image of %s:%s", ref, v, ref, Tag))
	}
	return nil
}

// description reads the product file of the description image into
// set.Spec and returns the refs to read: those it follows that are refs
// of a registry.
func (r *Reader) description(set *Set, s *seen, p *problems) []string {
	if s.fileErr != nil {
		p.unusable = append(p.unusable, "description: "+s.fileErr.Error())
		return nil
	}
	f, err := spec.Parse(s.file)
	if err != nil {
		p.unusable = append(p.unusable, "description: "+strings.TrimPrefix(err.Error(), DescriptionFile+": "))
		return nil
	}
	if f.Product != set.Product {
		p.unusable = append(p.unusable, fmt.Sprintf("description: the file is of product %s, not of %s", f.Product, set.Product))
		return nil
	}
	set.Spec = f
	var refs []string
	for _, ref := range f.Followed() {
		if err := registry.CheckRef(ref); err != nil {
			p.unusable = append(p.unusable, fmt.Sprintf("description: artifact.ref %q: %v", ref, err))
			continue
		}
		refs = append(refs, ref)
	}
	return refs
}

// revisionOf is the revision label kept: not empty, at most maxRevision
// bytes, without a space or a control or format character (as the
// report's revision); else "": a malformed label is ignored, the image
// stays usable without a commit.
func revisionOf(v string) string {
	if v == "" || len(v) > maxRevision ||
		strings.IndexFunc(v, func(c rune) bool { return unicode.IsSpace(c) || controlOrFormat(c) }) >= 0 {
		return ""
	}
	return v
}

// verdict is the state and the reason of the problems: unusable when any
// is, else waiting when any is, else ready; the reason is the first three
// of that kind and how many more.
func (p *problems) verdict() (state, reason string) {
	list, state := p.unusable, SetUnusable
	if len(list) == 0 {
		list, state = p.waiting, SetWaiting
	}
	if len(list) == 0 {
		return SetReady, ""
	}
	reason = strings.Join(list[:min(3, len(list))], "; ")
	if len(list) > 3 {
		reason += fmt.Sprintf(" (and %d more)", len(list)-3)
	}
	return state, reason
}
