package module

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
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
	req := `{"protocol":1,"product":"p","environment":"e","service":"s","artifact":{"ref":"x","version":"1"},"dir":"/d","secrets_dir":"/s","secrets":{"a":2},"future":true}`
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
	run(m, `{"protocol":1,"dir":"/d","timeout_ms":5000}`, "release")
	if !has {
		t.Fatal("no deadline with timeout_ms > 0")
	}
	run(m, `{"protocol":1,"dir":"/d"}`, "release")
	if has {
		t.Fatal("deadline with timeout_ms 0")
	}
}

func TestLogGoesToStderr(t *testing.T) {
	m := Module{Prepare: func(_ context.Context, _ Request, log io.Writer) Response {
		_, _ = io.WriteString(log, "hello\n")
		return Response{}
	}}
	_, out, errs := run(m, `{"protocol":1,"dir":"/d"}`, "prepare")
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
	if code, _, errs := run(m, `{"protocol":1,"dir":"/d","secrets_dir":"","secrets":{}}`, "release"); code != 0 || !called {
		t.Errorf("no secrets, no secrets_dir: exit %d err %q", code, errs)
	}
}
