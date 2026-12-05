package registry

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	rt "github.com/alekzonder/onedeploy/internal/registry/registrytest"
)

const doc = "format: 1\nproduct: crafter\n"

func newClient(t *testing.T, ref, user, pass string) *Client {
	t.Helper()
	c, err := New(ref, user, pass, "")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// fileLayer is the gzip layer of an image FROM scratch with the single
// file release.yaml holding the content.
func fileLayer(content string) []byte {
	return rt.Gzip(rt.Tar(rt.File{Name: "release.yaml", Body: []byte(content)}))
}

func TestDigestAndFile(t *testing.T) {
	ctx := context.Background()
	r := rt.New(t, "crafter/onedeploy-release")
	want := r.PushImage("latest", fileLayer(doc))
	c := newClient(t, r.Ref(), "", "")
	d, err := c.Digest(ctx, "latest")
	if err != nil || d != want {
		t.Fatalf("Digest = %q %v, want %q", d, err, want)
	}
	if r.Count(http.MethodHead, "/manifests/latest") != 1 || r.Count(http.MethodGet, "/manifests/") != 0 {
		t.Errorf("Digest did not use one HEAD: %+v", r.Requests())
	}
	for _, name := range []string{"release.yaml", "/release.yaml"} {
		got, err := c.File(ctx, "latest", name)
		if err != nil || string(got) != doc {
			t.Fatalf("File(%s) = %q %v", name, got, err)
		}
	}

	// Without the digest header, the digest is that of the manifest's bytes.
	r.NoDigestHeader()
	if d, err := c.Digest(ctx, "latest"); err != nil || d != want {
		t.Fatalf("Digest without the header = %q %v, want %q", d, err, want)
	}

	// The last layer that has the file wins; a leading ./ is the same name;
	// a plain tar layer is read as well.
	r.PushImage("multi",
		rt.Gzip(rt.Tar(rt.File{Name: "release.yaml", Body: []byte("old")})),
		rt.Gzip(rt.Tar(rt.File{Name: "other", Body: []byte("x")})),
		rt.Gzip(rt.Tar(rt.File{Name: "./release.yaml", Body: []byte("new")})))
	if got, err := c.File(ctx, "multi", "release.yaml"); err != nil || string(got) != "new" {
		t.Fatalf("multi = %q %v", got, err)
	}
	cfg := r.Blob(rt.OCIConfig, []byte(`{}`))
	plain := r.Blob(rt.OCILayer, rt.Tar(rt.File{Name: "release.yaml", Body: []byte("plain")}))
	r.PutManifest("plain", rt.OCIManifest, rt.ImageManifest(cfg, plain))
	if got, err := c.File(ctx, "plain", "release.yaml"); err != nil || string(got) != "plain" {
		t.Fatalf("plain = %q %v", got, err)
	}

	// No such file; a release.yaml that is not a regular file.
	r.PushImage("none", rt.Gzip(rt.Tar(rt.File{Name: "other", Body: []byte("x")})))
	if _, err := c.File(ctx, "none", "release.yaml"); err == nil || !strings.Contains(err.Error(), "has no file release.yaml") {
		t.Errorf("no file: %v", err)
	}
	if _, err := c.File(ctx, "none", "release.yaml"); !errors.Is(err, ErrBadImage) {
		t.Errorf("no file is not ErrBadImage: %v", err)
	}

	// The file of a manifest named by its digest.
	if got, err := c.File(ctx, want, "release.yaml"); err != nil || string(got) != doc {
		t.Errorf("by digest: %q %v", got, err)
	}

	// A blob whose content is not its digest is refused.
	bad := rt.Descriptor{MediaType: rt.OCILayerGz, Digest: rt.Digest([]byte("something else")), Size: 10}
	r.PutBlobAs(bad.Digest, rt.Gzip(rt.Tar(rt.File{Name: "release.yaml", Body: []byte("evil")})))
	bad.Size = int64(len(rt.Gzip(rt.Tar(rt.File{Name: "release.yaml", Body: []byte("evil")}))))
	r.PutManifest("tampered", rt.OCIManifest, rt.ImageManifest(cfg, bad))
	if _, err := c.File(ctx, "tampered", "release.yaml"); err == nil || !strings.Contains(err.Error(), "does not match its digest") ||
		errors.Is(err, ErrBadImage) {
		t.Errorf("tampered: %v", err)
	}
}

func TestFileTakesOnlyARegularFile(t *testing.T) {
	ctx := context.Background()
	r := rt.New(t, "crafter/onedeploy-release")
	r.PushImage("latest", fileLayer(doc))
	c := newClient(t, r.Ref(), "", "")
	// Only a regular file is the file: a hard link, a symbolic link or a
	// directory of the name is passed over, in its layer and down to the
	// lower layers.
	lower := rt.Gzip(rt.Tar(rt.File{Name: "release.yaml", Body: []byte("lower")}))
	for _, typ := range []byte{tar.TypeLink, tar.TypeSymlink, tar.TypeChar, tar.TypeDir} {
		tag := fmt.Sprintf("type-%c", typ)
		r.PushImage(tag, lower, rt.Gzip(rt.Tar(rt.File{Name: "release.yaml", Typeflag: typ})))
		if got, err := c.File(ctx, tag, "release.yaml"); err != nil || string(got) != "lower" {
			t.Errorf("type %c over a lower layer: %q %v", typ, got, err)
		}
		r.PushImage(tag+"-alone", rt.Gzip(rt.Tar(rt.File{Name: "release.yaml", Typeflag: typ})))
		if _, err := c.File(ctx, tag+"-alone", "release.yaml"); err == nil || !strings.Contains(err.Error(), "has no file release.yaml") {
			t.Errorf("type %c alone: %v", typ, err)
		}
	}
	// A name with a .. element is not the file.
	for i, name := range []string{"../release.yaml", "x/../release.yaml", "./../release.yaml"} {
		tag := fmt.Sprintf("dotdot-%d", i)
		r.PushImage(tag, rt.Gzip(rt.Tar(rt.File{Name: name, Body: []byte("evil")})))
		if _, err := c.File(ctx, tag, "release.yaml"); err == nil || !strings.Contains(err.Error(), "has no file") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := c.File(ctx, "latest", "../release.yaml"); err == nil {
		t.Error("a wanted name with ..")
	}
	// A whiteout in a later layer removes the file of the lower ones.
	r.PushImage("whiteout", lower, rt.Gzip(rt.Tar(rt.File{Name: ".wh.release.yaml"})))
	if _, err := c.File(ctx, "whiteout", "release.yaml"); err == nil || !strings.Contains(err.Error(), "has no file") {
		t.Errorf("whiteout: %v", err)
	}
}

func TestFileRefusesABadImage(t *testing.T) {
	ctx := context.Background()
	r := rt.New(t, "crafter/onedeploy-release")
	r.PushImage("latest", fileLayer(doc))
	c := newClient(t, r.Ref(), "", "")
	// A zstd layer is refused with a clear error.
	r.PushImage("zstd", []byte{0x28, 0xb5, 0x2f, 0xfd, 0, 0, 0})
	if _, err := c.File(ctx, "zstd", "release.yaml"); !errors.Is(err, ErrBadImage) || !strings.Contains(err.Error(), "zstd") {
		t.Errorf("zstd: %v", err)
	}
	// More than MaxLayers layers are refused before any download.
	var many []rt.Descriptor
	for i := range MaxLayers + 1 {
		many = append(many, r.Blob(rt.OCILayerGz, rt.Gzip(rt.Tar(rt.File{Name: fmt.Sprint(i)}))))
	}
	cfgD := r.Blob(rt.OCIConfig, []byte(`{"many":1}`))
	r.PutManifest("many", rt.OCIManifest, rt.ImageManifest(cfgD, many...))
	blobsBefore := r.Count(http.MethodGet, "/blobs/")
	if _, err := c.File(ctx, "many", "release.yaml"); !errors.Is(err, ErrBadImage) || !strings.Contains(err.Error(), "17 layers") {
		t.Errorf("many layers: %v", err)
	}
	if r.Count(http.MethodGet, "/blobs/") != blobsBefore {
		t.Error("layers of a manifest with too many were downloaded")
	}
}

func TestBlobRedirectWithoutCredentials(t *testing.T) {
	r := rt.New(t, "crafter/release")
	r.UseBasic("pull", "s3cret")
	r.RedirectBlobs(t)
	r.PushImage("latest", fileLayer(doc))
	c := newClient(t, r.Ref(), "pull", "s3cret")
	got, err := c.File(context.Background(), "latest", "release.yaml")
	if err != nil || string(got) != doc {
		t.Fatalf("File = %q %v", got, err)
	}
	n := 0
	for _, q := range r.Requests() {
		if q.Server == "storage" {
			n++
			if q.Auth != "" {
				t.Errorf("credentials sent to the storage: %+v", q)
			}
		}
	}
	if n == 0 {
		t.Fatal("the blobs were not redirected")
	}
}

// Redirects of a manifest call or of the token service are not followed:
// nothing, credentials least of all, reaches the other host.
func TestRedirectsCarryNoCredentials(t *testing.T) {
	ctx := context.Background()
	r := rt.New(t, "crafter/release")
	r.UseBasic("pull", "s3cret")
	r.PushImage("latest", fileLayer(doc))
	r.RedirectManifests(r.Trap(t) + "/elsewhere")
	c := newClient(t, r.Ref(), "pull", "s3cret")
	if _, err := c.Digest(ctx, "latest"); err == nil {
		t.Error("Digest followed a redirect")
	}
	if _, err := c.File(ctx, "latest", "release.yaml"); err == nil {
		t.Error("File followed a redirect")
	}

	b := rt.New(t, "crafter/release")
	b.UseBearer(t, "pull", "s3cret")
	b.PushImage("latest", fileLayer(doc))
	b.RedirectToken(r.Trap(t) + "/token")
	cb := newClient(t, b.Ref(), "pull", "s3cret")
	if _, err := cb.Digest(ctx, "latest"); err == nil {
		t.Error("the token request followed a redirect")
	}
	for _, q := range append(r.Requests(), b.Requests()...) {
		if q.Server == "trap" {
			t.Errorf("a request reached the other host: %+v", q)
		}
	}
}

func TestBlobRedirectLimitsAndRedaction(t *testing.T) {
	ctx := context.Background()
	// The Bearer token is not sent to the storage either.
	r := rt.New(t, "crafter/release")
	r.UseBearer(t, "pull", "s3cret")
	r.RedirectBlobs(t)
	r.PushImage("latest", fileLayer(doc))
	c := newClient(t, r.Ref(), "pull", "s3cret")
	if got, err := c.File(ctx, "latest", "release.yaml"); err != nil || string(got) != doc {
		t.Fatalf("File = %q %v", got, err)
	}
	for _, q := range r.Requests() {
		if q.Server == "storage" && q.Auth != "" {
			t.Errorf("credentials sent to the storage: %+v", q)
		}
	}
	// The signature in the storage's URL is not in an error.
	r.StorageFail(http.StatusForbidden)
	_, err := c.File(ctx, "latest", "release.yaml")
	if err == nil || strings.Contains(err.Error(), "secret-signature") || !strings.Contains(err.Error(), "403") || errors.Is(err, ErrBadImage) {
		t.Errorf("storage 403: %v", err)
	}
	// A redirect loop ends after a few hops.
	r.StorageFail(0)
	r.StorageLoop()
	before := r.Count(http.MethodGet, "/blobs/")
	_, err = c.File(ctx, "latest", "release.yaml")
	if err == nil || !strings.Contains(err.Error(), "more than 3 redirects") || strings.Contains(err.Error(), "secret-signature") {
		t.Errorf("loop: %v", err)
	}
	if n := r.Count(http.MethodGet, "/blobs/") - before; n > 4 {
		t.Errorf("%d requests for one blob", n)
	}
}

func TestFileFromIndex(t *testing.T) {
	r := rt.New(t, "crafter/release")
	cfg := r.Blob(rt.OCIConfig, []byte(`{}`))
	real := r.Blob(rt.OCILayerGz, rt.Gzip(rt.Tar(rt.File{Name: "release.yaml", Body: []byte(doc)})))
	att := r.Blob(rt.OCILayerGz, rt.Gzip(rt.Tar(rt.File{Name: "release.yaml", Body: []byte("attestation")})))
	attBody := rt.ImageManifest(cfg, att)
	realBody := rt.ImageManifest(cfg, real)
	attD := r.PutManifest("", rt.OCIManifest, attBody)
	realD := r.PutManifest("", rt.OCIManifest, realBody)
	index := rt.Index(
		rt.Descriptor{MediaType: rt.OCIManifest, Digest: attD, Size: int64(len(attBody)),
			Platform:    map[string]string{"architecture": "unknown", "os": "unknown"},
			Annotations: map[string]string{"vnd.docker.reference.type": "attestation-manifest"}},
		rt.Descriptor{MediaType: rt.OCIManifest, Digest: realD, Size: int64(len(realBody)),
			Platform: map[string]string{"architecture": "amd64", "os": "linux"}},
	)
	want := r.PutManifest("latest", rt.OCIIndex, index)
	c := newClient(t, r.Ref(), "", "")
	if d, err := c.Digest(context.Background(), "latest"); err != nil || d != want {
		t.Fatalf("Digest = %q %v", d, err)
	}
	got, err := c.File(context.Background(), "latest", "release.yaml")
	if err != nil || string(got) != doc {
		t.Fatalf("File = %q %v", got, err)
	}

	// A manifest the index names by a digest that is not its own is refused.
	r.PutManifestAs(realD, rt.OCIManifest, attBody)
	if _, err := c.File(context.Background(), "latest", "release.yaml"); err == nil || !strings.Contains(err.Error(), "does not match its digest") {
		t.Errorf("tampered manifest: %v", err)
	}
}

func TestBasicAuth(t *testing.T) {
	ctx := context.Background()
	r := rt.New(t, "crafter/release")
	r.UseBasic("pull", "s3cret")
	want := r.PushImage("latest", fileLayer(doc))
	c := newClient(t, r.Ref(), "pull", "s3cret")
	if d, err := c.Digest(ctx, "latest"); err != nil || d != want {
		t.Fatalf("Digest = %q %v", d, err)
	}
	if got, err := c.File(ctx, "latest", "release.yaml"); err != nil || string(got) != doc {
		t.Fatalf("File = %q %v", got, err)
	}
	for _, tc := range []struct{ user, pass string }{{"pull", "wrong-password"}, {"", ""}} {
		c := newClient(t, r.Ref(), tc.user, tc.pass)
		_, err := c.Digest(ctx, "latest")
		if !errors.Is(err, ErrUnauthorized) {
			t.Errorf("%q: %v", tc.user, err)
		}
		if err != nil && strings.Contains(err.Error(), "wrong-password") {
			t.Errorf("the password is in the error: %v", err)
		}
	}
	if _, err := New(r.Ref(), "pull", "", ""); err == nil {
		t.Error("a username without a password")
	}
}

func TestBearerTokenFlow(t *testing.T) {
	ctx := context.Background()
	r := rt.New(t, "crafter/release")
	r.UseBearer(t, "pull", "s3cret")
	want := r.PushImage("latest", fileLayer(doc))
	c := newClient(t, r.Ref(), "pull", "s3cret")
	if d, err := c.Digest(ctx, "latest"); err != nil || d != want {
		t.Fatalf("Digest = %q %v", d, err)
	}
	if got, err := c.File(ctx, "latest", "release.yaml"); err != nil || string(got) != doc {
		t.Fatalf("File = %q %v", got, err)
	}
	tokens := 0
	for _, q := range r.Requests() {
		if q.Server == "token" {
			tokens++
		}
		if q.Server == "registry" && strings.HasPrefix(q.Auth, "Bearer ") && q.Auth != "Bearer fake-registry-token" {
			t.Errorf("a wrong token: %+v", q)
		}
	}
	if tokens != 1 {
		t.Errorf("%d token requests, want 1 (the token is kept)", tokens)
	}

	// Wrong credentials: refused by the token service.
	bad := newClient(t, r.Ref(), "pull", "wrong-password")
	if _, err := bad.Digest(ctx, "latest"); !errors.Is(err, ErrUnauthorized) || strings.Contains(err.Error(), "wrong-password") {
		t.Errorf("wrong password: %v", err)
	}

	// A realm on plain http on another host never gets the credentials.
	evil := rt.New(t, "crafter/release")
	evil.SetBearerRealm(t, "http://token.example.org/token")
	c = newClient(t, evil.Ref(), "pull", "s3cret")
	_, err := c.Digest(ctx, "latest")
	if err == nil || !strings.Contains(err.Error(), "https") || !strings.Contains(err.Error(), "token.example.org") {
		t.Errorf("plain http realm: %v", err)
	}
}

func TestNotFound(t *testing.T) {
	ctx := context.Background()
	r := rt.New(t, "crafter/release")
	c := newClient(t, r.Ref(), "", "")
	if _, err := c.Digest(ctx, "latest"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Digest: %v", err)
	}
	if _, err := c.File(ctx, "latest", "release.yaml"); !errors.Is(err, ErrNotFound) {
		t.Errorf("File: %v", err)
	}
	other := newClient(t, strings.TrimSuffix(r.Ref(), "crafter/release")+"nosuch/repo", "", "")
	if _, err := other.Digest(ctx, "latest"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown repository: %v", err)
	}
	r.Fail(http.StatusInternalServerError)
	if _, err := c.Digest(ctx, "latest"); err == nil || errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "500") {
		t.Errorf("500: %v", err)
	}
}

func TestLayerTooLarge(t *testing.T) {
	ctx := context.Background()
	r := rt.New(t, "crafter/release")
	c := newClient(t, r.Ref(), "", "")
	cfg := r.Blob(rt.OCIConfig, []byte(`{}`))

	// The manifest says the layer is too large: it is not downloaded.
	big := rt.Descriptor{MediaType: rt.OCILayerGz, Digest: rt.Digest([]byte("x")), Size: 11 << 20}
	r.PutManifest("declared", rt.OCIManifest, rt.ImageManifest(cfg, big))
	if _, err := c.File(ctx, "declared", "release.yaml"); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("declared: %v", err)
	}
	if r.Count(http.MethodGet, "/blobs/"+big.Digest) != 0 {
		t.Error("the too large layer was downloaded")
	}

	// The manifest lies about the size: the download stops at the bound.
	data := bytes.Repeat([]byte{1}, 11<<20)
	lie := r.Blob(rt.OCILayerGz, data)
	lie.Size = 100
	r.PutManifest("lie", rt.OCIManifest, rt.ImageManifest(cfg, lie))
	if _, err := c.File(ctx, "lie", "release.yaml"); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("lie: %v", err)
	}

	// A gzip bomb: small compressed, too large once decompressed.
	bomb := rt.Gzip(rt.Tar(rt.File{Name: "padding", Body: make([]byte, 11<<20)}, rt.File{Name: "release.yaml", Body: []byte(doc)}))
	if len(bomb) > 1<<20 {
		t.Fatalf("the bomb is %d bytes compressed", len(bomb))
	}
	r.PushImage("bomb", bomb)
	if _, err := c.File(ctx, "bomb", "release.yaml"); err == nil || !strings.Contains(err.Error(), "decompressed") {
		t.Errorf("bomb: %v", err)
	}

	// release.yaml itself larger than 1 MiB.
	r.PushImage("huge", rt.Gzip(rt.Tar(rt.File{Name: "release.yaml", Body: make([]byte, 2<<20)})))
	if _, err := c.File(ctx, "huge", "release.yaml"); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("huge file: %v", err)
	}
}

func TestNewChecksTheRef(t *testing.T) {
	for _, ref := range []string{"", "registry.example.org", "https://registry.example.org/a/b", "registry.example.org/a/b:latest",
		"registry.example.org/a/b@sha256:00", "registry.example.org/A/b", "registry.example.org//b", "/a/b", "user@registry.example.org/a"} {
		if _, err := New(ref, "", "", ""); err == nil {
			t.Errorf("%q accepted", ref)
		}
	}
	for ref, scheme := range map[string]string{
		"registry.example.org/crafter/onedeploy-release": "https",
		"registry.example.org:5000/a":                    "https",
		"127.0.0.1:5000/crafter/release":                 "http",
		"localhost:5000/a":                               "http",
		"[::1]:5000/a":                                   "http",
	} {
		c, err := New(ref, "", "", "")
		if err != nil || c.scheme != scheme {
			t.Errorf("%s: %v %+v", ref, err, c)
		}
	}
	if _, err := New("127.0.0.1:5000/a", "", "", "/etc/ca.pem"); err == nil || !strings.Contains(err.Error(), "ca_file") {
		t.Errorf("ca_file with http: %v", err)
	}
}

var contractLabels = map[string]string{
	"org.opencontainers.image.version":  "1.4.0",
	"org.opencontainers.image.revision": "0123abcd",
	"io.onebuilder.modified":            "true",
}

func TestLabels(t *testing.T) {
	ctx := context.Background()
	r := rt.New(t, "crafter/api")
	r.UseBasic("pull", "s3cret")
	d := r.PushLabelled("crafter/api", "latest", contractLabels, rt.File{Name: ".onedeploy.yaml", Body: []byte("x")})
	c := newClient(t, r.Ref(), "pull", "s3cret")
	for _, ref := range []string{"latest", d} {
		got, err := c.Labels(ctx, ref)
		if err != nil || len(got) != 3 {
			t.Fatalf("Labels(%s) = %v %v", ref, got, err)
		}
		for k, v := range contractLabels {
			if got[k] != v {
				t.Errorf("Labels(%s)[%s] = %q, want %q", ref, k, got[k], v)
			}
		}
	}
	for _, q := range r.Requests() {
		if q.Server == "registry" && !strings.HasPrefix(q.Auth, "Basic ") {
			t.Errorf("a request without Basic auth: %+v", q)
		}
	}
	if _, err := c.Labels(ctx, "not a tag"); err == nil {
		t.Error("an invalid reference accepted")
	}
}

func TestLabelsFromIndex(t *testing.T) {
	r := rt.New(t, "crafter/api")
	imgD := r.PushLabelled("crafter/api", "", map[string]string{"org.opencontainers.image.version": "2"})
	attD := r.PushLabelled("crafter/api", "", map[string]string{"org.opencontainers.image.version": "attestation"})
	index := rt.Index(
		rt.Descriptor{MediaType: rt.OCIManifest, Digest: attD, Size: 1,
			Annotations: map[string]string{"vnd.docker.reference.type": "attestation-manifest"}},
		rt.Descriptor{MediaType: rt.OCIManifest, Digest: imgD, Size: 1},
	)
	r.PutManifest("latest", rt.OCIIndex, index)
	got, err := newClient(t, r.Ref(), "", "").Labels(context.Background(), "latest")
	if err != nil || got["org.opencontainers.image.version"] != "2" {
		t.Fatalf("Labels = %v %v", got, err)
	}
}

func TestLabelsOfAnImageWithoutLabels(t *testing.T) {
	r := rt.New(t, "crafter/api")
	r.PushImage("latest", rt.Gzip(rt.Tar()))
	got, err := newClient(t, r.Ref(), "", "").Labels(context.Background(), "latest")
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("Labels = %#v %v, want an empty map", got, err)
	}
}

func TestLabelsRefusesABadConfig(t *testing.T) {
	ctx := context.Background()
	r := rt.New(t, "crafter/api")
	c := newClient(t, r.Ref(), "", "")
	push := func(tag string, cfg rt.Descriptor) {
		r.PutManifest(tag, rt.OCIManifest, rt.ImageManifest(cfg, r.Blob(rt.OCILayerGz, rt.Gzip(rt.Tar()))))
	}
	push("huge", r.Blob(rt.OCIConfig, bytes.Repeat([]byte{' '}, MaxConfig+1)))
	push("notjson", r.Blob(rt.OCIConfig, []byte("not json")))
	// The size in the manifest is a lie: the download is bounded all the same.
	huge := r.Blob(rt.OCIConfig, bytes.Repeat([]byte{' '}, MaxConfig+1))
	huge.Size = 2
	push("lying", huge)
	for _, tag := range []string{"huge", "notjson", "lying"} {
		if _, err := c.Labels(ctx, tag); !errors.Is(err, ErrBadImage) {
			t.Errorf("%s: %v, want ErrBadImage", tag, err)
		}
	}
	// A config that does not match its digest is not a bad image.
	cfg := r.Blob(rt.OCIConfig, []byte(`{}`))
	r.PutBlobAs(cfg.Digest, []byte(`{"config":{"Labels":{"a":"b"}}}`))
	push("tampered", cfg)
	if _, err := c.Labels(ctx, "tampered"); err == nil || errors.Is(err, ErrBadImage) || !strings.Contains(err.Error(), "does not match its digest") {
		t.Errorf("tampered config: %v", err)
	}
}

// A registry that sends more config than the manifest declared, and more
// than the bound, serves a bad image, not a failure to try again.
func TestLabelsRefusesAConfigLargerThanTheBound(t *testing.T) {
	r := rt.New(t, "crafter/api")
	cfg := r.Blob(rt.OCIConfig, bytes.Repeat([]byte{' '}, MaxConfig+100))
	cfg.Size = 2
	r.PutManifest("latest", rt.OCIManifest, rt.ImageManifest(cfg, r.Blob(rt.OCILayerGz, rt.Gzip(rt.Tar()))))
	_, err := newClient(t, r.Ref(), "", "").Labels(context.Background(), "latest")
	if !errors.Is(err, ErrBadImage) || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("Labels = %v, want ErrBadImage", err)
	}
}

func TestLabelsNotFound(t *testing.T) {
	r := rt.New(t, "crafter/api")
	if _, err := newClient(t, r.Ref(), "", "").Labels(context.Background(), "latest"); !errors.Is(err, ErrNotFound) {
		t.Errorf("no tag: %v", err)
	}
}

func TestValidTag(t *testing.T) {
	for _, tag := range []string{"15", "v1.2-rc_1", "latest", "_x", strings.Repeat("a", 128)} {
		if !ValidTag(tag) {
			t.Errorf("%q rejected", tag)
		}
	}
	for _, tag := range []string{"", "1 5", "-x", ".x", "a:b", strings.Repeat("a", 129)} {
		if ValidTag(tag) {
			t.Errorf("%q accepted", tag)
		}
	}
}

func TestHostOf(t *testing.T) {
	for ref, want := range map[string]string{
		"registry.example.org/crafter/api": "registry.example.org",
		"127.0.0.1:5000/a":                 "127.0.0.1:5000",
		"[::1]:5000/a":                     "[::1]:5000",
		"":                                 "",
		"registry.example.org":             "",
		"https://registry.example.org/a":   "",
		"registry.example.org/A/b":         "",
		"registry.example.org/a:latest":    "",
	} {
		if got := HostOf(ref); got != want {
			t.Errorf("HostOf(%q) = %q, want %q", ref, got, want)
		}
	}
}

func TestFakeServesSeveralRepositories(t *testing.T) {
	ctx := context.Background()
	r := rt.New(t, "crafter/release")
	api := r.PushLabelled("crafter/api", "latest", map[string]string{"org.opencontainers.image.version": "1"},
		rt.File{Name: "f", Body: []byte("api")})
	r.PushLabelled("crafter/web", "latest", map[string]string{"org.opencontainers.image.version": "2"})
	r.PushImage("latest", fileLayer(doc))
	for repo, version := range map[string]string{"crafter/api": "1", "crafter/web": "2"} {
		c := newClient(t, r.RefOf(repo), "", "")
		got, err := c.Labels(ctx, "latest")
		if err != nil || got["org.opencontainers.image.version"] != version {
			t.Errorf("%s: %v %v", repo, got, err)
		}
	}
	if got, err := newClient(t, r.Ref(), "", "").File(ctx, "latest", "release.yaml"); err != nil || string(got) != doc {
		t.Errorf("the repository of New: %q %v", got, err)
	}
	if _, err := newClient(t, r.RefOf("crafter/other"), "", "").Labels(ctx, "latest"); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown repository: %v", err)
	}
	r.TagAs("crafter/api", "v1", api)
	c := newClient(t, r.RefOf("crafter/api"), "", "")
	if d, err := c.Digest(ctx, "v1"); err != nil || d != api {
		t.Errorf("TagAs: %q %v", d, err)
	}
	r.Untag("crafter/api", "v1")
	if _, err := c.Digest(ctx, "v1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Untag: %v", err)
	}
	release := r.Hold()
	ctx2, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if _, err := c.Digest(ctx2, "latest"); err == nil {
		t.Error("a request was answered while held")
	}
	release()
	if _, err := c.Digest(ctx, "latest"); err != nil {
		t.Errorf("after release: %v", err)
	}
}
