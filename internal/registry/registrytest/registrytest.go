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

// Registry is a fake registry serving every repository pushed to: Name, the
// one of New, and any other named by PushLabelled, TagAs or Untag.
type Registry struct {
	*httptest.Server
	Name string

	mu             sync.Mutex
	manifests      map[string]map[string]manifest // by repository, then by tag and by digest
	blobs          map[string][]byte              // by digest, shared by the repositories
	hold           chan struct{}                  // non-nil: requests wait until it is closed
	basicUser      string
	basicPass      string
	bearer         bool
	token          string
	tokenSrv       *httptest.Server
	storage        *httptest.Server
	noDigestHeader bool
	fail           int
	requests       []Request

	manifestRedirect string              // non-empty: manifests answer a redirect there
	tokenRedirect    string              // non-empty: the token service answers a redirect there
	storageLoop      bool                // the storage redirects every blob to itself
	storageFail      int                 // the storage answers every blob with this status
	staleGet         map[string]manifest // by tag: what a GET by tag answers, while a HEAD answers the current one
}

// New starts a fake registry for the repository name; it stops when the
// test ends.
func New(t *testing.T, name string) *Registry {
	t.Helper()
	r := &Registry{Name: name, manifests: map[string]map[string]manifest{name: {}}, blobs: map[string][]byte{}, token: "fake-registry-token"}
	r.Server = httptest.NewServer(http.HandlerFunc(r.serve))
	t.Cleanup(r.Close)
	return r
}

// Ref is the reference of the repository: host:port/name.
func (r *Registry) Ref() string { return strings.TrimPrefix(r.URL, "http://") + "/" + r.Name }

// RefOf is the reference of the repository repo: host:port/repo.
func (r *Registry) RefOf(repo string) string {
	return strings.TrimPrefix(r.URL, "http://") + "/" + repo
}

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
		r.mu.Lock()
		redirect := r.tokenRedirect
		r.mu.Unlock()
		if redirect != "" {
			http.Redirect(w, req, redirect, http.StatusTemporaryRedirect)
			return
		}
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
		loop, fail := r.storageLoop, r.storageFail
		r.mu.Unlock()
		if loop {
			http.Redirect(w, req, req.URL.Path+"?X-Signature=secret-signature", http.StatusFound)
			return
		}
		if fail != 0 {
			http.Error(w, http.StatusText(fail), fail)
			return
		}
		if !ok {
			http.NotFound(w, req)
			return
		}
		_, _ = w.Write(b)
	}))
	t.Cleanup(r.storage.Close)
}

// Trap starts another loopback server that records every request as
// server "trap" and answers 200 with an empty body; it returns its URL.
func (r *Registry) Trap(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.record("trap", req)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// RedirectManifests makes every manifest call (HEAD and GET) answer a
// redirect to the URL.
func (r *Registry) RedirectManifests(url string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.manifestRedirect = url
}

// RedirectToken makes the token service answer a redirect to the URL.
func (r *Registry) RedirectToken(url string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tokenRedirect = url
}

// StorageLoop makes the storage of RedirectBlobs redirect every blob to
// itself, for ever.
func (r *Registry) StorageLoop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.storageLoop = true
}

// StorageFail makes the storage of RedirectBlobs answer every blob with
// the status.
func (r *Registry) StorageFail(status int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.storageFail = status
}

// StaleGet makes a GET of the manifest of the tag answer the body (an
// older manifest, as a lagging replica would), while a HEAD of the tag
// answers the current one; empty body: GET answers the current one again.
func (r *Registry) StaleGet(tag, mediaType string, body []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.staleGet == nil {
		r.staleGet = map[string]manifest{}
	}
	if body == nil {
		delete(r.staleGet, tag)
		return
	}
	r.staleGet[tag] = manifest{mediaType, body}
}

// PutManifestAs stores a manifest under a reference (a tag or a digest
// that may not be its own).
func (r *Registry) PutManifestAs(reference, mediaType string, body []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.repo(r.Name)[reference] = manifest{mediaType, body}
}

// repo is the manifests of a repository, made when there are none; the
// caller holds r.mu.
func (r *Registry) repo(name string) map[string]manifest {
	m := r.manifests[name]
	if m == nil {
		m = map[string]manifest{}
		r.manifests[name] = m
	}
	return m
}

// TagAs makes tag name the stored manifest digest in repo.
func (r *Registry) TagAs(repo, tag, digest string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	m, ok := r.repo(repo)[digest]
	if !ok {
		panic("registrytest: no manifest " + digest + " in " + repo)
	}
	r.repo(repo)[tag] = m
}

// Untag removes a tag of repo; the manifest stays under its digest.
func (r *Registry) Untag(repo, tag string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.repo(repo), tag)
}

// Hold makes every request wait, until release is called.
func (r *Registry) Hold() (release func()) {
	ch := make(chan struct{})
	r.mu.Lock()
	r.hold = ch
	r.mu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { close(ch) }) }
}

// Manifest is the manifest stored under a reference; nil when none.
func (r *Registry) Manifest(reference string) []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.manifests[r.Name][reference].body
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
	r.putManifest(r.Name, d, tag, manifest{mediaType, body})
	return d
}

// putManifest stores m in repo under its digest d and, if not empty, tag;
// the caller holds r.mu.
func (r *Registry) putManifest(repo, d, tag string, m manifest) {
	r.repo(repo)[d] = m
	if tag != "" {
		r.repo(repo)[tag] = m
	}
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

// PushLabelled stores in repo an image whose config has the labels and whose
// one gzip layer holds the files, under tag; it returns the manifest digest.
func (r *Registry) PushLabelled(repo, tag string, labels map[string]string, files ...File) string {
	cfg, _ := json.Marshal(map[string]any{
		"architecture": "amd64", "os": "linux",
		"config": map[string]any{"Labels": labels},
		"rootfs": map[string]any{"type": "layers"},
	})
	config := r.Blob(OCIConfig, cfg)
	layer := r.Blob(OCILayerGz, Gzip(Tar(files...)))
	body := ImageManifest(config, layer)
	d := Digest(body)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.putManifest(repo, d, tag, manifest{OCIManifest, body})
	return d
}

// PushRelease stores the image onebuilder publishes, FROM scratch with the
// single file /release.yaml, under the tag; it returns the digest of its
// manifest.
func (r *Registry) PushRelease(tag string, doc []byte) string {
	return r.PushImage(tag, Gzip(Tar(File{Name: "release.yaml", Body: doc})))
}

func (r *Registry) serve(w http.ResponseWriter, req *http.Request) {
	r.record("registry", req)
	r.mu.Lock()
	hold := r.hold
	r.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-req.Context().Done():
			return
		}
	}
	if !r.authorized(w, req) {
		return
	}
	r.mu.Lock()
	fail, noDigest, storage, mredirect := r.fail, r.noDigestHeader, r.storage, r.manifestRedirect
	r.mu.Unlock()
	if fail != 0 {
		http.Error(w, http.StatusText(fail), fail)
		return
	}
	repo, rest, ok := splitPath(req.URL.Path)
	r.mu.Lock()
	_, known := r.manifests[repo]
	r.mu.Unlock()
	if !ok || !known {
		notFound(w, "NAME_UNKNOWN")
		return
	}
	switch {
	case strings.HasPrefix(rest, "manifests/") && mredirect != "":
		http.Redirect(w, req, mredirect, http.StatusTemporaryRedirect)
	case strings.HasPrefix(rest, "manifests/"):
		reference := strings.TrimPrefix(rest, "manifests/")
		r.mu.Lock()
		m, ok := r.manifests[repo][reference]
		if stale, isStale := r.staleGet[reference]; isStale && repo == r.Name && req.Method == http.MethodGet {
			m = stale
		}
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

// splitPath splits /v2/<repo>/manifests/<ref> or /v2/<repo>/blobs/<digest>
// into the repository and "manifests/<ref>" or "blobs/<digest>".
func splitPath(p string) (repo, rest string, ok bool) {
	p, ok = strings.CutPrefix(p, "/v2/")
	if !ok {
		return "", "", false
	}
	for _, kind := range []string{"/manifests/", "/blobs/"} {
		if i := strings.LastIndex(p, kind); i > 0 {
			return p[:i], p[i+1:], true
		}
	}
	return "", "", false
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
