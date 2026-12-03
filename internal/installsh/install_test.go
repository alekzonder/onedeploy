// Package installsh tests install.sh, the installer in the repository root,
// against a local stand-in for GitHub.
package installsh

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// fakeGitHub serves a "latest release" answer and release downloads.
type fakeGitHub struct {
	latest   string            // tag of the latest release
	releases map[string]bool   // versions that exist
	badSum   map[string]string // version -> program whose checksum is wrong

	mu   sync.Mutex
	auth map[string]string // path -> the Authorization header it got
}

var programs = []string{"onedeploy", "onedeploy-docker"}

func asset(program string) string {
	return fmt.Sprintf("%s_%s_%s", program, runtime.GOOS, runtime.GOARCH)
}

// fakeBinary is a shell script that behaves like a program of a release as
// far as the installer cares: it answers "version".
func fakeBinary(program, version string) string {
	return "#!/bin/sh\necho \"" + program + " " + version + " (protocol 1)\"\n"
}

func (g *fakeGitHub) checksums(version string) string {
	out := strings.Repeat("0", 64) + "  onedeploy_plan9_386\n"
	for _, p := range programs {
		sum := sha256.Sum256([]byte(fakeBinary(p, version)))
		if g.badSum[version] == p {
			sum = sha256.Sum256([]byte("something else"))
		}
		out += hex.EncodeToString(sum[:]) + "  " + asset(p) + "\n"
	}
	return out
}

func (g *fakeGitHub) start(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		if g.auth == nil {
			g.auth = map[string]string{}
		}
		g.auth[r.URL.Path] = r.Header.Get("Authorization")
		g.mu.Unlock()
		if r.URL.Path == "/repos/alekzonder/onedeploy/releases/latest" {
			_, _ = fmt.Fprintf(w, "{\n  \"id\": 1,\n  \"tag_name\": %q,\n  \"name\": \"x\"\n}\n", g.latest)
			return
		}
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/download/"), "/")
		if len(parts) != 2 || !g.releases[strings.TrimPrefix(parts[0], "v")] {
			http.NotFound(w, r)
			return
		}
		version := strings.TrimPrefix(parts[0], "v")
		if parts[1] == "checksums.txt" {
			_, _ = w.Write([]byte(g.checksums(version)))
			return
		}
		for _, p := range programs {
			if parts[1] == asset(p) {
				_, _ = w.Write([]byte(fakeBinary(p, version)))
				return
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

type env struct {
	t    *testing.T
	srv  *httptest.Server
	root string
	bin  string
	mods string
}

func newEnv(t *testing.T, g *fakeGitHub) *env {
	t.Helper()
	dir := t.TempDir()
	return &env{
		t:    t,
		srv:  g.start(t),
		root: filepath.Join(dir, "root"),
		bin:  filepath.Join(dir, "bin"),
		mods: filepath.Join(dir, "modules"),
	}
}

// install runs install.sh with the test directories plus extra arguments.
func (e *env) install(args ...string) (string, error) {
	e.t.Helper()
	return e.installScript("../../install.sh", nil, args...)
}

// installScript runs the script with the test directories, the extra
// environment and the arguments.
func (e *env) installScript(script string, extraEnv []string, args ...string) (string, error) {
	e.t.Helper()
	full := append([]string{script,
		"--root", e.root, "--bin-dir", e.bin, "--modules-dir", e.mods}, args...)
	cmd := exec.Command("sh", full...)
	cmd.Env = append(os.Environ(),
		"ONEDEPLOY_GITHUB_API="+e.srv.URL,
		"ONEDEPLOY_DOWNLOAD_URL="+e.srv.URL+"/download",
		"HOME="+e.t.TempDir(),
	)
	cmd.Env = append(cmd.Env, extraEnv...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (e *env) linkTarget() string {
	e.t.Helper()
	target, err := os.Readlink(filepath.Join(e.bin, "onedeploy"))
	if err != nil {
		e.t.Fatalf("no symlink in bin dir: %v", err)
	}
	return target
}

func (e *env) versionPath(v string) string {
	return filepath.Join(e.root, "versions", v, "onedeploy")
}

func twoReleases() *fakeGitHub {
	return &fakeGitHub{
		latest:   "v1.3.0",
		releases: map[string]bool{"1.2.0": true, "1.3.0": true},
	}
}

func TestInstallsLatestVersionByDefault(t *testing.T) {
	e := newEnv(t, twoReleases())
	out, err := e.install("--no-modules")
	if err != nil {
		t.Fatalf("install failed: %v\n%s", err, out)
	}
	if got := e.linkTarget(); got != e.versionPath("1.3.0") {
		t.Errorf("symlink points to %s, want %s", got, e.versionPath("1.3.0"))
	}
	info, err := os.Stat(e.versionPath("1.3.0"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Errorf("binary mode %o, want 755", info.Mode().Perm())
	}
	ran, err := exec.Command(filepath.Join(e.bin, "onedeploy"), "version").Output()
	if err != nil || !strings.Contains(string(ran), "onedeploy 1.3.0") {
		t.Errorf("installed binary does not run: %v %q", err, ran)
	}
}

func TestInstallsRequestedVersion(t *testing.T) {
	for _, arg := range []string{"1.2.0", "v1.2.0"} {
		e := newEnv(t, twoReleases())
		if out, err := e.install("--no-modules", "--version", arg); err != nil {
			t.Fatalf("--version %s failed: %v\n%s", arg, err, out)
		}
		if got := e.linkTarget(); got != e.versionPath("1.2.0") {
			t.Errorf("--version %s: symlink points to %s", arg, got)
		}
	}
}

func TestSwitchingVersionKeepsTheOldOne(t *testing.T) {
	e := newEnv(t, twoReleases())
	for _, v := range []string{"1.2.0", "1.3.0", "1.2.0"} {
		if out, err := e.install("--no-modules", "--version", v); err != nil {
			t.Fatalf("install %s failed: %v\n%s", v, err, out)
		}
		if got := e.linkTarget(); got != e.versionPath(v) {
			t.Errorf("after installing %s the symlink points to %s", v, got)
		}
	}
	for _, v := range []string{"1.2.0", "1.3.0"} {
		if _, err := os.Stat(e.versionPath(v)); err != nil {
			t.Errorf("version %s is gone: %v", v, err)
		}
	}
}

func TestChecksumMismatchInstallsNothing(t *testing.T) {
	g := twoReleases()
	g.badSum = map[string]string{"1.3.0": "onedeploy"}
	e := newEnv(t, g)
	if out, err := e.install("--no-modules", "--version", "1.2.0"); err != nil {
		t.Fatalf("install 1.2.0 failed: %v\n%s", err, out)
	}
	out, err := e.install("--no-modules")
	if err == nil {
		t.Fatalf("install with a wrong checksum succeeded:\n%s", out)
	}
	if !strings.Contains(out, "checksum") {
		t.Errorf("error does not mention the checksum:\n%s", out)
	}
	if _, err := os.Stat(e.versionPath("1.3.0")); err == nil {
		t.Error("a binary with a wrong checksum was installed")
	}
	if got := e.linkTarget(); got != e.versionPath("1.2.0") {
		t.Errorf("symlink moved to %s after a failed install", got)
	}
}

func TestUnknownVersionFailsClearly(t *testing.T) {
	e := newEnv(t, twoReleases())
	out, err := e.install("--no-modules", "--version", "9.9.9")
	if err == nil {
		t.Fatalf("install of a missing version succeeded:\n%s", out)
	}
	if !strings.Contains(out, "9.9.9") {
		t.Errorf("error does not name the version:\n%s", out)
	}
	if _, err := os.Lstat(filepath.Join(e.bin, "onedeploy")); err == nil {
		t.Error("a symlink was created for a version that does not exist")
	}
}

// module returns what the installed module prints for "version".
func (e *env) module(name string) string {
	out, _ := exec.Command(filepath.Join(e.mods, "onedeploy-"+name), "version").Output()
	return strings.TrimSpace(string(out))
}

func TestInstallsBundledModulesOfTheSameVersion(t *testing.T) {
	e := newEnv(t, twoReleases())
	for _, v := range []string{"1.3.0", "1.2.0"} {
		if out, err := e.install("--version", v); err != nil {
			t.Fatalf("install %s failed: %v\n%s", v, err, out)
		}
		for _, m := range []string{"docker"} {
			want := "onedeploy-" + m + " " + v + " (protocol 1)"
			if got := e.module(m); got != want {
				t.Errorf("after installing %s module %s says %q, want %q", v, m, got, want)
			}
		}
	}
}

func TestModuleChecksumMismatchInstallsNothing(t *testing.T) {
	g := twoReleases()
	g.badSum = map[string]string{"1.3.0": "onedeploy-docker"}
	e := newEnv(t, g)
	out, err := e.install()
	if err == nil {
		t.Fatalf("install with a wrong module checksum succeeded:\n%s", out)
	}
	if !strings.Contains(out, "checksum mismatch for "+asset("onedeploy-docker")) {
		t.Errorf("error does not name the module:\n%s", out)
	}
	if _, err := os.Lstat(filepath.Join(e.bin, "onedeploy")); err == nil {
		t.Error("onedeploy was installed although a module could not be verified")
	}
	if entries, _ := os.ReadDir(e.mods); len(entries) != 0 {
		t.Errorf("modules were installed: %v", entries)
	}
}

func TestNoModulesSkipsModuleInstall(t *testing.T) {
	e := newEnv(t, twoReleases())
	if out, err := e.install("--no-modules"); err != nil {
		t.Fatalf("install failed: %v\n%s", err, out)
	}
	if entries, _ := os.ReadDir(e.mods); len(entries) != 0 {
		t.Errorf("--no-modules still installed modules: %v", entries)
	}
}

// The installer names the bundled modules itself; the list must follow cmd/.
func TestInstallerKnowsEveryBundledModule(t *testing.T) {
	script, err := os.ReadFile("../../install.sh")
	if err != nil {
		t.Fatal(err)
	}
	dirs, err := filepath.Glob("../../cmd/onedeploy-*")
	if err != nil || len(dirs) == 0 {
		t.Fatalf("no bundled modules found: %v", err)
	}
	var names []string
	for _, d := range dirs {
		names = append(names, strings.TrimPrefix(filepath.Base(d), "onedeploy-"))
	}
	want := `MODULES="` + strings.Join(names, " ") + `"`
	if !strings.Contains(string(script), want) {
		t.Errorf("install.sh does not have %s", want)
	}
}

func TestRefusesToReplaceADirectory(t *testing.T) {
	e := newEnv(t, twoReleases())
	if err := os.MkdirAll(filepath.Join(e.bin, "onedeploy"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := e.install("--no-modules")
	if err == nil {
		t.Fatalf("install over a directory succeeded:\n%s", out)
	}
}

// M15: the token goes to the API call only, never to an asset download.
func TestTokenIsSentToTheAPIOnly(t *testing.T) {
	g := twoReleases()
	e := newEnv(t, g)
	if out, err := e.installScript("../../install.sh", []string{"GITHUB_TOKEN=t0ken"}); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if got := g.auth["/repos/alekzonder/onedeploy/releases/latest"]; got != "Bearer t0ken" {
		t.Errorf("the API call got %q", got)
	}
	downloads := 0
	for path, got := range g.auth {
		if strings.HasPrefix(path, "/download/") {
			downloads++
			if got != "" {
				t.Errorf("%s got the token", path)
			}
		}
	}
	if downloads == 0 {
		t.Fatal("nothing was downloaded")
	}
}

// M15: a script cut short, as by a broken "curl | sh", does nothing.
func TestTruncatedScriptDoesNothing(t *testing.T) {
	data, err := os.ReadFile("../../install.sh")
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	cut := filepath.Join(t.TempDir(), "install.sh")
	if err := os.WriteFile(cut, []byte(text[:strings.LastIndex(text, "main \"$@\"")]), 0o644); err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, twoReleases())
	out, err := e.installScript(cut, nil)
	if err != nil || out != "" {
		t.Fatalf("%v: %q", err, out)
	}
	if _, err := os.Stat(e.root); !os.IsNotExist(err) {
		t.Fatalf("something was installed: %v", err)
	}
}
