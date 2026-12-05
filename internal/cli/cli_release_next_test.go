package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	rt "github.com/alekzonder/onedeploy/internal/registry/registrytest"
	"github.com/alekzonder/onedeploy/internal/release"
	"github.com/alekzonder/onedeploy/internal/server/config"
	"github.com/alekzonder/onedeploy/internal/spec"
	"github.com/alekzonder/onedeploy/internal/state"
	"github.com/alekzonder/onedeploy/internal/store"
	"github.com/alekzonder/onedeploy/pkg/module"
)

// img is an image of the registry: its version and the labels of the build.
type img struct {
	version, revision string
	modified          bool
}

// push publishes the image under latest and under its version.
func (e *cliEnv) push(repo string, i img, files ...rt.File) {
	e.t.Helper()
	labels := map[string]string{"org.opencontainers.image.version": i.version}
	if i.revision != "" {
		labels["org.opencontainers.image.revision"] = i.revision
	}
	if i.modified {
		labels["io.onebuilder.modified"] = "true"
	}
	d := e.reg.PushLabelled(repo, "latest", labels, files...)
	e.reg.TagAs(repo, i.version, d)
}

// specText is the product file whose services api and web follow the images
// crafter/api and the repository webRepo.
func (e *cliEnv) specText(webRepo string) []byte {
	return fmt.Appendf(nil, "product: crafter\ndefaults: {module: docker}\nservices:\n"+
		"  api: {artifact: {ref: %s}, environments: {testing: {}}}\n  web: {artifact: {ref: %s}, environments: {testing: {}}}\n",
		e.reg.RefOf("crafter/api"), e.reg.RefOf(webRepo))
}

// publish makes the registry hold the description and the two images.
func (e *cliEnv) publish(desc, api, web img) {
	e.t.Helper()
	e.push("crafter/deploy-config", desc, rt.File{Name: ".onedeploy.yaml", Body: e.specText("crafter/web")})
	e.push("crafter/api", api)
	e.push("crafter/web", web)
}

// storeRelease stores a release whose images are as given.
func (e *cliEnv) storeRelease(created time.Time, desc, api, web img) {
	e.t.Helper()
	f, err := spec.Parse(e.specText("crafter/web"))
	if err != nil {
		e.t.Fatal(err)
	}
	art := func(i img) release.Artifact {
		return release.Artifact{Version: i.version, Revision: i.revision, Modified: i.modified}
	}
	rel := &release.Release{Format: release.Format, Product: "crafter", Created: created, Spec: f,
		Description: &release.Description{Ref: e.reg.RefOf("crafter/deploy-config"), Version: desc.version, Revision: desc.revision},
		Artifacts:   map[string]release.Artifact{e.reg.RefOf("crafter/api"): art(api), e.reg.RefOf("crafter/web"): art(web)}}
	doc, err := rel.YAML()
	if err != nil {
		e.t.Fatal(err)
	}
	if _, _, err := e.st.AddRelease(rel, doc, store.MadeByPush, "alice"); err != nil {
		e.t.Fatal(err)
	}
}

// cleanReport is a clean report of the build of commit a1b2c3d.
func (e *cliEnv) cleanReport() {
	e.t.Helper()
	rep := store.BuildReport{Digest: "d1", Received: time.Now().Truncate(time.Second), Revision: "a1b2c3d4e5f6",
		Subject: "fix login", Clean: true, Complete: true}
	if _, err := e.st.RecordBuildReport("crafter", rep, nil); err != nil {
		e.t.Fatal(err)
	}
}

// asTerminal makes the input of the commands a terminal until the test ends.
func asTerminal(t *testing.T) {
	t.Helper()
	saved := isTerminal
	t.Cleanup(func() { isTerminal = saved })
	isTerminal = func(io.Reader) bool { return true }
}

func TestCLIReleaseNext(t *testing.T) {
	e := newCLIEnv(t)
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for i := 1; i <= 7; i++ {
		e.storeRelease(base.Add(time.Duration(i)*time.Hour), img{"3", "66bb002", false}, img{"13", "9f8e7d6a", false}, img{fmt.Sprint(20 + i), "9f8e7d6a", false})
	}
	e.storeRelease(base.Add(8*time.Hour), img{"4", "77aa001", false}, img{"14", "9f8e7d6a", false}, img{"31", "9f8e7d6a", false})
	e.publish(img{"4", "77aa001", false}, img{"15", "a1b2c3d4e5f6", true}, img{"32", "a1b2c3d4e5f6", false})
	e.cleanReport()
	code, out, errs := e.exec("", "release", "next", "crafter")
	want := `               RELEASE 8      IN REGISTRY
api            14  9f8e7d6    15  a1b2c3d, modified tree   new
web            31  9f8e7d6    32  a1b2c3d                  new
deploy-config  4   77aa001    4   77aa001

ready: every build of a1b2c3d is done
create it:  onedeploy release create crafter
`
	if code != 0 || errs != "" || out != want {
		t.Errorf("next: %d %q\n%s\nwant\n%s", code, errs, out, want)
	}
}

// TestCLIReleaseNextStates: one look per master (a look is not repeated
// within 2 s), one state each.
func TestCLIReleaseNextStates(t *testing.T) {
	// the web image is missing
	e := newCLIEnv(t)
	e.push("crafter/deploy-config", img{version: "4"}, rt.File{Name: ".onedeploy.yaml", Body: e.specText("crafter/web")})
	e.push("crafter/api", img{version: "15"})
	code, out, _ := e.exec("", "release", "next", "crafter")
	if code != 0 || !strings.Contains(out, "\nwaiting: ") || !strings.HasSuffix(out, "/crafter/web:latest does not exist\n") {
		t.Errorf("waiting: %d\n%s", code, out)
	}

	// ready, but automation would not make it: no report of the build
	e = newCLIEnv(t)
	e.publish(img{version: "4"}, img{version: "15"}, img{version: "32"})
	code, out, _ = e.exec("", "release", "next", "crafter")
	if code != 0 || !strings.Contains(out, "\nwaiting for the report of the build until ") ||
		!strings.HasSuffix(out, "create it anyway:  onedeploy release create crafter\n") {
		t.Errorf("held: %d\n%s", code, out)
	}
	if code, _, _ = e.exec("", "release", "create", "crafter", "--yes"); code != 0 {
		t.Fatal("create")
	}
	code, out, _ = e.exec("", "release", "next", "crafter")
	if code != 0 || !strings.HasSuffix(out, "\n\nnothing new\n") {
		t.Errorf("nothing new: %d\n%s", code, out)
	}

	// a description that cannot be a release
	e = newCLIEnv(t)
	e.publish(img{version: "4"}, img{version: "15"}, img{version: "32"})
	e.push("crafter/deploy-config", img{version: "5"}, rt.File{Name: ".onedeploy.yaml", Body: []byte("product: crafter\nservices: {web: {}}\n")})
	code, out, _ = e.exec("", "release", "next", "crafter")
	if code != 0 || !strings.Contains(out, "\ncannot be made: description: ") || strings.Contains(out, "create it") {
		t.Errorf("unusable: %d\n%s", code, out)
	}
}

func TestCLIReleaseNextSameNames(t *testing.T) {
	e := newCLIEnv(t)
	e.push("crafter/deploy-config", img{version: "4"}, rt.File{Name: ".onedeploy.yaml", Body: e.specText("other/api")})
	e.push("crafter/api", img{version: "15"})
	e.push("other/api", img{version: "7"})
	code, out, _ := e.exec("", "release", "next", "crafter")
	lines := strings.Split(out, "\n")
	if code != 0 || len(lines) < 5 ||
		!strings.HasPrefix(lines[1], e.reg.RefOf("crafter/api")+" ") || !strings.HasPrefix(lines[2], e.reg.RefOf("other/api")+" ") ||
		!strings.HasPrefix(lines[3], "deploy-config ") {
		t.Errorf("same names: %d\n%s", code, out)
	}
}

func TestCLIReleaseNextNoReleaseYet(t *testing.T) {
	e := newCLIEnv(t)
	e.publish(img{"4", "77aa001", false}, img{"15", "", false}, img{"32", "", false})
	code, out, _ := e.exec("", "release", "next", "crafter")
	lines := strings.Split(out, "\n")
	if code != 0 || len(lines) < 4 || lines[0] != "               NO RELEASE  IN REGISTRY" ||
		lines[1] != "api            -           15            new" ||
		lines[3] != "deploy-config  -           4   77aa001   new" {
		t.Errorf("no release: %d\n%s", code, out)
	}
}

func TestCLIReleaseNextWhenTheRegistryFails(t *testing.T) {
	e := newCLIEnv(t)
	e.publish(img{version: "4"}, img{version: "15"}, img{version: "32"})
	code, out, _ := e.exec("", "release", "next", "crafter", "-o", "json")
	var first api.NextRelease
	if code != 0 || json.Unmarshal([]byte(out), &first) != nil || first.Looked == nil {
		t.Fatalf("first look: %d %s", code, out)
	}
	e.reg.Fail(http.StatusInternalServerError)
	time.Sleep(2100 * time.Millisecond) // past the 2 s within which a look is not repeated
	code, out, errs := e.exec("", "release", "next", "crafter")
	line := ""
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "registry: ") {
			line = l
		}
	}
	if code != 0 || errs != "" || !strings.Contains(line, "500 Internal Server Error") ||
		!strings.HasSuffix(line, "; this is the look of "+timeText(*first.Looked)+" UTC") || !strings.Contains(out, "\napi ") {
		t.Errorf("failing registry: %d %q\n%s", code, errs, out)
	}
}

func TestCLIReleaseNextJSON(t *testing.T) {
	e := newCLIEnv(t)
	e.publish(img{version: "4"}, img{version: "15"}, img{version: "32"})
	code, out, _ := e.exec("", "release", "next", "crafter", "--output", "json")
	var n api.NextRelease
	if code != 0 || json.Unmarshal([]byte(out), &n) != nil || n.Product != "crafter" || n.State != "ready" || len(n.Images) != 3 || !n.New {
		t.Errorf("json: %d %s", code, out)
	}
	if code, _, _ = e.exec("", "release", "next", "crafter", "-o", "xml"); code != 2 {
		t.Errorf("bad output: %d", code)
	}
	if code, _, errs := e.exec("", "release", "next", "nosuch"); code != 1 || !strings.Contains(errs, "unknown product nosuch") {
		t.Errorf("unknown: %d %q", code, errs)
	}
}

func TestCLIReleaseCreate(t *testing.T) {
	e := newCLIEnv(t)
	e.publish(img{"4", "77aa001", false}, img{version: "15"}, img{version: "32"})
	e.cleanReport()
	code, out, errs := e.exec("", "release", "create", "crafter", "--yes")
	if code != 0 || errs != "" || !strings.HasSuffix(out, "\nready: every build of a1b2c3d is done\nrelease 1 of crafter made\n") ||
		strings.Contains(out, "create it") || !strings.HasPrefix(out, "               NO RELEASE  IN REGISTRY\n") {
		t.Errorf("create: %d %q\n%s", code, errs, out)
	}
	code, out, _ = e.exec("", "releases", "crafter")
	f := strings.Fields(out)
	if code != 0 || len(f) < 8 || f[5] != "1" || f[6] != "create" {
		t.Errorf("releases: %d\n%s", code, out)
	}
}

func TestCLIReleaseCreateNeedsATerminal(t *testing.T) {
	e := newCLIEnv(t)
	e.publish(img{version: "4"}, img{version: "15"}, img{version: "32"})
	e.cleanReport()
	code, out, errs := e.exec("y\n", "release", "create", "crafter")
	if code != 2 || errs != "onedeploy: refusing to make a release without --yes: the input is not a terminal\n" || out != "" {
		t.Errorf("no terminal: %d %q %q", code, out, errs)
	}
	if rows, _ := e.st.Releases("crafter", 0); len(rows) != 0 {
		t.Errorf("stored %+v", rows)
	}
	asTerminal(t)
	code, _, errs = e.exec("n\n", "release", "create", "crafter")
	if code != 1 || errs != "Make a release of crafter from these versions? [y/N] onedeploy: no release made\n" {
		t.Errorf("no: %d %q", code, errs)
	}
	if rows, _ := e.st.Releases("crafter", 0); len(rows) != 0 {
		t.Errorf("stored %+v", rows)
	}
	code, out, _ = e.exec("YES\n", "release", "create", "crafter")
	if code != 0 || !strings.HasSuffix(out, "release 1 of crafter made\n") {
		t.Errorf("yes: %d %q", code, out)
	}
}

func TestCLIReleaseCreateRefused(t *testing.T) {
	e := newCLIEnv(t)
	e.publish(img{version: "4"}, img{version: "15"}, img{version: "32"})
	e.cleanReport()
	if code, _, _ := e.exec("", "release", "create", "crafter", "--yes"); code != 0 {
		t.Fatal("create")
	}
	code, out, errs := e.exec("", "release", "create", "crafter", "--yes")
	if code != 1 || errs != "onedeploy: no release made: nothing new\n" || !strings.HasSuffix(out, "\n\nnothing new\n") {
		t.Errorf("nothing new: %d %q\n%s", code, errs, out)
	}
	if rows, _ := e.st.Releases("crafter", 0); len(rows) != 1 {
		t.Errorf("stored %+v", rows)
	}
	code, _, errs = e.exec("", "release", "create", "nosuch", "--yes")
	if code != 1 || !strings.Contains(errs, "unknown product nosuch") {
		t.Errorf("unknown: %d %q", code, errs)
	}
}

// TestCLIReleaseCreateYesRefusesAfterAFailedLook: with --yes the command
// does not make a release of the remembered set when the newest look
// failed; a person who sees the registry line may.
func TestCLIReleaseCreateYesRefusesAfterAFailedLook(t *testing.T) {
	e := newCLIEnv(t)
	e.publish(img{version: "4"}, img{version: "15"}, img{version: "32"})
	e.cleanReport()
	if code, out, _ := e.exec("", "release", "next", "crafter"); code != 0 {
		t.Fatalf("release next: %d\n%s", code, out)
	}
	e.reg.Fail(http.StatusInternalServerError)
	time.Sleep(2100 * time.Millisecond) // past the 2 s within which a look is not repeated
	code, out, errs := e.exec("", "release", "create", "crafter", "--yes")
	if code != 1 || !strings.HasPrefix(errs, "onedeploy: no release made: the newest look at the registry failed: ") ||
		!strings.Contains(errs, "500 Internal Server Error") ||
		!strings.HasSuffix(errs, "; run without --yes to decide from the set of the last look that worked\n") ||
		!strings.Contains(out, "\nregistry: ") || strings.Contains(out, "made") {
		t.Errorf("--yes: %d %q\n%s", code, errs, out)
	}
	if rows, _ := e.st.Releases("crafter", 0); len(rows) != 0 {
		t.Errorf("stored %+v", rows)
	}
	asTerminal(t)
	if code, out, _ = e.exec("y\n", "release", "create", "crafter"); code != 0 || !strings.HasSuffix(out, "release 1 of crafter made\n") {
		t.Errorf("asked: %d\n%s", code, out)
	}
}

func TestCLIReleaseCreateSaysWhatItGoesAround(t *testing.T) {
	e := newCLIEnv(t)
	e.publish(img{version: "4"}, img{version: "15"}, img{version: "32"})
	asTerminal(t)
	code, out, errs := e.exec("y\n", "release", "create", "crafter")
	if code != 0 || errs != "Make a release of crafter from these versions? [y/N] " ||
		!strings.Contains(out, "\nautomation would not make this release: waiting for the report of the build until ") ||
		!strings.HasSuffix(out, "release 1 of crafter made\n") {
		t.Errorf("around: %d %q\n%s", code, errs, out)
	}
}

func TestCLIStatusHint(t *testing.T) {
	e := newCLIEnv(t)
	e.revision(devAt14)
	e.publish(img{version: "4"}, img{version: "15"}, img{version: "32"})
	e.cleanReport()
	hint := "crafter: the registry holds versions and no release is made yet: onedeploy release next crafter\n"
	if code, _, errs := e.exec("", "status"); code != 0 || errs != "" {
		t.Errorf("before a look: %d %q", code, errs)
	}
	e.exec("", "release", "next", "crafter")
	code, out, errs := e.exec("", "status")
	if code != 0 || errs != hint || strings.Contains(out, "registry holds") {
		t.Errorf("status: %d %q\n%s", code, errs, out)
	}
	if _, _, errs = e.exec("", "status", "crafter"); errs != hint {
		t.Errorf("status crafter: %q", errs)
	}
	if _, _, errs = e.exec("", "status", "crafter", "testing"); errs != hint {
		t.Errorf("status crafter testing: %q", errs)
	}
	if code, _, errs = e.exec("", "status", "-o", "json"); code != 0 || errs != "" {
		t.Errorf("json: %d %q", code, errs)
	}
	e.exec("", "release", "create", "crafter", "--yes")
	if _, _, errs = e.exec("", "status"); errs != "" {
		t.Errorf("nothing new: %q", errs)
	}
	e.push("crafter/api", img{version: "16"})
	time.Sleep(2100 * time.Millisecond) // past the 2 s within which a look is not repeated
	e.exec("", "release", "next", "crafter")
	want := "crafter: the registry holds versions newer than release 1: onedeploy release next crafter\n"
	if _, _, errs = e.exec("", "status"); errs != want {
		t.Errorf("newer: %q", errs)
	}
}

// TestCLIStatusHintOfAnEmptyRegistry: a registry that holds no image of
// the product yet gives no hint.
func TestCLIStatusHintOfAnEmptyRegistry(t *testing.T) {
	e := newCLIEnv(t)
	e.revision(devAt14)
	if code, out, _ := e.exec("", "release", "next", "crafter"); code != 0 || !strings.Contains(out, "waiting: ") {
		t.Fatalf("release next: %d\n%s", code, out)
	}
	if code, _, errs := e.exec("", "status"); code != 0 || errs != "" {
		t.Errorf("status: %d %q", code, errs)
	}
}

func TestCLIStatusHintWithoutARegistrySection(t *testing.T) {
	e := newCLIEnvConfig(t, false, func(cfg *config.Config) {
		p := cfg.Products["crafter"]
		p.Registry = config.Registry{}
		cfg.Products["crafter"] = p
	})
	e.revision(devAt14)
	if code, _, errs := e.exec("", "status"); code != 0 || errs != "" {
		t.Errorf("status: %d %q", code, errs)
	}
}

func TestCLIPlanHint(t *testing.T) {
	e := newCLIEnv(t)
	e.publish(img{version: "4"}, img{version: "15"}, img{version: "32"})
	e.cleanReport()
	e.exec("", "release", "next", "crafter")
	hint := "crafter: the registry holds versions and no release is made yet: onedeploy release next crafter\n"
	e.agent("host-a", map[string]string{"role": "web"})
	code, out, errs := e.exec(devAt14, "plan", "crafter", "testing", "-f", "-")
	if code != 0 || errs != hint || !strings.HasPrefix(out, "plan 1 ") {
		t.Errorf("plan: %d %q\n%s", code, errs, out)
	}
	code, _, errs = e.exec(devAt14, "plan", "crafter", "testing", "-f", "-", "-o", "json")
	if code != 0 || errs != "" {
		t.Errorf("json: %d %q", code, errs)
	}
	// nothing to change
	e.revision(devAt14)
	e.report("host-a", map[string]state.Service{"dev": serviceOf(t, devAt14, "dev")})
	e.run.status["host-a/dev"] = module.StatusResponse{Present: true, Converged: true}
	code, out, errs = e.exec("", "plan", "crafter", "testing", "--revision", "1")
	if code != 0 || out != "nothing to change: crafter/testing is at revision 1\n" || errs != hint {
		t.Errorf("nothing to change: %d %q %q", code, out, errs)
	}
}

// TestHintAsksNoRegistry: the hint is built of what the master remembers;
// status and plan never send the master to the registry.
func TestHintAsksNoRegistry(t *testing.T) {
	e := newCLIEnv(t)
	e.revision(devAt14)
	e.publish(img{version: "4"}, img{version: "15"}, img{version: "32"})
	e.exec("", "release", "next", "crafter")
	before := len(e.reg.Requests())
	e.exec("", "status")
	e.exec("", "status", "crafter", "testing")
	e.exec("", "plan", "crafter", "testing", "--revision", "1")
	if k := len(e.reg.Requests()); k != before {
		t.Errorf("%d requests to the registry", k-before)
	}
}
