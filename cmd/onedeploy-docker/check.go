package main

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/alekzonder/onedeploy/pkg/module"
)

const revisionLabel = "org.opencontainers.image.revision"

const noHealthcheckWarning = "no healthcheck in params: the image's own HEALTHCHECK is used; " +
	"without one a container counts as healthy after rollout.settle"

// check finds the image of the request in the registry.
func check(ctx context.Context, e engine, req module.Request, log io.Writer) module.CheckResponse {
	p, err := decodeParams(req.Params)
	if err == nil {
		_, err = render(req, p)
	}
	if err != nil {
		return module.CheckResponse{Error: module.Errorf("%v", err)}
	}
	image := req.Artifact.Ref + ":" + req.Artifact.Version
	fmt.Fprintf(log, "inspect %s\n", image)
	img, err := e.Inspect(ctx, image)
	switch {
	case errors.Is(err, errNotFound):
		return module.CheckResponse{Missing: true, Error: module.Errorf("image %s does not exist", image)}
	case err != nil:
		return module.CheckResponse{Error: module.Errorf("cannot read %s: %v", image, err)}
	}
	resp := module.CheckResponse{Artifact: &module.Artifact{
		Ref:      req.Artifact.Ref,
		Version:  req.Artifact.Version,
		Revision: img.Labels[revisionLabel],
		Digest:   img.Digest,
	}}
	if p.Healthcheck == nil {
		resp.Warnings = append(resp.Warnings, noHealthcheckWarning)
	}
	return resp
}
