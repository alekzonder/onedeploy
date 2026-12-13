// Command onedeploy-fake is a module for tests. Its params script it:
//
//	fail      a command name: that command answers with an error
//	crash     a command name: that command exits with code 3
//	garbage   a command name: that command prints text instead of JSON
//	sleep_ms  every command sleeps this long before it answers
//	missing   "check" answers that the artifact is missing
//	grandchild every command first starts a process of its own that
//	          appends a line to <dir>/heartbeat every 10ms until it is killed
//	downtime  "check" answers downtime: true
//	release_timeout_ms  "check" answers this release_timeout_ms
//
// "check" answers the request's artifact with digest "sha256:<version>"
// and, when the request names no revision, revision "rev-<version>": an
// image carries the commit the release names.
//
// Every call is appended as "<command> <service> <version>" to <dir>/calls,
// and "fake: <command> <service> <version>" is written to stderr first; with
// a slot the service is written <service>@<slot>. The module says slots:
// true unless it is built with -ldflags "-X main.slots=false".
//
// "prepare" and "release" fail when a secret of the request has no file
// <secrets_dir>/<name>/<version>, as the docker module does.
//
// "release" stores the request's artifact, params (canonical JSON, null as
// {}) and secrets (name -> version) in <dir>/released, as {"artifact": ...,
// "params": ..., "secrets": ...},
// and answers config_hash "fake-<version>"; a scripted failure of release
// answers changed: true and serves: "previous" (it changed nothing, but a
// module omits serves when nothing changed). "remove" deletes <dir>/released. "status"
// answers present when a release is stored, the version and revision of the
// stored release, wanted 1 and serving 1, and converged exactly when the
// request's artifact, params and secrets equal the stored ones. A file <dir>/broken
// (a test creates it) makes status answer serving 0 and converged false.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/alekzonder/onedeploy/internal/fsutil"
	"github.com/alekzonder/onedeploy/pkg/module"

	paramsmap "github.com/alekzonder/onedeploy/internal/params"
)

// slots is "false" in a build of BuildFakeNoSlots (-X sets a string).
var slots = "true"

type params struct {
	Fail    string `json:"fail"`
	Crash   string `json:"crash"`
	Garbage string `json:"garbage"`
	SleepMS int    `json:"sleep_ms"`
	Missing bool   `json:"missing"`
	// Grandchild starts a heartbeat process, see the package comment.
	Grandchild       bool  `json:"grandchild"`
	Downtime         bool  `json:"downtime"`
	ReleaseTimeoutMS int64 `json:"release_timeout_ms"`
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
    "grandchild": {"type": "boolean"},
    "downtime": {"type": "boolean"},
    "release_timeout_ms": {"type": "integer", "minimum": 0}
  }
}`

// begin records the call and applies the scripted misbehaviour. It returns
// the params and a message when the command must answer with an error.
func begin(cmd string, req module.Request, log io.Writer) (p params, failure *module.Error) {
	unit := req.Service
	if req.Slot != "" {
		unit += "@" + req.Slot
	}
	fmt.Fprintf(log, "fake: %s %s %s\n", cmd, unit, req.Artifact.Version)
	if err := module.DecodeParams(req.Params, &p); err != nil {
		return p, module.Errorf("%v", err)
	}
	// A verification after remove must not recreate the service directory.
	if _, err := os.Stat(req.Dir); cmd != "status" || !os.IsNotExist(err) {
		if err := os.MkdirAll(req.Dir, 0o755); err != nil {
			return p, module.Errorf("%v", err)
		}
		f, err := os.OpenFile(filepath.Join(req.Dir, "calls"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return p, module.Errorf("%v", err)
		}
		fmt.Fprintf(f, "%s %s %s\n", cmd, unit, req.Artifact.Version)
		f.Close()
	}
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

// stored is what release keeps in <dir>/released.
type stored struct {
	Artifact module.Artifact `json:"artifact"`
	Params   json.RawMessage `json:"params"`
	Secrets  map[string]int  `json:"secrets,omitempty"`
}

// asStored is the request as release keeps it: params in canonical JSON.
func asStored(req module.Request) (stored, error) {
	var p paramsmap.Map
	if len(req.Params) > 0 && string(req.Params) != "null" {
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return stored{}, err
		}
	}
	return stored{Artifact: req.Artifact, Params: paramsmap.Canonical(p), Secrets: req.Secrets}, nil
}

// secretFiles fails unless every secret of the request has its file.
func secretFiles(req module.Request) *module.Error {
	for _, name := range slices.Sorted(maps.Keys(req.Secrets)) {
		fi, err := os.Stat(filepath.Join(req.SecretsDir, name, strconv.Itoa(req.Secrets[name])))
		if err != nil || !fi.Mode().IsRegular() {
			return module.Errorf("secret %s version %d: file is missing", name, req.Secrets[name])
		}
	}
	return nil
}

// released reads <dir>/released; nil when nothing is stored.
func released(req module.Request) *stored {
	data, err := os.ReadFile(filepath.Join(req.Dir, "released"))
	if err != nil {
		return nil
	}
	var s stored
	if json.Unmarshal(data, &s) != nil {
		return nil
	}
	return &s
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
	if a.Revision == "" {
		a.Revision = "rev-" + a.Version
	}
	a.Digest = "sha256:" + a.Version
	return module.CheckResponse{Artifact: &a, Downtime: p.Downtime, ReleaseTimeoutMS: p.ReleaseTimeoutMS}
}

func prepare(_ context.Context, req module.Request, log io.Writer) module.Response {
	if _, fail := begin("prepare", req, log); fail != nil {
		return module.Response{Error: fail}
	}
	return module.Response{Error: secretFiles(req)}
}

func release(_ context.Context, req module.Request, log io.Writer) module.Response {
	if _, fail := begin("release", req, log); fail != nil {
		return module.Response{Changed: true, Error: fail, Serves: module.ServesPrevious}
	}
	if fail := secretFiles(req); fail != nil {
		return module.Response{Error: fail}
	}
	want, err := asStored(req)
	if err != nil {
		return module.Response{Error: module.Errorf("%v", err)}
	}
	data, err := json.Marshal(want)
	if err != nil {
		return module.Response{Error: module.Errorf("%v", err)}
	}
	changed := true
	if old := released(req); old != nil {
		prev, _ := json.Marshal(old)
		changed = string(prev) != string(data)
	}
	if changed {
		// Atomically: the tests read the file while the module runs.
		if err := fsutil.WriteFileAtomic(filepath.Join(req.Dir, "released"), data, 0o644); err != nil {
			return module.Response{Error: module.Errorf("%v", err)}
		}
	}
	return module.Response{Changed: changed, ConfigHash: "fake-" + req.Artifact.Version}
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
	cur := released(req)
	if cur == nil {
		wanted := 0
		if req.Artifact.Version != "" {
			wanted = 1
		}
		return module.StatusResponse{Wanted: wanted, Instances: []module.Instance{}}
	}
	_, err := os.Stat(filepath.Join(req.Dir, "broken"))
	broken := err == nil
	serving := 1
	if broken {
		serving = 0
	}
	v := cur.Artifact.Version
	converged := false
	if req.Artifact.Version != "" {
		want, err := asStored(req)
		converged = err == nil && !broken && want.Artifact == cur.Artifact && string(want.Params) == string(cur.Params) &&
			maps.Equal(want.Secrets, cur.Secrets)
	}
	return module.StatusResponse{
		Present:    true,
		Version:    v,
		Revision:   cur.Artifact.Revision,
		ConfigHash: "fake-" + v,
		Wanted:     1,
		Serving:    serving,
		Converged:  converged,
		Instances: []module.Instance{{
			ID: "fake-1", Name: req.Service, Version: v, State: "running", Health: "healthy", Serving: !broken,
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
			Slots:        slots != "false",
		},
		Check:   check,
		Prepare: prepare,
		Release: release,
		Remove:  remove,
		Status:  status,
	})
}
