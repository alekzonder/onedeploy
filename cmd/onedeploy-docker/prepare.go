package main

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"

	"github.com/alekzonder/onedeploy/pkg/module"
)

// checkSecretFiles requires the regular file <secrets_dir>/<name>/<version>
// for every secret of the request.
func checkSecretFiles(req module.Request) error {
	for _, name := range slices.Sorted(maps.Keys(req.Secrets)) {
		fi, err := os.Stat(secretFile(req, name))
		if err != nil || !fi.Mode().IsRegular() {
			return fmt.Errorf("secret %s version %d: file is missing", name, req.Secrets[name])
		}
	}
	return nil
}

// prepare checks what a release needs and pulls the image ahead of it.
func prepare(ctx context.Context, e engine, req module.Request, log io.Writer) module.Response {
	if err := checkSecretFiles(req); err != nil {
		return module.Response{Error: module.Errorf("%v", err)}
	}
	p, err := decodeParams(req.Params)
	if err == nil {
		_, err = render(req, p)
	}
	if err != nil {
		return module.Response{Error: module.Errorf("%v", err)}
	}
	image := req.Artifact.Ref + ":" + req.Artifact.Version
	fmt.Fprintf(log, "pull %s\n", image)
	if err := e.Pull(ctx, image, log); err != nil {
		return module.Response{Error: module.Errorf("%v", err)}
	}
	return module.Response{}
}
