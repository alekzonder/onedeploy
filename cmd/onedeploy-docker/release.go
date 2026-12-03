package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/alekzonder/onedeploy/internal/fsutil"
	"github.com/alekzonder/onedeploy/pkg/module"
)

const (
	pollInterval = time.Second
	keepsServing = "; the previous version keeps serving"

	composeNext = "compose.next.yaml"
	composePrev = "compose.prev.yaml"
)

// envFileRe finds the env files the module writes; envFileNameRe is the
// whole name of one.
var (
	envFileRe     = regexp.MustCompile(`app\.[0-9a-f]{12}\.env`)
	envFileNameRe = regexp.MustCompile(`^app\.[0-9a-f]{12}\.env$`)
)

// The files of a service: compose.yaml names the current pair (it names
// its env file, which is content-addressed); compose.next.yaml is the
// target while a release runs; compose.prev.yaml is a pair that served
// before, to go back to. Only renames of compose files change which pair
// is current, so a kill at any point leaves a pair that can be told.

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
	initial  []container
	changed  bool
	promoted bool            // this call replaced compose.yaml
	created  map[string]bool // containers this call created
	drained  map[string]bool // containers this call drained
	// switched is set once all of the target are healthy and the old
	// containers are being drained: from then on the target serves.
	switched bool
}

// release replaces the containers of the service by containers of the
// request without a moment in which fewer than the wanted number of healthy
// containers serve (strategy rolling). A call that was interrupted is
// simply made again: it goes on from where the containers are.
func release(ctx context.Context, e engine, req module.Request, p Params, log io.Writer, clk clock) module.Response {
	rel := &releaser{
		ctx: ctx, e: e, req: req, p: p, log: &lockedWriter{w: log}, clock: clk,
		name: project(req), created: map[string]bool{}, drained: map[string]bool{},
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
	cs, err := rel.e.Containers(rel.ctx, rel.name)
	if err != nil {
		return err
	}
	if cs, err = rel.removeLeftovers(cs); err != nil {
		return err
	}
	rel.initial = cs
	var old, cur []container
	for _, c := range cs {
		if c.hash() == r.Hash {
			cur = append(cur, c)
		} else {
			old = append(old, c)
		}
	}
	if err := rel.writeNext(); err != nil {
		return err
	}
	if err := rel.promote(); err != nil {
		return err
	}
	if len(old) > 0 && rel.p.Rollout.Strategy == "recreate" {
		err = rel.recreate(old, cur)
	} else {
		err = rel.converge(old, cur)
	}
	if err != nil {
		return rel.recover(err)
	}
	rel.pruneImages()
	rel.pruneEnvFiles()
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

// writeNext writes the env file of the target (its name is its content)
// and compose.next.yaml; those of an interrupted call are overwritten.
func (rel *releaser) writeNext() error {
	if err := os.MkdirAll(rel.req.Dir, 0o755); err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(rel.path(rel.r.EnvFile), []byte(rel.r.Env), 0o644); err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(rel.path(composeNext), []byte(rel.r.Compose), 0o644)
}

// composeHash is the config hash a compose file of the module sets.
func composeHash(text []byte) string {
	var doc struct {
		Services struct {
			App struct {
				Labels map[string]string `yaml:"labels"`
			} `yaml:"app"`
		} `yaml:"services"`
	}
	if yaml.Unmarshal(text, &doc) != nil {
		return ""
	}
	return doc.Services.App.Labels[labelPrefix+"config-hash"]
}

// promote makes compose.next.yaml the current compose.yaml with one
// rename. The current one becomes compose.prev.yaml only when a container
// of it serves: a pair that never served (an interrupted target) is no
// version to go back to.
func (rel *releaser) promote() error {
	cur, err := os.ReadFile(rel.path(composeFile))
	switch {
	case err == nil && string(cur) == rel.r.Compose:
		return removeIfExists(rel.path(composeNext))
	case err == nil && rel.serves(composeHash(cur)):
		if err := fsutil.WriteFileAtomic(rel.path(composePrev), cur, 0o644); err != nil {
			return err
		}
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return err
	}
	fmt.Fprintf(rel.log, "promote %s to %s\n", composeNext, composeFile)
	if err := os.Rename(rel.path(composeNext), rel.path(composeFile)); err != nil {
		return err
	}
	rel.changed, rel.promoted = true, true
	return nil
}

// serves reports whether a container of the config hash served when the
// call began.
func (rel *releaser) serves(hash string) bool {
	for _, c := range rel.initial {
		if hash != "" && c.hash() == hash && rel.healthy(c) {
			return true
		}
	}
	return false
}

// previous is the text of compose.prev.yaml when it is another config
// than the target.
func (rel *releaser) previous() ([]byte, bool) {
	prev, err := os.ReadFile(rel.path(composePrev))
	if err != nil || composeHash(prev) == rel.r.Hash {
		return nil, false
	}
	return prev, true
}

// restore makes compose.prev.yaml the current file again; without one, a
// compose.yaml this call created is removed.
func (rel *releaser) restore() {
	prev, err := os.ReadFile(rel.path(composePrev))
	switch {
	case err == nil:
		fmt.Fprintf(rel.log, "restore %s from %s\n", composeFile, composePrev)
		err = fsutil.WriteFileAtomic(rel.path(composeFile), prev, 0o644)
	case errors.Is(err, os.ErrNotExist) && rel.promoted:
		fmt.Fprintf(rel.log, "delete %s\n", composeFile)
		err = removeIfExists(rel.path(composeFile))
	case errors.Is(err, os.ErrNotExist):
		err = nil
	}
	if err != nil {
		fmt.Fprintf(rel.log, "restore %s: %v\n", composeFile, err)
	}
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
			rel.created[c.ID] = true
		}
	}
	return created, upErr
}

// healthy reports whether a proxy sends the container traffic; one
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

// mayServe reports whether a proxy may send the container traffic, so
// that it must be drained before it stops.
func mayServe(c container) bool {
	return c.State == "running" && (c.Health == "healthy" || c.Health == "none")
}

// drainAndRemove runs drain.command in every container that may serve,
// waits drain.wait once, then stops and removes all of them at once.
func (rel *releaser) drainAndRemove(cs []container) error {
	if len(cs) == 0 {
		return nil
	}
	rel.changed = true
	if command := rel.p.Drain.Command; command != "" {
		drained := 0
		for _, c := range cs {
			if !mayServe(c) {
				continue
			}
			drained++
			rel.drained[c.ID] = true
			fmt.Fprintf(rel.log, "drain %s\n", c.Name)
			if err := rel.e.Exec(rel.ctx, c.ID, command); err != nil {
				fmt.Fprintf(rel.log, "drain %s: %v\n", c.Name, err)
			}
		}
		if drained > 0 {
			fmt.Fprintf(rel.log, "wait %s for the drain\n", rel.p.Drain.Wait)
			if err := rel.clock.Sleep(rel.ctx, time.Duration(rel.p.Drain.Wait)); err != nil {
				return fmt.Errorf("stopped while draining: %w", err)
			}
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

// splitKeep keeps n containers: those that serve first, then the oldest
// by compose's number and creation; the rest is surplus.
func (rel *releaser) splitKeep(cs []container, n int) (keep, surplus []container) {
	sorted := append([]container(nil), cs...)
	sort.SliceStable(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if ha, hb := rel.healthy(a), rel.healthy(b); ha != hb {
			return ha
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
// and removes the old ones and the surplus. An unhealthy container of the
// target (drained or broken) is not counted: it is replaced and removed.
func (rel *releaser) converge(old, cur []container) error {
	replicas := rel.p.Replicas
	var candidates, broken []container
	for _, c := range cur {
		if c.Health == "unhealthy" {
			broken = append(broken, c)
		} else {
			candidates = append(candidates, c)
		}
	}
	pool := candidates
	if need := replicas - len(candidates); need > 0 {
		created, err := rel.up(len(old) + len(cur) + need)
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
	if len(old) > 0 {
		fmt.Fprintf(rel.log, "settle %s\n", rel.p.Rollout.Settle)
		if err := rel.clock.Sleep(rel.ctx, time.Duration(rel.p.Rollout.Settle)); err != nil {
			return fmt.Errorf("stopped while settling: %w", err)
		}
	}
	rel.switched = true
	return rel.drainAndRemove(append(append(old, broken...), surplus...))
}

// recreate removes the old containers before it starts the target.
func (rel *releaser) recreate(old, cur []container) error {
	if err := rel.drainAndRemove(old); err != nil {
		return err
	}
	return rel.converge(nil, cur)
}

// recover leaves the service in the best state it can after err:
//   - old containers serve: every container of the target goes and the
//     previous files come back;
//   - the target serves (it served before the call, or the old ones are
//     drained already): it stays, what of it does not serve goes;
//   - nothing serves and compose.prev.yaml is another config: everything
//     goes and the previous version is started again;
//   - else (a first release): the target's containers go.
//
// A cancelled call has no time for that and leaves it to the next one.
func (rel *releaser) recover(err error) error {
	if rel.ctx.Err() != nil {
		return fmt.Errorf("%w%s", err, rel.describe())
	}
	cs, e := rel.e.Containers(rel.ctx, rel.name)
	if e != nil {
		return fmt.Errorf("%w; cannot see the containers: %w", err, e)
	}
	var target, kept, discard []container
	oldServing := false
	for _, c := range cs {
		switch {
		case c.hash() != rel.r.Hash:
			oldServing = oldServing || (rel.healthy(c) && !rel.drained[c.ID])
		case rel.healthy(c) && (rel.switched || !rel.created[c.ID]):
			target = append(target, c)
			kept = append(kept, c)
		default:
			target = append(target, c)
			discard = append(discard, c)
		}
	}
	prev, hasPrev := rel.previous()
	switch {
	case oldServing:
		rel.discard(target)
		rel.restore()
	case len(kept) > 0:
		rel.discard(discard)
	case hasPrev:
		return rel.startPrevious(err, cs, prev)
	default:
		rel.discard(target)
		if rel.promoted {
			rel.restore()
		}
	}
	return fmt.Errorf("%w%s", err, rel.describe())
}

// startPrevious removes every container of the project (none serves) and
// starts the version of compose.prev.yaml.
func (rel *releaser) startPrevious(err error, cs []container, prev []byte) error {
	rel.discard(cs)
	fmt.Fprintf(rel.log, "restore %s from %s\n", composeFile, composePrev)
	if e := fsutil.WriteFileAtomic(rel.path(composeFile), prev, 0o644); e != nil {
		return fmt.Errorf("%w; cannot restore the previous version: %w", err, e)
	}
	if _, e := rel.up(rel.p.Replicas); e != nil {
		return fmt.Errorf("%w; starting the previous version failed: %w", err, e)
	}
	return fmt.Errorf("%w; the previous version was started again", err)
}

// discard removes containers after a failure: one that may serve is
// drained and stopped with its grace, the others are removed at once.
func (rel *releaser) discard(cs []container) {
	var serving []container
	for _, c := range cs {
		if mayServe(c) {
			serving = append(serving, c)
			continue
		}
		rel.changed = true
		fmt.Fprintf(rel.log, "remove %s\n", c.Name)
		if err := rel.e.Remove(rel.ctx, c.ID); err != nil {
			fmt.Fprintf(rel.log, "remove %s: %v\n", c.Name, err)
		}
	}
	if err := rel.drainAndRemove(serving); err != nil {
		fmt.Fprintf(rel.log, "remove the containers: %v\n", err)
	}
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
		if !rel.healthy(c) {
			continue
		}
		if c.hash() != rel.r.Hash && !rel.drained[c.ID] {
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

// pruneEnvFiles deletes the env files no compose file names.
func (rel *releaser) pruneEnvFiles() {
	named := map[string]bool{}
	for _, f := range []string{composeFile, composeNext, composePrev} {
		text, _ := os.ReadFile(rel.path(f))
		for _, name := range envFileRe.FindAllString(string(text), -1) {
			named[name] = true
		}
	}
	entries, err := os.ReadDir(rel.req.Dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if !envFileNameRe.MatchString(name) || named[name] {
			continue
		}
		fmt.Fprintf(rel.log, "delete %s\n", name)
		if err := os.Remove(rel.path(name)); err != nil {
			fmt.Fprintf(rel.log, "delete %s: %v\n", name, err)
		}
	}
}
