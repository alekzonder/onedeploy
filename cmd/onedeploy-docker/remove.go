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

// moduleFiles is the files of the module in dir in the order they are
// deleted: compose files before env files, so that a compose file is never
// left without the env file it names, then state.json. Only names the
// module writes are listed; nothing else in dir is touched.
func moduleFiles(dir string) []string {
	var compose, env []string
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
		if composeNameRe.MatchString(e.Name()) {
			return e.Name()
		}
	}
	return ""
}

// remove takes the service off the host: its containers and its files.
func remove(ctx context.Context, e engine, req module.Request, log io.Writer) module.Response {
	changed := false
	name := project(req)
	if req.Guarded {
		if err := checkRemoval(ctx, e, req); err != nil {
			return module.Response{Error: module.Errorf("%v", err)}
		}
	}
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

// A project name alone is not proof that we created a container.
func checkOwned(st modState, cs []container) error {
	for _, c := range cs {
		ref := st.Completed
		if ref == nil || ref.Hash != c.hash() {
			ref = st.Target
		}
		if ref == nil || ref.Hash != c.hash() {
			ref = st.Superseded[c.ID]
		}
		if ref == nil || ref.Hash != c.hash() || ref.Version != "" && ref.Version != c.version() || ref.ImageID != "" && ref.ImageID != c.ImageID {
			return fmt.Errorf("container %s does not match the recorded release", c.Name)
		}
	}
	return nil
}

func checkRemoval(ctx context.Context, e engine, req module.Request) error {
	st, err := readState(req.Dir)
	if err != nil {
		return err
	}
	cs, err := e.Containers(ctx, project(req))
	if err != nil {
		return err
	}
	if err := checkOwned(st, cs); err != nil {
		return err
	}
	if st.unfinished(cs) {
		return errors.New("cannot confirm the unfinished target was approved for removal")
	}
	if st.Completed == nil {
		return nil
	}
	p, err := requestParams(req)
	if err != nil {
		return err
	}
	r, err := render(req, p)
	if err != nil {
		return err
	}
	if st.Completed.Hash != r.Hash || st.Completed.Version != req.Artifact.Version {
		return errors.New("the completed release is not the one approved for removal")
	}
	if req.Artifact.Digest != "" && len(cs) > 0 {
		return verifyImages(ctx, e, req.Artifact, st.Completed.Version, cs)
	}
	return nil
}

func (st modState) unfinished(cs []container) bool {
	if st.Target != nil {
		return true
	}
	for _, c := range cs {
		if st.Superseded[c.ID] != nil {
			return true
		}
	}
	return false
}
