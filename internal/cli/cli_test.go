package cli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alekzonder/onedeploy/internal/testmods"
)

// fakeModules is the directory of the fake module, built on first use; it
// lives below a temporary directory that TestMain removes.
var fakeModules string

func TestMain(m *testing.M) {
	code := m.Run()
	if fakeModules != "" {
		if err := os.RemoveAll(filepath.Dir(fakeModules)); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	}
	os.Exit(code)
}

func fakeModulesDir(t *testing.T) string {
	t.Helper()
	dir, err := testmods.BuildFake()
	if err != nil {
		t.Fatal(err)
	}
	fakeModules = dir
	return dir
}

func TestVersionCommand(t *testing.T) {
	var out, errb bytes.Buffer
	code := Execute([]string{"version"}, strings.NewReader(""), &out, &errb)
	if code != 0 || out.String() != "onedeploy dev\nmodule protocol 1\n" || errb.Len() != 0 {
		t.Errorf("code=%d out=%q err=%q", code, out.String(), errb.String())
	}
}

func TestUnknownCommandIsUsageError(t *testing.T) {
	var out, errb bytes.Buffer
	code := Execute([]string{"nope"}, strings.NewReader(""), &out, &errb)
	if code != 2 || !strings.Contains(errb.String(), "unknown command") || !strings.Contains(errb.String(), "Usage:") {
		t.Errorf("code=%d err=%q", code, errb.String())
	}
	if out.Len() != 0 {
		t.Errorf("stdout=%q", out.String())
	}
}

func TestModuleListCommand(t *testing.T) {
	dir := fakeModulesDir(t)
	var out, errb bytes.Buffer
	code := Execute([]string{"module", "list", "--modules", dir}, strings.NewReader(""), &out, &errb)
	if code != 0 || errb.Len() != 0 {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 || strings.Fields(lines[0])[0] != "NAME" ||
		strings.Join(strings.Fields(lines[1]), " ") != "fake 0.0.1 1 a module for tests" {
		t.Errorf("out = %q", out.String())
	}
}

func TestModuleListBrokenModuleFails(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "onedeploy-bad"), []byte("#!/bin/sh\necho nope\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	code := Execute([]string{"module", "list", "--modules", dir}, strings.NewReader(""), &out, &errb)
	if code != 1 || !strings.Contains(errb.String(), "onedeploy-bad") {
		t.Errorf("code=%d err=%q", code, errb.String())
	}
}

func TestPlainErrorAfterStartExitsOne(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "missing")
	var out, errb bytes.Buffer
	code := Execute([]string{"module", "list", "--modules", dir}, strings.NewReader(""), &out, &errb)
	if code != 1 || !strings.Contains(errb.String(), dir) || strings.Contains(errb.String(), "Usage:") {
		t.Errorf("code=%d err=%q", code, errb.String())
	}
}
