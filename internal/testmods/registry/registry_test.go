package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/registry"
	"github.com/alekzonder/onedeploy/internal/registry/registrytest"
	"github.com/alekzonder/onedeploy/internal/testmods"
)

// The test registry on a loopback httptest server, its content in dir.
func start(t *testing.T, dir string) *httptest.Server {
	t.Helper()
	g, err := newServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(g)
	t.Cleanup(srv.Close)
	return srv
}

// answer is a response whose body was read and closed.
type answer struct {
	StatusCode    int
	Header        http.Header
	ContentLength int64
	Request       *http.Request
}

// do sends a request and returns the answer with its body read.
func do(t *testing.T, srv *httptest.Server, method, path string, body []byte, header ...string) (answer, []byte) {
	t.Helper()
	u := path
	if strings.HasPrefix(path, "/") {
		u = srv.URL + path
	}
	req, err := http.NewRequest(method, u, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return answer{StatusCode: resp.StatusCode, Header: resp.Header, ContentLength: resp.ContentLength, Request: resp.Request}, data
}

func want(t *testing.T, resp answer, body []byte, status int, code string) {
	t.Helper()
	if resp.StatusCode != status {
		t.Fatalf("%s %s: status %d, want %d: %s", resp.Request.Method, resp.Request.URL.Path, resp.StatusCode, status, body)
	}
	if code == "" {
		return
	}
	var doc struct {
		Errors []struct{ Code string } `json:"errors"`
	}
	if resp.Request.Method == http.MethodHead {
		return // a HEAD answer has no body
	}
	if err := json.Unmarshal(body, &doc); err != nil || len(doc.Errors) != 1 || doc.Errors[0].Code != code {
		t.Fatalf("%s %s: body %s, want the error code %s", resp.Request.Method, resp.Request.URL.Path, body, code)
	}
}

// pushChunked pushes a blob as a client does in chunks: POST, a PATCH per
// chunk (the first with Content-Range, the next without), PUT with the
// digest. It returns the digest.
func pushChunked(t *testing.T, srv *httptest.Server, name string, data []byte) string {
	t.Helper()
	resp, body := do(t, srv, http.MethodPost, "/v2/"+name+"/blobs/uploads/", nil)
	want(t, resp, body, http.StatusAccepted, "")
	loc := resp.Header.Get("Location")
	if !strings.HasPrefix(loc, "/v2/"+name+"/blobs/uploads/") || resp.Header.Get("Docker-Upload-UUID") == "" {
		t.Fatalf("POST: Location %q, Docker-Upload-UUID %q", loc, resp.Header.Get("Docker-Upload-UUID"))
	}
	half := len(data) / 2
	resp, body = do(t, srv, http.MethodPatch, loc, data[:half],
		"Content-Type", "application/octet-stream", "Content-Range", "0-"+strconv.Itoa(half-1))
	want(t, resp, body, http.StatusAccepted, "")
	if got := resp.Header.Get("Range"); got != "0-"+strconv.Itoa(half-1) {
		t.Fatalf("PATCH 1: Range %q", got)
	}
	resp, body = do(t, srv, http.MethodPatch, resp.Header.Get("Location"), data[half:])
	want(t, resp, body, http.StatusAccepted, "")
	resp, body = do(t, srv, http.MethodGet, resp.Header.Get("Location"), nil)
	want(t, resp, body, http.StatusNoContent, "")
	if got := resp.Header.Get("Range"); got != "0-"+strconv.Itoa(len(data)-1) {
		t.Fatalf("upload status: Range %q, want 0-%d", got, len(data)-1)
	}
	d := registrytest.Digest(data)
	resp, body = do(t, srv, http.MethodPut, resp.Header.Get("Location")+"?digest="+d, nil)
	want(t, resp, body, http.StatusCreated, "")
	if resp.Header.Get("Docker-Content-Digest") != d || resp.Header.Get("Location") != "/v2/"+name+"/blobs/"+d {
		t.Fatalf("PUT: Docker-Content-Digest %q, Location %q", resp.Header.Get("Docker-Content-Digest"), resp.Header.Get("Location"))
	}
	return d
}

// pushMonolithic pushes a blob with one POST ?digest=.
func pushMonolithic(t *testing.T, srv *httptest.Server, name string, data []byte) string {
	t.Helper()
	d := registrytest.Digest(data)
	resp, body := do(t, srv, http.MethodPost, "/v2/"+name+"/blobs/uploads/?digest="+d, data, "Content-Type", "application/octet-stream")
	want(t, resp, body, http.StatusCreated, "")
	return d
}

func putManifest(t *testing.T, srv *httptest.Server, name, reference, mediaType string, body []byte) string {
	t.Helper()
	resp, rbody := do(t, srv, http.MethodPut, "/v2/"+name+"/manifests/"+reference, body, "Content-Type", mediaType)
	want(t, resp, rbody, http.StatusCreated, "")
	d := registrytest.Digest(body)
	if resp.Header.Get("Docker-Content-Digest") != d {
		t.Fatalf("PUT manifest: Docker-Content-Digest %q, want %s", resp.Header.Get("Docker-Content-Digest"), d)
	}
	return d
}

// TestPushThenProductClientReads pushes a release image the way a client
// does (a layer in chunks, the config in one POST, the manifest by tag),
// to a repository of several path components, and reads it with the
// product's registry client; a registry on the same directory still has
// it after a restart.
func TestPushThenProductClientReads(t *testing.T) {
	dir := t.TempDir()
	srv := start(t, dir)
	const name = "onedeploy-demo/releases/web"
	doc := []byte("format: 1\nproduct: onedeploy-demo\n")
	layer := registrytest.Gzip(registrytest.Tar(registrytest.File{Name: "release.yaml", Body: doc}))
	config := []byte(`{"architecture":"amd64","os":"linux","rootfs":{"type":"layers"}}`)
	ld := pushChunked(t, srv, name, layer)
	cd := pushMonolithic(t, srv, name, config)
	manifest := registrytest.ImageManifest(
		registrytest.Descriptor{MediaType: registrytest.OCIConfig, Digest: cd, Size: int64(len(config))},
		registrytest.Descriptor{MediaType: registrytest.OCILayerGz, Digest: ld, Size: int64(len(layer))})
	md := putManifest(t, srv, name, "latest", registrytest.OCIManifest, manifest)

	for _, s := range []*httptest.Server{srv, start(t, dir)} {
		c, err := registry.New(strings.TrimPrefix(s.URL, "http://")+"/"+name, "", "", "")
		if err != nil {
			t.Fatal(err)
		}
		got, err := c.Digest(context.Background(), "latest")
		if err != nil || got != md {
			t.Fatalf("Digest: %q, %v; want %s", got, err, md)
		}
		file, err := c.File(context.Background(), "latest", "/release.yaml")
		if err != nil || !bytes.Equal(file, doc) {
			t.Fatalf("File: %q, %v; want %q", file, err, doc)
		}
	}

	resp, body := do(t, srv, http.MethodGet, "/v2/"+name+"/tags/list", nil)
	want(t, resp, body, http.StatusOK, "")
	if got := strings.TrimSpace(string(body)); got != `{"name":"`+name+`","tags":["latest"]}` {
		t.Fatalf("tags/list: %s", got)
	}
}

// TestDockerPushAndPull replays what docker 29 (containerd image store)
// sends for a push and a pull, as logged against this registry: an image
// built by docker build is an OCI index with an attestation manifest; each
// blob goes up as POST then one PUT with the whole body; a blob shared
// with a base image is offered as a cross-repository mount first; the
// manifests go by digest, the index by tag. A second push finds every
// blob and the tag with HEAD and sends nothing. The pull asks HEAD of the
// tag, the referrers API (absent: 404) and the fallback tag sha256-<hex>,
// then the manifests by digest and the blobs.
func TestDockerPushAndPull(t *testing.T) {
	srv := start(t, t.TempDir())
	const name = "onedeploy-demo/app"
	layer := registrytest.Gzip(registrytest.Tar(registrytest.File{Name: "www/index.html", Body: []byte("1\n")}))
	config := []byte(`{"architecture":"amd64","os":"linux","config":{"Labels":{"org.opencontainers.image.revision":"e2e"}},"rootfs":{"type":"layers"}}`)
	empty := []byte("{}")
	provenance := []byte(`{"_type":"https://in-toto.io/Statement/v0.1"}`)

	// The push: HEAD every blob (404), then POST and PUT each.
	blobs := [][]byte{layer, config, empty, provenance}
	for _, b := range blobs {
		resp, body := do(t, srv, http.MethodHead, "/v2/"+name+"/blobs/"+registrytest.Digest(b), nil)
		want(t, resp, body, http.StatusNotFound, "BLOB_UNKNOWN")
	}
	for i, b := range blobs {
		start := "/v2/" + name + "/blobs/uploads/"
		if i == 0 {
			start += "?mount=" + registrytest.Digest(b) + "&from=library/busybox"
		}
		resp, body := do(t, srv, http.MethodPost, start, nil)
		want(t, resp, body, http.StatusAccepted, "")
		resp, body = do(t, srv, http.MethodPut, resp.Header.Get("Location")+"?digest="+strings.ReplaceAll(registrytest.Digest(b), ":", "%3A"),
			b, "Content-Type", "application/octet-stream")
		want(t, resp, body, http.StatusCreated, "")
	}
	image := registrytest.ImageManifest(
		registrytest.Descriptor{MediaType: registrytest.OCIConfig, Digest: registrytest.Digest(config), Size: int64(len(config))},
		registrytest.Descriptor{MediaType: registrytest.OCILayerGz, Digest: registrytest.Digest(layer), Size: int64(len(layer))})
	attestation, _ := json.Marshal(map[string]any{
		"schemaVersion": 2, "mediaType": registrytest.OCIManifest,
		"artifactType": "application/vnd.docker.attestation.manifest.v1+json",
		"config":       registrytest.Descriptor{MediaType: "application/vnd.oci.empty.v1+json", Digest: registrytest.Digest(empty), Size: 2},
		"layers":       []registrytest.Descriptor{{MediaType: "application/vnd.in-toto+json", Digest: registrytest.Digest(provenance), Size: int64(len(provenance))}},
		"subject":      registrytest.Descriptor{MediaType: registrytest.OCIManifest, Digest: registrytest.Digest(image), Size: int64(len(image))},
	})
	for _, m := range [][]byte{image, attestation} {
		resp, body := do(t, srv, http.MethodHead, "/v2/"+name+"/manifests/"+registrytest.Digest(m), nil)
		want(t, resp, body, http.StatusNotFound, "")
		putManifest(t, srv, name, registrytest.Digest(m), registrytest.OCIManifest, m)
	}
	index := registrytest.Index(
		registrytest.Descriptor{MediaType: registrytest.OCIManifest, Digest: registrytest.Digest(image), Size: int64(len(image)),
			Platform: map[string]string{"architecture": "amd64", "os": "linux"}},
		registrytest.Descriptor{MediaType: registrytest.OCIManifest, Digest: registrytest.Digest(attestation), Size: int64(len(attestation)),
			Platform: map[string]string{"architecture": "unknown", "os": "unknown"},
			Annotations: map[string]string{
				"vnd.docker.reference.digest": registrytest.Digest(image),
				"vnd.docker.reference.type":   "attestation-manifest",
			}})
	resp, body := do(t, srv, http.MethodHead, "/v2/"+name+"/manifests/1", nil)
	want(t, resp, body, http.StatusNotFound, "")
	indexDigest := putManifest(t, srv, name, "1", registrytest.OCIIndex, index)

	// The second push: every blob and the tag are there.
	for _, b := range blobs {
		resp, body := do(t, srv, http.MethodHead, "/v2/"+name+"/blobs/"+registrytest.Digest(b), nil)
		want(t, resp, body, http.StatusOK, "")
		if resp.ContentLength != int64(len(b)) || resp.Header.Get("Docker-Content-Digest") != registrytest.Digest(b) || len(body) != 0 {
			t.Fatalf("HEAD blob: Content-Length %d, Docker-Content-Digest %q, body %d bytes", resp.ContentLength, resp.Header.Get("Docker-Content-Digest"), len(body))
		}
	}

	// The pull.
	accept := strings.Join([]string{registrytest.OCIManifest, registrytest.OCIIndex, "application/vnd.docker.distribution.manifest.v2+json"}, ", ")
	resp, body = do(t, srv, http.MethodHead, "/v2/"+name+"/manifests/1", nil, "Accept", accept)
	want(t, resp, body, http.StatusOK, "")
	if resp.Header.Get("Docker-Content-Digest") != indexDigest || resp.Header.Get("Content-Type") != registrytest.OCIIndex ||
		resp.ContentLength != int64(len(index)) {
		t.Fatalf("HEAD tag: digest %q, type %q, length %d", resp.Header.Get("Docker-Content-Digest"), resp.Header.Get("Content-Type"), resp.ContentLength)
	}
	resp, body = do(t, srv, http.MethodGet, "/v2/"+name+"/referrers/"+registrytest.Digest(image), nil)
	want(t, resp, body, http.StatusNotFound, "")
	resp, body = do(t, srv, http.MethodGet, "/v2/"+name+"/manifests/sha256-"+strings.TrimPrefix(registrytest.Digest(image), "sha256:"), nil)
	want(t, resp, body, http.StatusNotFound, "MANIFEST_UNKNOWN")
	for _, m := range [][]byte{index, image, attestation} {
		resp, body := do(t, srv, http.MethodGet, "/v2/"+name+"/manifests/"+registrytest.Digest(m), nil, "Accept", accept)
		want(t, resp, body, http.StatusOK, "")
		if !bytes.Equal(body, m) {
			t.Fatalf("GET manifest by digest: %s, want %s", body, m)
		}
	}
	resp, body = do(t, srv, http.MethodGet, "/v2/"+name+"/blobs/"+registrytest.Digest(layer), nil)
	want(t, resp, body, http.StatusOK, "")
	if !bytes.Equal(body, layer) {
		t.Fatal("GET blob: not the layer")
	}
	resp, body = do(t, srv, http.MethodGet, "/v2/"+name+"/blobs/"+registrytest.Digest(layer), nil, "Range", "bytes=0-3")
	want(t, resp, body, http.StatusPartialContent, "")
	if !bytes.Equal(body, layer[:4]) {
		t.Fatal("GET blob with Range: not the first 4 bytes")
	}

	// The product's client reads the image through the index, past the
	// attestation.
	c, err := registry.New(strings.TrimPrefix(srv.URL, "http://")+"/"+name, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	file, err := c.File(context.Background(), "1", "www/index.html")
	if err != nil || string(file) != "1\n" {
		t.Fatalf("File through the index: %q, %v", file, err)
	}
}

// TestDigestMismatchRefused refuses an upload, chunked or monolithic, and
// a manifest put by digest whose content is not that of the digest.
func TestDigestMismatchRefused(t *testing.T) {
	srv := start(t, t.TempDir())
	const name = "onedeploy-e2e/app"
	other := registrytest.Digest([]byte("other"))

	resp, body := do(t, srv, http.MethodPost, "/v2/"+name+"/blobs/uploads/", nil)
	want(t, resp, body, http.StatusAccepted, "")
	loc := resp.Header.Get("Location")
	resp, body = do(t, srv, http.MethodPatch, loc, []byte("data"))
	want(t, resp, body, http.StatusAccepted, "")
	resp, body = do(t, srv, http.MethodPut, loc+"?digest="+other, nil)
	want(t, resp, body, http.StatusBadRequest, "DIGEST_INVALID")
	resp, body = do(t, srv, http.MethodHead, "/v2/"+name+"/blobs/"+other, nil)
	want(t, resp, body, http.StatusNotFound, "")
	resp, body = do(t, srv, http.MethodHead, "/v2/"+name+"/blobs/"+registrytest.Digest([]byte("data")), nil)
	want(t, resp, body, http.StatusNotFound, "")
	resp, body = do(t, srv, http.MethodGet, loc, nil)
	want(t, resp, body, http.StatusNotFound, "BLOB_UPLOAD_UNKNOWN")

	resp, body = do(t, srv, http.MethodPost, "/v2/"+name+"/blobs/uploads/?digest="+other, []byte("data"))
	want(t, resp, body, http.StatusBadRequest, "DIGEST_INVALID")

	resp, body = do(t, srv, http.MethodPost, "/v2/"+name+"/blobs/uploads/", nil)
	want(t, resp, body, http.StatusAccepted, "")
	resp, body = do(t, srv, http.MethodPut, resp.Header.Get("Location"), []byte("data"))
	want(t, resp, body, http.StatusBadRequest, "DIGEST_INVALID")

	m := []byte(`{"schemaVersion":2}`)
	resp, body = do(t, srv, http.MethodPut, "/v2/"+name+"/manifests/"+other, m, "Content-Type", registrytest.OCIManifest)
	want(t, resp, body, http.StatusBadRequest, "DIGEST_INVALID")
}

// TestUploadsInProgress: a Content-Range that does not continue the
// upload is refused; DELETE cancels an upload.
func TestUploadsInProgress(t *testing.T) {
	srv := start(t, t.TempDir())
	const name = "a/b/c"
	resp, body := do(t, srv, http.MethodPost, "/v2/"+name+"/blobs/uploads/", nil)
	want(t, resp, body, http.StatusAccepted, "")
	loc := resp.Header.Get("Location")
	resp, body = do(t, srv, http.MethodPatch, loc, []byte("abc"), "Content-Range", "0-2")
	want(t, resp, body, http.StatusAccepted, "")
	resp, body = do(t, srv, http.MethodPatch, loc, []byte("def"), "Content-Range", "5-7")
	want(t, resp, body, http.StatusRequestedRangeNotSatisfiable, "BLOB_UPLOAD_INVALID")
	if got := resp.Header.Get("Range"); got != "0-2" {
		t.Fatalf("Range after a refused chunk: %q, want 0-2", got)
	}
	resp, body = do(t, srv, http.MethodDelete, loc, nil)
	want(t, resp, body, http.StatusNoContent, "")
	resp, body = do(t, srv, http.MethodPatch, loc, []byte("def"))
	want(t, resp, body, http.StatusNotFound, "BLOB_UPLOAD_UNKNOWN")
}

// TestUnknownAndUnsupported answers what the registry does not have with
// 404 and the registry's error code, and what it does not do with
// UNSUPPORTED.
func TestUnknownAndUnsupported(t *testing.T) {
	srv := start(t, t.TempDir())
	const name = "onedeploy-demo/app"
	unknown := registrytest.Digest([]byte("nothing"))
	putManifest(t, srv, name, "1", registrytest.OCIManifest, []byte(`{"schemaVersion":2,"mediaType":"`+registrytest.OCIManifest+`"}`))

	for _, tc := range []struct {
		method, path string
		status       int
		code         string
	}{
		{http.MethodGet, "/v2/" + name + "/blobs/" + unknown, http.StatusNotFound, "BLOB_UNKNOWN"},
		{http.MethodGet, "/v2/" + name + "/manifests/2", http.StatusNotFound, "MANIFEST_UNKNOWN"},
		{http.MethodGet, "/v2/" + name + "/manifests/" + unknown, http.StatusNotFound, "MANIFEST_UNKNOWN"},
		{http.MethodGet, "/v2/other/app/manifests/1", http.StatusNotFound, "NAME_UNKNOWN"},
		{http.MethodGet, "/v2/other/app/tags/list", http.StatusNotFound, "NAME_UNKNOWN"},
		{http.MethodGet, "/v2/" + name + "/blobs/uploads/0123456789abcdef0123456789abcdef", http.StatusNotFound, "BLOB_UPLOAD_UNKNOWN"},
		{http.MethodGet, "/v2/" + name + "/blobs/md5:abc", http.StatusBadRequest, "DIGEST_INVALID"},
		{http.MethodGet, "/v2/Upper/app/manifests/1", http.StatusBadRequest, "NAME_INVALID"},
		{http.MethodDelete, "/v2/" + name + "/manifests/1", http.StatusMethodNotAllowed, "UNSUPPORTED"},
		{http.MethodDelete, "/v2/" + name + "/blobs/" + unknown, http.StatusMethodNotAllowed, "UNSUPPORTED"},
		{http.MethodGet, "/v2/_catalog", http.StatusNotFound, "UNSUPPORTED"},
	} {
		resp, body := do(t, srv, tc.method, tc.path, nil)
		want(t, resp, body, tc.status, tc.code)
	}

	resp, body := do(t, srv, http.MethodGet, "/v2/", nil)
	want(t, resp, body, http.StatusOK, "")
	if resp.Header.Get("Docker-Distribution-API-Version") != "registry/2.0" {
		t.Fatalf("GET /v2/: Docker-Distribution-API-Version %q", resp.Header.Get("Docker-Distribution-API-Version"))
	}
}

// TestManifestByDigest serves a manifest by its digest, GET and HEAD, with
// its media type, as stored.
func TestManifestByDigest(t *testing.T) {
	srv := start(t, t.TempDir())
	const name = "onedeploy-demo/app"
	m := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.docker.distribution.manifest.v2+json"}`)
	const docker = "application/vnd.docker.distribution.manifest.v2+json"
	d := putManifest(t, srv, name, "v1", docker, m)
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		resp, body := do(t, srv, method, "/v2/"+name+"/manifests/"+d, nil)
		want(t, resp, body, http.StatusOK, "")
		if resp.Header.Get("Content-Type") != docker || resp.Header.Get("Docker-Content-Digest") != d || resp.ContentLength != int64(len(m)) {
			t.Fatalf("%s: type %q, digest %q, length %d", method, resp.Header.Get("Content-Type"), resp.Header.Get("Docker-Content-Digest"), resp.ContentLength)
		}
		if method == http.MethodGet && !bytes.Equal(body, m) {
			t.Fatalf("GET: %s", body)
		}
	}
	// Without a Content-Type the mediaType of the manifest is its type.
	resp, body := do(t, srv, http.MethodPut, "/v2/"+name+"/manifests/v2", m)
	want(t, resp, body, http.StatusCreated, "")
	resp, body = do(t, srv, http.MethodHead, "/v2/"+name+"/manifests/v2", nil)
	want(t, resp, body, http.StatusOK, "")
	if resp.Header.Get("Content-Type") != docker {
		t.Fatalf("type %q, want %s", resp.Header.Get("Content-Type"), docker)
	}
}

// TestBounds refuses a blob or a manifest over its bound.
func TestBounds(t *testing.T) {
	g, err := newServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	g.maxBlob, g.maxManifest = 8, 16
	srv := httptest.NewServer(g)
	defer srv.Close()
	const name = "a/b"

	resp, body := do(t, srv, http.MethodPost, "/v2/"+name+"/blobs/uploads/", nil)
	want(t, resp, body, http.StatusAccepted, "")
	loc := resp.Header.Get("Location")
	resp, body = do(t, srv, http.MethodPatch, loc, []byte("12345"))
	want(t, resp, body, http.StatusAccepted, "")
	resp, body = do(t, srv, http.MethodPatch, loc, []byte("6789"))
	want(t, resp, body, http.StatusRequestEntityTooLarge, "SIZE_INVALID")
	resp, body = do(t, srv, http.MethodPut, loc+"?digest="+registrytest.Digest([]byte("12345678")), []byte("678"))
	want(t, resp, body, http.StatusCreated, "")

	big := []byte("123456789")
	resp, body = do(t, srv, http.MethodPost, "/v2/"+name+"/blobs/uploads/?digest="+registrytest.Digest(big), big)
	want(t, resp, body, http.StatusRequestEntityTooLarge, "SIZE_INVALID")
	resp, body = do(t, srv, http.MethodPut, "/v2/"+name+"/manifests/1", []byte(`{"schemaVersion":2,"x":1}`), "Content-Type", registrytest.OCIManifest)
	want(t, resp, body, http.StatusRequestEntityTooLarge, "SIZE_INVALID")
}

func TestCheckLoopback(t *testing.T) {
	for addr, ok := range map[string]bool{
		"127.0.0.1:0": true, "127.0.0.2:5000": true, "[::1]:0": true, "localhost:0": true,
		"0.0.0.0:0": false, ":5000": false, "192.168.1.1:0": false, "example.org:0": false, "127.0.0.1": false,
	} {
		if err := checkLoopback(addr); (err == nil) != ok {
			t.Errorf("checkLoopback(%q) = %v, want ok %v", addr, err, ok)
		}
	}
}

// TestExecutable runs the built executable: it refuses a non-loopback
// --listen; it writes --addr-file once it serves, logs a line per request
// and ends on SIGTERM with exit 0.
func TestExecutable(t *testing.T) {
	bin, err := testmods.BuildRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(bin) != testmods.RegistryName {
		t.Fatalf("built %s", bin)
	}
	dir := t.TempDir()

	var stderr bytes.Buffer
	cmd := exec.Command(bin, "--listen", "0.0.0.0:0", "--dir", dir)
	cmd.Stderr = &stderr
	err = cmd.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(stderr.String(), "not a loopback address") {
		t.Fatalf("--listen 0.0.0.0:0: %v, stderr %q; want exit 2 naming the loopback rule", err, stderr.String())
	}

	addrFile := filepath.Join(dir, "addr")
	stderr.Reset()
	cmd = exec.Command(bin, "--dir", filepath.Join(dir, "data"), "--addr-file", addrFile)
	cmd.Stderr = &stderr // read only after Wait
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	ended := false
	defer func() {
		if !ended {
			_ = cmd.Process.Kill()
			t.Logf("killed: %v", <-done)
		}
	}()
	var addr string
	for end := time.Now().Add(30 * time.Second); addr == ""; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("no --addr-file within 30s")
		}
		b, _ := os.ReadFile(addrFile)
		addr = strings.TrimSpace(string(b))
	}
	if !strings.HasPrefix(addr, "127.0.0.1:") {
		t.Fatalf("address %q", addr)
	}
	resp, err := http.Get("http://" + addr + "/v2/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v2/: %s", resp.Status)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		ended = true
		if err != nil {
			t.Fatalf("after SIGTERM: %v; stderr:\n%s", err, stderr.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatal("still running 15s after SIGTERM")
	}
	if log := stderr.String(); !strings.Contains(log, "GET /v2/ 200") {
		t.Fatalf("no log line of the request:\n%s", log)
	}
}

// TestHostileNamesAndReferences: names and references that could reach
// outside the registry's directory, or name its own files, are refused
// with the registry's error codes, and nothing is written outside the
// directory.
func TestHostileNamesAndReferences(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "registry")
	srv := start(t, dir)
	manifest := []byte(`{"schemaVersion":2,"mediaType":"` + registrytest.OCIManifest + `"}`)
	short := "sha256:" + strings.Repeat("a", 63)
	for _, tc := range []struct {
		method, path string
		status       int
		code         string
	}{
		{http.MethodPut, "/v2/app/../../escape/manifests/1", http.StatusBadRequest, "NAME_INVALID"},
		{http.MethodPut, "/v2/app/%2e%2e/%2e%2e/escape/manifests/1", http.StatusBadRequest, "NAME_INVALID"},
		{http.MethodPut, "/v2/app%2f..%2f..%2fescape/manifests/1", http.StatusBadRequest, "NAME_INVALID"},
		{http.MethodPut, "/v2/_app/manifests/1", http.StatusBadRequest, "NAME_INVALID"},
		{http.MethodPut, "/v2/.app/manifests/1", http.StatusBadRequest, "NAME_INVALID"},
		{http.MethodPut, "/v2/app/_tags/manifests/1", http.StatusBadRequest, "NAME_INVALID"},
		{http.MethodPut, "/v2/app/manifests/..", http.StatusBadRequest, "TAG_INVALID"},
		{http.MethodPut, "/v2/app/manifests/%2e%2e", http.StatusBadRequest, "TAG_INVALID"},
		{http.MethodPut, "/v2/app/manifests/.hidden", http.StatusBadRequest, "TAG_INVALID"},
		{http.MethodPut, "/v2/app/manifests/" + short, http.StatusBadRequest, "TAG_INVALID"},
		{http.MethodGet, "/v2/app/manifests/sha512:" + strings.Repeat("a", 128), http.StatusBadRequest, "TAG_INVALID"},
		{http.MethodGet, "/v2/app/blobs/" + short, http.StatusBadRequest, "DIGEST_INVALID"},
		{http.MethodGet, "/v2/app/blobs/sha256:" + strings.Repeat("A", 64), http.StatusBadRequest, "DIGEST_INVALID"},
		// An encoded slash is a slash: these paths are no route at all.
		{http.MethodGet, "/v2/app/blobs/sha256:..%2f..%2f" + strings.Repeat("a", 58), http.StatusNotFound, "UNSUPPORTED"},
		{http.MethodPost, "/v2/app/blobs/uploads/?digest=" + short, http.StatusBadRequest, "DIGEST_INVALID"},
		{http.MethodGet, "/v2/app/blobs/uploads/..%2f..%2fescape", http.StatusNotFound, "UNSUPPORTED"},
		{http.MethodGet, "/v2/app/blobs/uploads/..", http.StatusNotFound, "BLOB_UPLOAD_UNKNOWN"},
	} {
		var body []byte
		var header []string
		if tc.method == http.MethodPut {
			body, header = manifest, []string{"Content-Type", registrytest.OCIManifest}
		}
		resp, got := do(t, srv, tc.method, tc.path, body, header...)
		if resp.StatusCode != tc.status || !strings.Contains(string(got), `"code":"`+tc.code+`"`) {
			t.Errorf("%s %s: %d %s, want %d %s", tc.method, tc.path, resp.StatusCode, got, tc.status, tc.code)
		}
	}
	err := filepath.WalkDir(parent, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p != parent && p != dir && !strings.HasPrefix(p, dir+string(filepath.Separator)) {
			t.Errorf("written outside the registry's directory: %s", p)
		}
		if !d.IsDir() {
			t.Errorf("a file was written: %s", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestUploadsOfAnEarlierRunAreRemoved: an upload left in progress by a run
// that ended is removed when the registry starts on the same directory.
func TestUploadsOfAnEarlierRunAreRemoved(t *testing.T) {
	dir := t.TempDir()
	srv := start(t, dir)
	resp, body := do(t, srv, http.MethodPost, "/v2/app/blobs/uploads/", nil)
	want(t, resp, body, http.StatusAccepted, "")
	entries, err := os.ReadDir(filepath.Join(dir, "uploads"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("uploads in progress: %v %v", entries, err)
	}
	srv.Close()
	start(t, dir)
	if entries, err := os.ReadDir(filepath.Join(dir, "uploads")); err != nil || len(entries) != 0 {
		t.Errorf("uploads after a new start: %v %v", entries, err)
	}
}

func TestProductClientReadsLabels(t *testing.T) {
	srv := start(t, t.TempDir())
	const name = "onedeploy-demo/api"
	labels := map[string]string{"org.opencontainers.image.version": "1.4.0", "io.onebuilder.modified": "true"}
	config, _ := json.Marshal(map[string]any{"architecture": "amd64", "os": "linux",
		"config": map[string]any{"Labels": labels}, "rootfs": map[string]any{"type": "layers"}})
	layer := registrytest.Gzip(registrytest.Tar(registrytest.File{Name: ".onedeploy.yaml", Body: []byte("x")}))
	ld := pushChunked(t, srv, name, layer)
	cd := pushMonolithic(t, srv, name, config)
	md := putManifest(t, srv, name, "latest", registrytest.OCIManifest, registrytest.ImageManifest(
		registrytest.Descriptor{MediaType: registrytest.OCIConfig, Digest: cd, Size: int64(len(config))},
		registrytest.Descriptor{MediaType: registrytest.OCILayerGz, Digest: ld, Size: int64(len(layer))}))
	c, err := registry.New(strings.TrimPrefix(srv.URL, "http://")+"/"+name, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"latest", md} {
		got, err := c.Labels(context.Background(), ref)
		if err != nil || len(got) != 2 || got["org.opencontainers.image.version"] != "1.4.0" || got["io.onebuilder.modified"] != "true" {
			t.Fatalf("Labels(%s) = %v, %v", ref, got, err)
		}
	}
}
