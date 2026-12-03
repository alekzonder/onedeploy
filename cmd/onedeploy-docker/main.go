// Command onedeploy-docker is the onedeploy module that runs services with docker compose.
package main

import (
	"context"
	"io"

	"github.com/alekzonder/onedeploy/internal/version"
	"github.com/alekzonder/onedeploy/pkg/module"
)

var errNotImplemented = module.Errorf("not implemented")

func main() {
	docker := dockerCLI{bin: "docker"}
	module.Main(module.Module{
		Description: module.Description{
			Protocol:     module.ProtocolVersion,
			Name:         "docker",
			Version:      version.String(),
			Description:  "Runs a service as a docker compose project with a rolling update",
			ParamsSchema: paramsSchema,
		},
		Check: func(ctx context.Context, req module.Request, log io.Writer) module.CheckResponse {
			return check(ctx, docker, req, log)
		},
		Prepare: func(ctx context.Context, req module.Request, log io.Writer) module.Response {
			return prepare(ctx, docker, req, log)
		},
		Release: func(context.Context, module.Request, io.Writer) module.Response {
			return module.Response{Error: errNotImplemented}
		},
		Remove: func(ctx context.Context, req module.Request, log io.Writer) module.Response {
			return remove(ctx, docker, req, log)
		},
		Status: func(ctx context.Context, req module.Request, log io.Writer) module.StatusResponse {
			return status(ctx, docker, req, log)
		},
	})
}
