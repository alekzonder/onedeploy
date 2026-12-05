// Package registry reads one file from an image in a docker registry: a
// minimal client of the Registry HTTP API v2 (the OCI distribution API),
// enough to find the digest of a tag, to read the labels of an image and
// to read a small file, such as /.onedeploy.yaml of the description image,
// from the layers of the image.
//
// The image is content from another host: every answer is bounded, every
// blob is checked against its digest, the names in a layer are only
// compared (nothing is written to disk), the credentials are sent only to
// the registry itself and to a token service on https (or on a loopback
// host), never along a redirect to another host, and they never appear in
// an error.
package registry

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// DefaultTimeout bounds one HTTP call to the registry or its token
// service, the answer read in full.
const DefaultTimeout = 30 * time.Second

// Bounds of what the registry may send.
const (
	// MaxManifest bounds a manifest, an index and a token answer.
	MaxManifest = 1 << 20
	// MaxLayer bounds a layer, compressed and decompressed alike.
	MaxLayer = 10 << 20
	// MaxConfig bounds an image config.
	MaxConfig = 1 << 20
	// MaxFile bounds the file read from the layers.
	MaxFile = 1 << 20
	// maxRedirects bounds the redirects of a blob download.
	maxRedirects = 3
	// MaxLayers bounds the layers of an image: a description image has one.
	MaxLayers = 16
	// maxIndexEntries bounds the manifests of an index looked at.
	maxIndexEntries = 64
)

// The media types of manifests the client asks for and reads.
const (
	MediaOCIManifest    = "application/vnd.oci.image.manifest.v1+json"
	MediaOCIIndex       = "application/vnd.oci.image.index.v1+json"
	MediaDockerManifest = "application/vnd.docker.distribution.manifest.v2+json"
	MediaDockerList     = "application/vnd.docker.distribution.manifest.list.v2+json"
)

var manifestTypes = []string{MediaOCIManifest, MediaOCIIndex, MediaDockerManifest, MediaDockerList}

var (
	// ErrNotFound is a tag, an image or a repository the registry does not
	// have.
	ErrNotFound = errors.New("not found in the registry")
	// ErrUnauthorized is a call the registry or its token service refused
	// with the credentials given (or without any).
	ErrUnauthorized = errors.New("401 Unauthorized")
	// ErrBadImage is an image whose content, as named by its digest, cannot
	// give the file: no such file, a file or a layer too large, too many
	// layers, a layer that is not a gzip or plain tar stream, a manifest
	// that is not an image manifest. Reading the same digest again gives
	// the same error; a transport error, a 5xx or a blob that does not
	// match its digest is not one.
	ErrBadImage = errors.New("the image cannot give the file")
)

// badImage is an error that is ErrBadImage, with its own text.
type badImage struct{ msg string }

func (e *badImage) Error() string        { return e.msg }
func (e *badImage) Is(target error) bool { return target == ErrBadImage }

func badImagef(format string, args ...any) error {
	return &badImage{msg: fmt.Sprintf(format, args...)}
}

var (
	// pathComponent is a component of a repository name, as the docker
	// reference grammar has it.
	pathComponent = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*$`)
	tagRE         = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
	digestRE      = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// Client reads images of one repository of a registry. It is safe for
// concurrent use.
type Client struct {
	ref      string // host[:port]/name
	scheme   string // http for a loopback host, else https
	host     string
	name     string
	username string
	password string // never in an error or a log
	http     *http.Client

	mu    sync.Mutex
	token string // the Bearer token of the token flow; never in an error
}

// CheckRef checks a reference of a repository: host[:port]/path, without
// a scheme, a tag or a digest; the path is lower case, as docker names it.
func CheckRef(ref string) error {
	_, _, _, err := parseRef(ref)
	return err
}

func parseRef(ref string) (scheme, host, name string, err error) {
	const want = "must be host[:port]/path, such as registry.example.org/crafter/api"
	switch {
	case strings.Contains(ref, "://"):
		return "", "", "", fmt.Errorf("ref %q: %s, without a scheme", ref, want)
	case strings.Contains(ref, "@"):
		return "", "", "", fmt.Errorf("ref %q: %s, without a digest or a user", ref, want)
	}
	host, name, ok := strings.Cut(ref, "/")
	if !ok || host == "" || name == "" {
		return "", "", "", fmt.Errorf("ref %q: %s", ref, want)
	}
	if strings.Contains(name, ":") {
		return "", "", "", fmt.Errorf("ref %q: %s, without a tag: the master reads the tag latest", ref, want)
	}
	for _, seg := range strings.Split(name, "/") {
		if !pathComponent.MatchString(seg) {
			return "", "", "", fmt.Errorf("ref %q: path component %q: lower case letters, digits and . _ - between them", ref, seg)
		}
	}
	u, perr := url.Parse("//" + host)
	if perr != nil || u.Host != host || u.Hostname() == "" || u.User != nil {
		return "", "", "", fmt.Errorf("ref %q: host %q: %s", ref, host, want)
	}
	scheme = "https"
	if isLoopback(u.Hostname()) {
		scheme = "http"
	}
	return scheme, host, name, nil
}

// ValidTag reports whether tag is a tag as Digest and File accept it.
func ValidTag(tag string) bool { return tagRE.MatchString(tag) }

// HostOf is the host[:port] of a valid ref (see CheckRef), "" otherwise.
func HostOf(ref string) string {
	_, host, _, err := parseRef(ref)
	if err != nil {
		return ""
	}
	return host
}

// IsPlainHTTP reports whether the registry of a valid ref is reached by
// http: it is on a loopback host.
func IsPlainHTTP(ref string) bool {
	scheme, _, _, err := parseRef(ref)
	return err == nil && scheme == "http"
}

// isLoopback reports whether a host name is this machine: localhost or a
// loopback address.
func isLoopback(host string) bool {
	name := strings.TrimSuffix(strings.ToLower(host), ".")
	ip := net.ParseIP(host)
	return name == "localhost" || (ip != nil && ip.IsLoopback())
}

// New makes a client of the repository ref (see CheckRef). A registry on a
// loopback host (localhost, 127.0.0.1, [::1]) is reached by http, any
// other by https. username and password go together; caFile, for https
// only, adds a CA to the system's.
func New(ref, username, password, caFile string) (*Client, error) {
	scheme, host, name, err := parseRef(ref)
	if err != nil {
		return nil, err
	}
	if (username == "") != (password == "") {
		return nil, errors.New("a username needs a password, and a password a username")
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if caFile != "" {
		if scheme != "https" {
			return nil, fmt.Errorf("ca_file is only for https; the registry %s is on a loopback host, reached by http", host)
		}
		pool, err := caPool(caFile)
		if err != nil {
			return nil, err
		}
		tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	return &Client{
		ref: ref, scheme: scheme, host: host, name: name, username: username, password: password,
		// No redirect is followed by the client: a blob download follows
		// them by hand, without the credentials (see blob).
		http: &http.Client{Transport: tr, Timeout: DefaultTimeout, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}, nil
}

func caPool(caFile string) (*x509.CertPool, error) {
	data, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("ca_file: %w", err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(data) {
		return nil, fmt.Errorf("ca_file %s holds no PEM certificate", caFile)
	}
	return pool, nil
}

// String is the reference of the repository.
func (c *Client) String() string { return c.ref }

func (c *Client) url(kind, reference string) string {
	return c.scheme + "://" + c.host + "/v2/" + c.name + "/" + kind + "/" + reference
}

// Digest is the digest of the manifest of the tag: the Docker-Content-Digest
// header of a HEAD, else the SHA-256 of the manifest read with a GET.
// ErrNotFound when the registry has no such tag or repository.
func (c *Client) Digest(ctx context.Context, tag string) (string, error) {
	if !ValidTag(tag) {
		return "", fmt.Errorf("tag %q is not a valid tag", tag)
	}
	u := c.url("manifests", tag)
	resp, err := c.call(ctx, http.MethodHead, u, manifestTypes)
	if err != nil {
		return "", err
	}
	_ = resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusOK:
		if d := resp.Header.Get("Docker-Content-Digest"); digestRE.MatchString(d) {
			return d, nil
		}
	case resp.StatusCode != http.StatusMethodNotAllowed:
		return "", statusError(http.MethodHead, u, resp)
	}
	body, _, err := c.manifest(ctx, tag)
	if err != nil {
		return "", err
	}
	return sha256Digest(body), nil
}

// File reads the file name (a leading / or ./ does not matter) from the
// layers of the image of the tag, or of the digest of a manifest (read by
// its digest and checked against it): the last layer that has it as a
// regular file wins. An index (a multi-platform image) gives the first of
// its manifests that is not an attestation. ErrNotFound when the registry
// has no such tag; ErrBadImage when the image's content cannot give the
// file.
func (c *Client) File(ctx context.Context, tag, name string) ([]byte, error) {
	if !ValidTag(tag) && !digestRE.MatchString(tag) {
		return nil, fmt.Errorf("%q is neither a valid tag nor a sha256 digest", tag)
	}
	want, ok := entryName(name)
	if !ok {
		return nil, fmt.Errorf("file name %q must not have a .. element", name)
	}
	m, err := c.imageManifest(ctx, tag)
	if err != nil {
		return nil, err
	}
	if len(m.Layers) > MaxLayers {
		return nil, badImagef("%s:%s: the image has %d layers, more than %d: a description image has one", c.ref, tag, len(m.Layers), MaxLayers)
	}
	for i := len(m.Layers) - 1; i >= 0; i-- {
		data, found, err := c.fileInLayer(ctx, m.Layers[i], want)
		if err != nil {
			return nil, err
		}
		if found == layerHas {
			return data, nil
		}
		if found == layerRemoves {
			break
		}
	}
	return nil, badImagef("the image %s:%s has no file %s", c.ref, tag, want)
}

// Labels reads config.Labels of the image config of a tag or of the sha256
// digest of a manifest. An index gives its first manifest that is not an
// attestation, as File does. An image without labels gives an empty map.
// ErrNotFound: no such tag. ErrBadImage: not an image manifest, a config
// larger than MaxConfig, a config that is not JSON.
func (c *Client) Labels(ctx context.Context, reference string) (map[string]string, error) {
	if !ValidTag(reference) && !digestRE.MatchString(reference) {
		return nil, fmt.Errorf("%q is neither a valid tag nor a sha256 digest", reference)
	}
	m, err := c.imageManifest(ctx, reference)
	if err != nil {
		return nil, err
	}
	if !digestRE.MatchString(m.Config.Digest) {
		return nil, badImagef("%s:%s: the config has the digest %q, not sha256", c.ref, reference, m.Config.Digest)
	}
	if m.Config.Size > MaxConfig {
		return nil, badImagef("%s:%s: the config is larger than %d bytes (%d)", c.ref, reference, MaxConfig, m.Config.Size)
	}
	data, err := c.blob(ctx, m.Config.Digest, MaxConfig+1)
	if err != nil && !errors.Is(err, errTooLarge) {
		return nil, err
	}
	if err != nil || len(data) > MaxConfig {
		return nil, badImagef("%s:%s: the config is larger than %d bytes", c.ref, reference, MaxConfig)
	}
	var cfg struct {
		Config struct {
			Labels map[string]string `json:"Labels"`
		} `json:"config"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, badImagef("%s:%s: the config is not the JSON of an image config", c.ref, reference)
	}
	if cfg.Config.Labels == nil {
		return map[string]string{}, nil
	}
	return cfg.Config.Labels, nil
}

// imageManifest resolves a tag or a digest to the image manifest: an index
// gives its first manifest that is not an attestation.
func (c *Client) imageManifest(ctx context.Context, reference string) (*imageDoc, error) {
	body, mediaType, err := c.manifest(ctx, reference)
	if err != nil {
		return nil, err
	}
	if mediaType == MediaOCIIndex || mediaType == MediaDockerList {
		d, err := pickManifest(body)
		if err != nil {
			return nil, badImagef("%s:%s: %v", c.ref, reference, err)
		}
		if body, mediaType, err = c.manifest(ctx, d); err != nil {
			return nil, err
		}
	}
	if mediaType != MediaOCIManifest && mediaType != MediaDockerManifest {
		return nil, badImagef("%s:%s: the manifest is of type %q, not an image manifest", c.ref, reference, mediaType)
	}
	var m imageDoc
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, badImagef("%s:%s: the manifest is not the JSON of an image manifest", c.ref, reference)
	}
	return &m, nil
}

// imageDoc is the part of an image manifest that is read.
type imageDoc struct {
	Config descriptor   `json:"config"`
	Layers []descriptor `json:"layers"`
}

// entryName is a name of a file in a layer without a leading / or ./;
// ok is false for a name with a .. element, which names no file of the
// image.
func entryName(name string) (string, bool) {
	if slices.Contains(strings.Split(name, "/"), "..") {
		return "", false
	}
	return strings.TrimPrefix(path.Clean("/"+name), "/"), true
}

// descriptor is a content descriptor of a manifest or an index.
type descriptor struct {
	MediaType string `json:"mediaType"`
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
	Platform  *struct {
		OS string `json:"os"`
	} `json:"platform"`
	Annotations map[string]string `json:"annotations"`
}

// pickManifest is the digest of the first manifest of an index that is not
// an attestation (buildx adds those, with the platform unknown/unknown).
func pickManifest(index []byte) (string, error) {
	var idx struct {
		Manifests []descriptor `json:"manifests"`
	}
	if err := json.Unmarshal(index, &idx); err != nil {
		return "", errors.New("the index is not the JSON of an image index")
	}
	for i, m := range idx.Manifests {
		if i == maxIndexEntries {
			return "", fmt.Errorf("the index has no manifest that is not an attestation among its first %d", maxIndexEntries)
		}
		if m.Annotations["vnd.docker.reference.type"] == "attestation-manifest" || (m.Platform != nil && m.Platform.OS == "unknown") {
			continue
		}
		if !digestRE.MatchString(m.Digest) {
			return "", fmt.Errorf("the index names a manifest by the digest %q, not sha256", m.Digest)
		}
		return m.Digest, nil
	}
	return "", errors.New("the index has no manifest that is not an attestation")
}

// manifest reads the manifest of a tag or a digest: its bytes and its
// media type. One read by digest is checked against the digest.
func (c *Client) manifest(ctx context.Context, reference string) ([]byte, string, error) {
	u := c.url("manifests", reference)
	resp, err := c.call(ctx, http.MethodGet, u, manifestTypes)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, "", statusError(http.MethodGet, u, resp)
	}
	body, err := readBounded(resp.Body, MaxManifest, "GET "+u)
	if err != nil {
		return nil, "", err
	}
	if digestRE.MatchString(reference) && sha256Digest(body) != reference {
		return nil, "", fmt.Errorf("GET %s: the manifest does not match its digest", u)
	}
	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if !slices.Contains(manifestTypes, mediaType) {
		var head struct {
			MediaType string `json:"mediaType"`
		}
		_ = json.Unmarshal(body, &head)
		mediaType = head.MediaType
	}
	return body, mediaType, nil
}

// What a layer says of the file.
const (
	layerLacks   = iota // the layer does not have it
	layerHas            // the layer has it
	layerRemoves        // the layer removes it (a whiteout)
)

// fileInLayer reads the file from one layer, a tar stream, gzip or plain.
func (c *Client) fileInLayer(ctx context.Context, d descriptor, want string) ([]byte, int, error) {
	if !digestRE.MatchString(d.Digest) {
		return nil, layerLacks, badImagef("%s: a layer has the digest %q, not sha256", c.ref, d.Digest)
	}
	if d.Size > MaxLayer {
		return nil, layerLacks, badImagef("%s: the layer %s is larger than %d bytes (%d)", c.ref, d.Digest, MaxLayer, d.Size)
	}
	data, err := c.blob(ctx, d.Digest, MaxLayer)
	if err != nil {
		return nil, layerLacks, err
	}
	var stream io.Reader = bytes.NewReader(data)
	switch {
	case bytes.HasPrefix(data, []byte{0x1f, 0x8b}):
		zr, err := gzip.NewReader(stream)
		if err != nil {
			return nil, layerLacks, badImagef("%s: the layer %s: %v", c.ref, d.Digest, err)
		}
		stream = zr
	case bytes.HasPrefix(data, []byte{0x28, 0xb5, 0x2f, 0xfd}):
		return nil, layerLacks, badImagef("%s: the layer %s is compressed with zstd: only gzip and plain tar layers are read", c.ref, d.Digest)
	}
	bounded := &boundedReader{r: stream, left: MaxLayer}
	data, found, err := findInTar(bounded, want)
	if bounded.exceeded {
		return nil, layerLacks, badImagef("%s: the layer %s is larger than %d bytes decompressed", c.ref, d.Digest, MaxLayer)
	}
	if err != nil {
		return nil, layerLacks, badImagef("%s: the layer %s: %v", c.ref, d.Digest, err)
	}
	return data, found, nil
}

// findInTar reads a tar stream to its end; the last regular file of the
// name (or its whiteout) wins. An entry of the name that is not a regular
// file (a hard or symbolic link, a device, a directory) is not the file.
// Names are only compared.
func findInTar(r io.Reader, want string) ([]byte, int, error) {
	whiteout := path.Join(path.Dir(want), ".wh."+path.Base(want))
	tr := tar.NewReader(r)
	var (
		data  []byte
		found = layerLacks
	)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return data, found, nil
		}
		if err != nil {
			return nil, layerLacks, fmt.Errorf("not a tar stream: %w", err)
		}
		name, ok := entryName(h.Name)
		if !ok {
			continue
		}
		switch name {
		case want:
			if h.Typeflag != tar.TypeReg && h.Typeflag != '\x00' { // '\x00': the old TypeRegA
				continue
			}
			if h.Size > MaxFile {
				return nil, layerLacks, fmt.Errorf("%s is larger than %d bytes", want, MaxFile)
			}
			if data, err = io.ReadAll(io.LimitReader(tr, MaxFile)); err != nil {
				return nil, layerLacks, fmt.Errorf("read %s: %w", want, err)
			}
			found = layerHas
		case whiteout:
			data, found = nil, layerRemoves
		}
	}
}

// boundedReader reads at most left bytes and fails after.
type boundedReader struct {
	r        io.Reader
	left     int64
	exceeded bool
}

var errTooLarge = errors.New("the stream is too large")

// tooLarge is the error of an answer larger than its bound: it is
// errTooLarge, with its own text.
type tooLarge struct{ msg string }

func (e *tooLarge) Error() string        { return e.msg }
func (e *tooLarge) Is(target error) bool { return target == errTooLarge }

func (b *boundedReader) Read(p []byte) (int, error) {
	if b.left <= 0 {
		// One byte more tells a stream of exactly the bound from a larger one.
		var one [1]byte
		if n, _ := b.r.Read(one[:]); n > 0 {
			b.exceeded = true
			return 0, errTooLarge
		}
		return 0, io.EOF
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.r.Read(p)
	b.left -= int64(n)
	return n, err
}

// blob downloads a blob, at most max bytes, and checks it against its
// digest. A redirect (registries send blobs from object storage) is
// followed, at most maxRedirects times, with the credentials only when it
// stays on the registry itself.
func (c *Client) blob(ctx context.Context, digest string, max int64) ([]byte, error) {
	u := c.url("blobs", digest)
	resp, err := c.call(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	for hops := 0; isRedirect(resp.StatusCode); hops++ {
		_ = resp.Body.Close()
		if hops == maxRedirects {
			return nil, fmt.Errorf("GET %s: more than %d redirects", redact(u), maxRedirects)
		}
		next, err := c.redirectTarget(u, resp.Header.Get("Location"))
		if err != nil {
			return nil, err
		}
		u = next
		if c.sameOrigin(u) {
			resp, err = c.call(ctx, http.MethodGet, u, nil)
		} else {
			resp, err = c.plainGet(ctx, u)
		}
		if err != nil {
			return nil, err
		}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, statusError(http.MethodGet, u, resp)
	}
	data, err := readBounded(resp.Body, max, "GET "+redact(u))
	if err != nil {
		return nil, err
	}
	if sha256Digest(data) != digest {
		return nil, fmt.Errorf("%s: the blob %s does not match its digest", c.ref, digest)
	}
	return data, nil
}

func isRedirect(status int) bool {
	switch status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}
	return false
}

// redirectTarget resolves the Location of a redirect from u; only http and
// https are followed.
func (c *Client) redirectTarget(from, location string) (string, error) {
	base, _ := url.Parse(from)
	to, err := base.Parse(location)
	if err != nil || location == "" || (to.Scheme != "http" && to.Scheme != "https") || to.User != nil {
		return "", fmt.Errorf("GET %s: the registry redirects to an address that is not http or https", redact(from))
	}
	return to.String(), nil
}

// sameOrigin reports whether u is on the registry itself, with its scheme.
func (c *Client) sameOrigin(u string) bool {
	p, err := url.Parse(u)
	return err == nil && p.Scheme == c.scheme && p.Host == c.host
}

// plainGet is a GET without any credentials, for a blob redirected to
// another host.
func (c *Client) plainGet(ctx context.Context, u string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", redact(u), err)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, netError(http.MethodGet, u, err)
	}
	return resp, nil
}

// call makes a request to the registry with its credentials: the Bearer
// token when there is one, else Basic auth when a username is given. A
// 401 with a Bearer challenge gets a token from the token service and
// tries once more; any other 401 is ErrUnauthorized.
func (c *Client) call(ctx context.Context, method, u string, accept []string) (*http.Response, error) {
	fetched := false
	for {
		req, err := http.NewRequestWithContext(ctx, method, u, nil)
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", method, redact(u), err)
		}
		if len(accept) > 0 {
			req.Header.Set("Accept", strings.Join(accept, ", "))
		}
		c.authorize(req)
		resp, err := c.http.Do(req)
		if err != nil {
			return nil, netError(method, u, err)
		}
		if resp.StatusCode != http.StatusUnauthorized {
			return resp, nil
		}
		challenge := resp.Header.Get("WWW-Authenticate")
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, MaxManifest))
		_ = resp.Body.Close()
		scheme, params := parseChallenge(challenge)
		if fetched || !strings.EqualFold(scheme, "bearer") {
			return nil, c.unauthorized(method, u)
		}
		if err := c.fetchToken(ctx, params); err != nil {
			return nil, err
		}
		fetched = true
	}
}

func (c *Client) unauthorized(method, u string) error {
	if c.username == "" {
		return fmt.Errorf("%s %s: %w: the registry needs credentials (username and password_file)", method, redact(u), ErrUnauthorized)
	}
	return fmt.Errorf("%s %s: %w: the registry refused the credentials of %s", method, redact(u), ErrUnauthorized, c.username)
}

func (c *Client) authorize(req *http.Request) {
	c.mu.Lock()
	tok := c.token
	c.mu.Unlock()
	switch {
	case tok != "":
		req.Header.Set("Authorization", "Bearer "+tok)
	case c.username != "":
		req.SetBasicAuth(c.username, c.password)
	}
}

// parseChallenge reads a WWW-Authenticate header: the scheme and its
// parameters, key="value" separated by commas.
func parseChallenge(h string) (string, map[string]string) {
	scheme, rest, _ := strings.Cut(strings.TrimSpace(h), " ")
	params := map[string]string{}
	for rest = strings.TrimSpace(rest); rest != ""; {
		key, after, ok := strings.Cut(rest, "=")
		if !ok {
			break
		}
		key = strings.ToLower(strings.TrimSpace(key))
		var val string
		if strings.HasPrefix(after, `"`) {
			end := strings.Index(after[1:], `"`)
			if end < 0 {
				break
			}
			val, after = after[1:end+1], after[end+2:]
		} else {
			val, after, _ = strings.Cut(after, ",")
			after = "," + after
		}
		params[key] = strings.TrimSpace(val)
		_, after, _ = strings.Cut(after, ",")
		rest = strings.TrimSpace(after)
	}
	return scheme, params
}

// fetchToken gets a Bearer token from the token service of a challenge,
// with the credentials, if any, as Basic auth. The realm must be https or
// on a loopback host: a registry's answer must not make the master send
// the credentials in clear to another host.
func (c *Client) fetchToken(ctx context.Context, params map[string]string) error {
	realm := params["realm"]
	u, err := url.Parse(realm)
	if err != nil || realm == "" || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return fmt.Errorf("%s: the registry asks for a token from %q, which is not an http or https URL", c.ref, redact(realm))
	}
	if u.Scheme != "https" && !isLoopback(u.Hostname()) {
		return fmt.Errorf("%s: the registry asks for a token from %s, which is not https: credentials are sent only over https (or to a loopback host)",
			c.ref, redact(realm))
	}
	q := u.Query()
	if s := params["service"]; s != "" {
		q.Set("service", s)
	}
	scope := params["scope"]
	if scope == "" {
		scope = "repository:" + c.name + ":pull"
	}
	q.Set("scope", scope)
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return fmt.Errorf("GET %s: %w", redact(realm), err)
	}
	if c.username != "" {
		req.SetBasicAuth(c.username, c.password)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return netError(http.MethodGet, realm, err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return c.unauthorized(http.MethodGet, realm)
	case resp.StatusCode != http.StatusOK:
		return statusError(http.MethodGet, realm, resp)
	}
	body, err := readBounded(resp.Body, MaxManifest, "GET "+redact(realm))
	if err != nil {
		return err
	}
	var ans struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	// The decoding error is not shown: it could quote the token.
	if json.Unmarshal(body, &ans) != nil {
		return fmt.Errorf("GET %s: the answer is not the JSON of a token", redact(realm))
	}
	tok := ans.Token
	if tok == "" {
		tok = ans.AccessToken
	}
	if tok == "" || strings.ContainsAny(tok, "\r\n") {
		return fmt.Errorf("GET %s: the answer holds no token", redact(realm))
	}
	c.mu.Lock()
	c.token = tok
	c.mu.Unlock()
	return nil
}

// readBounded reads a whole answer of at most max bytes.
func readBounded(r io.Reader, max int64, what string) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return nil, fmt.Errorf("%s: read the answer: %w", what, err)
	}
	if int64(len(data)) > max {
		return nil, &tooLarge{msg: fmt.Sprintf("%s: the answer is larger than %d bytes", what, max)}
	}
	return data, nil
}

// statusError is the error of an answer that is not a success: 404 is
// ErrNotFound; the registry's own error codes and messages are added, on
// one line, cut.
func statusError(method, u string, resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	text := fmt.Sprintf("%s %s: %d %s%s", method, redact(u), resp.StatusCode, http.StatusText(resp.StatusCode), registryErrors(body))
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("%s: %w", text, ErrNotFound)
	}
	return errors.New(text)
}

// registryErrors is ": " and the errors of an error answer of a registry,
// one line, cut; "" when there are none.
func registryErrors(body []byte) string {
	var doc struct {
		Errors []struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if json.Unmarshal(body, &doc) != nil || len(doc.Errors) == 0 {
		return ""
	}
	var parts []string
	for _, e := range doc.Errors {
		parts = append(parts, strings.TrimSpace(e.Code+" "+e.Message))
	}
	s := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, strings.Join(parts, "; "))
	if len(s) > 300 {
		s = strings.ToValidUTF8(s[:300], "") + "…"
	}
	return ": " + s
}

// netError is the error of a call that got no answer, with the URL
// without its query (a signed URL of object storage carries a signature).
func netError(method, u string, err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return fmt.Errorf("%s %s: %w", method, redact(u), err)
}

// redact is a URL without its query and fragment.
func redact(u string) string {
	p, err := url.Parse(u)
	if err != nil {
		return "(an address that does not parse)"
	}
	p.RawQuery, p.Fragment, p.User = "", "", nil
	return p.String()
}

func sha256Digest(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}
