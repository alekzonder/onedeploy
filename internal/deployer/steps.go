package deployer

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/secrets"
	"github.com/alekzonder/onedeploy/internal/state"
	"github.com/alekzonder/onedeploy/internal/store"
)

// lostTask is the error of a step whose task the store no longer knows.
const lostTask = "the task was lost in a restart"

// buildSteps lists the steps of a plan, seq from 1: stage prepare, a
// prepare per agent and unit to create or update; then stage release. It
// begins with the releases of the current version of the keep_versions
// services of the target, agent by agent (by name): they only add slots
// next to the running ones, so that the new version is everywhere before
// anything else changes. Then, agent by agent, the releases of the other
// units to create or update, by service, then the removes, by service.
func buildSteps(p *api.Plan) []api.Step {
	acts := slices.Clone(p.Actions)
	slices.SortStableFunc(acts, func(x, y api.Action) int {
		return cmp.Or(cmp.Compare(x.Agent, y.Agent), cmp.Compare(x.Service, y.Service))
	})
	var steps []api.Step
	add := func(stage, kind string, a api.Action) {
		steps = append(steps, api.Step{Seq: len(steps) + 1, Stage: stage, Agent: a.Agent, Service: a.Service, Slot: a.Slot,
			Kind: kind, Status: stepPending})
	}
	released := func(a api.Action) bool { return a.Action == state.Create || a.Action == state.Update }
	first := func(a api.Action) bool { return released(a) && currentSlot(p.Target, a) }
	for _, a := range acts {
		if released(a) {
			add(stagePrepare, "prepare", a)
		}
	}
	for _, a := range acts {
		if first(a) {
			add(stageRelease, "release", a)
		}
	}
	for i := 0; i < len(acts); {
		j := i
		for j < len(acts) && acts[j].Agent == acts[i].Agent {
			j++
		}
		for _, a := range acts[i:j] {
			if released(a) && !first(a) {
				add(stageRelease, "release", a)
			}
		}
		for _, a := range acts[i:j] {
			if a.Action == state.Remove {
				add(stageRelease, "remove", a)
			}
		}
		i = j
	}
	return steps
}

// currentSlot reports whether the action is on the slot of the current
// version of a keep_versions service of the target; false without a
// target.
func currentSlot(target *state.State, a api.Action) bool {
	if target == nil || a.Slot == "" {
		return false
	}
	svc, ok := target.Services[a.Service]
	return ok && svc.KeepVersions > 0 && a.Slot == state.SlotName(svc.Artifact.Version)
}

// outcome is how a step ended for the run.
type outcome int

const (
	stepOK      outcome = iota
	stepFail            // the step failed: the deployment fails
	interrupted         // the lifetime ended or the store failed: change nothing more
)

// run is one deployment being carried out.
type run struct {
	control *control
	again   bool
	restart bool
	d       *Deployer
	dep     *api.Deployment
	plan    *api.Plan
	actions map[unitKey]api.Action

	mu       sync.Mutex
	storeErr error // the failure of the store that interrupted the run
	// advanced is set when the run stored progress: a step that changed
	// status, or the revision recorded.
	advanced atomic.Bool
}

// unitKey names a unit on an agent.
type unitKey struct{ agent, service, slot string }

func newRun(d *Deployer, dep *api.Deployment, p *api.Plan) *run {
	r := &run{control: d.controller(dep.ID), d: d, dep: dep, plan: p, actions: map[unitKey]api.Action{}}
	for _, a := range p.Actions {
		r.actions[unitKey{a.Agent, a.Service, a.Slot}] = a
	}
	return r
}

// execute carries the deployment out from where it stands; it reports
// whether the deployment finished (false: interrupted, it stays running;
// storeErr says why when the store failed). A plan without a target ends
// the deployment failed in prepare.
func (r *run) execute() bool {
	if r.dep.Recovery != nil && !r.begin() {
		return false
	}
	if r.plan.Target == nil {
		r.d.log.Error("the plan has no target", "deployment", r.dep.ID, "plan", r.plan.ID)
		return r.end(stagePrepare, &api.Step{Error: "the plan has no target"})
	}
	if r.dep.Stage != stageRelease {
		failed, ok := r.prepare()
		if !ok {
			return false
		}
		if failed != nil {
			return r.end(stagePrepare, failed)
		}
		if !r.record() {
			return false
		}
	}
	failed, ok := r.release()
	if !ok {
		return false
	}
	return r.end(stageRelease, failed)
}

// prepare runs the prepare steps: every agent at once, an agent's own one
// after another. After a failure no prepare step starts; those running are
// waited for. It returns the first failed step (by seq), and false when
// interrupted.
func (r *run) prepare() (*api.Step, bool) {
	byAgent := map[string][]int{}
	for i, st := range r.dep.Steps {
		if st.Stage == stagePrepare {
			byAgent[st.Agent] = append(byAgent[st.Agent], i)
		}
	}
	var (
		failed, stopped atomic.Bool
		wg              sync.WaitGroup
	)
	for _, idxs := range byAgent {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, i := range idxs {
				st := r.dep.Steps[i]
				switch {
				case st.Status == stepFailed:
					failed.Store(true)
					return
				case st.Status == stepDone || st.Status == stepSkipped:
					continue
				case st.Status == stepPending && failed.Load():
					return
				}
				switch r.runStep(i) {
				case stepFail:
					failed.Store(true)
					return
				case interrupted:
					stopped.Store(true)
					return
				}
			}
		}()
	}
	wg.Wait()
	if stopped.Load() {
		return nil, false
	}
	return r.firstFailed(stagePrepare), true
}

// release runs the release steps one after another until one fails.
func (r *run) release() (*api.Step, bool) {
	for i, st := range r.dep.Steps {
		if st.Stage != stageRelease {
			continue
		}
		switch st.Status {
		case stepDone, stepSkipped:
			continue
		case stepFailed:
			return &r.dep.Steps[i], true
		}
		switch r.runStep(i) {
		case stepFail:
			return &r.dep.Steps[i], true
		case interrupted:
			return nil, false
		}
	}
	return nil, true
}

func (r *run) firstFailed(stage string) *api.Step {
	for i, st := range r.dep.Steps {
		if st.Stage == stage && st.Status == stepFailed {
			return &r.dep.Steps[i]
		}
	}
	return nil
}

// record makes the target the desired revision, unless it already is
// (a retry, or a deployment resumed after it recorded it), and moves the
// deployment to the release stage.
func (r *run) record() bool {
	if !r.enter() {
		return false
	}
	defer r.control.boundary.RUnlock()
	defer r.control.mu.Unlock()
	p := r.plan
	desired, err := r.d.st.Desired(p.Product, p.Environment)
	if err != nil {
		return r.storeFailed(err)
	}
	recorded := desired != nil && desired.DeploymentID == r.dep.ID
	switch {
	case desired != nil && desired.ContentHash == p.Target.ContentHash() && !recorded:
		r.dep.Revision = desired.Number
	case recorded:
		// An earlier cycle recorded it; making the plans stale may be what
		// failed then.
		r.dep.Revision = desired.Number
		if err := r.d.st.StalePlans(p.Product, p.Environment, p.ID, desired.Number); err != nil {
			return r.storeFailed(err)
		}
	default:
		row, err := r.d.st.AddRevision(p.Target, p.Source, r.dep.By, r.dep.ID)
		if err != nil {
			return r.storeFailed(err)
		}
		r.advanced.Store(true)
		r.dep.Revision = row.Number
		if err := r.d.st.StalePlans(p.Product, p.Environment, p.ID, row.Number); err != nil {
			return r.storeFailed(err)
		}
	}
	r.dep.Stage = stageRelease
	if err := r.d.st.UpdateDeployment(r.dep); err != nil {
		return r.storeFailed(err)
	}
	r.advanced.Store(true)
	return true
}

// end skips the steps that did not run, writes the closing line and stores
// the end of the deployment and of its plan.
func (r *run) end(stage string, failed *api.Step) bool {
	for i, st := range r.dep.Steps {
		if st.Status == stepPending {
			st.Status = stepSkipped
			if !r.save(i, st, 0) {
				return false
			}
		}
	}
	if r.dep.Recovery != nil {
		return r.verify(stage, failed)
	}
	return r.finish(stage, failed)
}

func (r *run) finish(stage string, failed *api.Step) bool {
	now := r.d.now().UTC()
	r.dep.Stage, r.dep.Finished = stage, &now
	r.dep.Status, r.dep.Error = statusApplied, ""
	text := fmt.Sprintf("deployment %d applied", r.dep.ID)
	if failed != nil {
		r.dep.Status, r.dep.Error = statusFailed, failed.Error
		if stage == stagePrepare && r.dep.Recovery == nil {
			r.dep.Revision = 0
		}
		text = fmt.Sprintf("deployment %d failed in %s: %s", r.dep.ID, stage, failed.Error)
	}
	if r.dep.Recovery == nil {
		if err := r.d.st.AppendLog(r.dep.ID, "", "", "", []api.LogLine{{Time: now, Text: text}}); err != nil {
			return r.storeFailed(err)
		}
	}
	if err := r.d.st.FinishDeployment(r.dep, r.dep.Status); err != nil {
		return r.storeFailed(err)
	}
	if r.dep.Recovery != nil {
		r.d.logRecovery(r.dep.ID, text)
	}
	r.d.log.Info("deployment finished", "deployment", r.dep.ID, "status", r.dep.Status, "stage", stage, "error", r.dep.Error)
	return true
}

// storeFailed keeps an error of the store; the run stops and leaves the
// deployment as it is stored, for the deployer to continue (see drive).
func (r *run) storeFailed(err error) bool {
	r.mu.Lock()
	r.storeErr = err
	r.mu.Unlock()
	return false
}

// failure is the error of the store that interrupted the run; nil when none.
func (r *run) failure() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.storeErr
}

// save stores step i as st, with its task when taskID is not 0.
func (r *run) save(i int, st api.Step, taskID int64) bool {
	if err := r.d.st.SetStep(r.dep.ID, st, taskID); err != nil {
		return r.storeFailed(err)
	}
	if st.Status != r.dep.Steps[i].Status {
		r.advanced.Store(true)
	}
	if taskID != 0 {
		st.TaskID = taskID
	}
	r.dep.Steps[i] = st
	return true
}

// line writes a line of a step to the deployment's log.
func (r *run) line(st api.Step, what string) bool {
	text := fmt.Sprintf("step %d %s %s on %s: %s", st.Seq, st.Kind, state.UnitName(st.Service, st.Slot), st.Agent, what)
	if err := r.d.st.AppendLog(r.dep.ID, st.Agent, st.Service, st.Slot, []api.LogLine{{Time: r.d.now().UTC(), Text: text}}); err != nil {
		return r.storeFailed(err)
	}
	return true
}

// task is the task of a step.
func (r *run) task(st api.Step) api.Task {
	a := r.actions[unitKey{st.Agent, st.Service, st.Slot}]
	t := api.Task{Kind: st.Kind, Instance: a.Instance, From: a.From, Product: r.dep.Product, Environment: r.dep.Environment, Service: st.Service, Slot: st.Slot,
		Spec: a.To, TimeoutMS: r.d.stepTimeout.Milliseconds(), DeploymentID: r.dep.ID}
	switch st.Kind {
	case "remove":
		t.Spec = a.From
		t.Module = a.Module
	case "release":
		if a.ReleaseTimeoutMS > 0 {
			t.TimeoutMS = a.ReleaseTimeoutMS
		}
	}
	if (st.Kind == "prepare" || st.Kind == "release") && t.Spec != nil {
		t.Secrets = r.secretRefs(st.Service, t.Spec.Secrets)
	}
	return t
}

// secretRefs are the references of the secrets of a service, by name.
func (r *run) secretRefs(service string, sec state.Secrets) []api.SecretRef {
	var out []api.SecretRef
	for _, name := range slices.Sorted(maps.Keys(sec)) {
		out = append(out, api.SecretRef{Name: name, Version: sec[name],
			Path: secrets.Path(r.d.secretsPath, r.dep.Product, r.dep.Environment, service, name)})
	}
	return out
}

// runStep carries step i out: a pending step is marked running and its
// task queued; a running one (after a restart) waits for its task. Then
// the result is stored.
func (r *run) runStep(i int) outcome {
	if !r.enter() {
		return interrupted
	}
	defer r.control.boundary.RUnlock()
	locked := true
	defer func() {
		if locked {
			r.control.mu.Unlock()
		}
	}()
	st := r.dep.Steps[i]
	var taskID int64
	if st.Status == stepRunning {
		id, lost, err := r.resumedTask(st)
		switch {
		case err != nil:
			r.storeFailed(err)
			return interrupted
		case lost:
			locked = false
			r.control.mu.Unlock()
			return r.fail(i, lostTask, "")
		}
		if id == 0 && r.restart {
			// The previous master stopped before dispatch. Admission must run first.
			st.Status, st.Started = stepPending, nil
			if !r.save(i, st, 0) {
				return interrupted
			}
			return stepOK
		}
		taskID = id
		if taskID != 0 && !r.save(i, st, taskID) {
			return interrupted
		}
	} else {
		now := r.d.now().UTC()
		st.Status, st.Started = stepRunning, &now
		if !r.save(i, st, 0) || !r.line(st, "started") {
			return interrupted
		}
	}
	t := r.task(st)
	if taskID == 0 {
		id, err := r.d.run.Add(st.Agent, t)
		if err != nil {
			locked = false
			r.control.mu.Unlock()
			return r.fail(i, err.Error(), "")
		}
		taskID = id
		if !r.save(i, st, taskID) {
			return interrupted
		}
	}
	locked = false
	r.control.mu.Unlock()
	return r.await(i, st, t, taskID)
}

// await waits for the result of the step's task and stores it.
func (r *run) await(i int, st api.Step, t api.Task, taskID int64) outcome {
	limit := time.Duration(t.TimeoutMS)*time.Millisecond + r.d.grace
	ctx, cancel := context.WithTimeout(r.control.ctx, limit)
	res, err := r.d.run.Wait(ctx, taskID, nil)
	cancel()
	switch {
	case r.control.ctx.Err() != nil:
		return interrupted
	case errors.Is(err, context.DeadlineExceeded):
		return r.fail(i, fmt.Sprintf("no result from agent %s within %s", st.Agent, limit), "")
	case errors.Is(err, store.ErrNotFound):
		return r.fail(i, lostTask, "")
	case err != nil:
		// Not the step's failure: the task may well have succeeded. The
		// deployment is continued, and the task waited for again.
		r.storeFailed(err)
		return interrupted
	case !res.OK:
		msg := res.Error
		if msg == "" {
			msg = "the task failed"
		}
		serves := ""
		if st.Kind == "release" {
			serves = res.Serves
		}
		return r.fail(i, msg, serves)
	}
	if st.Kind == "release" {
		// Before the step is done: should the store fail here, the step
		// is still running on the next cycle and its result read again.
		if err := r.d.st.NoteReleased(st.Agent, r.dep.Product, r.dep.Environment, st.Service, st.Slot, t.Spec); err != nil {
			r.storeFailed(err)
			return interrupted
		}
	}
	now := r.d.now().UTC()
	st = r.dep.Steps[i]
	st.Status, st.Finished = stepDone, &now
	if !r.save(i, st, 0) || !r.line(st, "done") {
		return interrupted
	}
	return stepOK
}

// fail ends step i as failed.
func (r *run) fail(i int, msg, serves string) outcome {
	now := r.d.now().UTC()
	st := r.dep.Steps[i]
	st.Status, st.Error, st.Serves, st.Finished = stepFailed, msg, serves, &now
	if st.Started == nil {
		st.Started = &now
	}
	if !r.save(i, st, 0) || !r.line(st, "failed: "+msg) {
		return interrupted
	}
	if r.dep.Recovery != nil && !r.openWindow(now, msg) {
		return interrupted
	}
	return stepFail
}

// resumedTask finds the task of a step found running after a restart: the
// one stored with it (lost when the store no longer knows it as queued,
// sent or finished), else the newest task of the deployment for the same
// agent, kind and unit that no other step holds (the master stopped
// between queuing it and storing its id); 0 when there is none: the task
// is queued anew.
func (r *run) resumedTask(st api.Step) (id int64, lost bool, err error) {
	id, err = r.d.st.StepTask(r.dep.ID, st.Seq)
	if err != nil {
		return 0, false, err
	}
	if id != 0 {
		res, status, err := r.d.st.TaskResult(id)
		if errors.Is(err, store.ErrNotFound) {
			return 0, true, nil
		}
		if err != nil {
			return 0, false, err
		}
		if res == nil && status != store.TaskQueued && status != store.TaskSent {
			return 0, true, nil
		}
		return id, false, nil
	}
	tasks, err := r.d.st.DeploymentTasks(r.dep.ID)
	if err != nil {
		return 0, false, err
	}
	held, err := r.d.st.StepTasks(r.dep.ID)
	if err != nil {
		return 0, false, err
	}
	taken := map[int64]bool{}
	if r.dep.Recovery != nil {
		for _, a := range r.dep.Recovery.History {
			for _, prev := range a.Steps {
				taken[prev.TaskID] = true
			}
		}
	}
	for _, t := range held {
		taken[t] = true
	}
	for j := len(tasks) - 1; j >= 0; j-- {
		t := tasks[j]
		if t.Agent == st.Agent && t.Task.Kind == st.Kind && t.Task.Service == st.Service && t.Task.Slot == st.Slot && !taken[t.ID] {
			return t.ID, false, nil
		}
	}
	return 0, false, nil
}
