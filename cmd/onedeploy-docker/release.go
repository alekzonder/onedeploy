package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/alekzonder/onedeploy/internal/fsutil"
	"github.com/alekzonder/onedeploy/pkg/module"
)

const (
	pollInterval = time.Second
	keepsServing = "; the previous version keeps serving"

	composeNext = "compose.next.yaml"
	composePrev = "compose.prev.yaml"
	envNext     = envFileName + ".next"
	envPrev     = envFileName + ".prev"
)

// releaseFile is a file the module keeps in the service's directory: the
// current one, the next one while a release is in progress and the previous
// one, kept to go back to.
type releaseFile struct {
	cur, next, prev string
	of              func(rendered) string // the text of the file
}

var releaseFiles = []releaseFile{
	{composeFile, composeNext, composePrev, func(r rendered) string { return r.Compose }},
	{envFileName, envNext, envPrev, func(r rendered) string { return r.Env }},
}

// clock is the time of a release.
type clock interface {
	Now() time.Time
	// Sleep waits for d or until ctx is done, then returns ctx.Err().
	Sleep(ctx context.Context, d time.Duration) error
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

func (realClock) Sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
	return ctx.Err()
}

// releaser is one release call.
type releaser struct {
	ctx   context.Context
	e     engine
	req   module.Request
	p     Params
	log   io.Writer
	clock clock

	name     string   // compose project
	r        rendered // the target
	changed  bool
	promoted bool // this call replaced the current files
	// oldServing is true while containers of another config still serve.
	oldServing bool
}

// release replaces the containers of the service by containers of the
// request without a moment in which fewer than the wanted number of healthy
// containers serve (strategy rolling). A call that was interrupted is
// simply made again: it goes on from where the containers are.
func release(ctx context.Context, e engine, req module.Request, p Params, log io.Writer, clk clock) module.Response {
	rel := &releaser{ctx: ctx, e: e, req: req, p: p, log: log, clock: clk, name: project(req)}
	if err := rel.run(); err != nil {
		msg := err.Error()
		if rel.oldServing {
			msg += keepsServing
		}
		return module.Response{Changed: rel.changed, Error: module.Errorf("%s", msg)}
	}
	return module.Response{Changed: rel.changed}
}

func (rel *releaser) run() error {
	if err := checkSecretFiles(rel.req); err != nil {
		return err
	}
	r, err := render(rel.req, rel.p)
	if err != nil {
		return err
	}
	rel.r = r
	cs, err := rel.e.Containers(rel.ctx, rel.name)
	if err != nil {
		return err
	}
	if cs, err = rel.removeLeftovers(cs); err != nil {
		return err
	}
	var old, cur []container
	for _, c := range cs {
		if c.hash() == r.Hash {
			cur = append(cur, c)
		} else {
			old = append(old, c)
		}
	}
	rel.oldServing = len(old) > 0
	if err := rel.writeNext(); err != nil {
		return err
	}
	switch {
	case len(old) == 0 && len(cur) == 0:
		err = rel.first()
	case len(old) == 0:
		err = rel.rescale(cur)
	case rel.p.Rollout.Strategy == "recreate":
		err = rel.recreate(old, cur)
	default:
		err = rel.rolling(old, cur)
	}
	if err != nil {
		return err
	}
	rel.pruneImages()
	return nil
}

// removeLeftovers removes the containers that do not run: they are left by
// a failed or interrupted attempt, serve nothing, and "compose up" would
// start them again.
func (rel *releaser) removeLeftovers(cs []container) ([]container, error) {
	var kept []container
	for _, c := range cs {
		switch c.State {
		case "exited", "dead", "created":
			rel.changed = true
			fmt.Fprintf(rel.log, "remove %s: %s, left by an earlier attempt\n", c.Name, c.State)
			if err := rel.e.Remove(rel.ctx, c.ID); err != nil {
				return nil, err
			}
		default:
			kept = append(kept, c)
		}
	}
	return kept, nil
}

func (rel *releaser) path(name string) string { return filepath.Join(rel.req.Dir, name) }

// writeNext writes the files of the target as *.next; those of an
// interrupted call are overwritten.
func (rel *releaser) writeNext() error {
	if err := os.MkdirAll(rel.req.Dir, 0o755); err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(rel.path(composeNext), []byte(rel.r.Compose), 0o644); err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(rel.path(envNext), []byte(rel.r.Env), 0o644)
}

// promote makes the *.next files the current ones and keeps the current
// ones as *.prev. The files are one pair: when both are those of the target
// already (an interrupted call promoted them), nothing changes, *.prev
// included.
func (rel *releaser) promote() error {
	same := true
	for _, f := range releaseFiles {
		cur, err := os.ReadFile(rel.path(f.cur))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err != nil || string(cur) != f.of(rel.r) {
			same = false
		}
	}
	if same {
		for _, f := range releaseFiles {
			if err := removeIfExists(rel.path(f.next)); err != nil {
				return err
			}
		}
		return nil
	}
	for _, f := range releaseFiles {
		cur, err := os.ReadFile(rel.path(f.cur))
		switch {
		case err == nil:
			err = fsutil.WriteFileAtomic(rel.path(f.prev), cur, 0o644)
		case errors.Is(err, os.ErrNotExist):
			err = removeIfExists(rel.path(f.prev))
		}
		if err != nil {
			return err
		}
	}
	rel.changed, rel.promoted = true, true
	for _, f := range releaseFiles {
		fmt.Fprintf(rel.log, "promote %s to %s\n", f.next, f.cur)
		if err := os.Rename(rel.path(f.next), rel.path(f.cur)); err != nil {
			return err
		}
	}
	return nil
}

// restore brings back the *.prev files; a file this call created where
// there was none is removed.
func (rel *releaser) restore() error {
	for _, f := range releaseFiles {
		_, err := os.Stat(rel.path(f.prev))
		switch {
		case err == nil:
			fmt.Fprintf(rel.log, "restore %s from %s\n", f.cur, f.prev)
			err = os.Rename(rel.path(f.prev), rel.path(f.cur))
		case errors.Is(err, os.ErrNotExist) && rel.promoted:
			fmt.Fprintf(rel.log, "delete %s\n", f.cur)
			err = removeIfExists(rel.path(f.cur))
		case errors.Is(err, os.ErrNotExist):
			err = nil
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// up runs compose up with scale containers and returns those it created.
// A scale below the containers that exist would make compose remove some,
// so it is refused.
func (rel *releaser) up(scale int) ([]container, error) {
	before, err := rel.e.Containers(rel.ctx, rel.name)
	if err != nil {
		return nil, err
	}
	if scale < len(before) {
		return nil, fmt.Errorf("compose up with %d containers would remove some of the %d there", scale, len(before))
	}
	rel.changed = true
	fmt.Fprintf(rel.log, "compose up %s with %d containers\n", rel.name, scale)
	upErr := rel.e.ComposeUp(rel.ctx, rel.req.Dir, rel.name, composeFile, scale, rel.log)
	after, err := rel.e.Containers(rel.ctx, rel.name)
	if err != nil {
		return nil, errors.Join(upErr, err)
	}
	known := map[string]bool{}
	for _, c := range before {
		known[c.ID] = true
	}
	var created []container
	for _, c := range after {
		if !known[c.ID] {
			created = append(created, c)
		}
	}
	return created, upErr
}

// healthy reports whether a proxy may send the container traffic; one
// without a healthcheck must have run for rollout.settle.
func (rel *releaser) healthy(c container) bool {
	if c.State != "running" {
		return false
	}
	if c.Health == "none" {
		return rel.clock.Now().Sub(c.StartedAt) >= time.Duration(rel.p.Rollout.Settle)
	}
	return c.Health == "healthy"
}

// waitHealthy waits up to rollout.timeout until all of want are healthy. A
// container that stops or restarts fails the wait at once.
func (rel *releaser) waitHealthy(want []container) error {
	timeout := time.Duration(rel.p.Rollout.Timeout)
	deadline := rel.clock.Now().Add(timeout)
	logged := false
	for {
		cs, err := rel.e.Containers(rel.ctx, rel.name)
		if err != nil {
			return err
		}
		pending, err := rel.pending(want, cs)
		if err != nil || len(pending) == 0 {
			return err
		}
		names := strings.Join(pending, ", ")
		if !logged {
			logged = true
			fmt.Fprintf(rel.log, "wait until %s are healthy\n", names)
		}
		if !rel.clock.Now().Before(deadline) {
			return fmt.Errorf("%s did not become healthy within %s", names, timeout)
		}
		if err := rel.clock.Sleep(rel.ctx, pollInterval); err != nil {
			return fmt.Errorf("stopped while waiting for %s to become healthy: %w", names, err)
		}
	}
}

// pending is the names of the containers of want that are not healthy yet.
func (rel *releaser) pending(want, cs []container) ([]string, error) {
	byID := map[string]container{}
	for _, c := range cs {
		byID[c.ID] = c
	}
	var pending []string
	for _, w := range want {
		c, ok := byID[w.ID]
		switch {
		case !ok:
			return nil, fmt.Errorf("container %s is gone", w.Name)
		case c.State == "exited" || c.State == "dead":
			return nil, fmt.Errorf("container %s stopped: its state is %s", c.Name, c.State)
		case c.State == "restarting" || c.Restarts > w.Restarts:
			return nil, fmt.Errorf("container %s restarted: its state is %s", c.Name, c.State)
		case !rel.healthy(c):
			pending = append(pending, c.Name)
		}
	}
	return pending, nil
}

// drainAndRemove runs drain.command in every running container, waits
// drain.wait once, then stops and removes them.
func (rel *releaser) drainAndRemove(cs []container) error {
	if len(cs) == 0 {
		return nil
	}
	rel.changed = true
	if command := rel.p.Drain.Command; command != "" {
		for _, c := range cs {
			if c.State != "running" {
				continue
			}
			fmt.Fprintf(rel.log, "drain %s\n", c.Name)
			if err := rel.e.Exec(rel.ctx, c.ID, command); err != nil {
				fmt.Fprintf(rel.log, "drain %s: %v\n", c.Name, err)
			}
		}
		fmt.Fprintf(rel.log, "wait %s for the drain\n", rel.p.Drain.Wait)
		if err := rel.clock.Sleep(rel.ctx, time.Duration(rel.p.Drain.Wait)); err != nil {
			return fmt.Errorf("stopped while draining: %w", err)
		}
	}
	for _, c := range cs {
		fmt.Fprintf(rel.log, "stop %s\n", c.Name)
		if err := rel.e.Stop(rel.ctx, c.ID, time.Duration(rel.p.StopGrace)); err != nil {
			return err
		}
		fmt.Fprintf(rel.log, "remove %s\n", c.Name)
		if err := rel.e.Remove(rel.ctx, c.ID); err != nil {
			return err
		}
	}
	return nil
}

// fail undoes what the call started before err: the containers it created
// go and, with restore, the previous files come back. A cancelled call has
// no time for that and leaves it to the next one.
func (rel *releaser) fail(err error, created []container, restore bool) error {
	if rel.ctx.Err() != nil {
		return err
	}
	if e := rel.drainAndRemove(created); e != nil {
		fmt.Fprintf(rel.log, "remove the new containers: %v\n", e)
	}
	if restore {
		if e := rel.restore(); e != nil {
			fmt.Fprintf(rel.log, "restore the previous files: %v\n", e)
		}
	}
	return err
}

// splitNewest keeps the n oldest containers; the rest is surplus.
func splitNewest(cs []container, n int) (keep, surplus []container) {
	sorted := append([]container(nil), cs...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if !sorted[i].StartedAt.Equal(sorted[j].StartedAt) {
			return sorted[i].StartedAt.Before(sorted[j].StartedAt)
		}
		return sorted[i].Name < sorted[j].Name
	})
	if n > len(sorted) {
		n = len(sorted)
	}
	return sorted[:n], sorted[n:]
}

// first starts the service where none of its containers is.
func (rel *releaser) first() error {
	if err := rel.promote(); err != nil {
		return err
	}
	created, err := rel.up(rel.p.Replicas)
	if err == nil {
		err = rel.waitHealthy(created)
	}
	if err != nil {
		return rel.fail(err, created, rel.promoted)
	}
	return nil
}

// rescale adds or removes containers of the target; only replicas may
// have changed.
func (rel *releaser) rescale(cur []container) error {
	if err := rel.promote(); err != nil {
		return err
	}
	replicas := rel.p.Replicas
	switch {
	case len(cur) < replicas:
		created, err := rel.up(replicas)
		if err == nil {
			err = rel.waitHealthy(append(cur, created...))
		}
		if err != nil {
			return rel.fail(err, created, false)
		}
		return nil
	case len(cur) > replicas:
		keep, surplus := splitNewest(cur, replicas)
		if err := rel.waitHealthy(keep); err != nil {
			return err
		}
		return rel.drainAndRemove(surplus)
	}
	return rel.waitHealthy(cur)
}

// rolling starts the target next to the old containers and removes the old
// ones once all of the target are healthy.
func (rel *releaser) rolling(old, cur []container) error {
	if err := rel.promote(); err != nil {
		return err
	}
	replicas := rel.p.Replicas
	var created []container
	if need := replicas - len(cur); need > 0 {
		var err error
		if created, err = rel.up(len(old) + replicas); err != nil {
			return rel.fail(err, created, true)
		}
	}
	all := append(append([]container(nil), cur...), created...)
	if err := rel.waitHealthy(all); err != nil {
		return rel.fail(err, created, true)
	}
	fmt.Fprintf(rel.log, "settle %s\n", rel.p.Rollout.Settle)
	if err := rel.clock.Sleep(rel.ctx, time.Duration(rel.p.Rollout.Settle)); err != nil {
		return fmt.Errorf("stopped while settling: %w", err)
	}
	_, surplus := splitNewest(all, replicas)
	rel.oldServing = false
	return rel.drainAndRemove(append(old, surplus...))
}

// recreate removes the old containers before it starts the target; when
// the target does not become healthy, the previous version is started
// again.
func (rel *releaser) recreate(old, cur []container) error {
	if err := rel.promote(); err != nil {
		return err
	}
	rel.oldServing = false
	if err := rel.drainAndRemove(old); err != nil {
		return err
	}
	replicas := rel.p.Replicas
	var created []container
	var err error
	if len(cur) < replicas {
		created, err = rel.up(replicas)
	}
	all := append(append([]container(nil), cur...), created...)
	if err == nil {
		err = rel.waitHealthy(all)
	}
	if err != nil {
		return rel.startPrevious(err, len(old)+len(cur), created)
	}
	_, surplus := splitNewest(all, replicas)
	return rel.drainAndRemove(surplus)
}

// startPrevious is the way back of a failed recreate.
func (rel *releaser) startPrevious(err error, scale int, created []container) error {
	if rel.ctx.Err() != nil {
		return err
	}
	_, noPrevious := os.Stat(rel.path(composePrev))
	err = rel.fail(err, created, true)
	if noPrevious != nil {
		return fmt.Errorf("%w; there are no files of the previous version to start it again", err)
	}
	if _, e := rel.up(scale); e != nil {
		return fmt.Errorf("%w; starting the previous version failed: %w", err, e)
	}
	return fmt.Errorf("%w; the previous version was started again", err)
}

// pruneImages removes the local images of the ref beyond the keep_images
// newest, never the one released. It never fails the release.
func (rel *releaser) pruneImages() {
	ref := rel.req.Artifact.Ref
	running := ref + ":" + rel.req.Artifact.Version
	images, err := rel.e.LocalImages(rel.ctx, ref)
	if err != nil {
		fmt.Fprintf(rel.log, "list the images of %s: %v\n", ref, err)
		return
	}
	for i, image := range images {
		if i < rel.p.KeepImages || image == running {
			continue
		}
		fmt.Fprintf(rel.log, "remove image %s\n", image)
		if err := rel.e.RemoveImage(rel.ctx, image); err != nil {
			fmt.Fprintf(rel.log, "remove image %s: %v\n", image, err)
		}
	}
}
