// Command onedeploy-docker is the onedeploy module that runs services with docker compose.
package main

import (
	"context"
	"io"

	"github.com/alekzonder/onedeploy/internal/version"
	"github.com/alekzonder/onedeploy/pkg/module"
)

// description is what the module says about itself.
func description() module.Description {
	return module.Description{
		Protocol:     module.ProtocolVersion,
		Name:         "docker",
		Version:      version.String(),
		Description:  "Runs a service as a docker compose project with a rolling update",
		ParamsSchema: paramsSchema,
		Slots:        true,
		Digests:      true, Guarded: true,
	}
}

func main() {
	docker := dockerCLI{bin: "docker"}
	module.Main(module.Module{
		Description: description(),
		Check: func(ctx context.Context, req module.Request, log io.Writer) module.CheckResponse {
			return check(ctx, docker, req, log)
		},
		Prepare: func(ctx context.Context, req module.Request, log io.Writer) module.Response {
			return prepare(ctx, docker, req, log)
		},
		Release: func(ctx context.Context, req module.Request, log io.Writer) module.Response {
			p, err := requestParams(req)
			if err != nil {
				return module.Response{Error: module.Errorf("%v", err)}
			}
			return release(ctx, docker, req, p, log, realClock{})
		},
		Remove: func(ctx context.Context, req module.Request, log io.Writer) module.Response {
			return remove(ctx, docker, req, log)
		},
		Status: func(ctx context.Context, req module.Request, log io.Writer) module.StatusResponse {
			return status(ctx, docker, req, log)
		},
	})
}
