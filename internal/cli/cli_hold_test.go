package cli

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/state"
)

// cliAutomation answers the master's preview with plan and counts the
// triggers.
type cliAutomation struct {
	mu       sync.Mutex
	plan     *api.Plan
	preview  *api.AutomationPreview
	triggers int
}

func (a *cliAutomation) Preview(context.Context, string, string) (*api.Plan, *api.AutomationPreview, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.plan, a.preview, nil
}

func (a *cliAutomation) Trigger(string, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.triggers++
}

func (a *cliAutomation) Recheck(string, string) { a.Trigger("", "") }

func (a *cliAutomation) set(p *api.Plan) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.plan = p
}

func (a *cliAutomation) setPreview(p *api.Plan, what *api.AutomationPreview) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.plan, a.preview = p, what
}

func (e *cliEnv) held() bool {
	e.t.Helper()
	st, err := e.st.EnvState("crafter", "testing")
	if err != nil {
		e.t.Fatal(err)
	}
	return st.Hold
}

func terminal(t *testing.T) {
	t.Helper()
	saved := isTerminal
	t.Cleanup(func() { isTerminal = saved })
	isTerminal = func(io.Reader) bool { return true }
}

// expect runs a command and checks its exit code, its output and its
// errors exactly.
func (e *cliEnv) expect(stdin string, code int, out, errs string, args ...string) {
	e.t.Helper()
	gotCode, gotOut, gotErrs := e.exec(stdin, args...)
	if gotCode != code || gotOut != out || gotErrs != errs {
		e.t.Errorf("%s: code %d, out %q, err %q; want %d, %q, %q", strings.Join(args, " "), gotCode, gotOut, gotErrs, code, out, errs)
	}
}

// expectHeld checks hold and how often automation was triggered.
func (e *cliEnv) expectHeld(auto *cliAutomation, held bool, triggers int) {
	e.t.Helper()
	auto.mu.Lock()
	n := auto.triggers
	auto.mu.Unlock()
	if e.held() != held || n != triggers {
		e.t.Fatalf("hold %v, triggers %d; want %v, %d", e.held(), n, held, triggers)
	}
}

func TestResumeAsksEvenOnAuto(t *testing.T) {
	e := newCLIEnv(t)
	auto := &cliAutomation{}
	e.srv.SetAutomation(auto)
	e.expect("", 0, "crafter/testing is on hold (by alice: db migration)\n", "", "hold", "crafter", "testing", "--reason", "db migration")
	e.expect("", 0, "crafter/testing was already on hold (by alice: db migration)\n", "", "hold", "crafter", "testing", "--reason", "other")

	// crafter/testing deploys on its own (auto), and resume still asks.
	e.expect("y\n", 2, "", "onedeploy: resume asks for confirmation: run it in a terminal or pass --yes\n", "resume", "crafter", "testing")
	e.expectHeld(auto, true, 0)

	terminal(t)
	target := serviceOf(t, planTarget, "dev")
	auto.set(&api.Plan{ID: 7, Product: "crafter", Environment: "testing", Source: "release 5", Status: "ready",
		Actions: []api.Action{{Agent: "host-a", Service: "dev", Action: state.Create, To: &target}},
		Checks:  []api.Check{{Name: "state", OK: true}}})
	e.expect("n\n", 1, "plan 7  crafter/testing  (release 5)  READY\n  host-a\n    + dev  12 (4c1a0b2)\n  checks: state ok\n",
		"resume automation of crafter/testing? [y/N] onedeploy: not resumed\n", "resume", "crafter", "testing")
	e.expectHeld(auto, true, 0)

	auto.set(nil)
	e.expect("y\n", 0, "automation would change nothing\nautomation of crafter/testing resumed\n",
		"resume automation of crafter/testing? [y/N] ", "resume", "crafter", "testing")
	e.expectHeld(auto, false, 1)
	e.expect("", 0, "crafter/testing is not on hold: nothing to resume\n", "", "resume", "crafter", "testing")
	e.expect("", 2, "", "onedeploy: environment name \"Testing\": must match ^[a-z0-9][a-z0-9-]*$ and be at most 40 characters\n",
		"hold", "crafter", "Testing")
}

func TestCLIResumeWithYes(t *testing.T) {
	e := newCLIEnv(t)
	auto := &cliAutomation{}
	e.srv.SetAutomation(auto)
	e.expect("", 0, "crafter/testing is on hold (by alice)\n", "", "hold", "crafter", "testing")
	code, out, _ := e.exec("", "status", "crafter", "testing")
	if code != 0 || !strings.HasPrefix(out, "crafter/testing  auto  no revision yet  EMPTY  HOLD (by alice)\n") {
		t.Errorf("status: %d %q", code, out)
	}
	code, out, errs := e.exec("", "resume", "crafter", "testing", "--yes", "-o", "json")
	var res api.ResumeResult
	if code != 0 || json.Unmarshal([]byte(out), &res) != nil || !res.Resumed || res.Hold || errs != "" {
		t.Errorf("--yes: %d %q %q", code, out, errs)
	}
	e.expectHeld(auto, false, 1)

	// With --yes the last line says what automation will do, as the
	// master said after clearing hold; the JSON answer carries it.
	e.expect("", 0, "crafter/testing is on hold (by alice)\n", "", "hold", "crafter", "testing")
	approve := "automation will leave this plan of release 5 ready for a person (deploy: approve)"
	auto.setPreview(&api.Plan{ID: 9}, &api.AutomationPreview{Action: "approve", Text: approve})
	e.expect("", 0, "automation of crafter/testing resumed: "+approve+"\n", "", "resume", "crafter", "testing", "--yes")
	e.expectHeld(auto, false, 2)
	e.expect("", 0, "crafter/testing is on hold (by alice)\n", "", "hold", "crafter", "testing")
	code, out, errs = e.exec("", "resume", "crafter", "testing", "--yes", "-o", "json")
	res = api.ResumeResult{}
	if code != 0 || json.Unmarshal([]byte(out), &res) != nil || res.Automation == nil || res.Automation.Text != approve || res.Plan != nil || errs != "" {
		t.Errorf("--yes -o json: %d %q %q", code, out, errs)
	}
	if code, _, _ = e.exec("", "resume", "crafter"); code != 2 {
		t.Errorf("one argument: %d", code)
	}
}

func TestCLIPins(t *testing.T) {
	e := newCLIEnv(t)
	e.expect("", 0, "pinned dev of crafter/testing to version 12\n", "", "pin", "crafter", "testing", "dev", "12")
	e.expect("", 0, "pinned api of crafter/testing to version 3\n", "", "pin", "crafter", "testing", "api", "3")
	code, out, _ := e.exec("", "pins", "crafter", "testing")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if code != 0 || len(lines) != 3 || strings.Join(strings.Fields(lines[0]), " ") != "SERVICE VERSION BY PINNED" ||
		!strings.HasPrefix(strings.Join(strings.Fields(lines[1]), " "), "api 3 alice ") ||
		!strings.HasPrefix(strings.Join(strings.Fields(lines[2]), " "), "dev 12 alice ") {
		t.Errorf("pins: %d\n%s", code, out)
	}
	code, out, _ = e.exec("", "pins", "crafter", "testing", "-o", "json")
	var list []api.Pin
	if code != 0 || json.Unmarshal([]byte(out), &list) != nil || len(list) != 2 || list[1].Version != "12" {
		t.Errorf("pins json: %d %s", code, out)
	}
	code, out, _ = e.exec("", "pin", "crafter", "testing", "dev", "13", "-o", "json")
	var pin api.Pin
	if code != 0 || json.Unmarshal([]byte(out), &pin) != nil || pin.Service != "dev" || pin.Version != "13" {
		t.Errorf("pin json: %d %s", code, out)
	}
	if code, _, _ = e.exec("", "pin", "crafter", "testing", "dev", "-1"); code != 2 {
		t.Errorf("a version that looks like a flag: %d", code)
	}
	e.expect("", 1, "", "onedeploy: version \"-1\" must not begin with \"-\"\n", "pin", "crafter", "testing", "dev", "--", "-1")
	if code, _, _ = e.exec("", "pin", "crafter", "testing", "Dev", "1"); code != 2 {
		t.Errorf("a bad service name: %d", code)
	}
	e.expect("", 0, "unpinned dev of crafter/testing\n", "", "unpin", "crafter", "testing", "dev")
	e.expect("", 0, "dev of crafter/testing was not pinned\n", "", "unpin", "crafter", "testing", "dev")
	e.expect("", 0, "unpinned api of crafter/testing\n", "", "unpin", "crafter", "testing", "api")
	e.expect("", 0, "no pins\n", "", "pins", "crafter", "testing")
	e.expect("", 1, "", "onedeploy: crafter/nope is not configured on this master\n", "pins", "crafter", "nope")
}

func TestCLIStatusShowsHoldAndPins(t *testing.T) {
	e := newCLIEnv(t)
	e.agent("host-a", map[string]string{"role": "web"})
	e.revision(devAt14)
	e.report("host-a", map[string]state.Service{"dev": serviceOf(t, devAt14, "dev")})
	if code, _, _ := e.exec("", "pin", "crafter", "testing", "dev", "12"); code != 0 {
		t.Fatal("pin")
	}
	if code, _, _ := e.exec("", "hold", "crafter", "testing", "--reason", "db \u202e migration"); code != 0 {
		t.Fatal("hold")
	}
	code, out, _ := e.exec("", "status", "crafter", "testing")
	lines := strings.Split(out, "\n")
	if code != 0 || lines[0] != `crafter/testing  auto  revision 1 (manual)  OUT OF SYNC  HOLD (by alice: db \u202e migration)` ||
		lines[1] != "  automation: off (hold)" ||
		strings.Join(strings.Fields(lines[3]), " ") != "dev 14 (9f8e7d6) 14 (9f8e7d6) 0/0 pinned 12; not converged: 0 of 0 serving" {
		t.Errorf("detail: %d\n%s", code, out)
	}
	noControl(t, "status", out)
	code, out, _ = e.exec("", "status")
	lines = strings.Split(strings.TrimSpace(out), "\n")
	if code != 0 || strings.Join(strings.Fields(lines[2]), " ") != "crafter testing auto 1 manual out of sync, on hold 1/1" {
		t.Errorf("list: %d\n%s", code, out)
	}
}

func TestCLIStateFromAReleaseSaysWhichPins(t *testing.T) {
	e := newCLIEnv(t)
	doc, err := os.ReadFile("../../examples/release.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if code, _, errs := e.exec(string(doc), "release", "push", "-f", "-"); code != 0 {
		t.Fatalf("push: %d %q", code, errs)
	}
	code, plain, errs := e.exec("", "state", "get", "crafter", "testing", "--release", "1")
	if code != 0 || errs != "" {
		t.Fatalf("without pins: %d %q", code, errs)
	}
	e.expect("", 0, "pinned dev of crafter/testing to version 12\n", "", "pin", "crafter", "testing", "dev", "12")
	e.expect("", 0, "pinned zz of crafter/testing to version 1\n", "", "pin", "crafter", "testing", "zz", "1")
	code, out, errs := e.exec("", "state", "get", "crafter", "testing", "--release", "1")
	s, err := state.Parse([]byte(out))
	if code != 0 || err != nil || s.Services["dev"].Artifact.Version != "12" || strings.Contains(out, "pinned") || out == plain {
		t.Errorf("stdout is not the state alone: %d %v\n%s", code, err, out)
	}
	want := "service dev: pinned to version 12 (release 1 has 14)\n" +
		"the state holds the pinned versions; run \"onedeploy unpin crafter testing <service>\" first to get the release's own\n"
	if errs != want {
		t.Errorf("stderr %q\nwant %q", errs, want)
	}
	// The desired revision is not derived from a release: nothing is said.
	e.revision(devAt14)
	if code, _, errs = e.exec("", "state", "get", "crafter", "testing"); code != 0 || errs != "" {
		t.Errorf("revision: %d %q", code, errs)
	}
}

// TestResumeSaysWhatAutomationWillDo: the question shows what the master
// says automation will do, with its plan when there is one to apply, and
// the last line repeats it; a target that failed to deploy shows no plan.
func TestResumeSaysWhatAutomationWillDo(t *testing.T) {
	e := newCLIEnv(t)
	auto := &cliAutomation{}
	e.srv.SetAutomation(auto)
	terminal(t)
	e.expect("", 0, "crafter/testing is on hold (by alice)\n", "", "hold", "crafter", "testing")
	failed := "release 5 failed to deploy here; automation will not apply it again: onedeploy retry crafter testing, or wait for a new release"
	auto.setPreview(nil, &api.AutomationPreview{Action: "failed-before", Text: failed})
	e.expect("n\n", 1, "automation: "+failed+"\n", "resume automation of crafter/testing? [y/N] onedeploy: not resumed\n",
		"resume", "crafter", "testing")
	e.expectHeld(auto, true, 0)
	e.expect("y\n", 0, "automation: "+failed+"\nautomation of crafter/testing resumed: "+failed+"\n",
		"resume automation of crafter/testing? [y/N] ", "resume", "crafter", "testing")
	e.expectHeld(auto, false, 1)

	e.expect("", 0, "crafter/testing is on hold (by alice)\n", "", "hold", "crafter", "testing")
	target := serviceOf(t, planTarget, "dev")
	apply := "automation will apply this plan of release 5 (deploy: auto)"
	auto.setPreview(&api.Plan{Product: "crafter", Environment: "testing", Source: "release 5", Status: "ready",
		Actions: []api.Action{{Agent: "host-a", Service: "dev", Action: state.Create, To: &target}},
		Checks:  []api.Check{{Name: "state", OK: true}}}, &api.AutomationPreview{Action: "apply", Text: apply})
	e.expect("y\n", 0, "plan 0  crafter/testing  (release 5)  READY\n  host-a\n    + dev  12 (4c1a0b2)\n  checks: state ok\n"+
		"automation: "+apply+"\nautomation of crafter/testing resumed: "+apply+"\n",
		"resume automation of crafter/testing? [y/N] ", "resume", "crafter", "testing")
	e.expectHeld(auto, false, 2)
}
