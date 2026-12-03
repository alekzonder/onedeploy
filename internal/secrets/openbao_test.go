package secrets

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const testToken = "s.the-test-token"

// version is one version of a fake KV v2 entry.
type version struct {
	deleted, destroyed bool
	fields             map[string]any // nil: no data
}

// fakeBao is an OpenBao KV v2 mount "kv" in memory: entries by path, their
// versions by number. It records every request and refuses a token other
// than its own with 403.
type fakeBao struct {
	t       *testing.T
	mu      sync.Mutex
	token   string
	entries map[string]map[int]version
	paths   []string // "METHOD path?query" of every request
	tokens  []string // the token of every request
}

func newFakeBao(t *testing.T) (*fakeBao, *httptest.Server) {
	f := &fakeBao{t: t, token: testToken, entries: map[string]map[int]version{}}
	ts := httptest.NewServer(f)
	t.Cleanup(ts.Close)
	return f, ts
}

func (f *fakeBao) put(path string, n int, v version) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.entries[path] == nil {
		f.entries[path] = map[int]version{}
	}
	f.entries[path][n] = v
}

func (f *fakeBao) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...)
}

func (f *fakeBao) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	req := r.Method + " " + r.URL.Path
	if r.URL.RawQuery != "" {
		req += "?" + r.URL.RawQuery
	}
	f.paths = append(f.paths, req)
	f.tokens = append(f.tokens, r.Header.Get("X-Vault-Token"))
	if r.Header.Get("X-Vault-Token") != f.token {
		http.Error(w, `{"errors":["permission denied"]}`, http.StatusForbidden)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, `{"errors":["unsupported"]}`, http.StatusMethodNotAllowed)
		return
	}
	if path, ok := strings.CutPrefix(r.URL.Path, "/v1/kv/metadata/"); ok {
		f.metadata(w, path)
		return
	}
	if path, ok := strings.CutPrefix(r.URL.Path, "/v1/kv/data/"); ok {
		f.data(w, path, r.URL.Query().Get("version"))
		return
	}
	http.Error(w, `{"errors":[]}`, http.StatusNotFound)
}

func (f *fakeBao) metadata(w http.ResponseWriter, path string) {
	e, ok := f.entries[path]
	if !ok {
		http.Error(w, `{"errors":[]}`, http.StatusNotFound)
		return
	}
	versions := map[string]any{}
	current := 0
	for n, v := range e {
		dt := ""
		if v.deleted {
			dt = "2026-12-01T10:00:00Z"
		}
		versions[strconv.Itoa(n)] = map[string]any{"created_time": "2026-11-01T10:00:00Z", "deletion_time": dt, "destroyed": v.destroyed}
		current = max(current, n)
	}
	writeJSON(w, map[string]any{"data": map[string]any{"current_version": current, "versions": versions}})
}

func (f *fakeBao) data(w http.ResponseWriter, path, ver string) {
	n, err := strconv.Atoi(ver)
	if err != nil {
		f.t.Errorf("a data request without a version: %q", ver)
		http.Error(w, `{"errors":[]}`, http.StatusBadRequest)
		return
	}
	v, ok := f.entries[path][n]
	if !ok || v.deleted || v.destroyed {
		http.Error(w, `{"errors":[]}`, http.StatusNotFound)
		return
	}
	writeJSON(w, map[string]any{"data": map[string]any{"data": v.fields, "metadata": map[string]any{"version": n}}})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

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
	f, ts := newFakeBao(t)
	f.put("onedeploy/shop/prod/web/db_password", 1, version{})
	f.put("onedeploy/shop/prod/web/db_password", 2, version{})
	f.put("onedeploy/shop/prod/web/db_password", 3, version{deleted: true})
	f.put("onedeploy/shop/prod/web/db_password", 4, version{destroyed: true})
	o := newProvider(t, ts)
	n, err := o.Latest(context.Background(), "onedeploy/shop/prod/web/db_password")
	if err != nil || n != 2 {
		t.Errorf("Latest = %d, %v; want 2", n, err)
	}
	f.put("onedeploy/shop/prod/web/api_key", 1, version{deleted: true})
	if n, err := o.Latest(context.Background(), "onedeploy/shop/prod/web/api_key"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Latest of a secret without a usable version = %d, %v; want ErrNotFound", n, err)
	}
	for _, r := range f.requests() {
		if !strings.HasPrefix(r, "GET /v1/kv/metadata/") {
			t.Errorf("request %s", r)
		}
	}
}

func TestOpenBaoUsable(t *testing.T) {
	f, ts := newFakeBao(t)
	const path = "onedeploy/shop/prod/web/db_password"
	f.put(path, 1, version{})
	f.put(path, 2, version{deleted: true})
	f.put(path, 3, version{destroyed: true})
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
	for _, r := range f.requests() {
		if !strings.HasPrefix(r, "GET /v1/kv/metadata/") {
			t.Errorf("request %s", r)
		}
	}
}

func TestOpenBaoRead(t *testing.T) {
	f, ts := newFakeBao(t)
	const path = "onedeploy/shop/prod/web/db_password"
	f.put(path, 1, version{fields: map[string]any{"value": "old $ecret"}})
	f.put(path, 2, version{fields: map[string]any{"value": "new $ecret\n"}})
	o := newProvider(t, ts)
	got, err := o.Read(context.Background(), path, 1)
	if err != nil || string(got) != "old $ecret" {
		t.Errorf("Read(1) = %q, %v", got, err)
	}
	got, err = o.Read(context.Background(), path, 2)
	if err != nil || string(got) != "new $ecret\n" {
		t.Errorf("Read(2) = %q, %v", got, err)
	}
	if r := f.requests(); len(r) != 2 || r[0] != "GET /v1/kv/data/"+path+"?version=1" || r[1] != "GET /v1/kv/data/"+path+"?version=2" {
		t.Errorf("requests %q", r)
	}

	f.put(path, 3, version{fields: map[string]any{"password": "hunter2"}})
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
	f, ts := newFakeBao(t)
	const path = "onedeploy/shop/prod/web/tls_key"
	raw := []byte{0, 1, 2, 0xff, '\n'}
	f.put(path, 1, version{fields: map[string]any{"b64": base64.StdEncoding.EncodeToString(raw)}})
	f.put(path, 2, version{fields: map[string]any{"b64": "@@@ the-bad-value"}})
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
	f, ts := newFakeBao(t)
	f.put("onedeploy/shop/prod/web/db_password", 1, version{deleted: true})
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
	f, ts := newFakeBao(t)
	f.put("a/b", 1, version{fields: map[string]any{"value": "v"}})
	o := newProvider(t, ts)
	ctx := context.Background()
	if _, err := o.Latest(ctx, "a/b"); err != nil {
		t.Fatal(err)
	}
	if _, err := o.Read(ctx, "a/b", 1); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	tokens := append([]string(nil), f.tokens...)
	f.mu.Unlock()
	if len(tokens) != 2 || tokens[0] != testToken || tokens[1] != testToken {
		t.Errorf("tokens %q", tokens)
	}

	// A rotated token: the file is read again after a 403.
	f.mu.Lock()
	f.token = "s.rotated"
	f.mu.Unlock()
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
	_, ts := newFakeBao(t)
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
	_, ts := newFakeBao(t)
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
