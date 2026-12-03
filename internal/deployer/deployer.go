// Package deployer applies plans: it turns a ready plan into a deployment
// and carries its steps out through the agents, prepare on every agent at
// once, then the new revision, then release one agent and one service at a
// time. A deployment left running by a master that stopped is continued by
// Resume.
package deployer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/store"
)

// The kinds of the errors of Start, for errors.Is (with store.ErrBusy and
// store.ErrNotFound). The text of such an error is meant for the person
// who applies the plan.
var (
	// ErrNotReady: the plan is not ready (failed, applied, cancelled, ...).
	ErrNotReady = errors.New("the plan is not ready")
	// ErrStale: the environment changed since the plan was built; the plan
	// is now stale.
	ErrStale = errors.New("the plan is stale")
)

// errStopping is the error of Start once the deployer's lifetime ended.
var errStopping = errors.New("the master is stopping")

// startError is an error of Start: a text for the person, a kind for
// errors.Is.
type startError struct {
	msg  string
	kind error
}

func (e *startError) Error() string { return e.msg }
func (e *startError) Unwrap() error { return e.kind }

// The statuses and stages of deployments and steps.
const (
	stagePrepare = "prepare"
	stageRelease = "release"

	statusRunning = "running"
	statusApplied = "applied"
	statusFailed  = "failed"

	stepPending = "pending"
	stepRunning = "running"
	stepDone    = "done"
	stepFailed  = "failed"
	stepSkipped = "skipped"
)

// defaultGrace is how much longer than a task's TimeoutMS the deployer
// waits for its result.
const defaultGrace = 60 * time.Second

// Runner hands the tasks of deployments to agents; tasks.Queue implements
// it.
type Runner interface {
	// Add queues a task for an agent without waiting and returns its id.
	// An unknown, disabled or offline agent is an error and nothing is
	// queued.
	Add(agent string, t api.Task) (int64, error)
	// Wait waits for the result of a task. When ctx is cancelled it
	// returns an error and leaves the task of a deployment as it is; when
	// ctx's deadline passes the task fails.
	Wait(ctx context.Context, taskID int64, onLog func([]api.LogLine)) (api.TaskResult, error)
}

// Deployer starts and runs deployments. Its work runs under the context it
// was made with: when that context ends, it stops waiting and changes
// nothing, so that a restarted master continues with Resume.
type Deployer struct {
	ctx         context.Context
	st          *store.Store
	run         Runner
	stepTimeout time.Duration
	grace       time.Duration // a result is awaited TimeoutMS plus this
	now         func() time.Time
	log         *slog.Logger

	wg     sync.WaitGroup
	mu     sync.Mutex
	done   map[int64]chan struct{} // closed when the deployment finished
	active map[int64]bool          // deployments this deployer runs
	waited bool                    // Wait was called
}

// New returns a deployer. ctx is its lifetime: the master's, not a
// request's. stepTimeout is the time a module is given for a step whose
// module named none; now is the clock of deployments and steps.
func New(ctx context.Context, st *store.Store, run Runner, stepTimeout time.Duration, now func() time.Time, log *slog.Logger) *Deployer {
	return &Deployer{
		ctx: ctx, st: st, run: run, stepTimeout: stepTimeout, grace: defaultGrace, now: now, log: log,
		done: map[int64]chan struct{}{}, active: map[int64]bool{},
	}
}

// enter admits a new goroutine unless the lifetime ended.
func (d *Deployer) enter() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.waited || d.ctx.Err() != nil {
		return false
	}
	d.wg.Add(1)
	return true
}

// Wait blocks until every goroutine of the deployer returned. Call it
// after the deployer's context ended.
func (d *Deployer) Wait() {
	d.mu.Lock()
	d.waited = true // no goroutine starts after this
	d.mu.Unlock()
	d.wg.Wait()
}

// Start validates and starts a deployment of the plan, and runs it in the
// background; it returns once the deployment is stored with its steps and
// the plan is applying. A plan that is not ready is ErrNotReady; one made
// against another desired revision becomes stale and is ErrStale; a pair
// with a running deployment is store.ErrBusy; an unknown plan is
// store.ErrNotFound.
func (d *Deployer) Start(planID int64, by string) (*api.Deployment, error) {
	if !d.enter() {
		return nil, errStopping
	}
	launched := false
	defer func() {
		if !launched {
			d.wg.Done()
		}
	}()
	p, err := d.st.Plan(planID)
	if err != nil {
		return nil, err
	}
	dep := &api.Deployment{PlanID: planID, Status: statusRunning, Stage: stagePrepare, Started: d.now().UTC(), By: by,
		Steps: buildSteps(p)}
	if _, err := d.st.StartDeployment(dep); err != nil {
		return nil, d.startError(p, err)
	}
	d.log.Info("deployment started", "deployment", dep.ID, "plan", planID, "product", dep.Product,
		"environment", dep.Environment, "by", by)
	run := *dep
	run.Steps = slices.Clone(dep.Steps)
	d.launch(&run, p)
	launched = true
	return dep, nil
}

func (d *Deployer) startError(p *api.Plan, err error) error {
	var pse *store.PlanStatusError
	switch {
	case errors.As(err, &pse):
		return &startError{msg: fmt.Sprintf("plan %d is %s: only a ready plan can be applied", p.ID, pse.Status), kind: ErrNotReady}
	case errors.Is(err, store.ErrBaseChanged):
		return &startError{msg: "the environment changed since this plan was built; build a new plan", kind: ErrStale}
	case errors.Is(err, store.ErrBusy):
		msg := fmt.Sprintf("a deployment is running for %s/%s", p.Product, p.Environment)
		if running, lerr := d.st.RunningDeployments(); lerr == nil {
			for _, r := range running {
				if r.Product == p.Product && r.Environment == p.Environment {
					msg = fmt.Sprintf("deployment %d is running for %s/%s", r.ID, p.Product, p.Environment)
				}
			}
		}
		return &startError{msg: msg, kind: store.ErrBusy}
	}
	return err
}

// launch runs a deployment in a goroutine the caller admitted with enter.
func (d *Deployer) launch(dep *api.Deployment, p *api.Plan) {
	d.mu.Lock()
	d.active[dep.ID] = true
	d.mu.Unlock()
	go func() {
		defer d.wg.Done()
		r := newRun(d, dep, p)
		d.forget(dep.ID, r.execute())
	}()
}

// forget drops a deployment the deployer no longer runs; when it
// finished, its Done channel is closed.
func (d *Deployer) forget(id int64, finished bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.active, id)
	if finished {
		if ch := d.done[id]; ch != nil {
			close(ch)
		}
		delete(d.done, id)
	}
}

// Resume continues, in the background, every deployment the store holds
// as running that this deployer does not run: steps that ended are kept,
// a running step's task is waited for, then the pending steps run. Call
// it once when the master starts, before it serves.
func (d *Deployer) Resume() error {
	running, err := d.st.RunningDeployments()
	if err != nil {
		return err
	}
	for _, r := range running {
		d.mu.Lock()
		busy := d.active[r.ID]
		d.mu.Unlock()
		if busy {
			continue
		}
		if !d.enter() {
			return errStopping
		}
		dep, err := d.st.Deployment(r.ID)
		if err == nil {
			var p *api.Plan
			if p, err = d.st.Plan(dep.PlanID); err == nil {
				d.log.Info("deployment resumed", "deployment", dep.ID, "plan", p.ID)
				d.launch(dep, p)
				continue
			}
		}
		d.wg.Done()
		return fmt.Errorf("resume deployment %d: %w", r.ID, err)
	}
	return nil
}

// Done returns a channel closed when the deployment finished (applied or
// failed). For a deployment that is not running it is closed already; for
// one that runs but that no deployer runs, it is closed only if this
// deployer finishes it (after Resume).
func (d *Deployer) Done(id int64) <-chan struct{} {
	d.mu.Lock()
	defer d.mu.Unlock()
	if ch, ok := d.done[id]; ok {
		return ch
	}
	ch := make(chan struct{})
	if !d.active[id] {
		dep, err := d.st.Deployment(id)
		if err != nil || dep.Status != statusRunning {
			close(ch)
			return ch
		}
	}
	d.done[id] = ch
	return ch
}
