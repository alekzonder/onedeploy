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
	module.Main(module.Module{
		Description: module.Description{
			Protocol:     module.ProtocolVersion,
			Name:         "docker",
			Version:      version.String(),
			Description:  "Runs a service as a docker compose project with a rolling update",
			ParamsSchema: paramsSchema,
		},
		Check: func(context.Context, module.Request, io.Writer) module.CheckResponse {
			return module.CheckResponse{Error: errNotImplemented}
		},
		Prepare: func(context.Context, module.Request, io.Writer) module.Response {
			return module.Response{Error: errNotImplemented}
		},
		Release: func(context.Context, module.Request, io.Writer) module.Response {
			return module.Response{Error: errNotImplemented}
		},
		Remove: func(context.Context, module.Request, io.Writer) module.Response {
			return module.Response{Error: errNotImplemented}
		},
		Status: func(context.Context, module.Request, io.Writer) module.StatusResponse {
			return module.StatusResponse{Error: errNotImplemented}
		},
	})
}
