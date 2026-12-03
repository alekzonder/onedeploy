package secrets

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/configfile"
	"github.com/alekzonder/onedeploy/internal/secrets/baotest"
)

const testToken = "s.the-test-token"

// newProvider is an OpenBao over the fake, its token in a file.
func newProvider(t *testing.T, ts *httptest.Server) *OpenBao {
	t.Helper()
	tokenFile := filepath.Join(t.TempDir(), "openbao.token")
	if err := os.WriteFile(tokenFile, []byte(testToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	o, err := NewOpenBao(map[string]any{"addr": ts.URL, "token_file": tokenFile})
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestOpenBaoLatestSkipsDestroyed(t *testing.T) {
	f, ts := baotest.Start(t, testToken)
	f.Put("onedeploy/shop/prod/web/db_password", 1, baotest.Version{})
	f.Put("onedeploy/shop/prod/web/db_password", 2, baotest.Version{})
	f.Put("onedeploy/shop/prod/web/db_password", 3, baotest.Version{Deleted: true})
	f.Put("onedeploy/shop/prod/web/db_password", 4, baotest.Version{Destroyed: true})
	o := newProvider(t, ts)
	n, err := o.Latest(context.Background(), "onedeploy/shop/prod/web/db_password")
	if err != nil || n != 2 {
		t.Errorf("Latest = %d, %v; want 2", n, err)
	}
	f.Put("onedeploy/shop/prod/web/api_key", 1, baotest.Version{Deleted: true})
	if n, err := o.Latest(context.Background(), "onedeploy/shop/prod/web/api_key"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Latest of a secret without a usable version = %d, %v; want ErrNotFound", n, err)
	}
	for _, r := range f.Requests() {
		if !strings.HasPrefix(r, "GET /v1/kv/metadata/") {
			t.Errorf("request %s", r)
		}
	}
}

func TestOpenBaoUsable(t *testing.T) {
	f, ts := baotest.Start(t, testToken)
	const path = "onedeploy/shop/prod/web/db_password"
	f.Put(path, 1, baotest.Version{})
	f.Put(path, 2, baotest.Version{Deleted: true})
	f.Put(path, 3, baotest.Version{Destroyed: true})
	o := newProvider(t, ts)
	for _, c := range []struct {
		version int
		want    bool
	}{{1, true}, {2, false}, {3, false}} {
		got, err := o.Usable(context.Background(), path, c.version)
		if err != nil || got != c.want {
			t.Errorf("Usable(%d) = %v, %v; want %v", c.version, got, err, c.want)
		}
	}
	if got, err := o.Usable(context.Background(), path, 4); got || !errors.Is(err, ErrVersionNotFound) || errors.Is(err, ErrNotFound) {
		t.Errorf("Usable of a version that never existed = %v, %v", got, err)
	}
	for _, r := range f.Requests() {
		if !strings.HasPrefix(r, "GET /v1/kv/metadata/") {
			t.Errorf("request %s", r)
		}
	}
}

func TestOpenBaoRead(t *testing.T) {
	f, ts := baotest.Start(t, testToken)
	const path = "onedeploy/shop/prod/web/db_password"
	f.Put(path, 1, baotest.Version{Fields: map[string]any{"value": "old $ecret"}})
	f.Put(path, 2, baotest.Version{Fields: map[string]any{"value": "new $ecret\n"}})
	o := newProvider(t, ts)
	got, err := o.Read(context.Background(), path, 1)
	if err != nil || string(got) != "old $ecret" {
		t.Errorf("Read(1) = %q, %v", got, err)
	}
	got, err = o.Read(context.Background(), path, 2)
	if err != nil || string(got) != "new $ecret\n" {
		t.Errorf("Read(2) = %q, %v", got, err)
	}
	if r := f.Requests(); len(r) != 2 || r[0] != "GET /v1/kv/data/"+path+"?version=1" || r[1] != "GET /v1/kv/data/"+path+"?version=2" {
		t.Errorf("requests %q", r)
	}

	f.Put(path, 3, baotest.Version{Fields: map[string]any{"password": "hunter2"}})
	_, err = o.Read(context.Background(), path, 3)
	if err == nil || !strings.Contains(err.Error(), `"value"`) || !strings.Contains(err.Error(), `"b64"`) ||
		strings.Contains(err.Error(), "hunter2") {
		t.Errorf("Read of an entry without value or b64: %v", err)
	}
	if _, err := o.Read(context.Background(), path, 0); err == nil {
		t.Error("Read of version 0 succeeded")
	}
}

func TestOpenBaoReadB64(t *testing.T) {
	f, ts := baotest.Start(t, testToken)
	const path = "onedeploy/shop/prod/web/tls_key"
	raw := []byte{0, 1, 2, 0xff, '\n'}
	f.Put(path, 1, baotest.Version{Fields: map[string]any{"b64": base64.StdEncoding.EncodeToString(raw)}})
	f.Put(path, 2, baotest.Version{Fields: map[string]any{"b64": "@@@ the-bad-value"}})
	o := newProvider(t, ts)
	got, err := o.Read(context.Background(), path, 1)
	if err != nil || string(got) != string(raw) {
		t.Errorf("Read = %q, %v", got, err)
	}
	_, err = o.Read(context.Background(), path, 2)
	if err == nil || strings.Contains(err.Error(), "the-bad-value") {
		t.Errorf("Read of bad base64: %v", err)
	}
}

func TestOpenBaoNotFound(t *testing.T) {
	f, ts := baotest.Start(t, testToken)
	f.Put("onedeploy/shop/prod/web/db_password", 1, baotest.Version{Deleted: true})
	o := newProvider(t, ts)
	ctx := context.Background()
	if _, err := o.Latest(ctx, "onedeploy/shop/prod/web/nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Latest: %v", err)
	}
	if _, err := o.Usable(ctx, "onedeploy/shop/prod/web/nope", 1); !errors.Is(err, ErrNotFound) {
		t.Errorf("Usable: %v", err)
	}
	if _, err := o.Read(ctx, "onedeploy/shop/prod/web/nope", 1); !errors.Is(err, ErrNotFound) {
		t.Errorf("Read: %v", err)
	}
	if _, err := o.Read(ctx, "onedeploy/shop/prod/web/db_password", 1); !errors.Is(err, ErrNotFound) {
		t.Errorf("Read of a deleted version: %v", err)
	}
}

func TestOpenBaoSendsToken(t *testing.T) {
	f, ts := baotest.Start(t, testToken)
	f.Put("a/b", 1, baotest.Version{Fields: map[string]any{"value": "v"}})
	o := newProvider(t, ts)
	ctx := context.Background()
	if _, err := o.Latest(ctx, "a/b"); err != nil {
		t.Fatal(err)
	}
	if _, err := o.Read(ctx, "a/b", 1); err != nil {
		t.Fatal(err)
	}
	tokens := f.Tokens()
	if len(tokens) != 2 || tokens[0] != testToken || tokens[1] != testToken {
		t.Errorf("tokens %q", tokens)
	}

	// A rotated token: the file is read again after a 403.
	f.SetToken("s.rotated")
	tokenFile := o.tokenFile
	if _, err := o.Latest(ctx, "a/b"); err == nil || strings.Contains(err.Error(), testToken) || !strings.Contains(err.Error(), "403") {
		t.Errorf("Latest with a refused token: %v", err)
	}
	if err := os.WriteFile(tokenFile, []byte("s.rotated\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if n, err := o.Latest(ctx, "a/b"); err != nil || n != 1 {
		t.Errorf("Latest after the rotation: %d, %v", n, err)
	}
	if s := o.String(); strings.Contains(s, "rotated") || strings.Contains(s, testToken) {
		t.Errorf("String() shows the token: %s", s)
	}
}

func TestOpenBaoErrorsCarryNoToken(t *testing.T) {
	_, ts := baotest.Start(t, testToken)
	o := newProvider(t, ts)
	ts.Close()
	_, err := o.Latest(context.Background(), "a/b")
	if err == nil || strings.Contains(err.Error(), testToken) {
		t.Errorf("error: %v", err)
	}
}

func TestOpenBaoTimeout(t *testing.T) {
	hang := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-hang }))
	t.Cleanup(ts.Close)
	t.Cleanup(func() { close(hang) })
	o := newProvider(t, ts)
	o.Timeout = 50 * time.Millisecond
	start := time.Now()
	if _, err := o.Latest(context.Background(), "a/b"); err == nil {
		t.Error("no error from a hanging provider")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %v", d)
	}
}

func TestNewOpenBaoParams(t *testing.T) {
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenFile, []byte("tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	o, err := NewOpenBao(map[string]any{"addr": "https://bao.example.org:8200/", "token_file": tokenFile})
	if err != nil || o.Mount != "kv" || o.Addr != "https://bao.example.org:8200" || o.Token != "tok" {
		t.Errorf("%v %v", o, err)
	}
	for _, c := range []struct {
		params map[string]any
		want   string
	}{
		{map[string]any{"token_file": tokenFile}, "addr is required"},
		{map[string]any{"addr": "ftp://x", "token_file": tokenFile}, "must be an http or https URL"},
		{map[string]any{"addr": "https://x"}, "token_file is required"},
		{map[string]any{"addr": "https://x", "token_file": filepath.Join(dir, "missing")}, "token_file"},
		{map[string]any{"addr": "https://x", "token_file": tokenFile, "colour": "red"}, `unknown key "colour"`},
		{map[string]any{"addr": "https://x", "token_file": tokenFile, "mount": 3}, "mount must be a string"},
		{map[string]any{"addr": "http://x", "token_file": tokenFile, "ca_file": tokenFile}, "only for https"},
	} {
		_, err := NewOpenBao(c.params)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: %v, want %q", c.params, err, c.want)
		}
	}
}

func TestMetaOnlyHidesRead(t *testing.T) {
	_, ts := baotest.Start(t, testToken)
	m := MetaOnly(newProvider(t, ts))
	if _, ok := m.(Reader); ok {
		t.Error("MetaOnly can be read through")
	}
}

func TestPathTemplate(t *testing.T) {
	got := Path(DefaultPath, "shop", "prod", "web", "db_password")
	if got != "onedeploy/shop/prod/web/db_password" {
		t.Errorf("default: %s", got)
	}
	got = Path("apps/{product}-{environment}/{name}/{service}", "shop", "prod", "web", "db_password")
	if got != "apps/shop-prod/db_password/web" {
		t.Errorf("custom: %s", got)
	}
	for _, tpl := range []string{"", "a/b", "/abs/{name}", "a/{nope}/{name}", "a/../{name}", "a//{name}"} {
		if err := CheckPath(tpl); err == nil {
			t.Errorf("CheckPath(%q) passed", tpl)
		}
	}
	if err := CheckPath(DefaultPath); err != nil {
		t.Error(err)
	}
}

// TestOpenBaoNeverFollowsRedirects: neither the client NewOpenBao makes nor
// the one an OpenBao made by hand gets follows a redirect, which would carry
// the token to another place.
func TestOpenBaoNeverFollowsRedirects(t *testing.T) {
	var elsewhere []string
	var mu sync.Mutex
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		elsewhere = append(elsewhere, r.Header.Get("X-Vault-Token"))
		mu.Unlock()
	}))
	t.Cleanup(other.Close)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(ts.Close)
	for _, o := range []*OpenBao{newProvider(t, ts), {Addr: ts.URL, Token: testToken, Mount: "kv"}} {
		if _, err := o.Latest(context.Background(), "a/b"); err == nil || !strings.Contains(err.Error(), "307") {
			t.Errorf("Latest through a redirect: %v", err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(elsewhere) != 0 {
		t.Errorf("the redirect was followed, tokens sent elsewhere: %q", elsewhere)
	}
}

// TestOpenBaoParamsTagsAreTheKeys: the yaml tags of OpenBaoParams are
// exactly the keys ParseOpenBaoParams takes.
func TestOpenBaoParamsTagsAreTheKeys(t *testing.T) {
	keys := configfile.Keys(OpenBaoParams{})
	params := map[string]any{}
	for _, k := range keys {
		params[k] = "x"
	}
	params["addr"], params["token_file"] = "https://openbao.example.org:8200", "token"
	if _, err := ParseOpenBaoParams(params); err != nil || len(keys) != 4 {
		t.Errorf("%q: %v", keys, err)
	}
	params["other"] = "x"
	if _, err := ParseOpenBaoParams(params); err == nil || !strings.Contains(err.Error(), `unknown key "other"`) {
		t.Errorf("an unknown key: %v", err)
	}
}
