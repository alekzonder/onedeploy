// Package registrytest is a fake docker registry for tests: the manifest
// and blob routes of the Registry HTTP API v2 on a loopback httptest
// server, with optional Basic auth, the Bearer token flow and redirected
// blob downloads.
package registrytest

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Media types the fake serves.
const (
	OCIManifest = "application/vnd.oci.image.manifest.v1+json"
	OCIIndex    = "application/vnd.oci.image.index.v1+json"
	OCIConfig   = "application/vnd.oci.image.config.v1+json"
	OCILayerGz  = "application/vnd.oci.image.layer.v1.tar+gzip"
	OCILayer    = "application/vnd.oci.image.layer.v1.tar"
)

// Request is one request the fake (or its token service or its storage)
// received.
type Request struct {
	Server string // registry, token or storage
	Method string
	Path   string
	Query  string
	Auth   string // the Authorization header
}

type manifest struct {
	mediaType string
	body      []byte
}

// Registry is a fake registry serving one repository, Name.
type Registry struct {
	*httptest.Server
	Name string

	mu             sync.Mutex
	manifests      map[string]manifest // by tag and by digest
	blobs          map[string][]byte   // by digest
	basicUser      string
	basicPass      string
	bearer         bool
	token          string
	tokenSrv       *httptest.Server
	storage        *httptest.Server
	noDigestHeader bool
	fail           int
	requests       []Request
}

// New starts a fake registry for the repository name; it stops when the
// test ends.
func New(t *testing.T, name string) *Registry {
	t.Helper()
	r := &Registry{Name: name, manifests: map[string]manifest{}, blobs: map[string][]byte{}, token: "fake-registry-token"}
	r.Server = httptest.NewServer(http.HandlerFunc(r.serve))
	t.Cleanup(r.Close)
	return r
}

// Ref is the reference of the repository: host:port/name.
func (r *Registry) Ref() string { return strings.TrimPrefix(r.URL, "http://") + "/" + r.Name }

// UseBasic makes the registry require Basic auth with these credentials.
func (r *Registry) UseBasic(user, pass string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.basicUser, r.basicPass = user, pass
}

// UseBearer makes the registry require a Bearer token, which its token
// service (another loopback server) gives for these credentials (none:
// to anybody).
func (r *Registry) UseBearer(t *testing.T, user, pass string) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.bearer = true
	r.tokenSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.record("token", req)
		u, p, ok := req.BasicAuth()
		if user != "" && (!ok || u != user || p != pass) {
			http.Error(w, `{"details":"bad credentials"}`, http.StatusUnauthorized)
			return
		}
		q := req.URL.Query()
		if q.Get("service") != "fake-registry" || q.Get("scope") != "repository:"+r.Name+":pull" {
			http.Error(w, "bad service or scope", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"token":%q,"expires_in":300}`, r.token)
	}))
	t.Cleanup(r.tokenSrv.Close)
}

// RedirectBlobs makes the registry answer every blob with a redirect to
// another loopback server, the storage, which serves it without auth.
func (r *Registry) RedirectBlobs(t *testing.T) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.storage = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.record("storage", req)
		r.mu.Lock()
		b, ok := r.blobs[strings.TrimPrefix(req.URL.Path, "/blobs/")]
		r.mu.Unlock()
		if !ok {
			http.NotFound(w, req)
			return
		}
		_, _ = w.Write(b)
	}))
	t.Cleanup(r.storage.Close)
}

// NoDigestHeader makes the registry answer manifests without the
// Docker-Content-Digest header.
func (r *Registry) NoDigestHeader() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.noDigestHeader = true
}

// Fail makes the registry answer every call with the status; 0 serves
// again.
func (r *Registry) Fail(status int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fail = status
}

// Requests are the requests received so far.
func (r *Registry) Requests() []Request {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Request(nil), r.requests...)
}

// Count is the number of requests of the method whose path contains part.
func (r *Registry) Count(method, part string) int {
	n := 0
	for _, q := range r.Requests() {
		if q.Method == method && strings.Contains(q.Path, part) {
			n++
		}
	}
	return n
}

func (r *Registry) record(server string, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests = append(r.requests, Request{Server: server, Method: req.Method, Path: req.URL.Path,
		Query: req.URL.RawQuery, Auth: req.Header.Get("Authorization")})
}

// Digest is the sha256 digest of data.
func Digest(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// PutBlob stores a blob and returns its digest.
func (r *Registry) PutBlob(data []byte) string {
	d := Digest(data)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.blobs[d] = data
	return d
}

// PutBlobAs stores data under a digest that may not be its own.
func (r *Registry) PutBlobAs(digest string, data []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.blobs[digest] = data
}

// PutManifest stores a manifest under its digest and, when tag is not
// empty, under the tag; it returns the digest.
func (r *Registry) PutManifest(tag, mediaType string, body []byte) string {
	d := Digest(body)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.manifests[d] = manifest{mediaType, body}
	if tag != "" {
		r.manifests[tag] = manifest{mediaType, body}
	}
	return d
}

// Descriptor is an OCI content descriptor.
type Descriptor struct {
	MediaType   string            `json:"mediaType"`
	Digest      string            `json:"digest"`
	Size        int64             `json:"size"`
	Platform    map[string]string `json:"platform,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

// Blob stores data and describes it with the media type.
func (r *Registry) Blob(mediaType string, data []byte) Descriptor {
	return Descriptor{MediaType: mediaType, Digest: r.PutBlob(data), Size: int64(len(data))}
}

// ImageManifest is the JSON of an OCI image manifest.
func ImageManifest(config Descriptor, layers ...Descriptor) []byte {
	b, _ := json.Marshal(map[string]any{"schemaVersion": 2, "mediaType": OCIManifest, "config": config, "layers": layers})
	return b
}

// Index is the JSON of an OCI image index.
func Index(manifests ...Descriptor) []byte {
	b, _ := json.Marshal(map[string]any{"schemaVersion": 2, "mediaType": OCIIndex, "manifests": manifests})
	return b
}

// File is an entry of a tar layer.
type File struct {
	Name     string
	Body     []byte
	Typeflag byte // 0: a regular file
}

// Tar is a tar stream of the files, in order.
func Tar(files ...File) []byte {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, f := range files {
		h := &tar.Header{Name: f.Name, Mode: 0o644, Size: int64(len(f.Body)), Typeflag: f.Typeflag}
		if f.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
		}
		if h.Typeflag != tar.TypeReg {
			h.Size = 0
			h.Linkname = "elsewhere"
		}
		_ = tw.WriteHeader(h)
		if h.Typeflag == tar.TypeReg {
			_, _ = tw.Write(f.Body)
		}
	}
	_ = tw.Close()
	return buf.Bytes()
}

// Gzip compresses data.
func Gzip(data []byte) []byte {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write(data)
	_ = zw.Close()
	return buf.Bytes()
}

// PushImage stores an image of the layers (each a gzip tar layer) and
// tags it; it returns the digest of its manifest.
func (r *Registry) PushImage(tag string, layers ...[]byte) string {
	config := r.Blob(OCIConfig, []byte(`{"architecture":"amd64","os":"linux","rootfs":{"type":"layers"}}`))
	var ds []Descriptor
	for _, l := range layers {
		ds = append(ds, r.Blob(OCILayerGz, l))
	}
	return r.PutManifest(tag, OCIManifest, ImageManifest(config, ds...))
}

// PushRelease stores the image onebuilder publishes, FROM scratch with the
// single file /release.yaml, under the tag; it returns the digest of its
// manifest.
func (r *Registry) PushRelease(tag string, doc []byte) string {
	return r.PushImage(tag, Gzip(Tar(File{Name: "release.yaml", Body: doc})))
}

func (r *Registry) serve(w http.ResponseWriter, req *http.Request) {
	r.record("registry", req)
	if !r.authorized(w, req) {
		return
	}
	r.mu.Lock()
	fail, noDigest, storage := r.fail, r.noDigestHeader, r.storage
	r.mu.Unlock()
	if fail != 0 {
		http.Error(w, http.StatusText(fail), fail)
		return
	}
	rest, ok := strings.CutPrefix(req.URL.Path, "/v2/"+r.Name+"/")
	if !ok {
		notFound(w, "NAME_UNKNOWN")
		return
	}
	switch {
	case strings.HasPrefix(rest, "manifests/"):
		r.mu.Lock()
		m, ok := r.manifests[strings.TrimPrefix(rest, "manifests/")]
		r.mu.Unlock()
		if !ok {
			notFound(w, "MANIFEST_UNKNOWN")
			return
		}
		w.Header().Set("Content-Type", m.mediaType)
		if !noDigest {
			w.Header().Set("Docker-Content-Digest", Digest(m.body))
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(m.body)))
		if req.Method == http.MethodGet {
			_, _ = w.Write(m.body)
		}
	case strings.HasPrefix(rest, "blobs/") && req.Method == http.MethodGet:
		d := strings.TrimPrefix(rest, "blobs/")
		if storage != nil {
			http.Redirect(w, req, storage.URL+"/blobs/"+d+"?X-Signature=secret-signature", http.StatusTemporaryRedirect)
			return
		}
		r.mu.Lock()
		b, ok := r.blobs[d]
		r.mu.Unlock()
		if !ok {
			notFound(w, "BLOB_UNKNOWN")
			return
		}
		_, _ = w.Write(b)
	default:
		notFound(w, "UNSUPPORTED")
	}
}

func notFound(w http.ResponseWriter, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotFound)
	_, _ = fmt.Fprintf(w, `{"errors":[{"code":%q,"message":"not found"}]}`, code)
}

// authorized checks the auth the registry requires and answers 401 with
// the challenge when it is missing or wrong.
func (r *Registry) authorized(w http.ResponseWriter, req *http.Request) bool {
	r.mu.Lock()
	user, pass, bearer, token, tokenSrv := r.basicUser, r.basicPass, r.bearer, r.token, r.tokenSrv
	r.mu.Unlock()
	switch {
	case bearer:
		if req.Header.Get("Authorization") == "Bearer "+token {
			return true
		}
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s/token",service="fake-registry",scope="repository:%s:pull"`,
			tokenSrv.URL, r.Name))
	case user != "":
		if u, p, ok := req.BasicAuth(); ok && u == user && p == pass {
			return true
		}
		w.Header().Set("WWW-Authenticate", `Basic realm="fake-registry"`)
	default:
		return true
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = fmt.Fprint(w, `{"errors":[{"code":"UNAUTHORIZED","message":"authentication required"}]}`)
	return false
}

// SetBearerRealm makes the challenge name another realm (for a test of a
// realm the client must refuse).
func (r *Registry) SetBearerRealm(t *testing.T, realm string) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.bearer = true
	r.tokenSrv = &httptest.Server{URL: strings.TrimSuffix(realm, "/token")}
}
