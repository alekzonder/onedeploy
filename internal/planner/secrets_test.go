package planner

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/alekzonder/onedeploy/internal/release"
	"github.com/alekzonder/onedeploy/internal/secrets"
	"github.com/alekzonder/onedeploy/internal/state"
	"github.com/alekzonder/onedeploy/internal/store"
)

// fakeBao is the metadata side of an OpenBao KV v2 mount "kv": by path,
// the versions and whether each is usable. A request for a value (/data/)
// fails the test: the master never reads one.
type fakeBao struct {
	t        *testing.T
	mu       sync.Mutex
	versions map[string]map[int]bool
	requests []string
}

func (b *fakeBao) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.requests = append(b.requests, r.Method+" "+r.URL.String())
	if strings.Contains(r.URL.Path, "/data/") {
		b.t.Errorf("the master asked for a secret's value: %s %s", r.Method, r.URL)
		http.Error(w, `{"errors":["forbidden"]}`, http.StatusForbidden)
		return
	}
	path, ok := strings.CutPrefix(r.URL.Path, "/v1/kv/metadata/")
	vs, found := b.versions[path]
	if !ok || !found || r.Method != http.MethodGet {
		http.Error(w, `{"errors":[]}`, http.StatusNotFound)
		return
	}
	out := map[string]any{}
	for n, usable := range vs {
		dt := ""
		if !usable {
			dt = "2026-12-01T00:00:00Z"
		}
		out[strconv.Itoa(n)] = map[string]any{"deletion_time": dt, "destroyed": false}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"versions": out}})
}

// withSecrets gives the fixture's planner an OpenBao over a fake with the
// secrets of shop/prod/web: name -> versions (true: usable).
func (f *fixture) withSecrets(t *testing.T, web map[string]map[int]bool) (*fakeBao, *httptest.Server) {
	t.Helper()
	b := &fakeBao{t: t, versions: map[string]map[int]bool{}}
	for name, vs := range web {
		b.versions["onedeploy/shop/prod/web/"+name] = vs
	}
	ts := httptest.NewServer(b)
	t.Cleanup(ts.Close)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("s.master\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	o, err := secrets.NewOpenBao(map[string]any{"addr": ts.URL, "token_file": tokenFile})
	if err != nil {
		t.Fatal(err)
	}
	f.p = f.p.WithSecrets(secrets.MetaOnly(o), secrets.DefaultPath)
	return b, ts
}

func withSecretsDoc(secretsYAML string) string {
	return stateDoc("prod", "1", 0) + "    secrets: " + secretsYAML + "\n"
}

// specSecrets are the secrets of web in every task the runner got.
func specSecrets(f *fixture, agent string) []state.Secrets {
	var out []state.Secrets
	for _, c := range f.run.callsOf(agent) {
		out = append(out, c.task.Spec.Secrets)
	}
	return out
}

func TestSecretsCheckResolvesLatest(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.withSecrets(t, map[string]map[int]bool{"db_password": {1: true, 2: true, 3: false}, "api_key": {1: true}})
	p := f.build(t, fileSource(withSecretsDoc("[db_password, api_key]")))
	wantCheck(t, p, "secrets")
	want := state.Secrets{"db_password": 2, "api_key": 1}
	if p.Status != "ready" || !mapsEq(p.Target.Services["web"].Secrets, want) {
		t.Fatalf("status %q, secrets %v, checks %+v", p.Status, p.Target.Services["web"].Secrets, p.Checks)
	}
	stored, err := f.st.Plan(p.ID)
	if err != nil || !mapsEq(stored.Target.Services["web"].Secrets, want) {
		t.Errorf("stored target: %+v %v", stored, err)
	}
	if a := action(t, p, "a", "web"); a.To == nil || !mapsEq(a.To.Secrets, want) {
		t.Errorf("action %+v", a)
	}
	got := specSecrets(f, "a")
	if len(got) != 2 || !mapsEq(got[0], want) || !mapsEq(got[1], want) {
		t.Errorf("the check and status tasks carry %v", got)
	}

	// A release names no versions: the latest, also with --latest-secrets.
	doc := strings.Replace(fmt.Sprintf(releaseDoc, "2"), "      artifact: { ref: img/web }\n", "      artifact: { ref: img/web }\n      secrets: [db_password]\n", 1)
	rel, err := release.Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.st.AddRelease(rel, []byte(doc), store.MadeByPush, ""); err != nil {
		t.Fatal(err)
	}
	for _, latest := range []bool{false, true} {
		p = f.build(t, Source{Kind: SourceLatest, LatestSecrets: latest})
		if p == nil || !mapsEq(p.Target.Services["web"].Secrets, state.Secrets{"db_password": 2}) {
			t.Errorf("a release: %+v", p)
		}
	}
}

func mapsEq(a, b state.Secrets) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

func TestSecretsCheckKeepsGivenVersion(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.withSecrets(t, map[string]map[int]bool{"db_password": {1: true, 2: true}})
	p := f.build(t, fileSource(withSecretsDoc("{ db_password: 1 }")))
	wantCheck(t, p, "secrets")
	if p.Status != "ready" || p.Target.Services["web"].Secrets["db_password"] != 1 {
		t.Errorf("status %q, secrets %v", p.Status, p.Target.Services["web"].Secrets)
	}

	// A revision keeps its versions too.
	n := f.revision(t, strings.Replace(withSecretsDoc("{ db_password: 1 }"), `version: "1"`, `version: "0"`, 1))
	p = f.build(t, Source{Kind: SourceRevision, Revision: n})
	if p == nil || p.Target.Services["web"].Secrets["db_password"] != 1 {
		t.Errorf("revision: %+v", p)
	}
}

func TestSecretsCheckLatestFlag(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.withSecrets(t, map[string]map[int]bool{"db_password": {1: true, 2: true, 3: false}})
	src := fileSource(withSecretsDoc("{ db_password: 1 }"))
	src.LatestSecrets = true
	p := f.build(t, src)
	if p.Status != "ready" || p.Target.Services["web"].Secrets["db_password"] != 2 {
		t.Errorf("file: status %q, secrets %v", p.Status, p.Target.Services["web"].Secrets)
	}

	n := f.revision(t, strings.Replace(withSecretsDoc("{ db_password: 1 }"), `version: "1"`, `version: "0"`, 1))
	p = f.build(t, Source{Kind: SourceRevision, Revision: n, LatestSecrets: true})
	if p == nil || p.Target.Services["web"].Secrets["db_password"] != 2 {
		t.Errorf("revision: %+v", p)
	}
}

func TestSecretsCheckDestroyedVersion(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.withSecrets(t, map[string]map[int]bool{"db_password": {1: true, 2: true, 3: false}, "old_key": {1: false}, "db_user": {1: true}})
	p := f.build(t, fileSource(withSecretsDoc("{ db_password: 3, api_key: 0, old_key: 0, db_user: 9, gone: 1 }")))
	wantCheck(t, p, "secrets",
		"service web: secret api_key does not exist",
		"service web: secret db_password version 3 is deleted or destroyed",
		"service web: secret db_user version 9 does not exist",
		"service web: secret gone does not exist",
		"service web: secret old_key does not exist")
	if p.Status != "failed" || len(f.run.callsOf("a")) != 0 {
		t.Errorf("status %q, %d tasks run for a service whose secrets failed", p.Status, len(f.run.callsOf("a")))
	}
}

func TestSecretsCheckUnreachable(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	_, ts := f.withSecrets(t, map[string]map[int]bool{"db_password": {1: true}})
	ts.Close()
	p := f.build(t, fileSource(withSecretsDoc("[db_password]")))
	c := check(t, p, "secrets")
	if c.OK || len(c.Details) != 1 || !strings.HasPrefix(c.Details[0], "service web: secret db_password cannot read: ") ||
		strings.Contains(c.Details[0], "s.master") {
		t.Errorf("secrets check %+v", c)
	}
	if p.Status != "failed" {
		t.Errorf("status %q", p.Status)
	}
}

func TestMasterNeverReadsValues(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	b, _ := f.withSecrets(t, map[string]map[int]bool{"db_password": {1: true, 2: true}})
	f.build(t, fileSource(withSecretsDoc("[db_password]")))
	f.build(t, fileSource(withSecretsDoc("{ db_password: 1 }")))
	src := fileSource(withSecretsDoc("{ db_password: 1 }"))
	src.LatestSecrets = true
	f.build(t, src)
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.requests) == 0 {
		t.Fatal("the provider was not asked")
	}
	for _, r := range b.requests {
		if !strings.HasPrefix(r, "GET /v1/kv/metadata/") {
			t.Errorf("request %s", r)
		}
	}
	// The planner holds the provider only as secrets.Meta, and what the
	// server gives it cannot be read through.
	if _, ok := f.p.meta.(secrets.Reader); ok {
		t.Error("the planner's provider can read values")
	}
}

func TestSecretRotationIsAnUpdate(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	f.withSecrets(t, map[string]map[int]bool{"db_password": {1: true, 2: true}})
	released := parseState(t, withSecretsDoc("{ db_password: 1 }")).Services["web"]
	f.reports(t, "a", map[string]*state.Service{"web": &released})
	f.run.set("a", "web", "status", presentNotConverged())
	p := f.build(t, fileSource(withSecretsDoc("[db_password]")))
	if got := describeActions(p); got != "a/web:update[secrets]" {
		t.Errorf("actions %s", got)
	}
	if a := action(t, p, "a", "web"); !slices.Equal(a.Fields, []string{"secrets"}) {
		t.Errorf("fields %v", a.Fields)
	}
}

// TestSecretsUnreadKeepTheDesiredVersion: when the provider cannot be
// read, a secret whose latest version was to be found keeps the version
// the desired revision has (0 when it names none), so that an unchanged
// target is still the desired revision; the check fails all the same. A
// secret that does not exist gets 0, and a version the source names stays.
func TestSecretsUnreadKeepTheDesiredVersion(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", map[string]string{"role": "web"}, fakeModule())
	_, ts := f.withSecrets(t, map[string]map[int]bool{"db_password": {1: true, 2: true}})
	f.revision(t, withSecretsDoc("{ db_password: 2 }"))
	desired, err := f.st.Desired("shop", "prod")
	if err != nil || desired == nil {
		t.Fatalf("%+v %v", desired, err)
	}

	p := f.build(t, fileSource(withSecretsDoc("[db_password, api_key]")))
	if !mapsEq(p.Target.Services["web"].Secrets, state.Secrets{"db_password": 2, "api_key": 0}) {
		t.Errorf("the provider answers: %v", p.Target.Services["web"].Secrets)
	}
	ts.Close()
	p = f.build(t, fileSource(withSecretsDoc("[db_password]")))
	if p.Status != "failed" || check(t, p, "secrets").OK || p.Target.ContentHash() != desired.ContentHash {
		t.Errorf("unread: status %s, secrets %v, the target is the desired revision: %v", p.Status,
			p.Target.Services["web"].Secrets, p.Target.ContentHash() == desired.ContentHash)
	}
	p = f.build(t, fileSource(withSecretsDoc("[db_password, api_key]")))
	if !mapsEq(p.Target.Services["web"].Secrets, state.Secrets{"db_password": 2, "api_key": 0}) {
		t.Errorf("unread, one secret the desired revision does not name: %v", p.Target.Services["web"].Secrets)
	}
	p = f.build(t, fileSource(withSecretsDoc("{ db_password: 1 }")))
	if !mapsEq(p.Target.Services["web"].Secrets, state.Secrets{"db_password": 1}) {
		t.Errorf("unread, a version the source names: %v", p.Target.Services["web"].Secrets)
	}
}
