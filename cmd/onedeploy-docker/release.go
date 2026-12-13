package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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
	imageID string
	// same is set when the target is the version that completed last: a
	// re-release, a rescale or a repair.
	same    bool
	created map[string]bool // containers this call created
	// failed is the containers this call saw stop or restart while it
	// waited for them: they do not serve for the rest of the call (serves).
	failed map[string]bool
	// looked is set once the call read state.json and the containers.
	looked bool
	// after is what serves after a failure, read once (whatServes).
	after *afterFailure
}

// afterFailure is what serves after a failed release: the module.Serves
// value and the end of the error.
type afterFailure struct{ serves, text string }

// release replaces the containers of the service by containers of the
// request without a moment in which fewer than the wanted number of healthy
// containers serve (strategy rolling). A call that was interrupted is
// simply made again: state.json and the containers say where it stopped.
func release(ctx context.Context, e engine, req module.Request, p Params, log io.Writer, clk clock) module.Response {
	rel := &releaser{
		ctx: ctx, e: e, req: req, p: p, log: &lockedWriter{w: log}, clock: clk,
		name: project(req), created: map[string]bool{}, failed: map[string]bool{},
	}
	if err := rel.run(); err != nil {
		var serves string
		if rel.looked { // a failure before it says nothing: nothing was touched
			serves, _ = rel.whatServes()
		}
		return module.Response{Changed: rel.changed, Serves: serves, Error: module.Errorf("%v", err)}
	}
	return module.Response{Changed: rel.changed, ConfigHash: rel.r.Hash}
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
	if rel.req.Guarded {
		if err := checkOwned(rel.st, cs); err != nil {
			return err
		}
	}
	if rel.req.Artifact.Digest != "" {
		rel.imageID, err = rel.e.ImageID(rel.ctx, imageName(rel.req.Artifact))
		if err != nil {
			return err
		}
		for _, c := range cs {
			if c.hash() == r.Hash && !rel.matchesImage(c) {
				return fmt.Errorf("container %s does not match %s", c.Name, imageName(rel.req.Artifact))
			}
		}
	}
	rel.looked = true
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
	if rel.p.Rollout.Strategy == "recreate" {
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
	// Only the owner: env values are often passwords.
	if err := os.MkdirAll(rel.req.Dir, 0o700); err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(rel.path(rel.r.EnvFile), []byte(rel.r.Env), 0o600); err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(rel.path(rel.r.ComposeFile), []byte(rel.r.Compose), 0o600)
}

// saveState writes state.json; drained containers that are gone are
// dropped.
func (rel *releaser) saveState() error {
	return rel.saveReplacing(nil)
}

// Transfer ownership before overwriting Target, including on rollback.
func (rel *releaser) saveReplacing(old *stateRef) error {
	var exist map[string]bool
	if cs, err := rel.e.Containers(rel.ctx, rel.name); err == nil {
		exist = map[string]bool{}
		for _, c := range cs {
			exist[c.ID] = true
			if rel.req.Guarded && old != nil && c.hash() == old.Hash {
				if rel.st.Superseded == nil {
					rel.st.Superseded = map[string]*stateRef{}
				}
				rel.st.Superseded[c.ID] = old
			}
		}
		for id := range rel.st.Superseded {
			if !exist[id] {
				delete(rel.st.Superseded, id)
			}
		}
	} else if rel.req.Guarded && old != nil {
		return err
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
		if rel.req.Guarded {
			want.Version = rel.req.Artifact.Version
			want.ImageID = rel.imageID
		}
	}
	if (want == nil) == (rel.st.Target == nil) && (want == nil || *want == *rel.st.Target) {
		return nil
	}
	old := rel.st.Target
	rel.st.Target = want
	return rel.saveReplacing(old)
}

// complete records the target as completed, then deletes what no longer
// belongs to the service.
func (rel *releaser) complete() error {
	rel.st.Completed = &stateRef{
		Hash: rel.r.Hash, Compose: rel.r.ComposeFile, Replicas: rel.p.Replicas,
		ImageID: rel.imageID, Version: rel.req.Artifact.Version, Revision: rel.req.Artifact.Revision,
	}
	rel.st.Target, rel.st.Drained, rel.st.Superseded = nil, []drainedEntry{}, nil
	if err := rel.saveState(); err != nil {
		return err
	}
	rel.pruneFiles()
	rel.pruneImages()
	return nil
}

// serves reports whether a proxy sends the container traffic: it runs, is
// not drained and is healthy or has no healthcheck. A container the call
// saw stop or restart does not serve, whatever a later look finds: docker
// starts it again (restart: unless-stopped), and one that exits at once
// runs for a moment between two restarts, healthy if it has no healthcheck.
func (rel *releaser) serves(c container) bool { return !rel.failed[c.ID] && servesBy(rel.st, c) }

// servesBy is serves by the drained containers of st.
func servesBy(st modState, c container) bool {
	return c.State == "running" && !st.drained(c.ID) && (c.Health == "healthy" || c.Health == "none")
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

func (rel *releaser) matchesImage(c container) bool {
	return rel.imageID == "" || (c.ImageID == rel.imageID && c.version() == rel.req.Artifact.Version)
}

// pending is the names of the containers of want that are not ready yet.
// One that stopped or restarted fails the wait and is recorded in failed.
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
			rel.failed[c.ID] = true
			return nil, fmt.Errorf("container %s stopped: its state is %s", c.Name, c.State)
		case c.State == "restarting" || c.Restarts > w.Restarts:
			rel.failed[c.ID] = true
			return nil, fmt.Errorf("container %s restarted: its state is %s", c.Name, c.State)
		case !rel.matchesImage(c):
			return nil, fmt.Errorf("container %s does not match the requested image digest", c.Name)
		case !rel.ready(c):
			pending = append(pending, c.Name)
		}
	}
	return pending, nil
}

// drainAndRemove drains the containers, waits drain.wait, then stops and
// removes all of them at once.
func (rel *releaser) drainAndRemove(cs []container) error {
	if _, err := rel.drain(cs); err != nil {
		return err
	}
	return rel.stopAndRemove(cs)
}

// drain drains the containers and waits drain.wait; waited says whether it
// waited at all. state.json records every container before its drain
// command runs and again, with the time, once the commands returned: a
// later call runs the command again where it may not have run, and waits
// only what is left of drain.wait where it did.
func (rel *releaser) drain(cs []container) (waited bool, err error) {
	if len(cs) == 0 {
		return false, nil
	}
	rel.changed = true
	command, wait := rel.p.Drain.Command, time.Duration(rel.p.Drain.Wait)
	now := rel.clock.Now()
	var toDrain []container
	var rest time.Duration // what is left of the drains of earlier calls
	for _, c := range cs {
		e := rel.st.entry(c.ID)
		switch {
		case command != "" && c.State == "running" && ((e == nil && rel.serves(c)) || (e != nil && e.At == nil)):
			toDrain = append(toDrain, c)
			rel.st.setDrained(c.ID, nil)
		case e != nil && e.At != nil:
			// A time in the future (a clock stepped back) waits no
			// longer than drain.wait.
			rest = max(rest, min(wait, max(0, wait-now.Sub(*e.At))))
		default:
			// It does not serve, or there is no drain command: there is
			// nothing to wait for, as if it was drained drain.wait ago.
			done := now.Add(-wait)
			rel.st.setDrained(c.ID, &done)
		}
	}
	if err := rel.saveState(); err != nil {
		return false, err
	}
	if len(toDrain) > 0 {
		for _, c := range toDrain {
			fmt.Fprintf(rel.log, "drain %s\n", c.Name)
			if err := rel.e.Exec(rel.ctx, c.ID, command); err != nil {
				fmt.Fprintf(rel.log, "drain %s: %v\n", c.Name, err)
			}
		}
		at := rel.clock.Now()
		for _, c := range toDrain {
			rel.st.setDrained(c.ID, &at)
		}
		if err := rel.saveState(); err != nil {
			return false, err
		}
		rest = wait
	}
	if rest <= 0 {
		return false, nil
	}
	fmt.Fprintf(rel.log, "wait %s for the drain\n", rest)
	if err := rel.clock.Sleep(rel.ctx, rest); err != nil {
		return true, fmt.Errorf("stopped while draining: %w", err)
	}
	return true, nil
}

// stopAndRemove stops all of the containers at once, each with stop_grace,
// then removes them.
func (rel *releaser) stopAndRemove(cs []container) error {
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

// splitBroken parts the containers of the target into those that count and
// the broken ones, which are replaced: unhealthy or drained.
func (rel *releaser) splitBroken(target []container) (candidates, broken []container) {
	for _, c := range target {
		if c.Health == "unhealthy" || rel.st.drained(c.ID) {
			broken = append(broken, c)
		} else {
			candidates = append(candidates, c)
		}
	}
	return candidates, broken
}

// converge makes replicas healthy containers of the target, then drains
// and removes the other ones and the surplus. A container of the target
// that is unhealthy or drained is not counted: it is replaced and removed.
func (rel *releaser) converge(other, target []container) error {
	replicas := rel.p.Replicas
	candidates, broken := rel.splitBroken(target)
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
	// What the call began with is stale now: the new containers may have
	// died while settling, an old one may have begun to serve.
	cs, err := rel.stillReady(keep, "while settling")
	if err != nil {
		return err
	}
	old := fresh(append(append(other, broken...), surplus...), cs)
	waited, err := rel.drain(old)
	if err != nil {
		return err
	}
	// The new containers took all the traffic while the old ones drained:
	// they are looked at once more before the old ones are stopped.
	if waited {
		if _, err := rel.stillReady(keep, "while the old ones drained"); err != nil {
			return err
		}
	}
	return rel.stopAndRemove(old)
}

// stillReady reads the containers again and fails when a container of keep
// stopped, restarted or is not ready any more; when names the wait for the
// error. It returns what it read.
func (rel *releaser) stillReady(keep []container, when string) ([]container, error) {
	cs, err := rel.e.Containers(rel.ctx, rel.name)
	if err != nil {
		return nil, err
	}
	pending, err := rel.pending(keep, cs)
	if err != nil {
		return nil, fmt.Errorf("%w %s", err, when)
	}
	if len(pending) > 0 {
		return nil, fmt.Errorf("%s stopped being healthy %s", strings.Join(pending, ", "), when)
	}
	return cs, nil
}

// fresh is the containers of cs that are in list, as cs sees them.
func fresh(list, cs []container) []container {
	want := map[string]bool{}
	for _, c := range list {
		want[c.ID] = true
	}
	var out []container
	for _, c := range cs {
		if want[c.ID] {
			out = append(out, c)
		}
	}
	return out
}

// recreate removes what does not stay before it starts anything: the other
// containers and those of the target that are replaced (unhealthy or
// drained). A new container never runs beside the one it replaces, which
// holds what only one can have: a published port, a writable volume.
func (rel *releaser) recreate(other, target []container) error {
	candidates, broken := rel.splitBroken(target)
	if err := rel.drainAndRemove(append(append([]container(nil), other...), broken...)); err != nil {
		return err
	}
	return rel.converge(nil, candidates)
}

// recover leaves the service in the best state it can after err. A
// serving container is removed only when the completed version serves with
// all its replicas:
//  1. The target is the completed version: only the containers this call
//     created that do not serve go.
//  2. The completed version serves in full: every other container goes;
//     "the previous version keeps serving".
//  3. The completed version serves partly: what does not serve of the
//     target and of earlier targets goes; the error counts what serves.
//  4. Nothing of the completed version serves, other containers do: when
//     all replicas of the target serve, nothing goes back (the next call
//     completes it); else with rolling the completed version starts beside
//     what serves and then the rest goes, with recreate everything goes and
//     the completed version starts.
//  5. Nothing serves: everything goes and the completed version starts; a
//     first release removes its target.
//  6. The call is cancelled: nothing is cleaned up, the next call goes on.
//
// A container the call saw stop or restart serves in none of the cases
// (serves): a crash loop that runs at the moment of the look is not a
// version that serves.
//
// The answer then says what serves (whatServes): previous when the
// completed version serves in full (2, a failed rescale of 1, and 4 and 5
// when the completed version started again); target when the target serves
// in full (4, and 1); none when nothing serves; mixed for anything else (1,
// 3, failed fallbacks). docs/modules/docker.md "When something fails" tells
// the same.
func (rel *releaser) recover(err error) error {
	if rel.ctx.Err() != nil { // 6
		return fmt.Errorf("%w%s", err, rel.describe())
	}
	cs, e := rel.e.Containers(rel.ctx, rel.name)
	if e != nil {
		return fmt.Errorf("%w; cannot see the containers: %w", err, e)
	}
	completed := rel.st.Completed
	if completed != nil && !rel.exists(completed.Compose) {
		completed = nil
	}
	v := rel.classify(cs, completed)
	switch {
	case rel.req.Guarded && v.targetServing > 0:
		// Keep the healthy target replicas and their ownership record for the retry.
		rel.discard(v.idleTarget)
	case rel.same: // 1
		rel.discard(v.idleCreated)
	case completed != nil && v.completedServing >= completed.Replicas: // 2
		rel.discard(v.others)
		rel.dropTarget()
	case v.completedServing > 0: // 3
		rel.discard(v.idleOthers)
		rel.dropTarget()
	case v.serving > 0 && v.targetServing >= rel.p.Replicas: // 4, the target serves in full
		// Nothing is touched, so this look is the last one: the answer's
		// serves comes from it, as the end of the error does.
		serves, _ := rel.servesOf(cs)
		rel.after = &afterFailure{serves: serves, text: fmt.Sprintf(
			"; the new version serves with all %d instances, the next release call removes the rest", v.targetServing)}
	case completed != nil && rel.imageID != "" && completed.ImageID == "":
		rel.discard(v.idleTarget)
		rel.dropTarget()
		return fmt.Errorf("%w; cannot restart the previous version without a verified digest%s", err, rel.describe())
	case v.serving > 0 && completed != nil && rel.p.Rollout.Strategy == "recreate": // 4
		return rel.startCompleted(err, cs)
	case v.serving > 0 && completed != nil: // 4
		return rel.rollBack(err, cs)
	case v.serving > 0: // 4, no completed version to go back to
		rel.discard(v.idleTarget)
		rel.dropTarget()
	case completed != nil: // 5
		return rel.startCompleted(err, cs)
	default: // 5, a first release
		rel.discard(v.idleTarget)
		rel.dropTarget()
	}
	return fmt.Errorf("%w%s", err, rel.describe())
}

// failureView is the containers of the project as recover sees them.
type failureView struct {
	others      []container // not of the completed version
	idleOthers  []container // of those, the ones that do not serve
	idleTarget  []container // of the target, not serving
	idleCreated []container // created by this call, not serving
	// how many serve: of the completed version, of the target, in all
	completedServing, targetServing, serving int
}

func (rel *releaser) classify(cs []container, completed *stateRef) failureView {
	var v failureView
	for _, c := range cs {
		isCompleted := completed != nil && c.hash() == completed.Hash
		isTarget := c.hash() == rel.r.Hash && rel.matchesImage(c)
		if !isCompleted {
			v.others = append(v.others, c)
		}
		if !rel.serves(c) {
			if !isCompleted {
				v.idleOthers = append(v.idleOthers, c)
			}
			if isTarget {
				v.idleTarget = append(v.idleTarget, c)
			}
			if isTarget && rel.created[c.ID] {
				v.idleCreated = append(v.idleCreated, c)
			}
			continue
		}
		v.serving++
		switch {
		case isCompleted:
			v.completedServing++
		case isTarget:
			v.targetServing++
		}
	}
	return v
}

func (rel *releaser) exists(name string) bool {
	_, err := os.Stat(rel.path(name))
	return err == nil
}

func (rel *releaser) waitPrevious(created []container) error {
	previous := *rel
	previous.imageID = rel.st.Completed.ImageID
	previous.req.Artifact.Version = rel.st.Completed.Version
	return previous.waitHealthy(created)
}

// rollBack brings the completed version up beside the containers that
// serve, as a release rolls forward, then removes everything else. When it
// does not come up, what it created and does not serve goes.
func (rel *releaser) rollBack(err error, cs []container) error {
	var idle []container
	for _, c := range cs {
		if !rel.serves(c) {
			idle = append(idle, c)
		}
	}
	rel.discard(idle)
	current, e := rel.e.Containers(rel.ctx, rel.name)
	if e != nil {
		return fmt.Errorf("%w; cannot see the containers: %w", err, e)
	}
	c := rel.st.Completed
	fmt.Fprintf(rel.log, "start the previous version %s beside what serves\n", c.Version)
	created, e := rel.up(c.Compose, len(current)+c.Replicas)
	if e == nil && len(created) < c.Replicas {
		e = fmt.Errorf("only %d of the %d containers wanted exist after compose up", len(created), c.Replicas)
	}
	if e == nil {
		e = rel.waitPrevious(created)
	}
	rel.dropTarget()
	if e != nil {
		if now, e2 := rel.e.Containers(rel.ctx, rel.name); e2 == nil {
			var idleCreated []container
			for _, x := range now {
				if rel.created[x.ID] && !rel.serves(x) {
					idleCreated = append(idleCreated, x)
				}
			}
			rel.discard(idleCreated)
		}
		return fmt.Errorf("%w; starting the previous version failed: %w%s", err, e, rel.describe())
	}
	if e := rel.removeAll(subtract(current, created)); e != nil {
		return fmt.Errorf("%w; the previous version was started again, but removing the others failed: %w", err, e)
	}
	return fmt.Errorf("%w; the previous version was started again", err)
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
	old := rel.st.Target
	rel.st.Target = nil
	if err := rel.saveReplacing(old); err != nil {
		fmt.Fprintf(rel.log, "write %s: %v\n", stateFile, err)
	}
}

// discard removes containers after a failure; errors are logged.
func (rel *releaser) discard(cs []container) {
	if err := rel.removeAll(cs); err != nil {
		fmt.Fprintf(rel.log, "remove the containers: %v\n", err)
	}
}

// startCompleted removes every container of the project and starts the
// completed version with its replicas: when nothing serves, or with
// recreate, where two versions never run side by side.
func (rel *releaser) startCompleted(err error, cs []container) error {
	if e := rel.removeAll(cs); e != nil {
		return fmt.Errorf("%w; cannot remove the containers to start the previous version: %w", err, e)
	}
	c := rel.st.Completed
	fmt.Fprintf(rel.log, "start the previous version %s again\n", c.Version)
	created, e := rel.up(c.Compose, c.Replicas)
	if e == nil {
		// What was created is waited for even when it is too few: it
		// serves what it can.
		e = rel.waitPrevious(created)
	}
	if e == nil && len(created) < c.Replicas {
		e = fmt.Errorf("only %d of the %d containers wanted exist after compose up", len(created), c.Replicas)
	}
	rel.dropTarget()
	if e != nil {
		return fmt.Errorf("%w; starting the previous version failed: %w%s", err, e, rel.describe())
	}
	return fmt.Errorf("%w; the previous version was started again", err)
}

// describe says what serves after a failure, as the end of the error.
func (rel *releaser) describe() string {
	_, text := rel.whatServes()
	return text
}

// whatServes says what serves after a failure: one of the module.Serves
// values ("" when it cannot see the containers) and the end of the error.
// It reads the containers once, with a few seconds of its own when the
// call's time is up, at the end of the failure path; the error and the
// answer's serves come from that one read.
func (rel *releaser) whatServes() (serves, text string) {
	if rel.after == nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(rel.ctx), 5*time.Second)
		defer cancel()
		a := afterFailure{}
		if cs, err := rel.e.Containers(ctx, rel.name); err == nil {
			a.serves, a.text = rel.servesOf(cs)
		}
		rel.after = &a
	}
	return rel.after.serves, rel.after.text
}

// servesOf says what of cs serves: previous when the completed version
// serves in full, target when the version of the request does, none when
// nothing serves, mixed for anything else. In full means with at least its
// replicas and nothing else beside it. For a release of the completed
// version the two are the same version; target is said when the request's
// replicas serve, previous when only the completed release's do (a failed
// rescale up).
func (rel *releaser) servesOf(cs []container) (serves, text string) {
	byVersion := map[string]int{}
	completedServing, targetServing, serving := 0, 0, 0
	completed := rel.st.Completed
	for _, c := range cs {
		if !rel.serves(c) {
			continue
		}
		serving++
		byVersion[c.version()]++
		if completed != nil && c.hash() == completed.Hash {
			completedServing++
		}
		if c.hash() == rel.r.Hash && rel.matchesImage(c) {
			targetServing++
		}
	}
	completedInFull := completed != nil && completedServing >= completed.Replicas
	switch {
	case serving == 0:
		return module.ServesNone, "; the service is degraded: no instance serves"
	case targetServing >= rel.p.Replicas && targetServing == serving:
		return module.ServesTarget, ""
	case completedInFull && completedServing == serving:
		return module.ServesPrevious, keepsServing
	case completedInFull:
		return module.ServesMixed, keepsServing
	case completed == nil && targetServing == 0:
		// Nothing completed here: what serves was not lost by this call.
		return module.ServesMixed, "; " + servingText(byVersion, serving)
	}
	return module.ServesMixed, "; the service is degraded: " + servingText(byVersion, serving)
}

// servingText words the serving instances by version: "1 instance of
// version 14 and 1 of version 15 serve".
func servingText(byVersion map[string]int, total int) string {
	if total == 0 {
		return "no instance serves"
	}
	versions := slices.Sorted(maps.Keys(byVersion))
	parts := make([]string, len(versions))
	for i, v := range versions {
		n := byVersion[v]
		switch {
		case i > 0:
			parts[i] = fmt.Sprintf("%d of version %s", n, v)
		case n == 1:
			parts[i] = fmt.Sprintf("1 instance of version %s", v)
		default:
			parts[i] = fmt.Sprintf("%d instances of version %s", n, v)
		}
	}
	text := parts[0]
	if len(parts) > 1 {
		text = strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
	}
	if total == 1 {
		return text + " serves"
	}
	return text + " serve"
}

// pruneImages removes the local images of the ref beyond the keep_images
// newest, never the one released and never one a container uses: the kept
// versions of a keep_versions service and other services of the ref share
// these images. It never fails the release.
func (rel *releaser) pruneImages() {
	ref := rel.req.Artifact.Ref
	running := imageName(rel.req.Artifact)
	images, err := rel.e.LocalImages(rel.ctx, ref)
	if err != nil {
		fmt.Fprintf(rel.log, "list the images of %s: %v\n", ref, err)
		return
	}
	if len(images) <= rel.p.KeepImages {
		return
	}
	used, err := rel.e.UsedImages(rel.ctx)
	if err != nil {
		fmt.Fprintf(rel.log, "old images are kept: %v\n", err)
		return
	}
	for i, image := range images {
		if i < rel.p.KeepImages || image == running {
			continue
		}
		id, err := rel.e.ImageID(rel.ctx, image)
		if err != nil {
			fmt.Fprintf(rel.log, "keep image %s: %v\n", image, err)
			continue
		}
		if used[id] {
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
	// Compose files go before env files: a compose file is never left
	// without the env file it names.
	for _, re := range []*regexp.Regexp{composeNameRe, envNameRe} {
		for _, e := range entries {
			name := e.Name()
			if keep[name] || !re.MatchString(name) {
				continue
			}
			fmt.Fprintf(rel.log, "delete %s\n", name)
			if err := os.Remove(rel.path(name)); err != nil {
				fmt.Fprintf(rel.log, "delete %s: %v\n", name, err)
			}
		}
	}
}
