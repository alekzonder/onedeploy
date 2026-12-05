package server

import (
	"bytes"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	rt "github.com/alekzonder/onedeploy/internal/registry/registrytest"
	"github.com/alekzonder/onedeploy/internal/server/config"
)

// exampleRelease is examples/release.yaml for the product, with another
// subject: another subject is another content.
func exampleRelease(t *testing.T, product, subject string) []byte {
	t.Helper()
	data, err := os.ReadFile("../../examples/release.yaml")
	if err != nil {
		t.Fatal(err)
	}
	doc := strings.ReplaceAll(string(data), "crafter", product)
	doc = strings.Replace(doc, `subject: "fix login redirect"`, `subject: "`+subject+`"`, 1)
	return []byte(doc)
}

func TestPushRelease(t *testing.T) {
	e := newEnv(t)
	doc := exampleRelease(t, "crafter", "a")
	code, body := e.do("POST", "/api/v1/products/crafter/releases", e.user, doc)
	var res api.PushResult
	decode(t, body, &res)
	if code != 201 || res.Number != 1 || !res.Added {
		t.Fatalf("first push: %d %s", code, body)
	}
	code, body = e.do("POST", "/api/v1/products/crafter/releases", e.user, doc)
	res = api.PushResult{}
	decode(t, body, &res)
	if code != 200 || res.Number != 1 || res.Added {
		t.Fatalf("same push: %d %s", code, body)
	}

	code, body = e.do("GET", "/api/v1/products/crafter/releases?limit=10", e.user, nil)
	var list []api.Release
	decode(t, body, &list)
	if code != 200 || len(list) != 1 || list[0].Number != 1 || list[0].Subject != "a" || list[0].Document != "" {
		t.Fatalf("list: %d %s", code, body)
	}
	for _, n := range []string{"1", "latest"} {
		code, body = e.do("GET", "/api/v1/products/crafter/releases/"+n, e.user, nil)
		var one api.Release
		decode(t, body, &one)
		if code != 200 || one.Number != 1 || one.Document != string(doc) || one.Digest == "" {
			t.Fatalf("release %s: %d %s", n, code, body)
		}
	}
	if code, body = e.do("GET", "/api/v1/products/crafter/releases/7", e.user, nil); code != 404 {
		t.Fatalf("missing release: %d %s", code, body)
	}
	if code, body = e.do("GET", "/api/v1/products/crafter/releases/x", e.user, nil); code != 400 {
		t.Fatalf("bad number: %d %s", code, body)
	}
	for _, bad := range []string{"-1", "0", "1001", "x"} {
		code, body = e.do("GET", "/api/v1/products/crafter/releases?limit="+bad, e.user, nil)
		if got := errorOf(t, body); code != 400 || got.Error != fmt.Sprintf("limit %q: must be a number from 1 to 1000", bad) {
			t.Fatalf("limit %s: %d %s", bad, code, body)
		}
	}
}

// TestPushReleaseRefused: a document that cannot be a release is answered
// 422 with the reason; it is not stored, takes no number, and the audit
// entry of the call is not ok and carries the reason.
func TestPushReleaseRefused(t *testing.T) {
	e := newEnv(t)
	doc := exampleRelease(t, "flat683", "a") // usable, but of another product
	for range 2 {
		code, body := e.do("POST", "/api/v1/products/crafter/releases", e.user, doc)
		if got := errorOf(t, body); code != 422 || !strings.Contains(got.Error, "flat683") {
			t.Fatalf("%d %s", code, body)
		}
	}
	code, body := e.do("POST", "/api/v1/products/crafter/releases", e.user, []byte("garbage\n"))
	if got := errorOf(t, body); code != 422 || got.Error != "release: line 1: wrong kind of value: a mapping is expected" {
		t.Fatalf("garbage: %d %s", code, body)
	}
	if code, body = e.do("GET", "/api/v1/products/crafter/releases", e.user, nil); code != 200 || strings.TrimSpace(string(body)) != "[]" {
		t.Fatalf("list: %d %s", code, body)
	}
	if code, body = e.do("GET", "/api/v1/products/crafter/releases/1", e.user, nil); code != 404 {
		t.Fatalf("release 1: %d %s", code, body)
	}
	entries, _ := e.st.AuditEntries("crafter", "", 0)
	if len(entries) != 3 {
		t.Fatalf("audit %+v", entries)
	}
	for _, en := range entries {
		if en.Action != "release.push" || en.OK || en.Detail == "" {
			t.Errorf("audit entry %+v", en)
		}
	}
	if !strings.Contains(entries[0].Detail, "a mapping is expected") {
		t.Errorf("detail %q", entries[0].Detail)
	}
	// The next usable document is release 1.
	if code, body = e.do("POST", "/api/v1/products/crafter/releases", e.user, exampleRelease(t, "crafter", "a")); code != 201 {
		t.Fatalf("%d %s", code, body)
	}
	var res api.PushResult
	decode(t, body, &res)
	if res.Number != 1 {
		t.Errorf("number %d", res.Number)
	}
}

// TestPushRecordsWhoMadeIt: a pushed release is made by push, by the token
// of the call, in the list and in the one release alike.
func TestPushRecordsWhoMadeIt(t *testing.T) {
	e := newEnv(t)
	if code, body := e.do("POST", "/api/v1/products/crafter/releases", e.user, exampleRelease(t, "crafter", "a")); code != 201 {
		t.Fatalf("%d %s", code, body)
	}
	var list []api.Release
	_, body := e.do("GET", "/api/v1/products/crafter/releases", e.user, nil)
	decode(t, body, &list)
	var one api.Release
	_, body = e.do("GET", "/api/v1/products/crafter/releases/1", e.user, nil)
	decode(t, body, &one)
	if len(list) != 1 || list[0].MadeBy != "push" || list[0].By != "alice" || one.MadeBy != "push" || one.By != "alice" {
		t.Fatalf("%+v %+v", list, one)
	}
	if strings.Contains(string(body), `"status"`) || strings.Contains(string(body), `"reason"`) {
		t.Errorf("status and reason are gone: %s", body)
	}
}

// TestReleaseAnswerListsTheArtifacts: the one release lists its description
// and its artifacts, sorted by ref; the list does not.
func TestReleaseAnswerListsTheArtifacts(t *testing.T) {
	e := newEnv(t)
	if code, body := e.do("POST", "/api/v1/products/crafter/releases", e.user, exampleRelease(t, "crafter", "a")); code != 201 {
		t.Fatalf("%d %s", code, body)
	}
	_, body := e.do("GET", "/api/v1/products/crafter/releases/latest", e.user, nil)
	var one api.Release
	decode(t, body, &one)
	wantDesc := &api.ReleaseImage{Ref: "registry.example.internal/crafter/deploy-config", Version: "4", Revision: "77aa0015c0ffee0077aa0015c0ffee0077aa0015"}
	if !reflect.DeepEqual(one.Description, wantDesc) {
		t.Errorf("description %+v", one.Description)
	}
	want := []api.ReleaseImage{
		{Ref: "registry.example.internal/crafter/dev", Version: "14", Revision: "9f8e7d6c5b4a39281706f5e4d3c2b1a098765432"},
		{Ref: "registry.example.internal/crafter/probe", Version: "5", Revision: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", Modified: true},
	}
	if !reflect.DeepEqual(one.Artifacts, want) {
		t.Errorf("artifacts %+v", one.Artifacts)
	}
	_, body = e.do("GET", "/api/v1/products/crafter/releases", e.user, nil)
	var list []api.Release
	decode(t, body, &list)
	if len(list) != 1 || list[0].Description != nil || list[0].Artifacts != nil {
		t.Errorf("list %+v", list)
	}
}

func TestPushReleaseTooLarge(t *testing.T) {
	e := newEnv(t)
	big := bytes.Repeat([]byte("# padding\n"), (4<<20)/10+1)
	code, body := e.do("POST", "/api/v1/products/crafter/releases", e.user, big)
	if code != 413 {
		t.Fatalf("%d %s", code, body)
	}
	errorOf(t, body)
	if list, _ := e.st.Releases("crafter", 0); len(list) != 0 {
		t.Fatalf("stored: %+v", list)
	}
}

func TestPushUnknownProduct(t *testing.T) {
	e := newEnv(t)
	code, body := e.do("POST", "/api/v1/products/nosuch/releases", e.user, exampleRelease(t, "nosuch", "a"))
	if code != 404 || !strings.Contains(errorOf(t, body).Error, "nosuch") {
		t.Fatalf("%d %s", code, body)
	}
	if list, _ := e.st.Releases("nosuch", 0); len(list) != 0 {
		t.Fatalf("stored: %+v", list)
	}
}

func TestPublisherTokenScope(t *testing.T) {
	e := newEnv(t)
	code, body := e.do("POST", "/api/v1/products/flat683/releases", e.publisher, exampleRelease(t, "flat683", "a"))
	if code != 403 {
		t.Fatalf("%d %s", code, body)
	}
	errorOf(t, body)
	if list, _ := e.st.Releases("flat683", 0); len(list) != 0 {
		t.Fatalf("stored: %+v", list)
	}
}

// registryConfig is the test configuration with crafter's set read from
// the fake registry.
func registryConfig(reg *rt.Registry) *config.Config {
	cfg := testConfig()
	p := cfg.Products["crafter"]
	p.Registry = config.Registry{Description: reg.RefOf("crafter/deploy-config"), Interval: time.Hour, Wait: 10 * time.Minute}
	cfg.Products["crafter"] = p
	return cfg
}

func TestCheckReleases(t *testing.T) {
	reg := rt.New(t, "crafter/deploy-config")
	e := newEnvWith(t, registryConfig(reg))
	desc := reg.RefOf("crafter/deploy-config")
	code, body := e.do("POST", "/api/v1/products/nosuch/releases/check", e.user, nil)
	if code != 404 || errorOf(t, body).Error != "unknown product nosuch" {
		t.Fatalf("unknown product: %d %s", code, body)
	}
	code, body = e.do("POST", "/api/v1/products/flat683/releases/check", e.user, nil)
	if code != 409 || errorOf(t, body).Error != `product flat683 has no registry section: releases come only by "onedeploy release push"` {
		t.Fatalf("no registry section: %d %s", code, body)
	}
	for _, bad := range []string{`{"x":1}`, `[]`, `nonsense`} {
		if code, body = e.do("POST", "/api/v1/products/crafter/releases/check", e.user, []byte(bad)); code != 400 {
			t.Fatalf("body %s: %d %s", bad, code, body)
		}
	}
	for _, ok := range [][]byte{nil, []byte("{}"), []byte(" \n")} {
		code, body = e.do("POST", "/api/v1/products/crafter/releases/check", e.user, ok)
		var res api.CheckResult
		decode(t, body, &res)
		if code != 202 || !res.Checking || res.Ref != desc {
			t.Fatalf("body %q: %d %s", ok, code, body)
		}
	}
	entries, err := e.st.AuditEntries("crafter", "", 1)
	if err != nil || len(entries) != 1 || entries[0].Action != "release.check" || entries[0].Token != "alice" ||
		entries[0].Detail != "check "+desc+" now" {
		t.Fatalf("audit %+v %v", entries, err)
	}
}

func TestPingMakesTheMasterLook(t *testing.T) {
	reg := rt.New(t, "crafter/deploy-config")
	e := newEnvWith(t, registryConfig(reg))
	e.s.startBackground()
	code, body := e.do("POST", "/api/v1/products/crafter/releases/check", e.user, nil)
	if code != 202 {
		t.Fatalf("%d %s", code, body)
	}
	// The ping makes the watcher look at the registry.
	waitFor(t, "a look at the description", func() bool {
		return reg.Count(http.MethodHead, "/crafter/deploy-config/manifests/latest") > 0
	})
	// A publisher may not ping (TestPublisherTokenReportsOnly), nor may
	// an agent.
	if code, body = e.do("POST", "/api/v1/products/crafter/releases/check", e.publisher, nil); code != 403 {
		t.Fatalf("publisher: %d %s", code, body)
	}
	if code, body = e.do("POST", "/api/v1/products/crafter/releases/check", e.agent, nil); code != 403 {
		t.Fatalf("agent: %d %s", code, body)
	}
}
