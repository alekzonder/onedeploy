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
	"sync"
	"time"

	"github.com/alekzonder/onedeploy/internal/fsutil"
	"github.com/alekzonder/onedeploy/pkg/module"
)

const (
	pollInterval = time.Second
	keepsServing = "; the previous version keeps serving"
)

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

	name    string   // compose project
	r       rendered // the target
	st      modState
	changed bool
	// same is set when the target is the version that completed last: a
	// re-release, a rescale or a repair.
	same    bool
	created map[string]bool // containers this call created
	// switched is set once all of the target are healthy and the other
	// containers are being removed: from then on the target serves.
	switched bool
}

// release replaces the containers of the service by containers of the
// request without a moment in which fewer than the wanted number of healthy
// containers serve (strategy rolling). A call that was interrupted is
// simply made again: state.json and the containers say where it stopped.
func release(ctx context.Context, e engine, req module.Request, p Params, log io.Writer, clk clock) module.Response {
	rel := &releaser{
		ctx: ctx, e: e, req: req, p: p, log: &lockedWriter{w: log}, clock: clk,
		name: project(req), created: map[string]bool{},
	}
	if err := rel.run(); err != nil {
		return module.Response{Changed: rel.changed, Error: module.Errorf("%v", err)}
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
	if rel.st, err = readState(rel.req.Dir); err != nil {
		return err
	}
	cs, err := rel.e.Containers(rel.ctx, rel.name)
	if err != nil {
		return err
	}
	if cs, err = rel.removeLeftovers(cs); err != nil {
		return err
	}
	var other, target []container
	for _, c := range cs {
		if c.hash() == r.Hash {
			target = append(target, c)
		} else {
			other = append(other, c)
		}
	}
	if err := rel.writeFiles(); err != nil {
		return err
	}
	if err := rel.markTarget(); err != nil {
		return err
	}
	if len(other) > 0 && rel.p.Rollout.Strategy == "recreate" {
		err = rel.recreate(other, target)
	} else {
		err = rel.converge(other, target)
	}
	if err != nil {
		return rel.recover(err)
	}
	return rel.complete()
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

// writeFiles writes the env file and the compose file of the target;
// their names are their content, so writing them again changes nothing.
func (rel *releaser) writeFiles() error {
	if err := os.MkdirAll(rel.req.Dir, 0o755); err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(rel.path(rel.r.EnvFile), []byte(rel.r.Env), 0o644); err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(rel.path(rel.r.ComposeFile), []byte(rel.r.Compose), 0o644)
}

// saveState writes state.json; drained containers that are gone are
// dropped.
func (rel *releaser) saveState() error {
	var exist map[string]bool
	if cs, err := rel.e.Containers(rel.ctx, rel.name); err == nil {
		exist = map[string]bool{}
		for _, c := range cs {
			exist[c.ID] = true
		}
	}
	return writeState(rel.req.Dir, rel.st, exist)
}

// markTarget records the release in progress before its first compose up;
// a release of the completed version has none.
func (rel *releaser) markTarget() error {
	rel.same = rel.st.Completed != nil && rel.st.Completed.Hash == rel.r.Hash
	var want *stateRef
	if !rel.same {
		want = &stateRef{Hash: rel.r.Hash, Compose: rel.r.ComposeFile}
	}
	if (want == nil) == (rel.st.Target == nil) && (want == nil || *want == *rel.st.Target) {
		return nil
	}
	rel.st.Target = want
	return rel.saveState()
}

// complete records the target as completed, then deletes what no longer
// belongs to the service.
func (rel *releaser) complete() error {
	rel.st.Completed = &stateRef{
		Hash: rel.r.Hash, Compose: rel.r.ComposeFile, Replicas: rel.p.Replicas, Version: rel.req.Artifact.Version,
	}
	rel.st.Target, rel.st.Drained = nil, []string{}
	if err := rel.saveState(); err != nil {
		return err
	}
	rel.pruneFiles()
	rel.pruneImages()
	return nil
}

// serves reports whether a proxy sends the container traffic: it runs, is
// not drained and is healthy or has no healthcheck.
func (rel *releaser) serves(c container) bool {
	return c.State == "running" && !rel.st.drained(c.ID) && (c.Health == "healthy" || c.Health == "none")
}

// ready reports whether a container a call waits for is healthy; one
// without a healthcheck must have run for rollout.settle.
func (rel *releaser) ready(c container) bool {
	if !rel.serves(c) {
		return false
	}
	return c.Health != "none" || rel.clock.Now().Sub(c.StartedAt) >= time.Duration(rel.p.Rollout.Settle)
}

// up runs compose up of file with scale containers and returns those it
// created. A scale below the containers that exist would make compose
// remove some, so it is refused.
func (rel *releaser) up(file string, scale int) ([]container, error) {
	before, err := rel.e.Containers(rel.ctx, rel.name)
	if err != nil {
		return nil, err
	}
	if scale < len(before) {
		return nil, fmt.Errorf("compose up with %d containers would remove some of the %d there", scale, len(before))
	}
	rel.changed = true
	fmt.Fprintf(rel.log, "compose up %s with %d containers of %s\n", rel.name, scale, file)
	upErr := rel.e.ComposeUp(rel.ctx, rel.req.Dir, rel.name, file, scale, rel.log)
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
			rel.created[c.ID] = true
		}
	}
	return created, upErr
}

// waitHealthy waits up to rollout.timeout until all of want are ready. A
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

// pending is the names of the containers of want that are not ready yet.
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
		case !rel.ready(c):
			pending = append(pending, c.Name)
		}
	}
	return pending, nil
}

// drainAndRemove records the containers as drained, runs drain.command in
// those that serve, waits drain.wait once, then stops and removes all of
// them at once.
func (rel *releaser) drainAndRemove(cs []container) error {
	if len(cs) == 0 {
		return nil
	}
	rel.changed = true
	var serving []container
	for _, c := range cs {
		if rel.serves(c) {
			serving = append(serving, c)
		}
		rel.st.addDrained(c.ID)
	}
	if err := rel.saveState(); err != nil {
		return err
	}
	if command := rel.p.Drain.Command; command != "" && len(serving) > 0 {
		for _, c := range serving {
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
	errs := make([]error, len(cs))
	var wg sync.WaitGroup
	for i, c := range cs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fmt.Fprintf(rel.log, "stop %s\n", c.Name)
			if errs[i] = rel.e.Stop(rel.ctx, c.ID, time.Duration(rel.p.StopGrace)); errs[i] != nil {
				return
			}
			fmt.Fprintf(rel.log, "remove %s\n", c.Name)
			errs[i] = rel.e.Remove(rel.ctx, c.ID)
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

// removeAll removes containers: one that serves is drained and stopped
// with its grace, the others are removed at once.
func (rel *releaser) removeAll(cs []container) error {
	var serving []container
	var errs []error
	for _, c := range cs {
		if rel.serves(c) {
			serving = append(serving, c)
			continue
		}
		rel.changed = true
		fmt.Fprintf(rel.log, "remove %s\n", c.Name)
		if err := rel.e.Remove(rel.ctx, c.ID); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(append(errs, rel.drainAndRemove(serving))...)
}

// splitKeep keeps n containers: those that serve first, then the oldest
// by compose's number and creation; the rest is surplus.
func (rel *releaser) splitKeep(cs []container, n int) (keep, surplus []container) {
	sorted := append([]container(nil), cs...)
	sort.SliceStable(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if sa, sb := rel.serves(a), rel.serves(b); sa != sb {
			return sa
		}
		if a.Number != b.Number {
			return a.Number < b.Number
		}
		return a.Created.Before(b.Created)
	})
	n = min(n, len(sorted))
	return sorted[:n], sorted[n:]
}

// converge makes replicas healthy containers of the target, then drains
// and removes the other ones and the surplus. A container of the target
// that is unhealthy or drained is not counted: it is replaced and removed.
func (rel *releaser) converge(other, target []container) error {
	replicas := rel.p.Replicas
	var candidates, broken []container
	for _, c := range target {
		if c.Health == "unhealthy" || rel.st.drained(c.ID) {
			broken = append(broken, c)
		} else {
			candidates = append(candidates, c)
		}
	}
	pool := candidates
	if need := replicas - len(candidates); need > 0 {
		created, err := rel.up(rel.r.ComposeFile, len(other)+len(target)+need)
		if err != nil {
			return err
		}
		pool = append(append([]container(nil), candidates...), created...)
	}
	if len(pool) < replicas {
		return fmt.Errorf("only %d of the %d containers wanted exist after compose up", len(pool), replicas)
	}
	keep, surplus := rel.splitKeep(pool, replicas)
	if err := rel.waitHealthy(keep); err != nil {
		return err
	}
	if len(other) > 0 {
		fmt.Fprintf(rel.log, "settle %s\n", rel.p.Rollout.Settle)
		if err := rel.clock.Sleep(rel.ctx, time.Duration(rel.p.Rollout.Settle)); err != nil {
			return fmt.Errorf("stopped while settling: %w", err)
		}
	}
	rel.switched = true
	return rel.drainAndRemove(append(append(other, broken...), surplus...))
}

// recreate removes the other containers before it starts the target.
func (rel *releaser) recreate(other, target []container) error {
	if err := rel.drainAndRemove(other); err != nil {
		return err
	}
	return rel.converge(nil, target)
}

// recover leaves the service in the best state it can after err. A
// cancelled call has no time for that and leaves it to the next one,
// which finds the target in state.json.
func (rel *releaser) recover(err error) error {
	if rel.ctx.Err() != nil {
		return fmt.Errorf("%w%s", err, rel.describe())
	}
	cs, e := rel.e.Containers(rel.ctx, rel.name)
	if e != nil {
		return fmt.Errorf("%w; cannot see the containers: %w", err, e)
	}
	var target, servingTarget, created, stale []container
	otherServing, completedServing := false, false
	for _, c := range cs {
		completed := rel.st.Completed != nil && c.hash() == rel.st.Completed.Hash
		switch {
		case c.hash() != rel.r.Hash:
			otherServing = otherServing || rel.serves(c)
			completedServing = completedServing || (completed && rel.serves(c))
			if !completed {
				stale = append(stale, c) // of an interrupted release before
			}
		case rel.serves(c):
			servingTarget = append(servingTarget, c)
			target = append(target, c)
		default:
			target = append(target, c)
		}
		if rel.created[c.ID] && c.hash() == rel.r.Hash {
			created = append(created, c)
		}
	}
	switch {
	case rel.same:
		// Never another version in place of the completed one.
		rel.discard(created)
	case rel.switched:
		// The target served in full: serving containers are never removed
		// in favour of ones that do not serve.
		rel.discard(subtract(target, servingTarget))
	case otherServing:
		// What is not the completed version goes, once that one serves:
		// never two versions next to it.
		if completedServing {
			target = append(target, stale...)
		}
		rel.discard(target)
		rel.dropTarget()
	case rel.st.Completed != nil && rel.exists(rel.st.Completed.Compose):
		return rel.startCompleted(err, cs)
	default:
		rel.discard(target)
		rel.dropTarget()
	}
	return fmt.Errorf("%w%s", err, rel.describe())
}

func (rel *releaser) exists(name string) bool {
	_, err := os.Stat(rel.path(name))
	return err == nil
}

func subtract(cs, minus []container) []container {
	drop := map[string]bool{}
	for _, c := range minus {
		drop[c.ID] = true
	}
	var out []container
	for _, c := range cs {
		if !drop[c.ID] {
			out = append(out, c)
		}
	}
	return out
}

// dropTarget records that no release is in progress any more.
func (rel *releaser) dropTarget() {
	rel.st.Target = nil
	if err := rel.saveState(); err != nil {
		fmt.Fprintf(rel.log, "write %s: %v\n", stateFile, err)
	}
}

// discard removes containers after a failure; errors are logged.
func (rel *releaser) discard(cs []container) {
	if err := rel.removeAll(cs); err != nil {
		fmt.Fprintf(rel.log, "remove the containers: %v\n", err)
	}
}

// startCompleted removes every container of the project (none serves) and
// starts the completed version with its replicas.
func (rel *releaser) startCompleted(err error, cs []container) error {
	if e := rel.removeAll(cs); e != nil {
		return fmt.Errorf("%w; cannot remove the containers to start the previous version: %w", err, e)
	}
	c := rel.st.Completed
	fmt.Fprintf(rel.log, "start the previous version %s again\n", c.Version)
	created, e := rel.up(c.Compose, max(c.Replicas, 1))
	if e == nil {
		e = rel.waitHealthy(created)
	}
	rel.dropTarget()
	if e != nil {
		return fmt.Errorf("%w; starting the previous version failed: %w", err, e)
	}
	return fmt.Errorf("%w; the previous version was started again", err)
}

// describe says what serves after a failure, read with a few seconds of
// its own when the call's time is up.
func (rel *releaser) describe() string {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(rel.ctx), 5*time.Second)
	defer cancel()
	cs, err := rel.e.Containers(ctx, rel.name)
	if err != nil {
		return ""
	}
	serving := 0
	for _, c := range cs {
		if !rel.serves(c) {
			continue
		}
		if c.hash() != rel.r.Hash {
			return keepsServing
		}
		serving++
	}
	if serving < rel.p.Replicas {
		return fmt.Sprintf("; the service is degraded: %d of %d instances serve", serving, rel.p.Replicas)
	}
	return ""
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

// pruneFiles deletes the compose and env files that neither the completed
// version nor a container of the project needs.
func (rel *releaser) pruneFiles() {
	cs, err := rel.e.Containers(rel.ctx, rel.name)
	if err != nil {
		return
	}
	keep := map[string]bool{rel.st.Completed.Compose: true}
	for _, c := range cs {
		if c.hash() != "" {
			keep[composeFileName(c.hash())] = true
		}
	}
	for name := range keep {
		text, _ := os.ReadFile(rel.path(name))
		for _, env := range envRefRe.FindAllString(string(text), -1) {
			keep[env] = true
		}
	}
	entries, err := os.ReadDir(rel.req.Dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if keep[name] || (!composeNameRe.MatchString(name) && !envNameRe.MatchString(name)) {
			continue
		}
		fmt.Fprintf(rel.log, "delete %s\n", name)
		if err := os.Remove(rel.path(name)); err != nil {
			fmt.Fprintf(rel.log, "delete %s: %v\n", name, err)
		}
	}
}
