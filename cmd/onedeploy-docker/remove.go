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

// moduleFiles is the files of the module in dir: state.json, the
// compose and env files of every version and the files of earlier
// versions of the module.
func moduleFiles(dir string) []string {
	files := append([]string{stateFile}, legacyFiles...)
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if composeNameRe.MatchString(e.Name()) || envNameRe.MatchString(e.Name()) {
			files = append(files, e.Name())
		}
	}
	return files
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
		if err := e.ComposeDown(ctx, req.Dir, name, file, log); err != nil {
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
