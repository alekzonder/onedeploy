package main

import (
	"context"
	"io"
	"sort"

	"github.com/alekzonder/onedeploy/pkg/module"
)

// status reports the containers of the service.
func status(ctx context.Context, e engine, req module.Request, _ io.Writer) module.StatusResponse {
	cs, err := e.Containers(ctx, project(req))
	if err != nil {
		return module.StatusResponse{Instances: []module.Instance{}, Error: module.Errorf("%v", err)}
	}
	resp := module.StatusResponse{Present: len(cs) > 0, Instances: make([]module.Instance, 0, len(cs))}
	var newest *container
	for i, c := range cs {
		if newest == nil || c.StartedAt.After(newest.StartedAt) {
			newest = &cs[i]
		}
		resp.Instances = append(resp.Instances, module.Instance{
			ID:         c.ID,
			Name:       c.Name,
			Version:    c.version(),
			ConfigHash: c.hash(),
			State:      c.State,
			Health:     c.Health,
			StartedAt:  c.StartedAt,
			Restarts:   c.Restarts,
		})
	}
	sort.Slice(resp.Instances, func(i, j int) bool { return resp.Instances[i].Name < resp.Instances[j].Name })
	if newest != nil {
		resp.Version = newest.version()
		resp.Revision = newest.Labels[labelPrefix+"revision"]
		resp.ConfigHash = newest.hash()
	}
	return resp
}
