package registry

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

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

func TestDigestAndFile(t *testing.T) {
	ctx := context.Background()
	r := rt.New(t, "crafter/onedeploy-release")
	want := r.PushRelease("latest", []byte(doc))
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
	r.PushImage("link", rt.Gzip(rt.Tar(rt.File{Name: "release.yaml", Typeflag: tar.TypeSymlink})))
	if _, err := c.File(ctx, "link", "release.yaml"); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("symlink: %v", err)
	}

	// A blob whose content is not its digest is refused.
	bad := rt.Descriptor{MediaType: rt.OCILayerGz, Digest: rt.Digest([]byte("something else")), Size: 10}
	r.PutBlobAs(bad.Digest, rt.Gzip(rt.Tar(rt.File{Name: "release.yaml", Body: []byte("evil")})))
	bad.Size = int64(len(rt.Gzip(rt.Tar(rt.File{Name: "release.yaml", Body: []byte("evil")}))))
	r.PutManifest("tampered", rt.OCIManifest, rt.ImageManifest(cfg, bad))
	if _, err := c.File(ctx, "tampered", "release.yaml"); err == nil || !strings.Contains(err.Error(), "does not match its digest") {
		t.Errorf("tampered: %v", err)
	}
}

func TestBlobRedirectWithoutCredentials(t *testing.T) {
	r := rt.New(t, "crafter/release")
	r.UseBasic("pull", "s3cret")
	r.RedirectBlobs(t)
	r.PushRelease("latest", []byte(doc))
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
}

func TestBasicAuth(t *testing.T) {
	ctx := context.Background()
	r := rt.New(t, "crafter/release")
	r.UseBasic("pull", "s3cret")
	want := r.PushRelease("latest", []byte(doc))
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
	want := r.PushRelease("latest", []byte(doc))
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
