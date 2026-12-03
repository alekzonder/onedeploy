package modules

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
	os.RemoveAll(filepath.Dir(dir))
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

func TestCallTimeout(t *testing.T) {
	info := loadFake(t)
	start := time.Now()
	_, err := Release(context.Background(), info, request(t, `{"sleep_ms":2000}`), Call{Timeout: 50 * time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Errorf("err = %v", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("took %s", d)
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
