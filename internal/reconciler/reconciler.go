// Package reconciler is the master's automation: for every environment
// without hold it works out the release automation brings there (see
// Eligible), builds the plan of that target and, by the environment's
// deploy mode, applies it (auto) or leaves it ready for a person
// (approve). It remembers in the store what it tried last, so that a
// failed deployment is never retried and a failed plan is rebuilt only
// when the target or the online agents change.
package reconciler

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/planner"
	"github.com/alekzonder/onedeploy/internal/server/config"
	"github.com/alekzonder/onedeploy/internal/store"
)

// By is the name plans and deployments of automation carry as their
// author; no token may have it.
const By = "automation"

// The kinds of an Event.
const (
	EventPlanReady      = "plan-ready"
	EventPlanFailed     = "plan-failed"
	EventApplySucceeded = "apply-succeeded"
	EventApplyFailed    = "apply-failed"
)

// The outcomes of the last attempt of automation on a pair, as the store
// keeps them (store.EnvState.AutoOutcome).
const (
	OutcomeApplied      = "applied"
	OutcomeWaiting      = "waiting"
	OutcomePlanFailed   = "plan-failed"
	OutcomeDeployFailed = "deploy-failed"
)

// Event is something automation tells people about: a plan it built is
// ready or failed, a deployment (of any plan) ended.
type Event struct {
	Kind                 string
	Product, Environment string
	Plan                 *api.Plan
	Deployment           *api.Deployment // apply-succeeded and apply-failed only
	// Text is a one-line English summary a person can read alone.
	Text string
}

// Planner builds plans; *planner.Planner implements it.
type Planner interface {
	Prepare(ctx context.Context, product, environment string, src planner.Source, by string) (*api.Plan, error)
	Save(p *api.Plan) error
	Eligible(product, environment string) (int, error)
}

// Deployer starts deployments of automation; *deployer.Deployer
// implements it. The end of a deployment comes back through Finished.
type Deployer interface {
	StartAuto(planID int64, by string) (*api.Deployment, error)
}

// Defaults of the reconciler.
const (
	// workers is how many pairs are reconciled at once.
	workers = 4
	// planGrace is how much longer than check_timeout a plan may take.
	planGrace = 30 * time.Second
	// retryMin and retryMax bound the wait before a pass whose agents
	// did not answer (or whose store failed) is tried again.
	retryMin = 30 * time.Second
	retryMax = 5 * time.Minute
)

// Reconciler is the automation of the master.
type Reconciler struct {
	st *store.Store
	// movePlan moves a plan between statuses: the store's MovePlan; a
	// test counts the writes through it.
	movePlan func(id int64, from, to string, deploymentID int64) error
	cfg      *config.Config
	pl       Planner
	dp       Deployer
	online   func(product, environment string) string
	notify   func(Event)
	log      *slog.Logger

	planBound          time.Duration // a plan of automation may take this long
	retryMin, retryMax time.Duration
	// after runs f after d and returns what cancels it; tests replace it.
	after func(d time.Duration, f func()) (cancel func())
	// passed, when set, is called after every pass; for tests.
	passed func(api.Pair)

	mu      sync.Mutex
	queue   []api.Pair
	queued  map[api.Pair]bool
	running map[api.Pair]bool
	again   map[api.Pair]bool
	backoff map[api.Pair]time.Duration
	timers  map[api.Pair]func()
	order   map[api.Pair]*sync.Mutex // see announcing
	waiting map[api.Pair]string      // see Waiting
	wake    chan struct{}
}

// New returns a reconciler. onlineAgents returns the fingerprint of the
// online agents of a pair: their names, sorted, joined by commas. notify
// is told of every event; it must not block for long.
func New(st *store.Store, cfg *config.Config, pl Planner, dp Deployer, onlineAgents func(product, environment string) string,
	notify func(Event), log *slog.Logger) *Reconciler {
	return &Reconciler{
		st: st, movePlan: st.MovePlan, cfg: cfg, pl: pl, dp: dp, online: onlineAgents, notify: notify, log: log,
		planBound: cfg.CheckTimeout + planGrace, retryMin: retryMin, retryMax: retryMax,
		after: func(d time.Duration, f func()) func() {
			t := time.AfterFunc(d, f)
			return func() { t.Stop() }
		},
		queued: map[api.Pair]bool{}, running: map[api.Pair]bool{}, again: map[api.Pair]bool{},
		backoff: map[api.Pair]time.Duration{}, timers: map[api.Pair]func(){}, order: map[api.Pair]*sync.Mutex{},
		waiting: map[api.Pair]string{},
		wake:    make(chan struct{}, 1),
	}
}

// Trigger asks for a reconciliation of the pair. It never blocks and
// never drops: a trigger while the pair is being reconciled makes exactly
// one more pass after it. A pair the configuration does not have is
// ignored.
func (r *Reconciler) Trigger(product, environment string) {
	if !r.cfg.HasEnvironment(product, environment) {
		return
	}
	pair := api.Pair{Product: product, Environment: environment}
	r.mu.Lock()
	switch {
	case r.running[pair]:
		r.again[pair] = true
	case !r.queued[pair]:
		r.enqueueLocked(pair)
	}
	r.mu.Unlock()
}

// TriggerProduct triggers every environment of the product: a release
// was accepted.
func (r *Reconciler) TriggerProduct(product string) {
	for _, env := range slices.Sorted(maps.Keys(r.cfg.Products[product].Environments)) {
		r.Trigger(product, env)
	}
}

// triggerAll triggers every pair of the configuration.
func (r *Reconciler) triggerAll() {
	for _, product := range slices.Sorted(maps.Keys(r.cfg.Products)) {
		r.TriggerProduct(product)
	}
}

// triggerFollowers triggers every environment of the product that comes
// after the given one.
func (r *Reconciler) triggerFollowers(product, environment string) {
	envs := r.cfg.Products[product].Environments
	for _, env := range slices.Sorted(maps.Keys(envs)) {
		if envs[env].After == environment {
			r.Trigger(product, env)
		}
	}
}

func (r *Reconciler) enqueueLocked(pair api.Pair) {
	r.queued[pair] = true
	r.queue = append(r.queue, pair)
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Run reconciles every pair once, then every pair that is triggered,
// until ctx ends; it returns when no pass runs any more. Call it once,
// after the deployer resumed the deployments a previous run left.
func (r *Reconciler) Run(ctx context.Context) {
	r.triggerAll()
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.work(ctx)
		}()
	}
	wg.Wait()
	r.mu.Lock()
	for pair, cancel := range r.timers {
		cancel()
		delete(r.timers, pair)
	}
	r.mu.Unlock()
}

func (r *Reconciler) work(ctx context.Context) {
	for {
		pair, ok := r.next(ctx)
		if !ok {
			return
		}
		retry := r.pass(ctx, pair)
		r.done(pair, retry && ctx.Err() == nil)
		if r.passed != nil {
			r.passed(pair)
		}
	}
}

// next takes the next pair to reconcile; false when ctx ended.
func (r *Reconciler) next(ctx context.Context) (api.Pair, bool) {
	for {
		r.mu.Lock()
		if ctx.Err() != nil {
			r.mu.Unlock()
			return api.Pair{}, false
		}
		if len(r.queue) > 0 {
			pair := r.queue[0]
			r.queue = r.queue[1:]
			delete(r.queued, pair)
			r.running[pair] = true
			if len(r.queue) > 0 {
				select {
				case r.wake <- struct{}{}:
				default:
				}
			}
			r.mu.Unlock()
			return pair, true
		}
		r.mu.Unlock()
		select {
		case <-r.wake:
		case <-ctx.Done():
			return api.Pair{}, false
		}
	}
}

// done ends a pass of the pair: a trigger that came meanwhile queues it
// again; retry schedules the next pass after the wait, which doubles
// while passes ask for it and starts again after one that does not.
func (r *Reconciler) done(pair api.Pair, retry bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.running, pair)
	if cancel := r.timers[pair]; cancel != nil {
		cancel()
		delete(r.timers, pair)
	}
	if retry {
		wait := r.retryMin
		if prev := r.backoff[pair]; prev > 0 {
			wait = min(2*prev, r.retryMax)
		}
		r.backoff[pair] = wait
		r.timers[pair] = r.after(wait, func() { r.Trigger(pair.Product, pair.Environment) })
	} else {
		delete(r.backoff, pair)
	}
	if r.again[pair] {
		delete(r.again, pair)
		r.enqueueLocked(pair)
	}
}

// idle reports whether no pair is queued or being reconciled.
func (r *Reconciler) idle() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.queue) == 0 && len(r.running) == 0
}

// Eligible returns the release automation would use for the environment,
// 0 when none: without after the latest accepted release, with after the
// last release verified on that environment.
func (r *Reconciler) Eligible(product, environment string) (int, error) {
	return r.pl.Eligible(product, environment)
}

// Waiting says what keeps automation from building a plan for the pair
// now: no release is eligible there yet, the eligible release cannot be
// found, the agents did not answer, or the planner cannot build its
// target (the message of the error); "" when its last pass got a target,
// found the pair on hold or a deployment of the pair running. It is what
// the last pass found, kept in memory: a master that starts reconciles
// every pair, so it is found again.
func (r *Reconciler) Waiting(product, environment string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.waiting[api.Pair{Product: product, Environment: environment}]
}

func (r *Reconciler) setWaiting(pair api.Pair, reason string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if reason == "" {
		delete(r.waiting, pair)
	} else {
		r.waiting[pair] = reason
	}
}

// noAnswer is why a plan of automation was not built: these agents did
// not answer within the bound of a plan.
func (r *Reconciler) noAnswer(agents []string) string {
	if len(agents) == 0 {
		return fmt.Sprintf("the plan was not built within %s", r.planBound)
	}
	parts := make([]string, len(agents))
	for i, a := range agents {
		parts[i] = "agent " + a
	}
	return fmt.Sprintf("the plan was not built: no answer within %s from: %s", r.planBound, strings.Join(parts, ", "))
}

// oneLine is the first line of a message.
func oneLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

// noEligible is why a pair has no eligible release.
func (r *Reconciler) noEligible(pair api.Pair) string {
	if after := r.cfg.Products[pair.Product].Environments[pair.Environment].After; after != "" {
		return "no release has been verified on " + after + " yet"
	}
	return "no release of " + pair.Product + " has been accepted yet"
}

// Preview builds, without storing it, the plan automation would build now
// for the pair; nil when it would change nothing or there is no eligible
// release. Its errors are those of the planner.
func (r *Reconciler) Preview(ctx context.Context, product, environment string) (*api.Plan, error) {
	n, err := r.pl.Eligible(product, environment)
	if err != nil || n == 0 {
		return nil, err
	}
	return r.pl.Prepare(ctx, product, environment, planner.Source{Kind: planner.SourceAuto}, By)
}
