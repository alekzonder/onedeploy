package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/alekzonder/onedeploy/pkg/module"
)

const composeFile = "compose.yaml"

// moduleFiles are the files the module keeps in the service's directory.
var moduleFiles = []string{
	composeFile, envFileName,
	"compose.next.yaml", envFileName + ".next",
	"compose.prev.yaml", envFileName + ".prev",
}

// remove takes the service off the host: its containers and its files.
func remove(ctx context.Context, e engine, req module.Request, log io.Writer) module.Response {
	changed := false
	name := project(req)
	if _, err := os.Stat(filepath.Join(req.Dir, composeFile)); err == nil {
		changed = true
		fmt.Fprintf(log, "compose down %s\n", name)
		if err := e.ComposeDown(ctx, req.Dir, name, composeFile, log); err != nil {
			return module.Response{Changed: changed, Error: module.Errorf("%v", err)}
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
	for _, f := range moduleFiles {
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
