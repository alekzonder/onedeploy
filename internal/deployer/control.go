package deployer

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/store"
)

type RecoveryHooks struct {
	Policy     func(product, environment string) api.RetryPolicy
	Verify     func(context.Context, *api.Plan, bool) ([]api.Action, []api.UnitProgress, error)
	Revalidate func(context.Context, *api.Plan) error
	Notify     func(*api.Deployment, *api.Plan)
	Trigger    func(api.Pair)
}

// boundary spans issued steps. A replacement waits for them, a hold only
// waits for dispatch. Each committed clock snapshot is immutable.
type control struct {
	ctx      context.Context
	cancel   context.CancelFunc
	boundary sync.RWMutex
	mu       sync.Mutex
	rec      *api.Recovery
	changed  chan struct{}
	resuming bool
}

func (d *Deployer) WithRecovery(h RecoveryHooks) *Deployer { d.hooks = h; return d }

func (d *Deployer) controller(id int64) *control {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.active[id]
}

func (c *control) publish(r *api.Recovery) {
	c.rec = r
	close(c.changed)
	c.changed = make(chan struct{})
}

func (c *control) expired(now time.Time) bool {
	return c.rec != nil && c.rec.PausedAt == nil && c.rec.Deadline != nil && !now.Before(*c.rec.Deadline)
}

// Replace rechecks the approved change after all in-flight steps have ended.
func (d *Deployer) Replace(ctx context.Context, planID, oldID int64, by string, auto bool) (*api.Deployment, error) {
	c := d.controller(oldID)
	if c == nil {
		return nil, ErrStale
	}
	c.boundary.Lock()
	defer c.boundary.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.rec == nil || c.ctx.Err() != nil || c.expired(d.now()) {
		return nil, ErrStale
	}
	if c.rec.FirstFailure == nil && (auto && !c.resuming || !auto && c.rec.PausedAt == nil) {
		return nil, store.ErrBusy
	}
	old, err := d.st.Deployment(oldID)
	if err != nil {
		return nil, err
	}
	prev, err := d.st.Plan(old.PlanID)
	if err != nil {
		return nil, err
	}
	next, err := d.st.Plan(planID)
	if err != nil {
		return nil, err
	}
	if prev.Product != next.Product || prev.Environment != next.Environment || prev.Target == nil || next.Target == nil || prev.Target.ContentHash() == next.Target.ContentHash() {
		return nil, ErrStale
	}
	if until := c.rec.Deadline; until != nil && c.rec.PausedAt == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, until.Sub(d.now()))
		defer cancel()
	}
	dep, err := d.start(ctx, planID, oldID, by, auto)
	if err == nil {
		c.cancel()
		d.logRecovery(oldID, fmt.Sprintf("superseded by deployment %d", dep.ID))
	}
	return dep, err
}

func (d *Deployer) logRecovery(id int64, text string) {
	if err := d.st.AppendLog(id, "", "", "", []api.LogLine{{Time: d.now().UTC(), Text: text}}); err != nil {
		d.log.Error("write deployment log", "deployment", id, "error", err)
	}
}

// Pause stops new steps without waiting for already issued tasks.
func (d *Deployer) Pause(pair api.Pair, by, reason string) (*api.Deployment, bool, error) {
	list, err := d.st.RunningDeployments()
	if err != nil {
		return nil, false, err
	}
	for i := range list {
		dep := &list[i]
		if dep.Product != pair.Product || dep.Environment != pair.Environment || dep.Recovery == nil {
			continue
		}
		c := d.controller(dep.ID)
		if c == nil {
			return nil, false, nil
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		now := d.now().UTC()
		if c.rec == nil || c.ctx.Err() != nil || c.expired(now) {
			return nil, false, nil
		}
		rec := *c.rec
		dep.Recovery = &rec
		if rec.PausedAt != nil {
			return dep, false, nil
		}
		rec.PausedAt, rec.PauseBy, rec.PauseReason = &now, by, reason
		if err := d.st.PauseDeployment(dep, true); err != nil {
			return nil, false, err
		}
		c.publish(&rec)
		d.logRecovery(dep.ID, fmt.Sprintf("paused by %s: %s", by, reason))
		return dep, true, nil
	}
	return nil, false, nil
}

func (d *Deployer) Unpause(dep *api.Deployment, beforeWake func()) error {
	c := d.controller(dep.ID)
	if c == nil {
		return ErrStale
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ctx.Err() != nil || c.rec.PausedAt == nil {
		return ErrStale
	}
	rec := *c.rec
	now := d.now().UTC()
	for _, p := range []**time.Time{&rec.Deadline, &rec.NextAttempt, &rec.NextNotice} {
		if *p != nil {
			shifted := (*p).Add(now.Sub(*rec.PausedAt))
			*p = &shifted
		}
	}
	rec.PausedAt, rec.PauseBy, rec.PauseReason = nil, "", ""
	dep.Recovery = &rec
	if err := d.st.PauseDeployment(dep, false); err != nil {
		return err
	}
	d.logRecovery(dep.ID, "resumed")
	c.resuming = true
	c.publish(&rec)
	c.mu.Unlock()
	beforeWake()
	c.mu.Lock()
	c.resuming = false
	c.publish(c.rec)
	return nil
}
