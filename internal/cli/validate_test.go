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
