package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const examplesDir = "../../examples/"

func run(args ...string) (code int, out, errb string) {
	var o, e bytes.Buffer
	code = Execute(args, strings.NewReader(""), &o, &e)
	return code, o.String(), e.String()
}

func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestValidateExamples(t *testing.T) {
	files := []string{examplesDir + "onedeploy.yaml", examplesDir + "release.yaml", examplesDir + "state.yaml"}
	code, out, errb := run(append([]string{"validate"}, files...)...)
	if code != 0 || errb != "" {
		t.Fatalf("code=%d err=%q", code, errb)
	}
	want := []string{
		"OK  " + files[0] + "  (spec)",
		"OK  " + files[1] + "  (release)",
		"OK  " + files[2] + "  (state)",
	}
	if got := strings.Split(strings.TrimSpace(out), "\n"); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("out = %q", out)
	}
}

func TestValidateKindFlagOverridesGuess(t *testing.T) {
	code, out, errb := run("validate", "--kind", "spec", examplesDir+"state.yaml")
	if code != 1 || !strings.Contains(out, "FAIL  "+examplesDir+"state.yaml") || !strings.Contains(out, "unknown key") ||
		!strings.Contains(errb, "1 of 1 files failed") {
		t.Errorf("code=%d out=%q err=%q", code, out, errb)
	}
}

func TestValidateReportsFailure(t *testing.T) {
	bad := writeFile(t, "bad.yaml", "product: shop\nservices:\n  web:\n    module: docker\n    colour: red\n")
	code, out, errb := run("validate", examplesDir+"onedeploy.yaml", bad)
	if code != 1 {
		t.Fatalf("code=%d", code)
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) < 3 || lines[0] != "OK  "+examplesDir+"onedeploy.yaml  (spec)" || lines[1] != "FAIL  "+bad {
		t.Fatalf("out = %q", out)
	}
	if !strings.HasPrefix(lines[2], "    ") || !strings.Contains(out, "colour") {
		t.Errorf("the error is not indented or does not name the key: %q", out)
	}
	if errb != "onedeploy: 1 of 2 files failed\n" {
		t.Errorf("err = %q", errb)
	}
}

func TestValidateUnreadableFile(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "nope.yaml")
	code, out, _ := run("validate", missing)
	if code != 1 || !strings.HasPrefix(out, "FAIL  "+missing+"\n    ") || !strings.Contains(out, "no such file") {
		t.Errorf("code=%d out=%q", code, out)
	}
}

func TestValidateUsageErrors(t *testing.T) {
	for _, args := range [][]string{{"validate"}, {"validate", "--kind", "plan", examplesDir + "state.yaml"}} {
		code, out, errb := run(args...)
		if code != 2 || out != "" || !strings.Contains(errb, "Usage:") {
			t.Errorf("%v: code=%d out=%q err=%q", args, code, out, errb)
		}
	}
}

const fakeSpec = `product: shop
services:
  web:
    module: fake
    artifact: { ref: img, version: "1" }
    params: { PARAMS }
    environments:
      prod: {}
`

func TestValidateParamsAgainstModule(t *testing.T) {
	dir := fakeModulesDir(t)
	bad := writeFile(t, "bad.yaml", strings.Replace(fakeSpec, "PARAMS", "bogus: 1", 1))
	code, out, _ := run("validate", "--modules", dir, bad)
	if code != 1 || !strings.Contains(out, "FAIL  "+bad) || !strings.Contains(out, "bogus") ||
		!strings.Contains(out, `environment "prod", service "web"`) {
		t.Errorf("code=%d out=%q", code, out)
	}
	good := writeFile(t, "good.yaml", strings.Replace(fakeSpec, "PARAMS", "sleep_ms: 1", 1))
	code, out, _ = run("validate", "--modules", dir, good)
	if code != 0 || out != "OK  "+good+"  (spec, params checked)\n" {
		t.Errorf("code=%d out=%q", code, out)
	}
	// without --modules the params are not looked at and the line says nothing about them
	code, out, _ = run("validate", bad)
	if code != 0 || out != "OK  "+bad+"  (spec)\n" {
		t.Errorf("code=%d out=%q", code, out)
	}
}

func TestValidateUnknownModule(t *testing.T) {
	dir := fakeModulesDir(t)
	f := writeFile(t, "spec.yaml", strings.Replace(strings.Replace(fakeSpec, "PARAMS", "", 1), "module: fake", "module: nope", 1))
	code, out, _ := run("validate", "--modules", dir, f)
	if code != 1 || !strings.Contains(out, `module "nope" is not installed`) {
		t.Errorf("code=%d out=%q", code, out)
	}
}

func TestValidateReleaseAndStateParams(t *testing.T) {
	dir := fakeModulesDir(t)
	rel := writeFile(t, "release.yaml", `format: 1
product: shop
revision: abc
created: 2026-12-03T10:00:00Z
spec:
  product: shop
  services:
    web:
      module: fake
      environments:
        prod:
          params: { bogus: 1 }
artifacts:
  web: { module: fake, ref: img, version: "1", revision: abc }
`)
	code, out, _ := run("validate", "--modules", dir, rel)
	if code != 1 || !strings.Contains(out, "FAIL  "+rel) || !strings.Contains(out, "bogus") {
		t.Errorf("release: code=%d out=%q", code, out)
	}
	st := writeFile(t, "state.yaml", `format: 1
product: shop
environment: prod
services:
  web:
    module: fake
    artifact: { ref: img, version: "1" }
    params: { bogus: 1 }
`)
	code, out, _ = run("validate", "--modules", dir, st)
	if code != 1 || !strings.Contains(out, `service "web"`) || !strings.Contains(out, "bogus") {
		t.Errorf("state: code=%d out=%q", code, out)
	}
}

func TestValidateKindReleaseWithoutArtifacts(t *testing.T) {
	f := writeFile(t, "r.yaml", "format: 1\nproduct: shop\nrevision: abc\ncreated: 2026-12-03T10:00:00Z\nspec:\n  product: shop\n  services:\n    web: { module: docker }\n")
	code, out, _ := run("validate", f)
	if code != 1 || !strings.Contains(out, "unknown key") {
		t.Errorf("guessed: code=%d out=%q", code, out)
	}
	code, out, _ = run("validate", "--kind", "release", f)
	if code != 0 || out != "OK  "+f+"  (release)\n" {
		t.Errorf("--kind release: code=%d out=%q", code, out)
	}
}

func TestValidateParamsFromDefaultsAndUnscopedServices(t *testing.T) {
	dir := fakeModulesDir(t)
	f := writeFile(t, "d.yaml", `product: shop
defaults:
  module: fake
  params: { bogus: 1 }
services:
  web:
    artifact: { ref: img, version: "1" }
    environments:
      prod: {}
  idle:
    artifact: { ref: img, version: "1" }
`)
	code, out, _ := run("validate", "--modules", dir, f)
	if code != 1 || !strings.Contains(out, `environment "prod", service "web"`) ||
		!strings.Contains(out, `service "idle" (in no environment)`) || strings.Count(out, "bogus") != 2 {
		t.Errorf("code=%d out=%q", code, out)
	}
	// a spec without environments at all is still checked
	g := writeFile(t, "g.yaml", "product: shop\nservices:\n  web:\n    module: fake\n    params: { bogus: 1 }\n")
	code, out, _ = run("validate", "--modules", dir, g)
	if code != 1 || !strings.Contains(out, "bogus") {
		t.Errorf("no environments: code=%d out=%q", code, out)
	}
}

func TestValidateIncompatibleModule(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\necho '{\"protocol\":99,\"name\":\"odd\",\"version\":\"1\"}'\n"
	if err := os.WriteFile(filepath.Join(dir, "onedeploy-odd"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	f := writeFile(t, "s.yaml", "product: shop\nservices:\n  web:\n    module: odd\n    environments:\n      prod: {}\n")
	code, out, _ := run("validate", "--modules", dir, f)
	if code != 1 || !strings.Contains(out, "incompatible protocol") {
		t.Errorf("code=%d out=%q", code, out)
	}
}

func TestValidateDirectoryAsFile(t *testing.T) {
	dir := t.TempDir()
	code, out, _ := run("validate", dir)
	if code != 1 || !strings.HasPrefix(out, "FAIL  "+dir+"\n    ") {
		t.Errorf("code=%d out=%q", code, out)
	}
}

func TestModulesDirDefaults(t *testing.T) {
	none := func(string) string { return "" }
	home := func() (string, error) { return "/home/u", nil }
	if got := modulesDirFor("linux", none, home); got != "/usr/lib/onedeploy/modules" {
		t.Errorf("linux: %s", got)
	}
	if got := modulesDirFor("darwin", none, home); got != "/home/u/.local/lib/onedeploy/modules" {
		t.Errorf("darwin: %s", got)
	}
	env := func(k string) string {
		if k == "ONEDEPLOY_MODULES" {
			return "/opt/mods"
		}
		return ""
	}
	for _, goos := range []string{"linux", "darwin"} {
		if got := modulesDirFor(goos, env, home); got != "/opt/mods" {
			t.Errorf("%s with the variable: %s", goos, got)
		}
	}
}

func TestModulesFlagBeatsVariable(t *testing.T) {
	dir := fakeModulesDir(t)
	t.Setenv("ONEDEPLOY_MODULES", filepath.Join(t.TempDir(), "missing"))
	code, out, errb := run("module", "list", "--modules", dir)
	if code != 0 || !strings.Contains(out, "fake") {
		t.Errorf("flag: code=%d out=%q err=%q", code, out, errb)
	}
	t.Setenv("ONEDEPLOY_MODULES", dir)
	code, out, _ = run("module", "list")
	if code != 0 || !strings.Contains(out, "fake") {
		t.Errorf("variable: code=%d out=%q", code, out)
	}
}

// M10: the kind is guessed from the top-level keys only; a document that
// is not YAML at all is of no kind.
func TestValidateGuessesFromTopLevelKeysOnly(t *testing.T) {
	st := writeFile(t, "state.yaml", "format: 1\nproduct: shop\nenvironment: prod\nservices:\n  web: {module: docker, module: x}\n")
	code, out, _ := run("validate", st)
	if code != 1 || strings.Contains(out, ".onedeploy.yaml") || !strings.Contains(out, "state:") {
		t.Errorf("state with a duplicate key: code=%d out=%q", code, out)
	}
	broken := writeFile(t, "broken.yaml", "format: 1\nservices: [\n")
	code, out, _ = run("validate", broken)
	if code != 1 || !strings.Contains(out, "the kind of the document is unknown: yaml: ") || strings.Contains(out, ".onedeploy.yaml") {
		t.Errorf("not YAML: code=%d out=%q", code, out)
	}
}

// I6: a release from which a state cannot be derived is refused.
func TestValidateRefusesAReleaseWithoutTheArtifactOfABuild(t *testing.T) {
	data, err := os.ReadFile(examplesDir + "release.yaml")
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	rel := writeFile(t, "release.yaml", text[:strings.LastIndex(text, "  probe:")])
	code, out, _ := run("validate", rel)
	if code != 1 || !strings.Contains(out, `service probe: the release has no artifact of build "probe"`) {
		t.Errorf("code=%d out=%q", code, out)
	}
}
