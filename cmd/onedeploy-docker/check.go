package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/alekzonder/onedeploy/pkg/module"
)

const revisionLabel = "org.opencontainers.image.revision"

const noHealthcheckWarning = "no healthcheck in params: the image's own HEALTHCHECK is used; " +
	"without one a container counts as healthy after rollout.settle"

// minCompose is the first compose plugin that reads env_file format raw.
const minCompose = "2.30.0"

// check finds the image of the request in the registry.
func check(ctx context.Context, e engine, req module.Request, log io.Writer) module.CheckResponse {
	p, err := requestParams(req)
	if err == nil {
		_, err = render(req, p)
	}
	if err != nil {
		return module.CheckResponse{Error: module.Errorf("%v", err)}
	}
	image := imageName(req.Artifact)
	fmt.Fprintf(log, "inspect %s\n", image)
	img, err := e.Inspect(ctx, image)
	switch {
	case errors.Is(err, errNotFound):
		return module.CheckResponse{Missing: true, Error: module.Errorf("image %s does not exist", image)}
	case err != nil:
		return module.CheckResponse{Error: module.Errorf("cannot read %s: %v", image, err)}
	}
	if d := req.Artifact.Digest; d != "" && img.Digest != d {
		return module.CheckResponse{Error: module.Errorf("image %s: unexpected digest %q", image, img.Digest)}
	}
	return module.CheckResponse{
		Artifact: &module.Artifact{
			Ref:      req.Artifact.Ref,
			Version:  req.Artifact.Version,
			Revision: img.Labels[revisionLabel],
			Digest:   img.Digest,
		},
		Downtime:         p.Rollout.Strategy == "recreate",
		ReleaseTimeoutMS: releaseTimeout(p).Milliseconds(),
		Warnings:         warnings(ctx, e, p),
	}
}

// releaseTimeout is the longest a release may need: the rollout and a roll
// back each wait up to rollout.timeout, the settle, the drain and the stop
// of the old version and of the new one, and a minute for docker.
func releaseTimeout(p Params) time.Duration {
	return 2*time.Duration(p.Rollout.Timeout) + time.Duration(p.Rollout.Settle) +
		2*(time.Duration(p.Drain.Wait)+time.Duration(p.StopGrace)) + time.Minute
}

// warnings are what a release may stumble on, without stopping anything.
func warnings(ctx context.Context, e engine, p Params) []string {
	var out []string
	if p.Healthcheck == nil {
		out = append(out, noHealthcheckWarning)
	}
	for _, n := range p.Networks {
		ok, err := e.NetworkExists(ctx, n)
		switch {
		case err != nil:
			out = append(out, fmt.Sprintf("cannot check network %s: %v", n, err))
		case !ok:
			out = append(out, fmt.Sprintf("network %s does not exist on this host", n))
		}
	}
	if h := p.Healthcheck; h != nil && p.Drain.Command != "" {
		if detect := time.Duration(h.Interval) * time.Duration(h.Retries); time.Duration(p.Drain.Wait) <= detect {
			out = append(out, fmt.Sprintf("drain.wait %s is not above healthcheck interval x retries (%s): "+
				"a proxy may still send traffic to a drained container when it stops", p.Drain.Wait, detect))
		}
	}
	v, err := e.ComposeVersion(ctx)
	switch {
	case err != nil:
		out = append(out, fmt.Sprintf("cannot read the version of docker compose: %v", err))
	case versionBefore(v, minCompose):
		out = append(out, fmt.Sprintf("docker compose %s is older than %s, which the module needs (env_file format raw)", v, minCompose))
	}
	return out
}

// versionBefore reports whether the version v ("2.29.7", "2.30.0-desktop.1")
// is below least; a version it cannot read is not.
func versionBefore(v, least string) bool {
	parse := func(s string) ([3]int, bool) {
		var out [3]int
		s, _, _ = strings.Cut(s, "-")
		parts := strings.Split(s, ".")
		if len(parts) < 2 || len(parts) > 3 {
			return out, false
		}
		for i, part := range parts {
			n, err := strconv.Atoi(part)
			if err != nil {
				return out, false
			}
			out[i] = n
		}
		return out, true
	}
	a, ok := parse(v)
	b, _ := parse(least)
	if !ok {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}
