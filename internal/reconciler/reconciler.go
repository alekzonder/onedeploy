// Package reconciler is the master's automation: for every environment
// without hold it works out the release automation brings there (see
// Eligible), builds the plan of that target and, by the environment's
// deploy mode, applies it (auto) or leaves it ready for a person
// (approve). It remembers in the store what it tried last, so that a
// failed deployment is never retried and a failed plan is rebuilt only
// when the target, the online agents or the secrets it names change.
package reconciler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"runtime/debug"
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
	EventPlanReady       = "plan-ready"
	EventPlanFailed      = "plan-failed"
	EventApplySucceeded  = "apply-succeeded"
	EventApplyFailed     = "apply-failed"
	EventApplySuperseded = "apply-superseded"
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
	Deployment           *api.Deployment // terminal deployment events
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
	Replace(ctx context.Context, planID, oldID int64, by string, auto bool) (*api.Deployment, error)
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
	passes  map[api.Pair]*sync.Mutex // order resume and worker passes
	order   map[api.Pair]*sync.Mutex // announce start before completion
	waiting map[api.Pair]string      // see Waiting
	recheck map[api.Pair]bool        // see Recheck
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
		backoff: map[api.Pair]time.Duration{}, timers: map[api.Pair]func(){}, passes: map[api.Pair]*sync.Mutex{}, order: map[api.Pair]*sync.Mutex{},
		waiting: map[api.Pair]string{}, recheck: map[api.Pair]bool{},
		wake: make(chan struct{}, 1),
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

// Recheck asks for a pass of the pair, like Trigger, that builds the plan
// of its target again also when that plan failed its checks before with
// the same online agents: the secrets the target names changed in the
// secrets provider, or the provider answers again. A plan that fails again
// for the same target tells nobody; a target whose deployment failed is
// still never tried again. The recheck is kept, in memory, until a pass
// of the pair builds a plan (or finds the pair on hold).
func (r *Reconciler) Recheck(product, environment string) {
	if !r.cfg.HasEnvironment(product, environment) {
		return
	}
	r.keepRecheck(api.Pair{Product: product, Environment: environment})
	r.Trigger(product, environment)
}

func (r *Reconciler) keepRecheck(pair api.Pair) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recheck[pair] = true
}

// takeRecheck reports whether a recheck of the pair was asked for, and
// forgets it.
func (r *Reconciler) takeRecheck(pair api.Pair) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	asked := r.recheck[pair]
	delete(r.recheck, pair)
	return asked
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
		retry := r.safePass(ctx, pair, false)
		r.done(pair, retry && ctx.Err() == nil)
		if r.passed != nil {
			r.passed(pair)
		}
	}
}

// safePass is a pass that does not end the master when it panics: the
// panic is logged with the stack, and the pair waits for its next trigger
// (no retry: a pass that panics would panic again at once). The master
// never holds a value of a secret, so the stack holds none.
func (r *Reconciler) safePass(ctx context.Context, pair api.Pair, resuming bool) (retry bool) {
	defer func() {
		if v := recover(); v != nil {
			r.log.Error("automation: the pass panicked; the environment waits for its next trigger",
				"product", pair.Product, "environment", pair.Environment, "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
			retry = false
		}
	}()
	return r.pass(ctx, pair, resuming)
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
	if r.cfg.Products[pair.Product].Environments[pair.Environment].RequireDeployConfig {
		return "waiting for a verified deploy-config"
	}
	return "no release of " + pair.Product + " has been accepted yet"
}

// The actions of a preview (api.AutomationPreview.Action).
const (
	PreviewApply        = "apply"
	PreviewApprove      = "approve"
	PreviewWaits        = "waits"
	PreviewNothing      = "nothing"
	PreviewAtTarget     = "at-target"
	PreviewFailedBefore = "failed-before"
	PreviewPlanFailed   = "plan-failed"
	PreviewWaiting      = "waiting"
)

// Preview says what a pass of automation would do now for the pair, also
// on hold (resume asks it before it clears hold), by the rules a pass uses
// (judge), and builds the plan it would act on without storing it. The
// plan is nil when there is none to show: nothing to change, no eligible
// release or no target, a deployment running, and when the pass would act
// on no plan (the target is the desired revision, or it failed to deploy
// before). Its errors are those of the store and of the planner, but a
// target that cannot be planned (a *planner.Error), which is a reason to
// wait.
func (r *Reconciler) Preview(ctx context.Context, product, environment string) (*api.Plan, *api.AutomationPreview, error) {
	pair := api.Pair{Product: product, Environment: environment}
	waiting := func(reason string) (*api.Plan, *api.AutomationPreview, error) {
		return nil, &api.AutomationPreview{Action: PreviewWaiting, Text: "automation waits: " + reason}, nil
	}
	es, err := r.st.EnvState(product, environment)
	if err != nil {
		return nil, nil, err
	}
	busy, err := r.deploying(pair)
	if err != nil {
		return nil, nil, err
	}
	if busy != nil {
		return waiting("a deployment of the environment runs")
	}
	n, err := r.pl.Eligible(product, environment)
	if err != nil {
		return nil, nil, err
	}
	if n == 0 {
		return waiting(r.noEligible(pair))
	}
	plan, err := r.pl.Prepare(ctx, product, environment, planner.Source{Kind: planner.SourceAuto}, By)
	var pe *planner.Error
	switch {
	case errors.As(err, &pe):
		return waiting(oneLine(err.Error()))
	case err != nil:
		return nil, nil, err
	case plan == nil:
		return nil, &api.AutomationPreview{Action: PreviewNothing, Text: "automation would change nothing"}, nil
	}
	v, ready, err := r.judge(pair, es, plan, r.online(product, environment), false)
	if err != nil {
		return nil, nil, err
	}
	shown, preview := previewOf(pair, plan, v, ready)
	return shown, preview, nil
}

// previewOf words a verdict for a person who is about to resume the pair.
func previewOf(pair api.Pair, plan *api.Plan, v verdict, ready int64) (*api.Plan, *api.AutomationPreview) {
	target := "this target"
	if n, ok := planner.ReleaseOf(plan.Source); ok {
		target = fmt.Sprintf("release %d", n)
	}
	switch v {
	case verdictFailedBefore:
		return nil, &api.AutomationPreview{Action: PreviewFailedBefore, Text: fmt.Sprintf(
			"%s failed to deploy here; automation will not apply it again: onedeploy retry %s %s, or wait for a new release",
			target, pair.Product, pair.Environment)}
	case verdictUnread:
		return nil, &api.AutomationPreview{Action: PreviewWaiting, Text: "automation waits: the secrets provider cannot be read"}
	case verdictAtTarget:
		return nil, &api.AutomationPreview{Action: PreviewAtTarget, Text: fmt.Sprintf(
			"the environment is at automation's target (%s); automation acts on a new release or pin only: "+
				"to repair the hosts, onedeploy plan %s %s", target, pair.Product, pair.Environment)}
	case verdictPlanFailed, verdictFailedAgain:
		return plan, &api.AutomationPreview{Action: PreviewPlanFailed, Text: fmt.Sprintf(
			"the plan of %s fails its checks (%s): automation applies nothing", target, failedChecks(plan))}
	case verdictWaits:
		return plan, &api.AutomationPreview{Action: PreviewWaits, Text: fmt.Sprintf(
			"plan %d of %s already waits for a person: onedeploy apply %d", ready, target, ready)}
	case verdictOffer:
		return plan, &api.AutomationPreview{Action: PreviewApprove, Text: fmt.Sprintf(
			"automation will leave this plan of %s ready for a person (deploy: approve)", target)}
	}
	return plan, &api.AutomationPreview{Action: PreviewApply, Text: fmt.Sprintf(
		"automation will apply this plan of %s (deploy: auto)", target)}
}
