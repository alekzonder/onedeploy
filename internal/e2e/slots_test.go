package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/testmods"
)

// TestE2EVersionsSideBySide: static, a service with keep_versions: 2 on
// the image of web, runs its current version and up to two earlier ones
// in slots of their own on the agents of testing. A release adds a slot
// and leaves the kept ones alone, the slot beyond keep_versions is
// removed, a rollback keeps the version it leaves, a version dropped by
// hand does not come back, and production, whose agent runs a module
// without slots, refuses the plan.
func TestE2EVersionsSideBySide(t *testing.T) {
	noSlots, err := testmods.BuildFakeNoSlots()
	if err != nil {
		t.Fatal(err)
	}
	w := newWorld(t)
	w.agentModules = map[string]string{"c": noSlots}
	w.startAgent("a", "shop/testing")
	w.startAgent("b", "shop/testing")
	w.startAgent("c", "shop/production")
	w.waitFor("three agents online", func() bool {
		ag := w.listAgents()
		return ag["a"].Online && ag["b"].Online && ag["c"].Online
	})
	w.slotsRelease1()
	w.slotsRelease2()
	w.slotsRelease3And4()
	w.slotsRollback()
	w.slotsByHand()
	w.slotsProduction()
}

// slotsReleaseDoc is a release of shop at version n: web and static on
// the image shop/web, static with keep_versions: 2.
func slotsReleaseDoc(n int) string {
	return fmt.Sprintf(`format: 1
product: shop
revision: %s
subject: "release %d"
created: 2026-12-06T10:00:00Z
spec:
  product: shop
  defaults:
    module: fake
  services:
    web:
      artifact: { ref: shop/web }
      environments:
        testing: {}
        production: {}
    static:
      artifact: { ref: shop/web }
      keep_versions: 2
      environments:
        testing: {}
        production: {}
artifacts:
  shop/web: { version: "%d" }
`, commit(n), n, n)
}

// slotsPlanRelease pushes release n and returns the text of its plan on
// testing.
func (w *world) slotsPlanRelease(n int) string {
	w.t.Helper()
	mustContain(w.t, fmt.Sprintf("push %d", n), w.push(slotsReleaseDoc(n)), fmt.Sprintf("release %d of shop accepted", n))
	return w.ok("plan", "shop", "testing", "--release", "latest")
}

// applySynced applies the plan in out and waits until testing is synced
// at the revision with the source.
func (w *world) applySynced(what, out string, revision int, source string) {
	w.t.Helper()
	if code, aout := w.apply(out); code != 0 {
		w.t.Fatalf("apply %s: %d\n%s", what, code, aout)
	}
	w.waitStatus(fmt.Sprintf("revision %d (%s)  SYNCED", revision, source))
}

// wantActions fails unless the actions of the plan are, on every agent of
// testing, lines beginning with each of want, in any order.
func wantActions(t *testing.T, what, plan string, want ...string) {
	t.Helper()
	got := actionLines(plan)
	if len(got) != 2*len(want) {
		t.Errorf("%s has %d actions, want %d:\n%s", what, len(got), 2*len(want), plan)
	}
	for _, p := range want {
		n := 0
		for _, l := range got {
			if l == p || strings.HasPrefix(l, p+" ") {
				n++
			}
		}
		if n != 2 {
			t.Errorf("%s has %d actions %q, want one on a and one on b:\n%s", what, n, p, plan)
		}
	}
}

// unitPath is a path of a unit's on an agent of testing: its directory,
// "" added; its record, ".json"; its secrets, ".secrets".
func (w *world) unitPath(agent, unit, suffix string) string {
	return filepath.Join(w.dir, "agents", agent, "state", "services", "shop", "testing", unit+suffix)
}

// callsOf counts the lines of the fake module's calls file of a unit of
// agent a that equal line.
func (w *world) callsOf(agent, unit, line string) int {
	w.t.Helper()
	data, err := os.ReadFile(filepath.Join(w.unitPath(agent, unit, ""), "calls"))
	if err != nil {
		w.t.Fatal(err)
	}
	n := 0
	for _, l := range strings.Split(string(data), "\n") {
		if l == line {
			n++
		}
	}
	return n
}

// slotsRelease1: the first release creates static@1 and web on a and b.
func (w *world) slotsRelease1() {
	t := w.t
	plan := w.slotsPlanRelease(1)
	mustContain(t, "plan 1", plan, "plan 1  shop/testing  (release 1)  READY")
	wantActions(t, "plan 1", plan, "+ static@1", "+ web")
	w.applySynced("release 1", plan, 1, "release 1")
	for _, agent := range []string{"a", "b"} {
		if r := w.released(agent, "testing", "static@1"); r == nil || r.Artifact.Version != "1" {
			t.Errorf("static@1 on %s: %+v", agent, r)
		}
	}
	mustContain(t, "status 1", w.ok("status", "shop", "testing"), "static@1")
}

// slotsRelease2: release 2 adds static@2 on every agent before web
// changes anywhere, and leaves static@1 as it was.
func (w *world) slotsRelease2() {
	t := w.t
	plan := w.slotsPlanRelease(2)
	wantActions(t, "plan 2", plan, "+ static@2", "= static@1", "~ web")
	w.applySynced("release 2", plan, 2, "release 2")
	var d api.Deployment
	w.jsonOf(&d, "deployments", "show", "2")
	var steps []string
	for _, s := range d.Steps {
		if s.Stage == "release" {
			steps = append(steps, fmt.Sprintf("%s %s@%s on %s", s.Kind, s.Service, s.Slot, s.Agent))
		}
	}
	want := []string{"release static@2 on a", "release static@2 on b", "release web@ on a", "release web@ on b"}
	if fmt.Sprint(steps) != fmt.Sprint(want) {
		t.Errorf("release steps of deployment 2:\n got %q\nwant %q", steps, want)
	}
	for _, line := range []string{"release static@1 1", "prepare static@1 1"} {
		if n := w.callsOf("a", "static@1", line); n != 1 {
			t.Errorf("static@1 on a has %d calls %q, want 1", n, line)
		}
	}
	mustContain(t, "status 2", w.ok("status", "shop", "testing"), "static@2", "static@1")
}

// slotsRelease3And4: release 4 keeps 3 and 2 and removes static@1 with
// its files.
func (w *world) slotsRelease3And4() {
	t := w.t
	plan := w.slotsPlanRelease(3)
	wantActions(t, "plan 3", plan, "+ static@3", "= static@2", "= static@1", "~ web")
	w.applySynced("release 3", plan, 3, "release 3")
	plan = w.slotsPlanRelease(4)
	wantActions(t, "plan 4", plan, "+ static@4", "= static@3", "= static@2", "- static@1", "~ web")
	w.applySynced("release 4", plan, 4, "release 4")
	for _, agent := range []string{"a", "b"} {
		for _, suffix := range []string{"", ".json", ".secrets"} {
			if _, err := os.Stat(w.unitPath(agent, "static@1", suffix)); !os.IsNotExist(err) {
				t.Errorf("static@1%s on %s is still there: %v", suffix, agent, err)
			}
		}
	}
	mustContain(t, "history 4", w.ok("history", "shop", "testing"),
		"~ static  3 (rev-3) -> 4 (rev-4), kept 3, 2 (was 2, 1)")
}

// slotsRollback: back to the revision of release 3, version 3 is current
// again and the version rolled back from is kept; only web changes.
func (w *world) slotsRollback() {
	t := w.t
	code, out, errs := w.run("", "rollback", "shop", "testing", "--to", "3", "--yes")
	if code != 0 {
		t.Fatalf("rollback: %d\n%s\n%s", code, out, errs)
	}
	mustContain(t, "rollback", out, "plan 5  shop/testing  (rollback to 3, from revision 4)  READY")
	wantActions(t, "rollback", out, "= static@3", "= static@4", "= static@2", "~ web")
	w.waitStatus("revision 5 (rollback to 3)  SYNCED")
	doc := w.ok("state", "get", "shop", "testing")
	if !keptRE("3", "4", "2").MatchString(doc) {
		t.Errorf("state after the rollback, want static at 3 with kept 4, 2:\n%s", doc)
	}
	for _, agent := range []string{"a", "b"} {
		if r := w.released(agent, "testing", "static@4"); r == nil || r.Artifact.Version != "4" {
			t.Errorf("static@4 on %s after the rollback: %+v", agent, r)
		}
		if v := w.versionOn(agent, "web"); v != "3" {
			t.Errorf("web on %s after the rollback: %s", agent, v)
		}
	}
}

// keptRE matches the service static of a state document at version with
// the kept versions, in order.
func keptRE(version string, kept ...string) *regexp.Regexp {
	// Lines indented by four spaces or more stay within the service.
	re := `\n  static:\n(?:    .*\n)*?      version: "` + version + `"\n(?:    .*\n)*?    keep_versions: 2\n    kept:\n`
	for _, k := range kept {
		re += `      - .*version: "` + k + `".*\n`
	}
	return regexp.MustCompile(re + `    [a-z]`)
}

// emptyKeptRE is the list kept of a state document.
var emptyKeptRE = regexp.MustCompile(`(?m)^    kept:\n(      - .*\n)+`)

// slotsByHand: a state with kept: [] removes the kept slots, and the next
// release does not bring them back.
func (w *world) slotsByHand() {
	t := w.t
	doc := w.ok("state", "get", "shop", "testing")
	if !emptyKeptRE.MatchString(doc) {
		t.Fatalf("state get has no kept:\n%s", doc)
	}
	file := w.write("keep-none.yaml", emptyKeptRE.ReplaceAllString(doc, "    kept: []\n"))
	plan := w.ok("plan", "shop", "testing", "-f", file)
	wantActions(t, "plan of kept: []", plan, "- static@4", "- static@2", "= static@3", "= web")
	w.applySynced("kept: []", plan, 6, "manual")

	plan = w.slotsPlanRelease(5)
	wantActions(t, "plan 5", plan, "+ static@5", "= static@3", "~ web")
	for _, gone := range []string{"static@4", "static@2"} {
		if strings.Contains(plan, gone) {
			t.Errorf("plan 5 names %s, removed by hand:\n%s", gone, plan)
		}
	}
	w.applySynced("release 5", plan, 7, "release 5")
}

// slotsProduction: agent c runs a module without slots; the plan of
// production fails its state check and nothing is released on c: the
// module was asked only to check the artifact of web, the plain service,
// and for its status.
func (w *world) slotsProduction() {
	t := w.t
	code, out, errs := w.run("", "plan", "shop", "production", "--release", "latest")
	if code != 1 {
		t.Errorf("plan of production: %d\n%s\n%s", code, out, errs)
	}
	mustContain(t, "plan of production", out, "FAILED", "state FAILED")
	var plan api.Plan
	w.jsonOf(&plan, "plans", "show", w.planID(out))
	var failed []string
	for _, c := range plan.Checks {
		for _, d := range c.Details {
			if !c.OK {
				failed = append(failed, c.Name+": "+d)
			}
		}
	}
	want := []string{"state: service static: module fake does not run several versions of a service (keep_versions)"}
	if plan.Status != "failed" || fmt.Sprint(failed) != fmt.Sprint(want) {
		t.Errorf("plan of production: %s, failed checks %q, want %q", plan.Status, failed, want)
	}
	dir := filepath.Join(w.dir, "agents", "c", "state", "services", "shop", "production")
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "web" {
			t.Errorf("agent c has %s", e.Name())
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "web", "calls"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if l != "" && l != "check web 5" && l != "status web 5" {
			t.Errorf("the module of c was called for more than a check and a status: %q", l)
		}
	}
	if r := w.released("c", "production", "web"); r != nil {
		t.Errorf("web was released on c: %+v", r)
	}
}
