package server

import (
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	rt "github.com/alekzonder/onedeploy/internal/registry/registrytest"
	"github.com/alekzonder/onedeploy/internal/release"
	"github.com/alekzonder/onedeploy/internal/spec"
	"github.com/alekzonder/onedeploy/internal/store"
)

const nextPath = "/api/v1/products/crafter/releases/next"

// setEnv is a server whose crafter reads its set from a fake registry.
type setEnv struct {
	*env
	reg           *rt.Registry
	desc, api, wb string // the refs of the description, api and web
}

func newSetEnv(t *testing.T) *setEnv {
	t.Helper()
	reg := rt.New(t, "crafter/deploy-config")
	return &setEnv{env: newEnvWith(t, registryConfig(reg)), reg: reg,
		desc: reg.RefOf("crafter/deploy-config"), api: reg.RefOf("crafter/api"), wb: reg.RefOf("crafter/web")}
}

// image publishes version v of repo under latest and under v.
func (e *setEnv) image(repo, v string, files ...rt.File) {
	d := e.reg.PushLabelled(repo, "latest", map[string]string{"org.opencontainers.image.version": v}, files...)
	e.reg.TagAs(repo, v, d)
}

// description publishes version v of the description: api and web follow
// their images in testing.
func (e *setEnv) description(v string) {
	e.image("crafter/deploy-config", v, rt.File{Name: ".onedeploy.yaml", Body: e.specText()})
}

func (e *setEnv) specText() []byte {
	return fmt.Appendf(nil, "product: crafter\ndefaults: {module: docker}\nservices:\n"+
		"  api: {artifact: {ref: %s}, environments: {testing: {}}}\n  web: {artifact: {ref: %s}, environments: {testing: {}}}\n", e.api, e.wb)
}

// spec is the product file of the description.
func (e *setEnv) spec() *spec.File {
	e.t.Helper()
	f, err := spec.Parse(e.specText())
	if err != nil {
		e.t.Fatal(err)
	}
	return f
}

// next asks for the next release of crafter; query is "" or "?…".
func (e *setEnv) next(query string) api.NextRelease {
	e.t.Helper()
	code, body := e.do("GET", nextPath+query, e.user, nil)
	if code != 200 {
		e.t.Fatalf("next: %d %s", code, body)
	}
	var n api.NextRelease
	decode(e.t, body, &n)
	return n
}

// create asks for a release of the next set.
func (e *setEnv) create(body any) (int, []byte) {
	e.t.Helper()
	return e.do("POST", nextPath, e.user, body)
}

func (e *setEnv) key(desc, apiV, webV string) string {
	return "description=" + desc + "\n" + e.api + "=" + apiV + "\n" + e.wb + "=" + webV
}

func TestNextRelease(t *testing.T) {
	e := newSetEnv(t)
	e.description("4")
	e.image("crafter/api", "15")
	e.image("crafter/web", "32")
	n := e.next("")
	if n.Product != "crafter" || n.Mode != "approve" || n.State != "ready" || n.Held != "report" ||
		!strings.HasPrefix(n.Line, "waiting for the report of the build until ") || n.Key != e.key("4", "15", "32") ||
		n.Last != 0 || !n.New || n.Looked == nil || n.RegistryError != "" {
		t.Fatalf("next %+v", n)
	}
	want := []api.NextImage{
		{Ref: e.api, Registry: &api.ReleaseImage{Ref: e.api, Version: "15"}, New: true},
		{Ref: e.wb, Registry: &api.ReleaseImage{Ref: e.wb, Version: "32"}, New: true},
		{Ref: e.desc, Description: true, Registry: &api.ReleaseImage{Ref: e.desc, Version: "4"}, New: true},
	}
	if !reflect.DeepEqual(n.Images, want) {
		t.Errorf("images %+v", n.Images)
	}
	entries, _ := e.st.AuditEntries("crafter", "", 0)
	if len(entries) != 0 {
		t.Errorf("audited: %+v", entries)
	}
}

// TestNextPairsTheLastRelease: the images are paired with the last
// release, whoever made it; after a release of the set nothing is new.
func TestNextPairsTheLastRelease(t *testing.T) {
	e := newSetEnv(t)
	e.description("4")
	e.image("crafter/api", "15")
	e.image("crafter/web", "32")
	e.next("")
	// The last release, pushed, has api 14.
	last := &release.Release{Format: release.Format, Product: "crafter", Created: time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC),
		Description: &release.Description{Ref: e.desc, Version: "4", Revision: "77aa001"},
		Spec:        e.spec(),
		Artifacts:   map[string]release.Artifact{e.api: {Version: "14", Revision: "a1b2c3d"}, e.wb: {Version: "32"}}}
	doc, err := last.YAML()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.st.AddRelease(last, doc, store.MadeByPush, "alice"); err != nil {
		t.Fatal(err)
	}
	n := e.next("?remembered=true")
	want := []api.NextImage{
		{Ref: e.api, Release: &api.ReleaseImage{Ref: e.api, Version: "14", Revision: "a1b2c3d"}, Registry: &api.ReleaseImage{Ref: e.api, Version: "15"}, New: true},
		{Ref: e.wb, Release: &api.ReleaseImage{Ref: e.wb, Version: "32"}, Registry: &api.ReleaseImage{Ref: e.wb, Version: "32"}},
		{Ref: e.desc, Description: true, Release: &api.ReleaseImage{Ref: e.desc, Version: "4", Revision: "77aa001"},
			Registry: &api.ReleaseImage{Ref: e.desc, Version: "4"}},
	}
	if n.State != "ready" || !n.New || n.Last != 1 || !reflect.DeepEqual(n.Images, want) {
		t.Errorf("against release 1: %+v", n)
	}

	if code, body := e.create(nil); code != 201 {
		t.Fatalf("create: %d %s", code, body)
	}
	if n = e.next("?remembered=true"); n.State != "nothing-new" || n.Line != "nothing new" || n.Last != 2 || n.New || n.Held != "" {
		t.Errorf("after the release: %+v", n)
	}
	for _, im := range n.Images {
		if im.New || im.Release == nil || im.Release.Version != im.Registry.Version {
			t.Errorf("image after the release: %+v", im)
		}
	}
}

func TestNextRefusals(t *testing.T) {
	e := newSetEnv(t)
	code, body := e.do("GET", "/api/v1/products/nosuch/releases/next", e.user, nil)
	if code != 404 {
		t.Errorf("unknown product: %d %s", code, body)
	}
	code, body = e.do("GET", "/api/v1/products/flat683/releases/next", e.user, nil)
	if got := errorOf(t, body); code != 409 || got.Reason != api.ReasonNoRegistry ||
		got.Error != `product flat683 has no registry section: releases come only by "onedeploy release push"` {
		t.Errorf("no registry: %d %s", code, body)
	}
	if code, body = e.do("GET", nextPath+"?remembered=maybe", e.user, nil); code != 400 {
		t.Errorf("remembered=maybe: %d %s", code, body)
	}
	if k := len(e.reg.Requests()); k != 0 {
		t.Errorf("%d requests to the registry", k)
	}
}

func TestNextRememberedAsksNoRegistry(t *testing.T) {
	e := newSetEnv(t)
	n := e.next("?remembered=true")
	if n.State != "unread" || n.Line != "the registry has not been read yet" || n.Key != "" || n.Looked != nil ||
		n.Images == nil || len(n.Images) != 0 {
		t.Errorf("before a look: %+v", n)
	}
	if k := len(e.reg.Requests()); k != 0 {
		t.Errorf("%d requests before a look", k)
	}
	e.description("4")
	e.image("crafter/api", "15")
	e.image("crafter/web", "32")
	looked := e.next("")
	before := len(e.reg.Requests())
	if n = e.next("?remembered=true"); n.Key != looked.Key || !n.Looked.Equal(*looked.Looked) {
		t.Errorf("remembered %+v, looked %+v", n, looked)
	}
	if k := len(e.reg.Requests()); k != before {
		t.Errorf("%d requests for a remembered answer", k-before)
	}
}

// TestNextOfAnEmptyRegistryIsNotNew: an image the registry gave no
// version (nothing pushed yet) is not new, and neither is the answer.
func TestNextOfAnEmptyRegistryIsNotNew(t *testing.T) {
	e := newSetEnv(t)
	n := e.next("")
	if n.State != "waiting" || n.New || len(n.Images) == 0 {
		t.Fatalf("an empty registry: %+v", n)
	}
	for _, im := range n.Images {
		if im.New || im.Registry == nil || im.Registry.Version != "" {
			t.Errorf("image %+v of %+v", im, im.Registry)
		}
	}
}

func TestNextShowsTheLastLookWhenTheRegistryFails(t *testing.T) {
	e := newSetEnv(t)
	e.description("4")
	e.image("crafter/api", "15")
	e.image("crafter/web", "32")
	first := e.next("")
	e.reg.Fail(http.StatusInternalServerError)
	time.Sleep(2100 * time.Millisecond) // past the 2 s within which a look is not repeated
	before := len(e.reg.Requests())
	n := e.next("")
	if len(e.reg.Requests()) == before {
		t.Fatal("the registry was not asked")
	}
	if !strings.Contains(n.RegistryError, "500 Internal Server Error") || n.Looked == nil || !n.Looked.Equal(*first.Looked) ||
		n.Key != first.Key || !reflect.DeepEqual(n.Images, first.Images) || n.State != "ready" {
		t.Errorf("next %+v\nfirst %+v", n, first)
	}
}

// TestCreateReleaseRefusesAWaitingSet: before the first look 503, a
// waiting set 422; nothing is stored.
func TestCreateReleaseRefusesAWaitingSet(t *testing.T) {
	e := newSetEnv(t)
	code, body := e.create(nil)
	if got := errorOf(t, body); code != 503 || got.Error != "the registry of crafter has not been read yet" {
		t.Fatalf("before a look: %d %s", code, body)
	}
	e.description("4")
	e.image("crafter/api", "15")
	waiting := e.next("")
	if waiting.State != "waiting" {
		t.Fatalf("without web: %+v", waiting)
	}
	code, body = e.create(struct{}{})
	if got := errorOf(t, body); code != 422 || got.Error != waiting.Line || !strings.HasPrefix(got.Error, "waiting: ") {
		t.Fatalf("waiting: %d %s", code, body)
	}
	if rows, _ := e.st.Releases("crafter", 0); len(rows) != 0 {
		t.Fatalf("a refusal stored %+v", rows)
	}
	if got := e.auditLines(); !slices.Equal(got, []string{
		"alice release.create false the registry of crafter has not been read yet",
		"alice release.create false " + waiting.Line,
	}) {
		t.Errorf("audit %q", got)
	}
}

func TestCreateRelease(t *testing.T) {
	e := newSetEnv(t)
	e.description("4")
	e.image("crafter/api", "15")
	e.image("crafter/web", "32")
	ready := e.next("")
	code, body := e.create(api.CreateRequest{Key: "description=3"})
	if got := errorOf(t, body); code != 409 || got.Reason != api.ReasonSetChanged ||
		got.Error != `the registry changed since it was shown: run "onedeploy release next crafter" again` {
		t.Fatalf("another key: %d %s", code, body)
	}
	if code, body = e.create([]byte(`{"x":1}`)); code != 400 {
		t.Fatalf("a bad body: %d %s", code, body)
	}
	if rows, _ := e.st.Releases("crafter", 0); len(rows) != 0 {
		t.Fatalf("a refusal stored %+v", rows)
	}
	code, body = e.create(api.CreateRequest{Key: ready.Key})
	var made api.CreatedRelease
	decode(t, body, &made)
	if code != 201 || made.Number != 1 || made.Bypassed != strings.TrimPrefix(ready.Line, "waiting for ") {
		t.Fatalf("create: %d %s, shown %q", code, body, ready.Line)
	}
	row, err := e.st.LatestRelease("crafter")
	if err != nil || row.Number != 1 || row.MadeBy != store.MadeByCreate || row.By != "alice" || row.Revision != "" {
		t.Fatalf("stored %+v %v", row, err)
	}
	code, body = e.create(nil)
	if got := errorOf(t, body); code != 409 || got.Reason != api.ReasonNothingNew ||
		got.Error != "nothing new: the registry holds what release 1 of crafter has" {
		t.Fatalf("again: %d %s", code, body)
	}
	code, body = e.do("POST", "/api/v1/products/flat683/releases/next", e.user, nil)
	if got := errorOf(t, body); code != 409 || got.Reason != api.ReasonNoRegistry ||
		got.Error != `product flat683 has no registry section: releases come only by "onedeploy release push"` {
		t.Fatalf("no registry: %d %s", code, body)
	}
	if got := e.auditLines(); !slices.Equal(got, []string{
		`alice release.create false the registry changed since it was shown: run "onedeploy release next crafter" again`,
		`alice release.create false request body: json: unknown field "x"`,
		"alice release.create true release 1 made from the registry, around: " + made.Bypassed,
		"alice release.create false nothing new: the registry holds what release 1 of crafter has",
	}) {
		t.Errorf("audit %q", got)
	}
}

// TestCreateReleaseWithACleanReport: a clean report in force: nothing is
// gone around, and the release carries the report's commit.
func TestCreateReleaseWithACleanReport(t *testing.T) {
	e := newSetEnv(t)
	e.description("4")
	e.image("crafter/api", "15")
	e.image("crafter/web", "32")
	rep := store.BuildReport{Digest: "d1", Received: time.Now().Truncate(time.Second), Revision: "a1b2c3d4e5f6",
		Subject: "fix login", Clean: true, Complete: true}
	if _, err := e.st.RecordBuildReport("crafter", rep, nil); err != nil {
		t.Fatal(err)
	}
	if n := e.next(""); n.Line != "ready: every build of a1b2c3d is done" || n.Held != "" {
		t.Fatalf("next %+v", n)
	}
	code, body := e.create(nil)
	var made api.CreatedRelease
	decode(t, body, &made)
	if code != 201 || made.Number != 1 || made.Bypassed != "" || strings.Contains(string(body), "bypassed") {
		t.Fatalf("create: %d %s", code, body)
	}
	if row, err := e.st.LatestRelease("crafter"); err != nil || row.Revision != rep.Revision || row.Subject != "fix login" {
		t.Fatalf("stored %+v %v", row, err)
	}
	if got := e.auditLines(); !slices.Equal(got, []string{"alice release.create true release 1 made from the registry"}) {
		t.Errorf("audit %q", got)
	}
}

// auditLines are the audit entries of crafter, oldest first:
// "<token> <action> <ok> <detail>".
func (e *setEnv) auditLines() []string {
	e.t.Helper()
	entries, err := e.st.AuditEntries("crafter", "", 0)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for _, en := range slices.Backward(entries) {
		out = append(out, fmt.Sprintf("%s %s %v %s", en.Token, en.Action, en.OK, en.Detail))
	}
	return out
}

func TestCreateTriggersAutomation(t *testing.T) {
	e := newSetEnv(t)
	auto := e.withAutomation()
	e.description("4")
	e.image("crafter/api", "15")
	e.image("crafter/web", "32")
	e.next("")
	if code, body := e.create(nil); code != 201 {
		t.Fatalf("%d %s", code, body)
	}
	if code, body := e.create(nil); code != 409 {
		t.Fatalf("%d %s", code, body)
	}
	if _, triggers := auto.calls(); !slices.Equal(triggers, []string{"crafter/production", "crafter/testing"}) {
		t.Errorf("triggers %q", triggers)
	}
}

func TestPublisherMayNotAskForTheNextRelease(t *testing.T) {
	e := newSetEnv(t)
	for _, method := range []string{"GET", "POST"} {
		if code, body := e.do(method, nextPath, e.publisher, nil); code != 403 {
			t.Errorf("%s: %d %s", method, code, body)
		}
		if code, body := e.do(method, nextPath, e.agent, nil); code != 403 {
			t.Errorf("%s by an agent: %d %s", method, code, body)
		}
	}
	if k := len(e.reg.Requests()); k != 0 {
		t.Errorf("%d requests to the registry", k)
	}
}
