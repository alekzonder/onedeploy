// Package testmods builds module executables for tests: the bundled modules
// and a fake one that misbehaves on request, and the test registry. It is
// only imported from _test files.
package testmods

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
)

var (
	mu       sync.Mutex
	tmpDir   string
	fakeOnce sync.Once
	fakeDir  string
	fakeErr  error

	noSlotsOnce sync.Once
	noSlotsDir  string
	noSlotsErr  error
)

func root() string {
	_, self, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(self), "..", "..")
}

// workDir is a directory below the system temp directory for the whole
// test binary; Cleanup removes it.
func workDir() (string, error) {
	mu.Lock()
	defer mu.Unlock()
	if tmpDir == "" {
		d, err := os.MkdirTemp("", "onedeploy-testmods")
		if err != nil {
			return "", err
		}
		tmpDir = d
	}
	return tmpDir, nil
}

func build(dir, name, pkg string) error {
	cmd := exec.Command("go", "build", "-o", filepath.Join(dir, "onedeploy-"+name), pkg)
	cmd.Dir = root()
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("build module %s: %w\n%s", name, err, out)
	}
	return nil
}

// Build compiles the named bundled modules (cmd/onedeploy-<name>) into a
// temporary directory and returns it. The directory lives until Cleanup.
func Build(names ...string) (string, error) {
	base, err := workDir()
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(base, "bundled")
	if err != nil {
		return "", err
	}
	for _, name := range names {
		if err := build(dir, name, "./cmd/onedeploy-"+name); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// BuildFake compiles the fake module as onedeploy-fake and returns its
// directory. It builds once per test binary. See fakemod for what it does.
func BuildFake() (string, error) {
	fakeOnce.Do(func() {
		base, err := workDir()
		if err != nil {
			fakeErr = err
			return
		}
		dir := filepath.Join(base, "fake")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			fakeErr = err
			return
		}
		if err := build(dir, "fake", "./internal/testmods/fakemod"); err != nil {
			fakeErr = err
			return
		}
		fakeDir = dir
	})
	return fakeDir, fakeErr
}

// BuildFakeNoSlots compiles the fake module as onedeploy-fake like
// BuildFake, but its describe has no slots: it does not run several versions
// of a service. It builds once per test binary, into a directory of its own.
func BuildFakeNoSlots() (string, error) {
	noSlotsOnce.Do(func() {
		base, err := workDir()
		if err != nil {
			noSlotsErr = err
			return
		}
		dir := filepath.Join(base, "fake-no-slots")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			noSlotsErr = err
			return
		}
		cmd := exec.Command("go", "build", "-ldflags", "-X main.slots=false",
			"-o", filepath.Join(dir, "onedeploy-fake"), "./internal/testmods/fakemod")
		cmd.Dir = root()
		if out, err := cmd.CombinedOutput(); err != nil {
			noSlotsErr = fmt.Errorf("build module fake without slots: %w\n%s", err, out)
			return
		}
		noSlotsDir = dir
	})
	return noSlotsDir, noSlotsErr
}

// RegistryName is the executable of the test registry
// (internal/testmods/registry).
const RegistryName = "onedeploy-test-registry"

// BuildRegistry compiles the test registry, a docker registry on loopback
// for the tests and the demo that run on a real docker, into dir and
// returns the path of the executable. The demo builds the same package
// with go build.
func BuildRegistry(dir string) (string, error) {
	if err := build(dir, "test-registry", "./internal/testmods/registry"); err != nil {
		return "", err
	}
	return filepath.Join(dir, RegistryName), nil
}

// Cleanup removes everything Build and BuildFake wrote. Call it from
// TestMain after m.Run.
func Cleanup() error {
	mu.Lock()
	defer mu.Unlock()
	if tmpDir == "" {
		return nil
	}
	err := os.RemoveAll(tmpDir)
	tmpDir = ""
	return err
}
