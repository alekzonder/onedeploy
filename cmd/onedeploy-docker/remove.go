package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/alekzonder/onedeploy/pkg/module"
)

// moduleFiles is the files of the module in dir in the order they are
// deleted: compose files before env files, so that a compose file is never
// left without the env file it names, then state.json. The files of
// earlier versions of the module go with them.
func moduleFiles(dir string) []string {
	var compose, env []string
	for _, f := range legacyFiles {
		if strings.HasPrefix(f, "compose.") {
			compose = append(compose, f)
		} else {
			env = append(env, f)
		}
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		switch {
		case composeNameRe.MatchString(e.Name()):
			compose = append(compose, e.Name())
		case envNameRe.MatchString(e.Name()):
			env = append(env, e.Name())
		}
	}
	return append(append(compose, env...), stateFile)
}

// composeDownFile is a compose file of the service to run compose down
// with: any will do, the project is the same.
func composeDownFile(dir string) string {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if composeNameRe.MatchString(e.Name()) || e.Name() == "compose.yaml" {
			return e.Name()
		}
	}
	return ""
}

// remove takes the service off the host: its containers and its files.
func remove(ctx context.Context, e engine, req module.Request, log io.Writer) module.Response {
	changed := false
	name := project(req)
	if file := composeDownFile(req.Dir); file != "" {
		changed = true
		fmt.Fprintf(log, "compose down %s\n", name)
		// The containers are stopped and removed below anyway.
		if err := e.ComposeDown(ctx, req.Dir, name, file, log); err != nil {
			fmt.Fprintf(log, "compose down %s: %v\n", name, err)
		}
	}
	cs, err := e.Containers(ctx, name)
	if err != nil {
		return module.Response{Changed: changed, Error: module.Errorf("%v", err)}
	}
	grace := 10 * time.Second
	if p, err := decodeParams(req.Params); err == nil {
		grace = time.Duration(p.StopGrace)
	}
	for _, c := range cs {
		changed = true
		fmt.Fprintf(log, "stop %s\n", c.Name)
		if err := e.Stop(ctx, c.ID, grace); err != nil {
			return module.Response{Changed: changed, Error: module.Errorf("%v", err)}
		}
		fmt.Fprintf(log, "remove %s\n", c.Name)
		if err := e.Remove(ctx, c.ID); err != nil {
			return module.Response{Changed: changed, Error: module.Errorf("%v", err)}
		}
	}
	files := moduleFiles(req.Dir)
	for _, f := range files {
		err := os.Remove(filepath.Join(req.Dir, f))
		switch {
		case err == nil:
			changed = true
			fmt.Fprintf(log, "delete %s\n", f)
		case !errors.Is(err, os.ErrNotExist):
			return module.Response{Changed: changed, Error: module.Errorf("%v", err)}
		}
	}
	return module.Response{Changed: changed}
}
