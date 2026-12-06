package modules

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/testmods"
	"github.com/alekzonder/onedeploy/pkg/module"
)

var fakeDir string

func TestMain(m *testing.M) {
	dir, err := testmods.BuildFake()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fakeDir = dir
	code := m.Run()
	if err := testmods.Cleanup(); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(code)
}

func loadFake(t *testing.T) *Info {
	t.Helper()
	info, err := Load(context.Background(), fakeDir, "fake")
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func request(t *testing.T, params string) module.Request {
	t.Helper()
	return module.Request{
		Product: "shop", Environment: "prod", Service: "web",
		Artifact: module.Artifact{Ref: "img", Version: "1.2.3"},
		Params:   json.RawMessage(params),
		Dir:      t.TempDir(),
	}
}

func TestListFindsModules(t *testing.T) {
	dir := t.TempDir()
	data, err := os.ReadFile(Path(fakeDir, "fake"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(Path(dir, "fake"), data, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(Path(dir, "plain"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "other-tool"), data, 0o755); err != nil {
		t.Fatal(err)
	}
	infos, errs := List(context.Background(), dir)
	if len(errs) != 0 || len(infos) != 1 {
		t.Fatalf("infos=%v errs=%v", infos, errs)
	}
	if infos[0].Name != "fake" || infos[0].Version != "0.0.1" || infos[0].Path != Path(dir, "fake") {
		t.Errorf("info = %+v", infos[0])
	}
	if err := infos[0].CompatError(); err != nil {
		t.Error(err)
	}
}

func TestLoadMissing(t *testing.T) {
	dir := t.TempDir()
	_, err := Load(context.Background(), dir, "nope")
	if err == nil || !strings.Contains(err.Error(), "onedeploy-nope") || !strings.Contains(err.Error(), dir) {
		t.Errorf("err = %v", err)
	}
}

func TestCallRoundTrip(t *testing.T) {
	info := loadFake(t)
	req := request(t, `{}`)
	resp, err := Release(context.Background(), info, req, Call{})
	if err != nil || resp.Error != nil || !resp.Changed {
		t.Fatalf("release: %+v %v", resp, err)
	}
	st, err := Status(context.Background(), info, req, Call{})
	if err != nil || !st.Present || st.Version != "1.2.3" || len(st.Instances) != 1 {
		t.Fatalf("status: %+v %v", st, err)
	}
	resp, err = Release(context.Background(), info, req, Call{})
	if err != nil || resp.Changed {
		t.Errorf("second release: %+v %v", resp, err)
	}
	chk, err := Check(context.Background(), info, req, Call{})
	if err != nil || chk.Artifact == nil || chk.Artifact.Revision != "rev-1.2.3" {
		t.Errorf("check: %+v %v", chk, err)
	}
	// An image carries the commit the request names.
	withRev := req
	withRev.Artifact.Revision = "a1b2c3d"
	chk, err = Check(context.Background(), info, withRev, Call{})
	if err != nil || chk.Artifact == nil || chk.Artifact.Revision != "a1b2c3d" {
		t.Errorf("check with a revision: %+v %v", chk, err)
	}
	if _, err := Prepare(context.Background(), info, req, Call{}); err != nil {
		t.Error(err)
	}
	if _, err := Remove(context.Background(), info, req, Call{}); err != nil {
		t.Error(err)
	}
	st, err = Status(context.Background(), info, req, Call{})
	if err != nil || st.Present {
		t.Errorf("status after remove: %+v %v", st, err)
	}
	calls, _ := os.ReadFile(filepath.Join(req.Dir, "calls"))
	if !strings.HasPrefix(string(calls), "release web 1.2.3\n") {
		t.Errorf("calls = %q", calls)
	}
}

func TestCallModuleError(t *testing.T) {
	info := loadFake(t)
	resp, err := Release(context.Background(), info, request(t, `{"fail":"release"}`), Call{})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Error == nil || resp.Error.Message == "" {
		t.Errorf("resp = %+v", resp)
	}
}

func TestCallCrash(t *testing.T) {
	info := loadFake(t)
	_, err := Prepare(context.Background(), info, request(t, `{"crash":"prepare"}`), Call{})
	if err == nil || !strings.Contains(err.Error(), "exit code 3") {
		t.Errorf("err = %v", err)
	}
}

func TestCallGarbage(t *testing.T) {
	info := loadFake(t)
	_, err := Check(context.Background(), info, request(t, `{"garbage":"check"}`), Call{})
	if err == nil || !strings.Contains(err.Error(), "invalid JSON") {
		t.Errorf("err = %v", err)
	}
}

// shortGrace makes the kill after a timeout come soon, for the test.
func shortGrace(t *testing.T) {
	old := killGrace
	killGrace = 100 * time.Millisecond
	t.Cleanup(func() { killGrace = old })
}

func TestCallTimeout(t *testing.T) {
	shortGrace(t)
	info := loadFake(t)
	start := time.Now()
	_, err := Release(context.Background(), info, request(t, `{"sleep_ms":20000}`), Call{Timeout: 50 * time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Errorf("err = %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %s", d)
	}
}

func TestKillGraceLeavesTheModuleSecondsToAnswer(t *testing.T) {
	if killGrace < 10*time.Second {
		t.Fatalf("killGrace %s", killGrace)
	}
}

// I7: after a timeout nothing the module started is left running.
func TestCallTimeoutKillsTheWholeGroup(t *testing.T) {
	shortGrace(t)
	info := loadFake(t)
	req := request(t, `{"sleep_ms":20000,"grandchild":true}`)
	_, err := Release(context.Background(), info, req, Call{Timeout: 50 * time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("err = %v", err)
	}
	beats := func() int {
		data, _ := os.ReadFile(filepath.Join(req.Dir, "heartbeat"))
		return strings.Count(string(data), "\n")
	}
	time.Sleep(50 * time.Millisecond) // a write that was under way ends
	before := beats()
	if before == 0 {
		t.Fatal("the grandchild never ran")
	}
	time.Sleep(300 * time.Millisecond)
	if after := beats(); after != before {
		t.Fatalf("the grandchild still runs: %d beats, then %d", before, after)
	}
}

// P5: a module of an unsupported protocol is never called.
func TestCallRefusesAnIncompatibleModule(t *testing.T) {
	info := *loadFake(t)
	info.Protocol = MaxProtocol + 1
	req := request(t, `{}`)
	_, err := Release(context.Background(), &info, req, Call{})
	if err == nil || !errors.Is(err, ErrIncompatible) {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(req.Dir, "calls")); !os.IsNotExist(err) {
		t.Fatalf("the module was called: %v", err)
	}
}

func TestCallStreamsLog(t *testing.T) {
	info := loadFake(t)
	var log bytes.Buffer
	if _, err := Release(context.Background(), info, request(t, `{}`), Call{Log: &log}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), "fake: release web 1.2.3") {
		t.Errorf("log = %q", log.String())
	}
}

// I3: a module name that is not a plain name never leaves the directory.
func TestLoadRefusesNamesThatAreNotPlain(t *testing.T) {
	for _, name := range []string{"x/../../elsewhere/tool", "../fake", "Fake", "", "a b"} {
		if _, err := Load(context.Background(), fakeDir, name); err == nil || !strings.Contains(err.Error(), "module name") {
			t.Errorf("%q: err = %v", name, err)
		}
	}
}

func TestListReportsFilesWithBadNames(t *testing.T) {
	dir := t.TempDir()
	data, err := os.ReadFile(Path(fakeDir, "fake"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "onedeploy-Bad_Name"), data, 0o755); err != nil {
		t.Fatal(err)
	}
	infos, errs := List(context.Background(), dir)
	if len(infos) != 0 || len(errs) != 1 || !strings.Contains(errs[0].Error(), "module name") {
		t.Fatalf("infos=%v errs=%v", infos, errs)
	}
}

// Minor 5: what is not a module (not executable, a directory, another
// name) is skipped and never reported; only an executable file with a bad
// name is.
func TestListSkipsWhatIsNotAModule(t *testing.T) {
	dir := t.TempDir()
	data, err := os.ReadFile(Path(fakeDir, "fake"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(Path(dir, "fake"), data, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "onedeploy-docker.bak"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "onedeploy-x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "onedeploy-notes.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README"), []byte("modules\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	infos, errs := List(context.Background(), dir)
	if len(errs) != 0 || len(infos) != 1 || infos[0].Name != "fake" {
		t.Fatalf("infos=%v errs=%v", infos, errs)
	}
}

// A module call on a service that another process works on is an ordinary
// module failure: the core sees the reason, not an exit code.
func TestCallReportsALockedService(t *testing.T) {
	info := loadFake(t)
	req := request(t, `{}`)
	f, err := os.OpenFile(filepath.Join(req.Dir, ".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	resp, err := Release(context.Background(), info, req, Call{})
	if err != nil || resp.Changed || resp.Error == nil ||
		!strings.Contains(resp.Error.Message, "another process is working on "+req.Dir) {
		t.Fatalf("resp %+v, err %v", resp, err)
	}
	calls, _ := os.ReadFile(filepath.Join(req.Dir, "calls"))
	if len(calls) != 0 {
		t.Fatalf("the module ran: %q", calls)
	}
}

func TestFakeWithoutSlots(t *testing.T) {
	if !loadFake(t).Slots {
		t.Error("the fake module says no slots")
	}
	dir, err := testmods.BuildFakeNoSlots()
	if err != nil {
		t.Fatal(err)
	}
	info, err := Load(context.Background(), dir, "fake")
	if err != nil {
		t.Fatal(err)
	}
	if info.Slots {
		t.Error("BuildFakeNoSlots says slots")
	}
}

func TestFakeNamesTheSlotInItsCalls(t *testing.T) {
	req := request(t, `{}`)
	req.Slot = "7"
	info := loadFake(t)
	if _, err := Check(context.Background(), info, req, Call{}); err != nil {
		t.Fatal(err)
	}
	calls, _ := os.ReadFile(filepath.Join(req.Dir, "calls"))
	if string(calls) != "check web@7 1.2.3\n" {
		t.Errorf("calls = %q", calls)
	}
}
