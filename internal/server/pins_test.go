package server

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/alekzonder/onedeploy/internal/api"
)

// fakeAutomation records the calls of the server and answers Preview with
// plan (nil: nothing to change).
type fakeAutomation struct {
	mu       sync.Mutex
	plan     *api.Plan
	preview  *api.AutomationPreview
	err      error    // of Preview
	onPrev   func()   // called at the start of Preview, when set
	order    []string // "preview" and "trigger" as they came
	previews []string
	triggers []string
	rechecks []string
}

func (f *fakeAutomation) Preview(_ context.Context, product, environment string) (*api.Plan, *api.AutomationPreview, error) {
	f.mu.Lock()
	on := f.onPrev
	f.mu.Unlock()
	if on != nil {
		on()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.previews = append(f.previews, product+"/"+environment)
	f.order = append(f.order, "preview")
	if f.err != nil {
		return nil, nil, f.err
	}
	return f.plan, f.preview, nil
}

func (f *fakeAutomation) Trigger(product, environment string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.triggers = append(f.triggers, product+"/"+environment)
	f.order = append(f.order, "trigger")
}

func (f *fakeAutomation) Recheck(product, environment string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rechecks = append(f.rechecks, product+"/"+environment)
}

// rechecked lists the rechecks asked for so far.
func (f *fakeAutomation) rechecked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.rechecks)
}

func (f *fakeAutomation) calls() (previews, triggers []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.previews), slices.Clone(f.triggers)
}

func (e *env) withAutomation() *fakeAutomation {
	a := &fakeAutomation{}
	e.s.SetAutomation(a)
	return a
}

const pinsPath = "/api/v1/products/crafter/environments/testing/pins"

// auditOf lists the audit entries of user tokens on crafter/testing with
// one of the actions, oldest first: "<token> <action> <ok> <detail>".
func (e *env) auditOf(actions ...string) []string {
	e.t.Helper()
	entries, err := e.st.AuditEntries("crafter", "testing", 0)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for _, a := range slices.Backward(entries) {
		if a.TokenKind == "user" && slices.Contains(actions, a.Action) {
			out = append(out, fmt.Sprintf("%s %s %v %s", a.Token, a.Action, a.OK, a.Detail))
		}
	}
	return out
}

func TestPinEndpoints(t *testing.T) {
	e := newEnv(t)
	auto := e.withAutomation()
	code, body := e.do("PUT", pinsPath+"/web", e.user, api.PinRequest{Version: "12"})
	var pin api.Pin
	decode(t, body, &pin)
	if code != 200 || pin.Service != "web" || pin.Version != "12" || pin.By != "alice" || pin.Created.IsZero() {
		t.Fatalf("put: %d %s", code, body)
	}
	if code, body = e.do("PUT", pinsPath+"/api", e.user, api.PinRequest{Version: "3"}); code != 200 {
		t.Fatalf("put api: %d %s", code, body)
	}
	if code, body = e.do("PUT", pinsPath+"/web", e.user, api.PinRequest{Version: "13"}); code != 200 {
		t.Fatalf("replace: %d %s", code, body)
	}
	code, body = e.do("GET", pinsPath, e.user, nil)
	var list []api.Pin
	decode(t, body, &list)
	if code != 200 || len(list) != 2 || list[0].Service != "api" || list[0].Version != "3" ||
		list[1].Service != "web" || list[1].Version != "13" || list[1].By != "alice" {
		t.Fatalf("list: %d %s", code, body)
	}

	code, body = e.do("DELETE", pinsPath+"/web", e.user, nil)
	var removed api.UnpinResult
	decode(t, body, &removed)
	if code != 200 || !removed.Removed {
		t.Errorf("delete: %d %s", code, body)
	}
	code, body = e.do("DELETE", pinsPath+"/web", e.user, nil)
	removed = api.UnpinResult{Removed: true}
	decode(t, body, &removed)
	if code != 200 || removed.Removed {
		t.Errorf("delete again: %d %s", code, body)
	}
	if pins, _ := e.st.Pins("crafter", "testing"); len(pins) != 1 || pins["api"] != "3" {
		t.Errorf("pins %v", pins)
	}

	// Every change of a pin triggers automation; a delete that removed
	// nothing does not.
	if _, triggers := auto.calls(); len(triggers) != 4 || triggers[0] != "crafter/testing" {
		t.Errorf("triggers %q", triggers)
	}
	want := []string{
		"alice pin.set true pin web to version 12",
		"alice pin.set true pin api to version 3",
		"alice pin.set true pin web to version 13",
		"alice pin.remove true unpin web",
		"alice pin.remove true web was not pinned",
	}
	if got := e.auditOf("pin.set", "pin.remove"); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("audit:\n%s", strings.Join(got, "\n"))
	}
}

func TestPinChecksItsCalls(t *testing.T) {
	e := newEnv(t)
	auto := e.withAutomation()
	bad := []struct {
		name, service string
		body          any
		want          string
	}{
		{"service name", "Web_1", api.PinRequest{Version: "1"}, `service name "Web_1"`},
		{"empty version", "web", api.PinRequest{Version: ""}, "version must not be empty"},
		{"control character", "web", api.PinRequest{Version: "1\n2"}, `version "1\n2" must not contain whitespace or control characters`},
		{"dash", "web", api.PinRequest{Version: "-1"}, `version "-1" must not begin with "-"`},
		{"long version", "web", api.PinRequest{Version: strings.Repeat("1", 129)}, "version is longer than 128 characters"},
		{"unknown field", "web", []byte(`{"version":"1","x":1}`), `unknown field "x"`},
	}
	for _, c := range bad {
		code, body := e.do("PUT", pinsPath+"/"+c.service, e.user, c.body)
		if code != 400 || !strings.Contains(errorOf(t, body).Error, c.want) {
			t.Errorf("%s: %d %s", c.name, code, body)
		}
	}

	for _, tok := range []string{e.publisher, e.agent} {
		if code, _ := e.do("PUT", pinsPath+"/web", tok, api.PinRequest{Version: "1"}); code != 403 {
			t.Errorf("put with a token that is not a user's: %d", code)
		}
		if code, _ := e.do("DELETE", pinsPath+"/web", tok, nil); code != 403 {
			t.Errorf("delete with a token that is not a user's: %d", code)
		}
		if code, _ := e.do("GET", pinsPath, tok, nil); code != 403 {
			t.Errorf("list with a token that is not a user's: %d", code)
		}
	}

	if pins, _ := e.st.Pins("crafter", "testing"); len(pins) != 0 {
		t.Errorf("pins %v", pins)
	}
	if _, triggers := auto.calls(); len(triggers) != 0 {
		t.Errorf("triggers %q", triggers)
	}
	want := []string{
		`alice pin.set false service name "Web_1": must match ^[a-z0-9][a-z0-9-]*$ and be at most 40 characters`,
		"alice pin.set false version must not be empty",
		`alice pin.set false version "1\n2" must not contain whitespace or control characters`,
		`alice pin.set false version "-1" must not begin with "-"`,
		"alice pin.set false version is longer than 128 characters",
		`alice pin.set false request body: json: unknown field "x"`,
	}
	if got := e.auditOf("pin.set", "pin.remove"); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("audit:\n%s", strings.Join(got, "\n"))
	}
}

func TestPinUnknownEnvironment(t *testing.T) {
	e := newEnv(t)
	for _, path := range []string{"/api/v1/products/crafter/environments/nope/pins", "/api/v1/products/nope/environments/testing/pins"} {
		if code, body := e.do("PUT", path+"/web", e.user, api.PinRequest{Version: "1"}); code != 404 ||
			!strings.Contains(errorOf(t, body).Error, "is not configured on this master") {
			t.Errorf("put %s: %d %s", path, code, body)
		}
		if code, _ := e.do("DELETE", path+"/web", e.user, nil); code != 404 {
			t.Errorf("delete %s: %d", path, code)
		}
		if code, _ := e.do("GET", path, e.user, nil); code != 404 {
			t.Errorf("list %s: %d", path, code)
		}
	}
}

func TestStrictPinsCanOnlyBeRemoved(t *testing.T) {
	e := newEnv(t)
	if code, body := e.do("PUT", pinsPath+"/web", e.user, api.PinRequest{Version: "1"}); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	envs := e.s.cfg.Products["crafter"].Environments
	cfg := envs["testing"]
	cfg.RequireDeployConfig = true
	envs["testing"] = cfg
	if code, body := e.do("PUT", pinsPath+"/web", e.user, api.PinRequest{Version: "2"}); code != 409 {
		t.Fatalf("%d %s", code, body)
	}
	if code, body := e.do("DELETE", pinsPath+"/web", e.user, nil); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
}
