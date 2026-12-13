package deployer

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
)

func after(t time.Time, d time.Duration) *time.Time { v := t.Add(d); return &v }

// enter admits one operation at a step boundary. Never hold the boundary
// while sleeping: a paused or waiting deployment may be replaced.
func (r *run) enter() bool {
	c := r.control
	for {
		c.boundary.RLock()
		c.mu.Lock()
		if c.expired(r.d.now()) {
			c.cancel()
		}
		if c.ctx.Err() != nil {
			c.mu.Unlock()
			c.boundary.RUnlock()
			return false
		}
		if !c.resuming && (c.rec == nil || c.rec.PausedAt == nil) {
			return true
		}
		changed := c.changed
		c.mu.Unlock()
		c.boundary.RUnlock()
		select {
		case <-changed:
		case <-c.ctx.Done():
			return false
		}
	}
}

func (r *run) persist(rec api.Recovery, reset bool) bool {
	if err := r.d.st.SaveRecovery(&api.Deployment{ID: r.dep.ID, Recovery: &rec, Stage: r.dep.Stage, Steps: r.dep.Steps}, reset); err != nil {
		return r.storeFailed(err)
	}
	r.control.publish(&rec)
	return true
}

func (r *run) openWindow(now time.Time, msg string) bool {
	c := r.control
	c.mu.Lock()
	defer c.mu.Unlock()
	return r.openWindowLocked(now, msg)
}

func (r *run) openWindowLocked(now time.Time, msg string) bool {
	c := r.control
	if c.rec.FirstFailure != nil {
		return true
	}
	rec := *c.rec
	first := now
	rec.FirstFailure = &first
	if rec.PausedAt != nil && rec.PausedAt.Before(now) {
		now = *rec.PausedAt
	}
	rec.Deadline = after(now, rec.Policy.Timeout)
	rec.NextNotice = after(now, rec.Policy.NotifyAfter)
	rec.LastError = msg
	for _, a := range r.plan.Actions {
		u := api.UnitProgress{Service: a.Service, Agent: a.Agent, Slot: a.Slot, Status: "unknown", Reason: "awaiting live status"}
		if a.To != nil {
			u.Version = a.To.Artifact.Version
		}
		rec.Units = append(rec.Units, u)
	}
	return r.persist(rec, false)
}

// A crash can leave a failed step durable before the recovery clock.
func (r *run) restoreWindow() bool {
	var first *api.Step
	for i, st := range r.dep.Steps {
		if st.Status == stepFailed && st.Finished != nil && (first == nil || st.Finished.Before(*first.Finished)) {
			first = &r.dep.Steps[i]
		}
	}
	return first == nil || r.openWindow(*first.Finished, first.Error)
}

// Settle issued tasks before checking admission. An interrupted attempt
// keeps its original steps and task IDs until the next scheduled retry.
func (r *run) resumeAttempt() bool {
	for i, st := range r.dep.Steps {
		if st.Status == stepRunning && r.runStep(i) == interrupted {
			return false
		}
	}
	if failed := r.firstFailed(r.dep.Stage); failed != nil {
		return r.end(r.dep.Stage, failed)
	}
	if !r.enter() {
		return false
	}
	defer r.control.boundary.RUnlock()
	defer r.control.mu.Unlock()
	return r.recheck(*r.control.rec)
}

// begin consumes at most one elapsed interval, even after a long outage.
func (r *run) begin() bool {
	c := r.control
	if r.restart && !r.restoreWindow() {
		return false
	}
	for {
		if !r.enter() {
			return false
		}
		rec := *c.rec
		if rec.Checking || rec.NextAttempt != nil && !r.d.now().Before(*rec.NextAttempt) {
			defer c.boundary.RUnlock()
			defer c.mu.Unlock()
			r.restart = false
			return r.recheck(rec)
		}
		changed := c.changed
		c.mu.Unlock()
		c.boundary.RUnlock()
		if rec.NextAttempt == nil {
			return !r.restart || r.resumeAttempt()
		}
		select {
		case <-changed:
		case <-time.After(rec.NextAttempt.Sub(r.d.now())):
		case <-c.ctx.Done():
			return false
		}
	}
}

// A previously completed or omitted unit may now need work. Rebuild the
// ordered steps on the next attempt before allowing dependent changes.
func (r *run) checkRemaining(actions []api.Action) error {
	pending := map[unitKey]bool{}
	for _, st := range r.dep.Steps {
		if st.Status == stepPending && st.Stage == stageRelease {
			pending[unitKey{st.Agent, st.Service, st.Slot}] = true
		}
	}
	for _, a := range actions {
		if !pending[unitKey{a.Agent, a.Service, a.Slot}] {
			return fmt.Errorf("%s on %s needs recovery before continuing", a.Service, a.Agent)
		}
	}
	return nil
}

func (r *run) skipReady(units []api.UnitProgress) bool {
	ready := map[unitKey]bool{}
	for _, u := range units {
		ready[unitKey{u.Agent, u.Service, u.Slot}] = u.Status == "ready"
	}
	for i, st := range r.dep.Steps {
		if st.Status == stepPending && ready[unitKey{st.Agent, st.Service, st.Slot}] {
			st.Status = stepSkipped
			if !r.save(i, st, 0) {
				return false
			}
		}
	}
	return true
}

func (r *run) recheck(rec api.Recovery) bool {
	c := r.control
	if !r.restart && !rec.Checking {
		rec.History = append(rec.History, api.Attempt{Number: rec.Attempt, Started: rec.Started, Finished: *rec.AttemptFinished, Error: rec.LastError, Steps: r.dep.Steps})
		rec.Attempt++
		rec.Started, rec.NextAttempt, rec.AttemptFinished, rec.Checking = r.d.now().UTC(), nil, nil, true
		r.dep.Stage, r.dep.Steps = stagePrepare, nil
		if !r.persist(rec, true) {
			return false
		}
		r.dep.Recovery = c.rec
		r.d.logRecovery(r.dep.ID, fmt.Sprintf("attempt %d", rec.Attempt))
	}
	c.mu.Unlock()
	actions, units, err := r.d.hooks.Verify(c.ctx, r.plan, true)
	c.mu.Lock()
	if !r.canCommit() {
		return false
	}
	if r.restart && err == nil {
		err = r.checkRemaining(actions)
	}
	if err != nil && !r.openWindowLocked(r.d.now().UTC(), err.Error()) {
		return false
	}
	rec = *c.rec
	rec.Checking = false
	// A preflight reports live health, not a new failure of a step. Keep
	// the last reason until that unit changes or the step has run again.
	for i, u := range units {
		if i >= len(rec.Units) {
			break
		}
		old := rec.Units[i]
		if old.Agent == u.Agent && old.Service == u.Service && old.Slot == u.Slot && old.Status == "failed" && (u.Status == "pending" || u.Status == "failed") && old.Serving == u.Serving && old.Wanted == u.Wanted {
			units[i].Status, units[i].Reason = old.Status, old.Reason
		}
	}
	rec.Units = units
	if err != nil {
		rec.LastError = err.Error()
		r.schedule(&rec)
	} else if r.restart {
		if !r.skipReady(units) {
			return false
		}
	} else {
		remaining := *r.plan
		remaining.Actions = actions
		r.dep.Steps = buildSteps(&remaining)
	}
	if !r.persist(rec, err == nil && !r.restart) {
		return false
	}
	r.dep.Recovery = c.rec
	return err == nil
}

func interval(rec api.Recovery) time.Duration {
	times := rec.Policy.Intervals
	return times[min(rec.Attempt, len(times))-1]
}

func (r *run) schedule(rec *api.Recovery) {
	now := r.d.now().UTC()
	rec.AttemptFinished = &now
	rec.NextAttempt = after(now, interval(*rec))
	r.d.logRecovery(r.dep.ID, fmt.Sprintf("attempt %d failed: %s; next attempt %s", rec.Attempt, rec.LastError, rec.NextAttempt.Format(time.RFC3339)))
	r.again = true
}

func (r *run) canCommit() bool {
	c := r.control
	if c.expired(r.d.now()) {
		c.cancel()
	}
	if c.ctx.Err() != nil {
		return false
	}
	if c.rec.PausedAt != nil || c.resuming {
		r.again = true
		return false
	}
	return true
}

func (r *run) verify(stage string, failed *api.Step) bool {
	c := r.control
	if failed != nil {
		when := r.d.now().UTC()
		if failed.Finished != nil {
			when = *failed.Finished
		}
		if !r.openWindow(when, failed.Error) {
			return false
		}
	}
	if !r.enter() {
		return false
	}
	defer c.boundary.RUnlock()
	c.mu.Unlock()
	remaining, units, err := r.d.hooks.Verify(c.ctx, r.plan, false)
	if c.ctx.Err() != nil {
		return false
	}
	msg := ""
	switch {
	case failed != nil:
		msg = failed.Error
	case err != nil:
		msg = err.Error()
	case len(remaining) > 0:
		msg = "live status does not confirm the entire target"
	}
	if msg != "" && !r.openWindow(r.d.now().UTC(), msg) {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !r.canCommit() {
		return false
	}
	rec := *c.rec
	rec.Units = units
	if msg == "" {
		rec.NextAttempt, rec.NextNotice, rec.Checking = nil, nil, false
		r.dep.Recovery = &rec
		if !r.finish(stage, nil) {
			return false
		}
		c.cancel()
		return true
	}
	if failed != nil {
		for i, u := range units {
			if u.Agent == failed.Agent && u.Service == failed.Service && u.Slot == failed.Slot && u.Status != "ready" && u.Status != "unknown" {
				units[i].Status, units[i].Reason = "failed", failed.Error
			}
		}
	}
	rec.LastError = msg
	r.schedule(&rec)
	if !r.persist(rec, false) {
		return false
	}
	if r.d.hooks.Trigger != nil {
		r.d.hooks.Trigger(api.Pair{Product: r.dep.Product, Environment: r.dep.Environment})
	}
	return false
}

func (r *run) expire() bool {
	c := r.control
	c.mu.Lock()
	defer c.mu.Unlock()
	rec := *c.rec
	rec.NextAttempt, rec.NextNotice, rec.Checking = nil, nil, false
	r.dep.Recovery = &rec
	msg := fmt.Sprintf("retry timeout after %s: %s", rec.Policy.Timeout, rec.LastError)
	for i, st := range r.dep.Steps {
		switch st.Status {
		case stepPending:
			st.Status = stepSkipped
		case stepRunning:
			st.Status, st.Error = stepFailed, msg
		default:
			continue
		}
		if !r.save(i, st, 0) {
			return false
		}
	}
	return r.finish(r.dep.Stage, &api.Step{Error: msg})
}

func reasonKey(s string) string {
	lower := strings.ToLower(s)
	for _, key := range []string{"connection", "i/o timeout", "deadline exceeded", "no such host", "network is unreachable", "dial tcp", "tls handshake"} {
		if strings.Contains(lower, key) {
			return "transport"
		}
	}
	return s
}

func noticeKey(rec *api.Recovery) string {
	var b strings.Builder
	b.WriteString(reasonKey(rec.LastError))
	for _, u := range rec.Units {
		fmt.Fprintf(&b, "|%s/%s/%s:%s:%d/%d:%t:%s", u.Agent, u.Service, u.Slot, u.Status, u.Serving, u.Wanted, u.Changed, reasonKey(u.Reason))
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(b.String())))
}

// watch keeps deadlines and reminders independent of a blocked agent.
func (d *Deployer) watch(c *control, id int64, p *api.Plan) {
	for {
		c.mu.Lock()
		if c.ctx.Err() != nil {
			c.mu.Unlock()
			return
		}
		now := d.now().UTC()
		if c.expired(now) {
			c.cancel()
			c.mu.Unlock()
			return
		}
		rec := *c.rec
		var timer <-chan time.Time
		if rec.Deadline != nil && rec.PausedAt == nil {
			due := *rec.Deadline
			if rec.NextNotice != nil && rec.NextNotice.Before(due) {
				due = *rec.NextNotice
			}
			key := noticeKey(&rec)
			if !now.Before(due) || rec.LastNotified != nil && rec.NotifiedKey != key {
				rec.NotifiedKey, rec.LastNotified, rec.NextNotice = key, &now, after(now, rec.Policy.RemindEvery)
				dep := &api.Deployment{ID: id, Recovery: &rec, Product: p.Product, Environment: p.Environment, PlanID: p.ID, Status: statusRunning}
				if err := d.st.SaveRecovery(dep, false); err == nil {
					c.publish(&rec)
					if d.hooks.Notify != nil {
						d.hooks.Notify(dep, p)
					}
					c.mu.Unlock()
					continue
				}
				due = now.Add(time.Second)
			}
			timer = time.After(due.Sub(now))
		}
		changed := c.changed
		c.mu.Unlock()
		select {
		case <-timer:
		case <-changed:
		case <-c.ctx.Done():
			return
		}
	}
}
