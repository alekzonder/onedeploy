package main

import (
	"context"
	"fmt"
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
	if req.Guarded {
		if err := checkOwned(st, cs); err != nil {
			return fail(err)
		}
	}
	completed := st.Completed
	resp := module.StatusResponse{
		Present:    len(cs) > 0 || completed != nil,
		InProgress: st.unfinished(cs),
		Instances:  make([]module.Instance, 0, len(cs)),
	}
	if completed != nil {
		resp.Version, resp.Revision, resp.ConfigHash = completed.Version, completed.Revision, completed.Hash
		resp.Wanted = completed.Replicas
	}
	// A request that names an artifact describes a whole service: absent
	// params are the defaults. One without asks only what is there.
	var hash string
	if req.Artifact.Ref != "" {
		p, err := requestParams(req)
		if err != nil {
			return fail(err)
		}
		resp.Wanted = p.Replicas
		r, err := render(req, p)
		if err != nil {
			return fail(err)
		}
		hash = r.Hash
		resp.TargetServing = new(int)
	}
	var matching []container

	for _, c := range cs {
		serving := servesBy(st, c)
		if serving {
			resp.Serving++
			if c.hash() == hash && hash != "" && c.version() == req.Artifact.Version {
				matching = append(matching, c)
			}
		}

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
	if hash != "" {
		if err := verifyImages(ctx, e, req.Artifact, req.Artifact.Version, matching); err != nil {
			return fail(err)
		}
		*resp.TargetServing = len(matching)
		resp.Converged = completed != nil && !resp.InProgress && completed.Hash == hash &&
			completed.Version == req.Artifact.Version && len(matching) == resp.Wanted && len(cs) == resp.Wanted
		if resp.Converged {
			resp.Digest = req.Artifact.Digest
		}
	}
	return resp
}

func verifyImages(ctx context.Context, e engine, a module.Artifact, version string, cs []container) error {
	if len(cs) == 0 || a.Digest == "" {
		return nil
	}
	id, err := e.ImageID(ctx, imageName(a))
	if err != nil {
		return err
	}
	for _, c := range cs {
		if version != a.Version || c.version() != a.Version || c.ImageID != id {
			return fmt.Errorf("container %s does not match version %s and digest %s", c.Name, a.Version, a.Digest)
		}
	}
	return nil
}
