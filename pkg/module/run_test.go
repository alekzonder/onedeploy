package module

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func run(m Module, stdin string, args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := Run(m, args, strings.NewReader(stdin), &out, &errb)
	return code, out.String(), errb.String()
}

func TestDescribe(t *testing.T) {
	m := Module{Description: Description{Protocol: 9, Name: "docker", Version: "1.0", Description: "d", ParamsSchema: json.RawMessage(`{"type":"object"}`)}}
	code, out, _ := run(m, "", "describe")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	var d Description
	if err := json.Unmarshal([]byte(out), &d); err != nil {
		t.Fatal(err)
	}
	if d.Protocol != ProtocolVersion || d.Name != "docker" || string(d.ParamsSchema) != `{"type":"object"}` {
		t.Fatalf("got %+v", d)
	}
}

func TestCommandRoundTrip(t *testing.T) {
	var got []Request
	rec := func(req Request) { got = append(got, req) }
	m := Module{
		Check: func(_ context.Context, r Request, _ io.Writer) CheckResponse {
			rec(r)
			return CheckResponse{Artifact: &Artifact{Ref: "r", Digest: "sha"}}
		},
		Prepare: func(_ context.Context, r Request, _ io.Writer) Response { rec(r); return Response{Changed: true} },
		Release: func(_ context.Context, r Request, _ io.Writer) Response {
			rec(r)
			return Response{Error: Errorf("boom %d", 1)}
		},
		Remove: func(_ context.Context, r Request, _ io.Writer) Response { rec(r); return Response{} },
		Status: func(_ context.Context, r Request, _ io.Writer) StatusResponse {
			rec(r)
			return StatusResponse{Present: true, Instances: []Instance{{ID: "i1", State: "running"}}}
		},
	}
	req := fmt.Sprintf(`{"protocol":1,"product":"p","environment":"e","service":"s","artifact":{"ref":"x","version":"1"},"dir":%q,"secrets_dir":"/s","secrets":{"a":2},"future":true}`, t.TempDir())
	want := map[string]string{
		"check":   `"digest":"sha"`,
		"prepare": `"changed":true`,
		"release": `"message":"boom 1"`,
		"remove":  `"changed":false`,
		"status":  `"present":true`,
	}
	for cmd, frag := range want {
		code, out, _ := run(m, req, cmd)
		if code != 0 || !strings.Contains(out, frag) {
			t.Errorf("%s: exit %d, out %q", cmd, code, out)
		}
	}
	if len(got) != 5 {
		t.Fatalf("got %d requests", len(got))
	}
	for _, r := range got {
		if r.Product != "p" || r.Service != "s" || r.Artifact.Ref != "x" || r.Secrets["a"] != 2 {
			t.Errorf("request %+v", r)
		}
	}
}

func TestWrongProtocol(t *testing.T) {
	m := Module{Release: func(context.Context, Request, io.Writer) Response { t.Fatal("called"); return Response{} }}
	code, out, errs := run(m, `{"protocol":7}`, "release")
	if code != 2 || out != "" || !strings.Contains(errs, "protocol 7") {
		t.Fatalf("exit %d out %q err %q", code, out, errs)
	}
}

func TestBadInput(t *testing.T) {
	m := Module{Remove: func(context.Context, Request, io.Writer) Response { return Response{} }}
	for _, in := range []string{"", "{nope"} {
		code, out, errs := run(m, in, "remove")
		if code != 2 || out != "" || !strings.Contains(errs, "invalid request") {
			t.Errorf("%q: exit %d out %q err %q", in, code, out, errs)
		}
	}
}

func TestUnknownCommand(t *testing.T) {
	for _, args := range [][]string{{"nope"}, {}} {
		code, out, _ := run(Module{}, "", args...)
		if code != 2 || out != "" {
			t.Fatalf("exit %d out %q", code, out)
		}
	}
}

func TestUnsupportedCommand(t *testing.T) {
	code, out, errs := run(Module{Description: Description{Name: "x"}}, `{"protocol":1}`, "remove")
	if code != 2 || out != "" || !strings.Contains(errs, `x: command "remove" is not supported`) {
		t.Fatalf("exit %d out %q err %q", code, out, errs)
	}
}

func TestDeadline(t *testing.T) {
	var has bool
	m := Module{Release: func(ctx context.Context, _ Request, _ io.Writer) Response {
		_, has = ctx.Deadline()
		return Response{}
	}}
	dir := t.TempDir()
	run(m, fmt.Sprintf(`{"protocol":1,"dir":%q,"timeout_ms":5000}`, dir), "release")
	if !has {
		t.Fatal("no deadline with timeout_ms > 0")
	}
	run(m, fmt.Sprintf(`{"protocol":1,"dir":%q}`, dir), "release")
	if has {
		t.Fatal("deadline with timeout_ms 0")
	}
}

func TestLogGoesToStderr(t *testing.T) {
	m := Module{Prepare: func(_ context.Context, _ Request, log io.Writer) Response {
		_, _ = io.WriteString(log, "hello\n")
		return Response{}
	}}
	_, out, errs := run(m, fmt.Sprintf(`{"protocol":1,"dir":%q}`, t.TempDir()), "prepare")
	if errs != "hello\n" || strings.Contains(out, "hello") {
		t.Fatalf("out %q err %q", out, errs)
	}
}

func TestDecodeParamsUnknownField(t *testing.T) {
	var p struct {
		A int `json:"a"`
	}
	if err := DecodeParams(json.RawMessage(`{"a":1,"b":2}`), &p); err == nil || !strings.Contains(err.Error(), `"b"`) {
		t.Fatalf("err %v", err)
	}
	if err := DecodeParams(nil, &p); err != nil {
		t.Fatal(err)
	}
	if err := DecodeParams(json.RawMessage(`{"a":3}`), &p); err != nil || p.A != 3 {
		t.Fatalf("%v %+v", err, p)
	}
}

func TestStatusWritesEmptyInstances(t *testing.T) {
	m := Module{Status: func(context.Context, Request, io.Writer) StatusResponse { return StatusResponse{} }}
	code, out, _ := run(m, `{"protocol":1,"dir":"/d"}`, "status")
	if code != 0 || !strings.Contains(out, `"instances":[]`) {
		t.Fatalf("exit %d out %q", code, out)
	}
}

// I2: a request without an absolute dir, or with secrets and without an
// absolute secrets_dir, is refused before the command runs.
func TestRequestPathsMustBeAbsolute(t *testing.T) {
	called := false
	answer := func(context.Context, Request, io.Writer) Response { called = true; return Response{} }
	m := Module{
		Check:   func(context.Context, Request, io.Writer) CheckResponse { called = true; return CheckResponse{} },
		Prepare: answer, Release: answer, Remove: answer,
		Status: func(context.Context, Request, io.Writer) StatusResponse { called = true; return StatusResponse{} },
	}
	cases := map[string]string{
		`{"protocol":1}`:                                                `"dir"`,
		`{"protocol":1,"directory":"/d"}`:                               `"dir"`,
		`{"protocol":1,"dir":"rel/d"}`:                                  `"dir"`,
		`{"protocol":1,"dir":"/d","secrets":{"a":1}}`:                   `"secrets_dir"`,
		`{"protocol":1,"dir":"/d","secrets_dir":"s","secrets":{"a":1}}`: `"secrets_dir"`,
	}
	for in, key := range cases {
		for _, cmd := range []string{"check", "prepare", "release", "remove", "status"} {
			code, out, errs := run(m, in, cmd)
			if code != 2 || out != "" || !strings.Contains(errs, "invalid request: "+key) || called {
				t.Errorf("%s %s: exit %d out %q err %q", cmd, in, code, out, errs)
			}
		}
	}
	if code, _, errs := run(m, fmt.Sprintf(`{"protocol":1,"dir":%q,"secrets_dir":"","secrets":{}}`, t.TempDir()), "release"); code != 0 || !called {
		t.Errorf("no secrets, no secrets_dir: exit %d err %q", code, errs)
	}
}

// lockHelperEnv makes the test binary a module process whose release
// blocks, see TestLockHelperProcess.
const lockHelperEnv = "ONEDEPLOY_TEST_LOCK_HELPER"

// TestLockHelperProcess is not a test: run with lockHelperEnv set to a
// request, it is a module process whose release says "began" on stderr and
// then blocks until it is killed.
func TestLockHelperProcess(t *testing.T) {
	req := os.Getenv(lockHelperEnv)
	if req == "" {
		return
	}
	m := Module{Release: func(_ context.Context, _ Request, log io.Writer) Response {
		fmt.Fprintln(log, "began")
		select {}
	}}
	os.Exit(Run(m, []string{"release"}, strings.NewReader(req), os.Stdout, os.Stderr))
}

// lockedOut asserts the answer of a call that another process holds the
// directory of.
func lockedOut(t *testing.T, what string, code int, out, dir string) {
	t.Helper()
	var resp Response
	if err := json.Unmarshal([]byte(out), &resp); err != nil || code != 0 || resp.Changed || resp.Error == nil ||
		resp.Error.Message != "another process is working on "+dir {
		t.Errorf("%s: exit %d, out %q", what, code, out)
	}
}

// One process at a time changes a service: while a release runs on a
// directory, release, prepare and remove on it are refused at once;
// status and check are answered. The lock goes with the process, also
// when it is killed.
func TestRunLocksTheServiceDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "svc") // created by the first release
	req := fmt.Sprintf(`{"protocol":1,"dir":%q}`, dir)
	began, proceed := make(chan struct{}), make(chan struct{})
	blocking := Module{Release: func(context.Context, Request, io.Writer) Response {
		close(began)
		<-proceed
		return Response{Changed: true}
	}}
	var called []string
	answer := func(cmd string) func(context.Context, Request, io.Writer) Response {
		return func(context.Context, Request, io.Writer) Response { called = append(called, cmd); return Response{} }
	}
	other := Module{
		Check: func(context.Context, Request, io.Writer) CheckResponse {
			called = append(called, "check")
			return CheckResponse{}
		},
		Prepare: answer("prepare"), Release: answer("release"), Remove: answer("remove"),
		Status: func(context.Context, Request, io.Writer) StatusResponse {
			called = append(called, "status")
			return StatusResponse{}
		},
	}

	done := make(chan int)
	go func() {
		code, _, _ := run(blocking, req, "release")
		done <- code
	}()
	<-began
	for _, cmd := range []string{"release", "prepare", "remove"} {
		code, out, _ := run(other, req, cmd)
		lockedOut(t, cmd, code, out, dir)
	}
	guarded := fmt.Sprintf(`{"protocol":1,"dir":%q,"guarded":true}`, dir)
	if code, out, _ := run(other, guarded, "status"); code != 0 || !strings.Contains(out, "another process") {
		t.Fatalf("guarded status during release: %d %q", code, out)
	}
	for _, cmd := range []string{"status", "check"} {
		if code, _, errs := run(other, req, cmd); code != 0 {
			t.Errorf("%s: exit %d, err %q", cmd, code, errs)
		}
	}
	if got := strings.Join(called, ","); got != "status,check" {
		t.Fatalf("called %s", got)
	}
	close(proceed)
	if code := <-done; code != 0 {
		t.Fatalf("the first release: exit %d", code)
	}
	if code, out, _ := run(other, req, "release"); code != 0 {
		t.Fatalf("after the first: exit %d, out %q", code, out)
	}
	if fi, err := os.Stat(filepath.Join(dir, ".lock")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("the lock file: %v", err)
	}

	// Another process that holds the lock and is killed.
	helper := exec.Command(os.Args[0], "-test.run=^TestLockHelperProcess$")
	helper.Env = append(os.Environ(), lockHelperEnv+"="+req)
	stderr, err := helper.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = helper.Process.Kill(); _ = helper.Wait() }) // also when the test fails
	if line, err := bufio.NewReader(stderr).ReadString('\n'); err != nil || line != "began\n" {
		t.Fatalf("helper: %q %v", line, err)
	}
	code, out, _ := run(other, req, "release")
	lockedOut(t, "beside another process", code, out, dir)
	if err := helper.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = helper.Wait() // the lock goes with the process
	if code, out, _ := run(other, req, "release"); code != 0 {
		t.Fatalf("after the other process was killed: exit %d, out %q", code, out)
	}
}

// remove of a directory that does not exist takes no lock and creates
// nothing.
func TestRunRemoveWithoutDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "gone")
	m := Module{Remove: func(context.Context, Request, io.Writer) Response { return Response{} }}
	if code, out, _ := run(m, fmt.Sprintf(`{"protocol":1,"dir":%q}`, dir), "remove"); code != 0 {
		t.Fatalf("exit %d, out %q", code, out)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("%s: %v", dir, err)
	}
}

func TestRunChecksTheSlot(t *testing.T) {
	ok := func(context.Context, Request, io.Writer) CheckResponse { return CheckResponse{} }
	m := Module{Description: Description{Name: "t", Slots: true}, Check: ok}
	if code, _, _ := run(m, `{"protocol":1,"dir":"/d","slot":"7"}`, "check"); code != 0 {
		t.Fatal(code)
	}
	code, stdout, stderr := run(m, `{"protocol":1,"dir":"/d","slot":"A_b"}`, "check")
	want := "invalid request: \"slot\" must match ^[a-z0-9][a-z0-9-]*$ and be at most 40 characters, got \"A_b\"\n"
	if code != 2 || stdout != "" || stderr != want {
		t.Fatalf("code %d stdout %q stderr %q", code, stdout, stderr)
	}
	long := strings.Repeat("a", 41)
	if code, _, _ := run(m, `{"protocol":1,"dir":"/d","slot":"`+long+`"}`, "check"); code != 2 {
		t.Fatalf("a slot of 41 characters: code %d", code)
	}
}

func TestRunRefusesASlotTheModuleDoesNotTake(t *testing.T) {
	called := false
	check := func(context.Context, Request, io.Writer) CheckResponse { called = true; return CheckResponse{} }
	resp := func(context.Context, Request, io.Writer) Response { called = true; return Response{} }
	status := func(context.Context, Request, io.Writer) StatusResponse { called = true; return StatusResponse{} }
	m := Module{
		Description: Description{Name: "t"},
		Check:       check, Prepare: resp, Release: resp, Remove: resp, Status: status,
	}
	for _, cmd := range []string{"check", "prepare", "release", "remove", "status"} {
		called = false
		code, stdout, stderr := run(m, `{"protocol":1,"dir":"`+t.TempDir()+`","slot":"7"}`, cmd)
		want := "invalid request: module t does not run several versions of a service: it takes no \"slot\"\n"
		if code != 2 || stdout != "" || called || stderr != want {
			t.Errorf("%s: code %d stdout %q called %v stderr %q", cmd, code, stdout, called, stderr)
		}
	}
}
