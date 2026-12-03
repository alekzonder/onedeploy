// Command onedeploy-fake is a module for tests. Its params script it:
//
//	fail      a command name: that command answers with an error
//	crash     a command name: that command exits with code 3
//	garbage   a command name: that command prints text instead of JSON
//	sleep_ms  every command sleeps this long before it answers
//	missing   "check" answers that the artifact is missing
//	grandchild every command first starts a process of its own that
//	          appends a line to <dir>/heartbeat every 10ms until it is killed
//
// Every call is appended as "<command> <service> <version>" to <dir>/calls.
// "release" keeps the released version in <dir>/released; "status" reports it.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/alekzonder/onedeploy/pkg/module"
)

type params struct {
	Fail    string `json:"fail"`
	Crash   string `json:"crash"`
	Garbage string `json:"garbage"`
	SleepMS int    `json:"sleep_ms"`
	Missing bool   `json:"missing"`
	// Grandchild starts a heartbeat process, see the package comment.
	Grandchild bool `json:"grandchild"`
}

const schema = `{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "fail": {"type": "string"},
    "crash": {"type": "string"},
    "garbage": {"type": "string"},
    "sleep_ms": {"type": "integer", "minimum": 0},
    "missing": {"type": "boolean"},
    "grandchild": {"type": "boolean"}
  }
}`

// begin records the call and applies the scripted misbehaviour. It returns
// the params and a message when the command must answer with an error.
func begin(cmd string, req module.Request, log io.Writer) (p params, failure *module.Error) {
	fmt.Fprintf(log, "fake: %s %s %s\n", cmd, req.Service, req.Artifact.Version)
	if err := module.DecodeParams(req.Params, &p); err != nil {
		return p, module.Errorf("%v", err)
	}
	if err := os.MkdirAll(req.Dir, 0o755); err != nil {
		return p, module.Errorf("%v", err)
	}
	f, err := os.OpenFile(filepath.Join(req.Dir, "calls"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return p, module.Errorf("%v", err)
	}
	fmt.Fprintf(f, "%s %s %s\n", cmd, req.Service, req.Artifact.Version)
	f.Close()
	if p.Grandchild {
		hb := exec.Command(os.Args[0], "heartbeat", filepath.Join(req.Dir, "heartbeat"))
		if err := hb.Start(); err != nil {
			return p, module.Errorf("%v", err)
		}
	}
	if p.SleepMS > 0 {
		time.Sleep(time.Duration(p.SleepMS) * time.Millisecond)
	}
	switch cmd {
	case p.Crash:
		os.Exit(3)
	case p.Garbage:
		fmt.Println("this is not json")
		os.Exit(0)
	case p.Fail:
		return p, module.Errorf("%s failed as scripted", cmd)
	}
	return p, nil
}

func released(req module.Request) string {
	data, err := os.ReadFile(filepath.Join(req.Dir, "released"))
	if err != nil {
		return ""
	}
	return string(data)
}

func check(_ context.Context, req module.Request, log io.Writer) module.CheckResponse {
	p, fail := begin("check", req, log)
	if fail != nil {
		return module.CheckResponse{Error: fail}
	}
	if p.Missing {
		return module.CheckResponse{Missing: true}
	}
	a := req.Artifact
	a.Revision = "rev-" + a.Version
	a.Digest = "sha256:" + a.Version
	return module.CheckResponse{Artifact: &a}
}

func prepare(_ context.Context, req module.Request, log io.Writer) module.Response {
	if _, fail := begin("prepare", req, log); fail != nil {
		return module.Response{Error: fail}
	}
	return module.Response{}
}

func release(_ context.Context, req module.Request, log io.Writer) module.Response {
	if _, fail := begin("release", req, log); fail != nil {
		return module.Response{Error: fail}
	}
	changed := released(req) != req.Artifact.Version
	if changed {
		if err := os.WriteFile(filepath.Join(req.Dir, "released"), []byte(req.Artifact.Version), 0o644); err != nil {
			return module.Response{Error: module.Errorf("%v", err)}
		}
	}
	return module.Response{Changed: changed}
}

func remove(_ context.Context, req module.Request, log io.Writer) module.Response {
	if _, fail := begin("remove", req, log); fail != nil {
		return module.Response{Error: fail}
	}
	err := os.Remove(filepath.Join(req.Dir, "released"))
	if err != nil && !os.IsNotExist(err) {
		return module.Response{Error: module.Errorf("%v", err)}
	}
	return module.Response{Changed: err == nil}
}

func status(_ context.Context, req module.Request, log io.Writer) module.StatusResponse {
	if _, fail := begin("status", req, log); fail != nil {
		return module.StatusResponse{Error: fail}
	}
	v := released(req)
	if v == "" {
		return module.StatusResponse{Instances: []module.Instance{}}
	}
	return module.StatusResponse{
		Present: true,
		Version: v,
		Instances: []module.Instance{{
			ID: "fake-1", Name: req.Service, Version: v, State: "running", Health: "healthy",
		}},
	}
}

// heartbeat appends a line to path every 10ms, forever.
func heartbeat(path string) {
	for {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err == nil {
			fmt.Fprintln(f, time.Now().UnixNano())
			f.Close()
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func main() {
	if len(os.Args) == 3 && os.Args[1] == "heartbeat" {
		heartbeat(os.Args[2])
	}
	module.Main(module.Module{
		Description: module.Description{
			Name:         "fake",
			Version:      "0.0.1",
			Description:  "a module for tests",
			ParamsSchema: []byte(schema),
		},
		Check:   check,
		Prepare: prepare,
		Release: release,
		Remove:  remove,
		Status:  status,
	})
}
