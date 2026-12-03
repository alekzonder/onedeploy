package server

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	rt "github.com/alekzonder/onedeploy/internal/registry/registrytest"
	"github.com/alekzonder/onedeploy/internal/server/config"
	"github.com/alekzonder/onedeploy/internal/store"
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
	code, body = e.do("POST", "/api/v1/products/crafter/releases", e.publisher, doc)
	res = api.PushResult{}
	decode(t, body, &res)
	if code != 200 || res.Number != 1 || res.Added {
		t.Fatalf("same push: %d %s", code, body)
	}

	code, body = e.do("GET", "/api/v1/products/crafter/releases?limit=10", e.user, nil)
	var list []api.Release
	decode(t, body, &list)
	if code != 200 || len(list) != 1 || list[0].Number != 1 || list[0].Status != store.ReleaseAccepted ||
		list[0].Subject != "a" || list[0].Document != "" {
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

func TestPushReleaseRejected(t *testing.T) {
	e := newEnv(t)
	doc := exampleRelease(t, "flat683", "a") // usable, but of another product
	code, body := e.do("POST", "/api/v1/products/crafter/releases", e.user, doc)
	if code != 422 {
		t.Fatalf("%d %s", code, body)
	}
	answer := errorOf(t, body)
	if answer.Number != 1 || !strings.Contains(answer.Error, "flat683") {
		t.Fatalf("answer: %+v", answer)
	}
	row, err := e.st.Release("crafter", 1)
	if err != nil || row == nil || row.Status != store.ReleaseRejected || row.Reason != answer.Error || !bytes.Equal(row.Doc, doc) {
		t.Fatalf("stored: %+v %v", row, err)
	}
	if code, body = e.do("GET", "/api/v1/products/crafter/releases/latest", e.user, nil); code != 404 {
		t.Fatalf("latest: %d %s", code, body)
	}
	code, body = e.do("POST", "/api/v1/products/crafter/releases", e.user, []byte("format: 2\n"))
	if code != 422 || errorOf(t, body).Number != 2 {
		t.Fatalf("garbage: %d %s", code, body)
	}
	// The same rejected document again is the same release, as for an
	// accepted one; another one is a new number.
	for range 2 {
		code, body = e.do("POST", "/api/v1/products/crafter/releases", e.user, doc)
		if code != 422 || errorOf(t, body).Number != 1 {
			t.Fatalf("again: %d %s", code, body)
		}
	}
	code, body = e.do("POST", "/api/v1/products/crafter/releases", e.user, []byte("garbage\n"))
	if got := errorOf(t, body); code != 422 || got.Number != 3 || got.Error != "release: line 1: wrong kind of value: a mapping is expected" {
		t.Fatalf("garbage: %d %+v", code, got)
	}
	if list, _ := e.st.Releases("crafter", 0); len(list) != 3 {
		t.Errorf("stored %d releases", len(list))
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

// releaseConfig is the test configuration with crafter's releases taken
// from the fake registry.
func releaseConfig(reg *rt.Registry) *config.Config {
	cfg := testConfig()
	p := cfg.Products["crafter"]
	p.Release = config.Release{Ref: reg.Ref(), Interval: time.Hour}
	cfg.Products["crafter"] = p
	return cfg
}

func TestPingRoute(t *testing.T) {
	reg := rt.New(t, "crafter/onedeploy-release")
	e := newEnvWith(t, releaseConfig(reg))
	code, body := e.do("POST", "/api/v1/products/nosuch/releases/check", e.user, nil)
	if code != 404 || errorOf(t, body).Error != "unknown product nosuch" {
		t.Fatalf("unknown product: %d %s", code, body)
	}
	code, body = e.do("POST", "/api/v1/products/flat683/releases/check", e.user, nil)
	if code != 409 || errorOf(t, body).Error != `product flat683 has no release.ref: releases are taken only by "onedeploy release push"` {
		t.Fatalf("no release.ref: %d %s", code, body)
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
		if code != 202 || !res.Checking || res.Ref != reg.Ref() {
			t.Fatalf("body %q: %d %s", ok, code, body)
		}
	}
	entries, err := e.st.AuditEntries("crafter", "", 1)
	if err != nil || len(entries) != 1 || entries[0].Action != "release.check" || entries[0].Token != "alice" ||
		entries[0].Detail != "check "+reg.Ref()+" now" {
		t.Fatalf("audit %+v %v", entries, err)
	}
}

func TestPublisherMayPing(t *testing.T) {
	reg := rt.New(t, "crafter/onedeploy-release")
	e := newEnvWith(t, releaseConfig(reg))
	reg.PushRelease("latest", exampleRelease(t, "crafter", "a"))
	e.s.startBackground()
	code, body := e.do("POST", "/api/v1/products/crafter/releases/check", e.publisher, nil)
	if code != 202 {
		t.Fatalf("%d %s", code, body)
	}
	waitFor(t, "the release from the registry", func() bool {
		row, _ := e.st.LatestRelease("crafter")
		return row != nil
	})
	// The publisher of crafter may not ping another product.
	if code, body = e.do("POST", "/api/v1/products/flat683/releases/check", e.publisher, nil); code != 403 {
		t.Fatalf("other product: %d %s", code, body)
	}
	if code, body = e.do("POST", "/api/v1/products/crafter/releases/check", e.agent, nil); code != 403 {
		t.Fatalf("agent: %d %s", code, body)
	}
}

func TestRejectedReleaseIsLogged(t *testing.T) {
	reg := rt.New(t, "crafter/onedeploy-release")
	e := newEnvWith(t, releaseConfig(reg))
	reg.PushRelease("latest", []byte("format: 2\n"))
	e.s.startBackground()
	waitFor(t, "the rejected release logged", func() bool {
		return strings.Contains(e.logText(), "level=WARN msg=\"release rejected\" product=crafter number=1")
	})
	// A rejected push is logged the same way.
	e.do("POST", "/api/v1/products/crafter/releases", e.user, []byte("garbage\n"))
	if !strings.Contains(e.logText(), "level=WARN msg=\"release rejected\" product=crafter number=2") {
		t.Errorf("log:\n%s", e.logText())
	}
}
