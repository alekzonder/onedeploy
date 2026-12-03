package server

import (
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/state"
)

const statePath = "/api/v1/products/crafter/environments/testing/state"

func TestStateGet(t *testing.T) {
	e := newEnv(t)
	code, body := e.do("GET", statePath, e.user, nil)
	if code != 404 || errorOf(t, body).Error != "nothing has been applied yet" {
		t.Fatalf("before the first apply: %d %s", code, body)
	}
	e.revision(devState("12"))
	e.revision(devState("14"))
	for _, c := range []struct{ query, version string }{{"", "14"}, {"?revision=1", "12"}} {
		code, body = e.do("GET", statePath+c.query, e.user, nil)
		row, err := e.st.Revision("crafter", "testing", map[string]int{"14": 2, "12": 1}[c.version])
		if err != nil {
			t.Fatal(err)
		}
		want, err := row.State.YAML()
		if err != nil {
			t.Fatal(err)
		}
		if code != 200 || string(body) != string(want) {
			t.Errorf("state%s: %d\n%s\nwant\n%s", c.query, code, body, want)
		}
	}

	if code, body = e.do("POST", "/api/v1/products/crafter/releases", e.user, exampleRelease(t, "crafter", "a")); code != 201 {
		t.Fatalf("push: %d %s", code, body)
	}
	code, body = e.do("GET", statePath+"?release=1", e.user, nil)
	draft, err := state.Parse(body)
	if code != 200 || err != nil || draft.Revision != 0 || draft.Source != "release 1" || len(draft.Services) != 3 {
		t.Errorf("draft: %d %v\n%s", code, err, body)
	}

	cases := []struct {
		query string
		want  int
		msg   string
	}{
		{"?revision=1&release=1", 400, "give revision or release, not both"},
		{"?revision=9", 404, "revision 9 of crafter/testing does not exist"},
		{"?release=9", 404, "release 9 of crafter does not exist"},
		{"?revision=x", 400, `revision "x": must be a number from 1`},
	}
	for _, c := range cases {
		code, body := e.do("GET", statePath+c.query, e.user, nil)
		if code != c.want || errorOf(t, body).Error != c.msg {
			t.Errorf("%s: %d %s", c.query, code, body)
		}
	}
	if code, _ := e.do("GET", "/api/v1/products/crafter/environments/staging/state", e.user, nil); code != 404 {
		t.Errorf("unknown pair: %d", code)
	}
}

func TestStateIsYAML(t *testing.T) {
	e := newEnv(t)
	e.revision(devState("12"))
	req := e.ts.URL + statePath
	resp, err := e.ts.Client().Do(mustRequest(t, req, e.user))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "application/yaml" {
		t.Errorf("content type %q", ct)
	}
}

const twoServicesState = `format: 1
product: crafter
environment: testing
services:
  dev:
    module: docker
    artifact: { ref: registry.example/crafter/dev, version: "%s" }
  probe:
    module: docker
    artifact: { ref: registry.example/crafter/probe, version: "3", revision: 77d0e1a9b8c7 }
`

func TestRevisionsChangesAndServiceFilter(t *testing.T) {
	e := newEnv(t)
	e.revision(strings.Replace(twoServicesState, "%s", "12", 1))
	e.revision(strings.Replace(twoServicesState, "%s", "14", 1))
	e.revision(devState("14"))
	depl := &api.Deployment{PlanID: 1, Product: "crafter", Environment: "testing", Status: "applied",
		Stage: "release", Revision: 4, Started: e.clock.Now(), By: "alice"}
	if _, err := e.st.AddDeployment(depl); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.AddRevision(mustState(t, devState("15")), "release 7", "bob", depl.ID); err != nil {
		t.Fatal(err)
	}

	code, body := e.do("GET", "/api/v1/products/crafter/environments/testing/revisions", e.user, nil)
	var list []api.Revision
	decode(t, body, &list)
	if code != 200 || len(list) != 4 {
		t.Fatalf("%d %s", code, body)
	}
	want := [][]string{
		{"~ dev  14 -> 15"},
		{"~ dev  where", "- probe  3"},
		{"~ dev  12 -> 14"},
		{"+ dev  12", "+ probe  3 (77d0e1a)"},
	}
	for i, r := range list {
		if r.Number != 4-i || !slices.Equal(r.Changes, want[i]) {
			t.Errorf("revision %d: %+v, want changes %q", 4-i, r, want[i])
		}
	}
	if top := list[0]; top.Source != "release 7" || top.By != "bob" || top.DeploymentID != depl.ID ||
		top.DeploymentStatus != "applied" || top.Created.IsZero() {
		t.Errorf("top %+v", top)
	}

	code, body = e.do("GET", "/api/v1/products/crafter/environments/testing/revisions?service=probe", e.user, nil)
	list = nil
	decode(t, body, &list)
	if code != 200 || len(list) != 2 || list[0].Number != 3 || !slices.Equal(list[0].Changes, []string{"- probe  3"}) ||
		list[1].Number != 1 || !slices.Equal(list[1].Changes, []string{"+ probe  3 (77d0e1a)"}) {
		t.Errorf("service=probe: %d %s", code, body)
	}
	code, body = e.do("GET", "/api/v1/products/crafter/environments/testing/revisions?limit=1", e.user, nil)
	list = nil
	decode(t, body, &list)
	if code != 200 || len(list) != 1 || list[0].Number != 4 {
		t.Errorf("limit=1: %d %s", code, body)
	}
	if code, _ = e.do("GET", "/api/v1/products/crafter/environments/testing/revisions?limit=-1", e.user, nil); code != 400 {
		t.Errorf("limit=-1: %d", code)
	}
}

// draftOf gets the state release 1 gives crafter/testing, with the
// headers of the answer.
func (e *env) draftOf() (*state.State, http.Header) {
	e.t.Helper()
	resp, err := e.ts.Client().Do(mustRequest(e.t, e.ts.URL+statePath+"?release=1", e.user))
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	draft, err := state.Parse(body)
	if resp.StatusCode != 200 || err != nil {
		e.t.Fatalf("draft: %d %v\n%s", resp.StatusCode, err, body)
	}
	return draft, resp.Header
}

// The state a release gives takes the pins of the environment, as a plan
// from the release does, and the answer says which: the pinned versions
// and the release's own, in two headers.
func TestStateFromAReleaseSaysWhichPins(t *testing.T) {
	e := newEnv(t)
	if code, body := e.do("POST", "/api/v1/products/crafter/releases", e.user, exampleRelease(t, "crafter", "a")); code != 201 {
		t.Fatalf("push: %d %s", code, body)
	}
	draft, h := e.draftOf()
	own := draft.Services["dev"].Artifact.Version
	if _, ok := h[api.PinnedHeader]; ok || h.Get(api.ReleaseVersionsHeader) != "" {
		t.Errorf("headers without pins: %v", h)
	}
	for svc, v := range map[string]string{"dev": "9&9=x", "absent": "3"} {
		if err := e.st.SetPin("crafter", "testing", svc, v, "alice"); err != nil {
			t.Fatal(err)
		}
	}
	draft, h = e.draftOf()
	if draft.Services["dev"].Artifact.Version != "9&9=x" {
		t.Errorf("draft with a pin: %+v", draft.Services["dev"])
	}
	pinned, err := url.ParseQuery(h.Get(api.PinnedHeader))
	if err != nil || len(pinned) != 1 || pinned.Get("dev") != "9&9=x" {
		t.Errorf("%s: %q (%v)", api.PinnedHeader, h.Get(api.PinnedHeader), err)
	}
	versions, err := url.ParseQuery(h.Get(api.ReleaseVersionsHeader))
	if err != nil || len(versions) != 1 || versions.Get("dev") != own {
		t.Errorf("%s: %q (%v), want dev=%s", api.ReleaseVersionsHeader, h.Get(api.ReleaseVersionsHeader), err, own)
	}
}

func mustRequest(t *testing.T, url, token string) *http.Request {
	t.Helper()
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return req
}
