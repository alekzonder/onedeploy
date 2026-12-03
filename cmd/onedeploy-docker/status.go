package main

import (
	"context"
	"io"
	"sort"

	"github.com/alekzonder/onedeploy/pkg/module"
)

// status reports the release that completed last, the containers of the
// service and whether they are what the request describes.
func status(ctx context.Context, e engine, req module.Request, _ io.Writer) module.StatusResponse {
	fail := func(err error) module.StatusResponse {
		return module.StatusResponse{Instances: []module.Instance{}, Error: module.Errorf("%v", err)}
	}
	st, err := readState(req.Dir)
	if err != nil {
		return fail(err)
	}
	cs, err := e.Containers(ctx, project(req))
	if err != nil {
		return fail(err)
	}
	completed := st.Completed
	resp := module.StatusResponse{
		Present:    len(cs) > 0 || completed != nil,
		InProgress: st.Target != nil,
		Instances:  make([]module.Instance, 0, len(cs)),
	}
	if completed != nil {
		resp.Version, resp.Revision, resp.ConfigHash = completed.Version, completed.Revision, completed.Hash
		resp.Wanted = completed.Replicas
	}
	var p Params
	if hasParams(req.Params) || req.Artifact.Ref != "" {
		if p, err = decodeParams(req.Params); err != nil {
			return fail(err)
		}
	}
	if hasParams(req.Params) {
		resp.Wanted = p.Replicas
	}
	allCompleted := true
	for _, c := range cs {
		serving := servesBy(st, c)
		if serving {
			resp.Serving++
		}
		allCompleted = allCompleted && serving && completed != nil && c.hash() == completed.Hash
		resp.Instances = append(resp.Instances, module.Instance{
			ID:         c.ID,
			Name:       c.Name,
			Version:    c.version(),
			ConfigHash: c.hash(),
			State:      c.State,
			Health:     c.Health,
			Serving:    serving,
			StartedAt:  c.StartedAt,
			Restarts:   c.Restarts,
		})
	}
	sort.Slice(resp.Instances, func(i, j int) bool { return resp.Instances[i].Name < resp.Instances[j].Name })
	if req.Artifact.Ref != "" && completed != nil && !resp.InProgress && allCompleted && resp.Serving == resp.Wanted {
		r, err := render(req, p)
		if err != nil {
			return fail(err)
		}
		resp.Converged = r.Hash == completed.Hash
	}
	return resp
}

// hasParams reports whether a request carries params.
func hasParams(raw []byte) bool {
	return len(raw) > 0 && string(raw) != "null"
}
