// Package deployer applies plans: it turns a ready plan into a deployment
// and carries its steps out through the agents, prepare on every agent at
// once, then the new revision, then release one step at a time: the slots of
// the current version of keep_versions services on every agent first, then
// one agent and one unit at a time. A deployment left running by a master that stopped is continued by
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
	"github.com/alekzonder/onedeploy/internal/secrets"
	"github.com/alekzonder/onedeploy/internal/state"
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
	ErrGate  = errors.New("deployment admission failed")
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
	// ctx's deadline passes the task fails. A task that fails for a
	// reason of the agent (offline, disabled) is a result, not an error:
	// any other error (an unknown task is store.ErrNotFound) is taken for
	// a failure of the store, which does not fail the step.
	Wait(ctx context.Context, taskID int64, onLog func([]api.LogLine)) (api.TaskResult, error)
}

// Store is what the deployer reads and writes; *store.Store implements it.
type Store interface {
	SaveRecovery(d *api.Deployment, reset bool) error
	PauseDeployment(d *api.Deployment, pause bool) error
	Plan(id int64) (*api.Plan, error)
	StartDeploymentWithHold(d *api.Deployment, hold *store.Hold) (id int64, held bool, err error)
	StartAutomatic(d *api.Deployment) (int64, error)
	RunningDeployments() ([]api.Deployment, error)
	Deployment(id int64) (*api.Deployment, error)
	UpdateDeployment(d *api.Deployment) error
	FinishDeployment(d *api.Deployment, planStatus string) error
	SetStep(deploymentID int64, st api.Step, taskID int64) error
	StepTask(deploymentID int64, seq int) (int64, error)
	StepTasks(deploymentID int64) (map[int]int64, error)
	DeploymentTasks(deploymentID int64) ([]store.TaskRow, error)
	TaskResult(id int64) (*api.TaskResult, string, error)
	Desired(product, environment string) (*store.RevisionRow, error)
	AddRevision(st *state.State, source, by string, deploymentID int64) (store.RevisionRow, error)
	StalePlans(product, environment string, except int64, revision int) error
	AppendLog(deploymentID int64, agent, service, slot string, lines []api.LogLine) error
	NoteReleased(agent, product, environment, service, slot string, released *state.Service) error
}

// Deployer starts and runs deployments. Its work runs under the context it
// was made with: when that context ends, it stops waiting and changes
// nothing, so that a restarted master continues with Resume.
type Deployer struct {
	ctx         context.Context
	st          Store
	run         Runner
	stepTimeout time.Duration
	secretsPath string        // the template of a secret's path in the provider
	grace       time.Duration // a result is awaited TimeoutMS plus this
	now         func() time.Time
	log         *slog.Logger
	// retryMin and retryMax bound the wait before a deployment is
	// continued after a failure of the store; it doubles from one to the
	// other.
	retryMin, retryMax time.Duration
	// sleep waits the given time before the store is tried again; false
	// when the lifetime ended first. A test replaces it.
	sleep func(time.Duration) bool

	wg        sync.WaitGroup
	mu        sync.Mutex
	done      map[int64]chan struct{} // closed when the deployment finished
	hooks     RecoveryHooks
	active    map[int64]*control // deployments this deployer runs (claimed)
	forgotten int                // how many times forget ran
	waited    bool               // Wait was called

	gate     func(context.Context, *api.Plan) error
	onFinish func(*api.Deployment) // told of every deployment that finished; nil: nobody
}

// New returns a deployer. ctx is its lifetime: the master's, not a
// request's. stepTimeout is the time a module is given for a step whose
// module named none; now is the clock of deployments and steps.
func New(ctx context.Context, st Store, run Runner, stepTimeout time.Duration, now func() time.Time, log *slog.Logger) *Deployer {
	d := &Deployer{
		ctx: ctx, st: st, run: run, stepTimeout: stepTimeout, secretsPath: secrets.DefaultPath,
		grace: defaultGrace, now: now, log: log,
		retryMin: time.Second, retryMax: 30 * time.Second,
		done: map[int64]chan struct{}{}, active: map[int64]*control{},
	}
	d.sleep = d.timerSleep
	return d
}

// WithGate sets the master's admission check for every deployment.
func (d *Deployer) WithGate(check func(context.Context, *api.Plan) error) *Deployer {
	d.gate = check
	return d
}

func (d *Deployer) admit(ctx context.Context, p *api.Plan) error {
	if d.gate != nil {
		if err := d.gate(ctx, p); err != nil {
			return &startError{kind: ErrGate, msg: err.Error()}
		}
	}
	return nil
}

// WithSecretsPath sets the template the prepare and release tasks build
// the path of each secret from (see secrets.Path); secrets.DefaultPath
// until it is called. Call it before the deployer starts anything.
func (d *Deployer) WithSecretsPath(template string) *Deployer {
	d.secretsPath = template
	return d
}

// OnFinish sets the function told, once, of every deployment this
// deployer finishes (applied or failed), also of one it resumed; a
// deployment interrupted by the end of the lifetime is not reported. It
// is called from the deployment's goroutine, holding no lock of the
// deployer, before Done of the deployment is closed. Call it before the
// deployer starts or resumes anything.
func (d *Deployer) OnFinish(f func(*api.Deployment)) *Deployer {
	d.onFinish = f
	return d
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
//
// A plan not made by automation (Plan.Auto false) puts the environment on
// hold, by the one who applies it, in the transaction that starts the
// deployment: otherwise automation would take the environment back to its
// release at once. The deployment returned then carries the hold in
// HoldSet; it does not when the environment was on hold already.
func (d *Deployer) Start(planID int64, by string) (*api.Deployment, error) {
	return d.start(d.ctx, planID, 0, by, false)
}

// StartAuto is Start for automation: it sets no hold, whatever the plan,
// and a pair on hold is refused with store.ErrHeld in the transaction
// that would start the deployment (hold may be set while automation built
// its plan).
func (d *Deployer) StartAuto(planID int64, by string) (*api.Deployment, error) {
	return d.start(d.ctx, planID, 0, by, true)
}

func (d *Deployer) start(ctx context.Context, planID, oldID int64, by string, auto bool) (*api.Deployment, error) {
	if d.stopped() {
		return nil, errStopping
	}
	p, err := d.st.Plan(planID)
	if err != nil {
		return nil, err
	}
	if p.Replaces != 0 && p.Replaces != oldID || oldID != 0 && p.RetryOf != 0 {
		return nil, ErrStale
	}
	if p.Status == "ready" {
		if oldID != 0 || p.RetryOf != 0 {
			if d.hooks.Revalidate == nil {
				return nil, ErrGate
			}
			p.Replaces = oldID
			if err := d.hooks.Revalidate(ctx, p); err != nil {
				return nil, fmt.Errorf("%w: %w", ErrStale, err)
			}
		}
		if err := d.admit(ctx, p); err != nil {
			return nil, err
		}
	}
	dep := &api.Deployment{PlanID: planID, Status: statusRunning, Stage: stagePrepare, Started: d.now().UTC(), By: by,
		Steps: buildSteps(p), RetryOf: p.RetryOf, Replaces: oldID}
	if d.hooks.Policy != nil {
		if policy := d.hooks.Policy(p.Product, p.Environment); policy.Enabled {
			dep.Recovery = &api.Recovery{Policy: policy, Started: dep.Started, Attempt: 1}
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var (
		hold *store.Hold
		held bool
	)
	if auto {
		_, err = d.st.StartAutomatic(dep)
	} else {
		if !p.Auto {
			hold = &store.Hold{By: by, Reason: ManualApplyReason(planID)}
		}
		_, held, err = d.st.StartDeploymentWithHold(dep, hold)
	}
	if err != nil {
		return nil, d.startError(p, err)
	}
	if held {
		d.log.Info("environment put on hold", "product", dep.Product, "environment", dep.Environment,
			"by", by, "reason", hold.Reason)
	}
	d.log.Info("deployment started", "deployment", dep.ID, "plan", planID, "product", dep.Product,
		"environment", dep.Environment, "by", by)
	// The deployment is stored as running: from here a Resume could see
	// it too, and whichever claims it first runs it.
	if d.claim(dep.ID) {
		run := *dep
		run.Steps = slices.Clone(dep.Steps)
		d.launch(&run, p, false)
	}
	if held {
		dep.HoldSet = &api.Hold{By: hold.By, Reason: hold.Reason}
	}
	return dep, nil
}

// ManualApplyReason is the reason of the hold a manual apply of the plan
// puts on its environment: "manual apply of plan <id>".
func ManualApplyReason(planID int64) string {
	return fmt.Sprintf("manual apply of plan %d", planID)
}

// claim makes the deployment this deployer's own and admits the goroutine
// that runs it, in one step under the lock; false when the deployer runs it
// already or its lifetime ended (a restarted master continues it).
func (d *Deployer) claim(id int64) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.active[id] != nil || d.waited || d.ctx.Err() != nil {
		return false
	}
	ctx, cancel := context.WithCancel(d.ctx)
	d.active[id] = &control{ctx: ctx, cancel: cancel, changed: make(chan struct{})}
	d.wg.Add(1)
	return true
}

// unclaim gives up a claim whose goroutine was not launched.
func (d *Deployer) unclaim(id int64) {
	d.mu.Lock()
	d.active[id].cancel()
	delete(d.active, id)
	d.mu.Unlock()
	d.wg.Done()
}

func (d *Deployer) startError(p *api.Plan, err error) error {
	var pse *store.PlanStatusError
	switch {
	case errors.As(err, &pse):
		return &startError{msg: fmt.Sprintf("plan %d is %s: only a ready plan can be applied", p.ID, pse.Status), kind: ErrNotReady}
	case errors.Is(err, store.ErrHeld):
		return &startError{msg: fmt.Sprintf("%s/%s is on hold", p.Product, p.Environment), kind: store.ErrHeld}
	case errors.Is(err, store.ErrBaseChanged):
		return &startError{msg: "the environment changed since this plan was built; build a new plan", kind: ErrStale}
	case errors.Is(err, store.ErrBusy):
		if errors.Is(err, store.ErrUnconfirmed) {
			return err
		}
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

// launch runs a deployment the caller claimed, in a goroutine.
func (d *Deployer) launch(dep *api.Deployment, p *api.Plan, restart bool) {
	c := d.controller(dep.ID)
	c.mu.Lock()
	c.rec = dep.Recovery
	c.mu.Unlock()
	go func() {
		defer d.wg.Done()
		if dep.Recovery != nil {
			done := make(chan struct{})
			go func() { defer close(done); d.watch(c, dep.ID, p) }()
			defer func() { c.cancel(); <-done }()
		}
		end, finished := d.drive(dep, p, restart)
		if finished && d.onFinish != nil {
			d.onFinish(end)
		}
		d.forget(dep.ID, finished)
	}()
}

// drive carries the deployment out until it finished (true, with the
// deployment as it ended) or the lifetime ended (false). After a failure of the store it does not give
// up: it waits, reads the deployment and its plan again and continues from
// what is stored, until the store answers or the lifetime ends. A
// deployment is never left running with nobody driving it while the
// master is up.
//
// The tries of one outage share one count: the wait doubles from retryMin
// to retryMax with every try, the cycles of the deployment included, and
// the count starts again only after a cycle that got further (a step
// changed status, the revision was recorded, the deployment ended). The
// outage is logged once when it begins (ERROR) and once when it is over
// (INFO).
func (d *Deployer) drive(dep *api.Deployment, p *api.Plan, restart bool) (*api.Deployment, bool) {
	tries := 0 // the waits of the current outage; 0: no outage
	for {
		r := newRun(d, dep, p)
		r.restart = restart && dep.Recovery != nil
		restart = true
		finished := r.execute()
		if !finished && d.ctx.Err() == nil && r.control.ctx.Err() != nil {
			fresh, err := d.st.Deployment(dep.ID)
			if err == nil {
				if fresh.Status != statusRunning {
					return fresh, true
				}
				dep = fresh
				r.dep = dep
				finished = r.expire()
			} else {
				r.storeFailed(err)
			}
		}
		if r.again && !finished && r.failure() == nil && d.ctx.Err() == nil {
			continue
		}
		if tries > 0 && (finished || r.advanced.Load()) {
			d.log.Info("the store answers again; the deployment continues", "deployment", dep.ID)
			tries = 0
		}
		if finished {
			return dep, true
		}
		if d.ctx.Err() != nil {
			return dep, false
		}
		if tries == 0 {
			d.log.Error("the store failed; the deployment is continued when the store answers again",
				"deployment", dep.ID, "error", r.failure())
		} else {
			d.log.Debug("the store still fails", "deployment", dep.ID, "error", r.failure())
		}
		var ok bool
		id := dep.ID
		if dep, p, ok = d.reload(id, &tries); !ok {
			return &api.Deployment{ID: id}, false
		}
		if dep.Status != statusRunning {
			d.log.Info("the store answers again; the deployment continues", "deployment", dep.ID)
			return dep, true
		}
	}
}

// reload reads a deployment and its plan, trying again while the store
// fails; before every try it waits by the count of tries, which it
// increments. False when the lifetime ended first.
func (d *Deployer) reload(id int64, tries *int) (*api.Deployment, *api.Plan, bool) {
	for {
		if !d.sleep(d.retryWait(*tries)) {
			return nil, nil, false
		}
		*tries++
		dep, err := d.st.Deployment(id)
		if err == nil {
			var p *api.Plan
			if p, err = d.st.Plan(dep.PlanID); err == nil {
				return dep, p, true
			}
		}
		d.log.Debug("the store still fails", "deployment", id, "error", err)
	}
}

// retryWait is the wait before try number n+1 (n from 0).
func (d *Deployer) retryWait(n int) time.Duration {
	w := d.retryMin
	for i := 0; i < n && w < d.retryMax; i++ {
		w *= 2
	}
	return min(w, d.retryMax)
}

// timerSleep waits w; false when the lifetime ended first.
func (d *Deployer) timerSleep(w time.Duration) bool {
	t := time.NewTimer(w)
	defer t.Stop()
	select {
	case <-d.ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// forget drops a deployment the deployer no longer runs; when it
// finished, its Done channel is closed.
func (d *Deployer) forget(id int64, finished bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.active[id].cancel()
	delete(d.active, id)
	d.forgotten++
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
// it once when the master starts, before it serves; it is safe at any
// time, also beside Start and a deployment being retried.
func (d *Deployer) Resume() error {
	running, err := d.st.RunningDeployments()
	if err != nil {
		return err
	}
	for _, r := range running {
		if !d.claim(r.ID) {
			if d.stopped() {
				return errStopping
			}
			continue
		}
		dep, err := d.st.Deployment(r.ID)
		if err == nil {
			var p *api.Plan
			if p, err = d.st.Plan(dep.PlanID); err == nil && dep.Recovery == nil {
				err = d.admit(d.ctx, p)
			}
			if err == nil {
				d.log.Info("deployment resumed", "deployment", dep.ID, "plan", p.ID)
				d.launch(dep, p, true)
				continue
			}
		}
		d.unclaim(r.ID)
		return fmt.Errorf("resume deployment %d: %w", r.ID, err)
	}
	return nil
}

// stopped reports whether the lifetime ended or Wait was called.
func (d *Deployer) stopped() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.waited || d.ctx.Err() != nil
}

// Done returns a channel closed when the deployment finished (applied or
// failed). For a deployment that is not running, or unknown, it is closed
// already; for one that runs but that no deployer runs, it is closed only
// if this deployer finishes it (after Resume). When the store cannot be
// read, the channel is never closed: the caller's own wait ends. The store
// is not read under the deployer's lock.
func (d *Deployer) Done(id int64) <-chan struct{} {
	for {
		d.mu.Lock()
		if ch, ok := d.done[id]; ok {
			d.mu.Unlock()
			return ch
		}
		if d.active[id] != nil {
			ch := make(chan struct{})
			d.done[id] = ch
			d.mu.Unlock()
			return ch
		}
		gen := d.forgotten
		d.mu.Unlock()
		dep, err := d.st.Deployment(id)
		switch {
		case errors.Is(err, store.ErrNotFound) || err == nil && dep.Status != statusRunning:
			ch := make(chan struct{})
			close(ch)
			return ch
		case err != nil:
			return make(chan struct{})
		}
		d.mu.Lock()
		// Unless a deployment ended meanwhile, nobody closed a channel of
		// this one: register it, its end closes it.
		if d.forgotten == gen || d.active[id] != nil {
			ch := d.done[id]
			if ch == nil {
				ch = make(chan struct{})
				d.done[id] = ch
			}
			d.mu.Unlock()
			return ch
		}
		d.mu.Unlock()
	}
}
