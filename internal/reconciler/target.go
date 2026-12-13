package reconciler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/deployer"
	"github.com/alekzonder/onedeploy/internal/planner"
	"github.com/alekzonder/onedeploy/internal/server/config"
	"github.com/alekzonder/onedeploy/internal/state"
	"github.com/alekzonder/onedeploy/internal/store"
)

// recentPlans is how many of the newest plans of a pair are looked at for
// a ready plan of automation.
const recentPlans = 50

// CheckReplacement runs a pass before resume wakes a waiting deployment.
func (r *Reconciler) CheckReplacement(ctx context.Context, product, environment string) {
	pair := api.Pair{Product: product, Environment: environment}
	if r.safePass(ctx, pair, true) {
		r.Trigger(product, environment)
	}
}

// A resume checks releases accepted during the pause before issuing even
// the first attempt's remaining steps. Normal passes wait for a failure.
func canReplace(rec *api.Recovery, resuming bool) bool {
	return rec != nil && rec.PausedAt == nil && (resuming || rec.FirstFailure != nil)
}

// pass reconciles the pair once; true asks for another pass after a wait
// (the agents did not answer, or the store failed).
func (r *Reconciler) pass(ctx context.Context, pair api.Pair, resuming bool) bool {
	// A synchronous resume may overlap the normal worker for this pair.
	mu := r.pairMutex(pair, r.passes)
	mu.Lock()
	defer mu.Unlock()
	log := r.log.With("product", pair.Product, "environment", pair.Environment)
	es, err := r.st.EnvState(pair.Product, pair.Environment)
	if err != nil {
		log.Error("automation: read the state of the environment", "error", err)
		return true
	}
	// A recheck asked for before this pass is this pass's; one asked for
	// while it runs is the next pass's. A pass that does not get as far as
	// a plan keeps it for the pass after it, but on hold.
	recheck := r.takeRecheck(pair)
	keep := func() {
		if recheck {
			r.keepRecheck(pair)
		}
	}
	if es.Hold {
		log.Debug("automation: the environment is on hold")
		r.setWaiting(pair, "")
		return false
	}
	busy, err := r.deploying(pair)
	if err != nil {
		keep()
		log.Error("automation: list the running deployments", "error", err)
		return true
	}
	if busy != nil && !canReplace(busy.Recovery, resuming) {
		keep()
		log.Debug("automation: a deployment runs")
		r.setWaiting(pair, "")
		return false
	}
	eligible, err := r.pl.Eligible(pair.Product, pair.Environment)
	if err != nil {
		keep()
		log.Error("automation: find the eligible release", "error", err)
		r.setWaiting(pair, oneLine(err.Error()))
		return true
	}
	if eligible == 0 {
		log.Debug("automation: no eligible release")
		r.setWaiting(pair, r.noEligible(pair))
		return false
	}
	src := planner.Source{Kind: planner.SourceAuto, Release: eligible}
	var oldHash string
	if busy != nil {
		old, err := r.st.Plan(busy.PlanID)
		if err != nil {
			keep()
			log.Error("automation: read the recovering plan", "error", err)
			return true
		}
		src.Replaces = busy.ID
		if old.Target != nil {
			oldHash = old.Target.ContentHash()
		}
		n, ok := planner.ReleaseOf(old.Source)
		if !ok || eligible <= n {
			keep()
			r.setWaiting(pair, "")
			return false
		}
	}
	pctx, cancel := context.WithTimeout(ctx, r.planBound)
	plan, err := r.pl.Prepare(pctx, pair.Product, pair.Environment, src, By)
	cancel()
	if err != nil {
		retry := r.prepareFailed(ctx, log, pair, src, es, err)
		if retry {
			keep()
		}
		return retry
	}
	r.setWaiting(pair, "")
	agents := r.online(pair.Product, pair.Environment)
	if busy != nil && (plan == nil || plan.Target.ContentHash() == oldHash) {
		return false
	}
	if plan == nil {
		return r.nothingToChange(pair, es, eligible, agents) != nil
	}
	if err := r.decide(ctx, pair, es, plan, agents, recheck); err != nil {
		if ctx.Err() != nil {
			return false
		}
		log.Error("automation: the pass failed; it is tried again", "error", err)
		return true
	}
	return false
}

func (r *Reconciler) deploying(pair api.Pair) (*api.Deployment, error) {
	running, err := r.st.RunningDeployments()
	if err != nil {
		return nil, err
	}
	for _, d := range running {
		if d.Product == pair.Product && d.Environment == pair.Environment {
			return &d, nil
		}
	}
	return nil, nil
}

// prepareFailed handles an error of building the plan: agents that did
// not answer and failures of the store are tried again after a wait; a
// target that cannot be planned waits for a trigger. For both of the
// first Waiting says why.
func (r *Reconciler) prepareFailed(ctx context.Context, log *slog.Logger, pair api.Pair, src planner.Source, es store.EnvState, err error) bool {
	var na *planner.NoAnswerError
	var pe *planner.Error
	switch {
	case ctx.Err() != nil:
		return false
	case errors.As(err, &na):
		log.Info("automation: the agents did not answer; the plan is tried again", "agents", strings.Join(na.Agents, ","))
		r.setWaiting(pair, r.noAnswer(na.Agents))
		return true
	case errors.As(err, &pe), errors.Is(err, planner.ErrRegistry):
		log.Warn("automation: the target cannot be planned", "error", err)
		r.setWaiting(pair, oneLine(err.Error()))
		// Proof and derivation can fail before the planner has a target to hash.
		source := planner.ReleaseSource(src.Release)
		if src.Replaces != 0 && (es.AutoOutcome != OutcomePlanFailed || es.AutoTargetHash != source) {
			failed := &api.Plan{Product: pair.Product, Environment: pair.Environment, Auto: true, By: By, Source: source, Status: planner.StatusFailed, Replaces: src.Replaces,
				Checks: []api.Check{{Name: planner.CheckArtifact, Details: []string{oneLine(err.Error())}}}}
			if saveErr := r.planFailed(pair, es, failed, source, r.online(pair.Product, pair.Environment)); saveErr != nil {
				log.Error("automation: record invalid replacement", "error", saveErr)
				return true
			}
		}
		return errors.Is(err, planner.ErrRegistry)
	}
	log.Error("automation: build the plan", "error", err)
	return true
}

// nothingToChange notes that the pair is at its target, so a ready plan
// of automation whose target is another one (see supersedeAway) is
// superseded, without an event; the eligible release is verified there
// (unless hold was set meanwhile), whatever the source of the desired
// revision: a release that changes nothing on this environment is verified
// like one that does, so that the environments after the pair get it. The
// environments after the pair are reconciled when the verified release
// grew. The remembered attempt is brought to the eligible release.
func (r *Reconciler) nothingToChange(pair api.Pair, es store.EnvState, eligible int, agents string) error {
	desired, err := r.st.Desired(pair.Product, pair.Environment)
	if err != nil || desired == nil {
		return err
	}
	// A late task may have converged after a timeout. It cannot verify the failed deployment.
	if failed, err := r.failedBefore(pair, desired.ContentHash); err != nil || failed {
		return err
	}
	if err := r.supersedeAway(pair, desired.ContentHash); err != nil {
		return err
	}
	if es.VerifiedRelease < eligible {
		grew, err := r.st.VerifyRelease(pair.Product, pair.Environment, eligible)
		if err != nil {
			return err
		}
		if grew {
			r.logVerified(pair.Product, pair.Environment, eligible)
			r.triggerFollowers(pair.Product, pair.Environment)
		}
	}
	if es.AutoOutcome == OutcomeApplied && es.AutoTargetHash == desired.ContentHash && es.AutoTargetRelease == eligible {
		return nil
	}
	return r.st.SetAutoAttempt(pair.Product, pair.Environment, store.AutoAttempt{
		TargetHash: desired.ContentHash, TargetRelease: eligible, Outcome: OutcomeApplied, Agents: agents})
}

// verdict is what automation does with a plan it built (see judge).
type verdict int

const (
	// verdictFailedBefore: the target failed to deploy; nothing is done.
	verdictFailedBefore verdict = iota + 1
	// verdictUnread: the secrets provider could not be read and the
	// target looks like the desired revision (it kept the desired
	// revision's versions): nothing is known about the real target, so
	// nothing is done, stored or told.
	verdictUnread
	// verdictAtTarget: the target is the desired revision; nothing is
	// done (see noteAtTarget).
	verdictAtTarget
	// verdictPlanFailed: the plan failed its checks; it is stored and
	// told, once per target.
	verdictPlanFailed
	// verdictFailedAgain: the plan of the target failed its checks before
	// with these agents; nothing is stored or told.
	verdictFailedAgain
	// verdictWaits: approve, and the ready plan of the target waits.
	verdictWaits
	// verdictOffer: approve; the plan is stored ready and told.
	verdictOffer
	// verdictApply: auto; the plan is stored and applied.
	verdictApply
)

// judge decides what automation does with a plan it built for the pair, by
// the remembered attempt, the deploy mode of the environment and the
// pair's deployments and plans; it changes nothing. A pass acts on it
// (decide) and resume shows it (Preview). recheck rebuilds a plan that
// failed its checks for the same target and agents (see Recheck). waiting
// is the ready plan that waits, for verdictWaits.
//
// Automation acts on a new target only: when the target is the desired
// revision of the pair and the plan is not "nothing to change" (an agent
// is offline, hosts drifted, a host was added, the secrets provider does
// not answer), nothing is done, nothing is stored and nobody is told;
// status shows the pair out of sync. When the secrets provider could not be
// read, a target that looks like the desired revision is no target at all:
// not even the ready plans of another target are superseded (verdictUnread).
func (r *Reconciler) judge(pair api.Pair, es store.EnvState, plan *api.Plan, agents string, recheck bool) (v verdict, waiting int64, err error) {
	hash := plan.Target.ContentHash()
	sameTarget := hash == es.AutoTargetHash
	failed, err := r.failedBefore(pair, hash)
	if err != nil {
		return 0, 0, err
	}
	desired, err := r.st.Desired(pair.Product, pair.Environment)
	if err != nil {
		return 0, 0, err
	}
	switch {
	case sameTarget && es.AutoOutcome == OutcomeDeployFailed, failed:
		return verdictFailedBefore, 0, nil
	case desired != nil && desired.ContentHash == hash && plan.SecretsUnread:
		return verdictUnread, 0, nil
	case plan.Replaces == 0 && desired != nil && desired.ContentHash == hash:
		return verdictAtTarget, 0, nil
	case plan.Status == planner.StatusFailed:
		if sameTarget && es.AutoOutcome == OutcomePlanFailed && es.AutoAgents == agents && !recheck {
			return verdictFailedAgain, 0, nil
		}
		return verdictPlanFailed, 0, nil
	}
	if r.cfg.Products[pair.Product].Environments[pair.Environment].Deploy != config.DeployApprove {
		return verdictApply, 0, nil
	}
	if sameTarget && (es.AutoOutcome == OutcomeWaiting || es.AutoOutcome == OutcomePlanFailed) {
		// A re-plan of the target may have failed (an outage) while its
		// ready plan waited: that plan is still the plan of the target.
		id, err := r.readyPlanOf(pair, hash, plan.Replaces)
		if err != nil {
			return 0, 0, err
		}
		if id != 0 {
			return verdictWaits, id, nil
		}
	}
	return verdictOffer, 0, nil
}

// decide acts on a plan automation built, as judge decides.
func (r *Reconciler) decide(ctx context.Context, pair api.Pair, es store.EnvState, plan *api.Plan, agents string, recheck bool) error {
	v, _, err := r.judge(pair, es, plan, agents, recheck)
	if err != nil {
		return err
	}
	hash := plan.Target.ContentHash()
	switch v {
	case verdictFailedBefore:
		r.log.Debug("automation: the target failed to deploy; it is not tried again", "product", pair.Product, "environment", pair.Environment)
		return nil
	case verdictUnread:
		r.log.Debug("automation: the secrets provider cannot be read: nothing is done", "product", pair.Product, "environment", pair.Environment)
		return nil
	case verdictAtTarget:
		r.log.Debug("automation: at its target, the hosts differ or cannot be checked: nothing is done",
			"product", pair.Product, "environment", pair.Environment, "revision", plan.BaseRevision)
		return r.noteAtTarget(pair, es, plan, hash, agents)
	case verdictFailedAgain:
		r.log.Debug("automation: the plan of the target failed its checks before with these agents: nothing is told again",
			"product", pair.Product, "environment", pair.Environment)
		return nil
	case verdictPlanFailed:
		return r.planFailed(pair, es, plan, hash, agents)
	case verdictWaits:
		r.log.Debug("automation: the plan of the target waits for a person: nothing is done",
			"product", pair.Product, "environment", pair.Environment)
		return r.noteWaiting(pair, es, plan, hash, agents)
	}
	if err := r.pl.Save(plan); err != nil {
		return err
	}
	if err := r.st.SupersedePlans(pair.Product, pair.Environment, plan.ID); err != nil {
		return err
	}
	if v == verdictApply {
		return r.start(ctx, pair, plan)
	}
	release, _ := planner.ReleaseOf(plan.Source)
	if err := r.st.SetAutoAttempt(pair.Product, pair.Environment, store.AutoAttempt{
		TargetHash: hash, TargetRelease: release, Outcome: OutcomeWaiting, Agents: agents, Notified: true}); err != nil {
		return err
	}
	r.emit(Event{Kind: EventPlanReady, Product: pair.Product, Environment: pair.Environment, Plan: plan,
		Text: readyText(plan, fmt.Sprintf("apply with: onedeploy apply %d", plan.ID))})
	return nil
}

// noteWaiting remembers that the ready plan of the target waits when the
// remembered attempt says the re-plan of that target failed (an outage
// while the plan waited); the failure was told, so nobody is told.
func (r *Reconciler) noteWaiting(pair api.Pair, es store.EnvState, plan *api.Plan, hash, agents string) error {
	if es.AutoOutcome == OutcomeWaiting {
		return nil
	}
	release, _ := planner.ReleaseOf(plan.Source)
	return r.st.SetAutoAttempt(pair.Product, pair.Environment, store.AutoAttempt{
		TargetHash: hash, TargetRelease: release, Outcome: OutcomeWaiting, Agents: agents, Notified: true})
}

// noteAtTarget supersedes the ready plans of automation of the pair, which
// is at its target, whose target is another one (see supersedeAway), and
// remembers that (outcome applied) when the
// remembered attempt is about another target: the environment got there
// by hand. No plan, no event.
func (r *Reconciler) noteAtTarget(pair api.Pair, es store.EnvState, plan *api.Plan, hash, agents string) error {
	if err := r.supersedeAway(pair, hash); err != nil {
		return err
	}
	if es.AutoTargetHash == hash {
		return nil
	}
	release, _ := planner.ReleaseOf(plan.Source)
	return r.st.SetAutoAttempt(pair.Product, pair.Environment, store.AutoAttempt{
		TargetHash: hash, TargetRelease: release, Outcome: OutcomeApplied, Agents: agents})
}

// start applies a ready plan. A start refused because the world changed
// (hold, a running deployment, a stale plan) is no failure: whatever
// changed it triggers a pass of its own.
func (r *Reconciler) start(ctx context.Context, pair api.Pair, plan *api.Plan) error {
	// The plan is announced only once it really starts; the end of its
	// deployment is announced after it (see Finished).
	mu := r.pairMutex(pair, r.order)
	mu.Lock()
	defer mu.Unlock()
	var err error
	if plan.Replaces != 0 {
		ctx, cancel := context.WithTimeout(ctx, r.planBound)
		defer cancel()
		_, err = r.dp.Replace(ctx, plan.ID, plan.Replaces, By, true)
		if errors.Is(err, store.ErrBusy) || errors.Is(err, deployer.ErrStale) {
			r.setWaiting(pair, oneLine(err.Error()))
			return err
		}
	} else {
		_, err = r.dp.StartAuto(plan.ID, By)
	}
	switch {
	case errors.Is(err, deployer.ErrGate):
		r.setWaiting(pair, oneLine(err.Error()))
		return err
	case errors.Is(err, store.ErrHeld), errors.Is(err, store.ErrBusy), errors.Is(err, deployer.ErrStale), errors.Is(err, deployer.ErrNotReady):
		r.log.Info("automation: the plan was not applied: the environment changed", "product", pair.Product,
			"environment", pair.Environment, "plan", plan.ID, "reason", err.Error())
		return nil
	case err != nil:
		return err
	}
	r.emit(Event{Kind: EventPlanReady, Product: pair.Product, Environment: pair.Environment, Plan: plan,
		Text: readyText(plan, "applying it")})
	return nil
}

// planFailed keeps a plan that failed its checks and supersedes the ready
// plans of automation of the pair whose target is another one; a ready plan
// of this very target is kept (the failure may be a passing outage). A
// target is notified once: a plan of the target that failed before, built
// again (the online agents changed, a recheck), tells nobody.
func (r *Reconciler) planFailed(pair api.Pair, es store.EnvState, plan *api.Plan, hash, agents string) error {
	sameFailure := hash == es.AutoTargetHash && es.AutoOutcome == OutcomePlanFailed
	if err := r.pl.Save(plan); err != nil {
		return err
	}
	if err := r.supersedeAway(pair, hash); err != nil {
		return err
	}
	release, _ := planner.ReleaseOf(plan.Source)
	if err := r.st.SetAutoAttempt(pair.Product, pair.Environment, store.AutoAttempt{
		TargetHash: hash, TargetRelease: release, Outcome: OutcomePlanFailed, Agents: agents, Notified: true}); err != nil {
		return err
	}
	if !sameFailure || !es.AutoNotified {
		r.emit(Event{Kind: EventPlanFailed, Product: pair.Product, Environment: pair.Environment, Plan: plan,
			Text: fmt.Sprintf("%s/%s: plan %d for %s failed its checks (%s); retry with: onedeploy plan %s %s",
				plan.Product, plan.Environment, plan.ID, plan.Source, failedChecks(plan), plan.Product, plan.Environment)})
	}
	return nil
}

// failedBefore reports whether the last deployment of the pair applied a
// plan with this target and failed: its end may not be
// noted yet (Finished runs after the deployment stopped running).
func (r *Reconciler) failedBefore(pair api.Pair, hash string) (bool, error) {
	last, err := r.st.Deployments(pair.Product, pair.Environment, 1)
	if err != nil || len(last) == 0 || last[0].Status != "failed" {
		return false, err
	}
	p, err := r.st.Plan(last[0].PlanID)
	if err != nil {
		return false, err
	}
	return p.Target != nil && p.Target.ContentHash() == hash, nil
}

// readyPlanOf is the ready plan of automation with the target that waits
// for the pair; 0 when none.
func (r *Reconciler) readyPlanOf(pair api.Pair, hash string, replaces int64) (int64, error) {
	plans, err := r.st.Plans(pair.Product, pair.Environment, recentPlans)
	if err != nil {
		return 0, err
	}
	for _, p := range plans {
		if p.Auto && p.Replaces == replaces && p.Status == planner.StatusReady && p.Target != nil && p.Target.ContentHash() == hash {
			// Pre-upgrade offers lack instance pins. CheckStart would refuse them.
			if r.cfg.Products[pair.Product].Environments[pair.Environment].Retry.Enabled && slices.ContainsFunc(p.Actions, func(a api.Action) bool { return a.Instance == "" }) {
				continue
			}
			return p.ID, nil
		}
	}
	return 0, nil
}

// Finished is told of the end of every deployment (the deployer's
// OnFinish): it sends apply-succeeded or apply-failed, and for a plan of
// automation notes the outcome and, when it applied without hold, verifies
// its release; then it reconciles the pair and, when the verified release
// grew, the environments that come after it.
func (r *Reconciler) Finished(d *api.Deployment) {
	log := r.log.With("product", d.Product, "environment", d.Environment, "deployment", d.ID)
	verified := false
	defer func() {
		r.Trigger(d.Product, d.Environment)
		if verified {
			r.triggerFollowers(d.Product, d.Environment)
		}
	}()
	plan, err := r.st.Plan(d.PlanID)
	if err != nil {
		log.Error("automation: read the plan of a deployment that ended", "error", err)
		return
	}
	ev := Event{Kind: EventApplySucceeded, Product: d.Product, Environment: d.Environment, Plan: plan, Deployment: d,
		Text: fmt.Sprintf("%s/%s: deployment %d of plan %d (%s) applied: revision %d", d.Product, d.Environment, d.ID, plan.ID,
			plan.Source, d.Revision)}
	if d.Status == "superseded" {
		ev.Kind = EventApplySuperseded
		ev.Text = fmt.Sprintf("%s/%s: deployment %d superseded by deployment %d", d.Product, d.Environment, d.ID, d.ReplacedBy)
		r.emit(ev)
		return
	}
	if d.Status != "applied" {
		ev.Kind = EventApplyFailed
		ev.Text = fmt.Sprintf("%s/%s: deployment %d of plan %d (%s) failed in %s: %s; retry with: onedeploy retry %s %s",
			d.Product, d.Environment, d.ID, plan.ID, plan.Source, d.Stage, d.Error, d.Product, d.Environment)
	}
	if plan.Auto && plan.Target != nil {
		var err error
		if verified, err = r.noteEnd(d, plan); err != nil {
			log.Error("automation: note the end of a deployment", "error", err)
		}
	}
	mu := r.pairMutex(api.Pair{Product: d.Product, Environment: d.Environment}, r.order)
	mu.Lock()
	defer mu.Unlock()
	r.emit(ev)
}

func (r *Reconciler) pairMutex(pair api.Pair, locks map[api.Pair]*sync.Mutex) *sync.Mutex {
	r.mu.Lock()
	defer r.mu.Unlock()
	mu := locks[pair]
	if mu == nil {
		mu = &sync.Mutex{}
		locks[pair] = mu
	}
	return mu
}

// noteEnd stores the outcome of a deployment of a plan of automation and,
// when it applied and the pair is not on hold, verifies its release;
// grew says whether the verified release grew.
func (r *Reconciler) noteEnd(d *api.Deployment, plan *api.Plan) (grew bool, err error) {
	release, _ := planner.ReleaseOf(plan.Source)
	attempt := store.AutoAttempt{TargetHash: plan.Target.ContentHash(), TargetRelease: release, Outcome: OutcomeApplied,
		Agents: r.online(d.Product, d.Environment)}
	if d.Status != "applied" {
		attempt.Outcome, attempt.Notified = OutcomeDeployFailed, true
	} else if release > 0 {
		if grew, err = r.st.VerifyRelease(d.Product, d.Environment, release); err != nil {
			return false, err
		}
		if grew {
			r.logVerified(d.Product, d.Environment, release)
		}
	}
	return grew, r.st.SetAutoAttempt(d.Product, d.Environment, attempt)
}

// supersedeAway supersedes every ready plan of automation of the pair whose
// target is not the one whose content hash is keep. For a pair at its
// target, keep is the desired revision's: a plan of a pin since removed, or
// of a target the pair has again (an agent back online, a release whose
// content is the desired revision) goes, while a plan whose target is the
// desired revision, such as one a person built without a source to repair
// drift, is kept. For a plan that failed its checks, keep is its target's
// (see planFailed). It writes only the plans it supersedes; a plan that
// left ready meanwhile is skipped.
func (r *Reconciler) supersedeAway(pair api.Pair, keep string) error {
	plans, err := r.st.Plans(pair.Product, pair.Environment, recentPlans)
	if err != nil {
		return err
	}
	for _, p := range plans {
		if !p.Auto || p.Status != planner.StatusReady || p.Target == nil || p.Target.ContentHash() == keep {
			continue
		}
		var moved *store.PlanStatusError
		if err := r.movePlan(p.ID, planner.StatusReady, "superseded", 0); err != nil && !errors.As(err, &moved) {
			return err
		}
	}
	return nil
}

// logVerified logs that the verified release of the pair grew to release.
func (r *Reconciler) logVerified(product, environment string, release int) {
	r.log.Info("automation: release verified", "product", product, "environment", environment, "release", release)
}

func (r *Reconciler) emit(e Event) {
	if r.notify != nil {
		r.notify(e)
	}
}

// readyText is "<pair>: plan 12 for release 14 is ready: 2 to update;
// <next>".
func readyText(p *api.Plan, next string) string {
	if p.Replaces != 0 {
		next = fmt.Sprintf("replaces deployment %d; %s", p.Replaces, next)
	}
	return fmt.Sprintf("%s/%s: plan %d for %s is ready: %s; %s", p.Product, p.Environment, p.ID, p.Source, changes(p), next)
}

// changes counts the actions of a plan: "1 to create, 2 to update, 1 to
// remove"; "no change on the hosts" when every action is none.
func changes(p *api.Plan) string {
	counts := map[state.Action]int{}
	for _, a := range p.Actions {
		counts[a.Action]++
	}
	var parts []string
	for _, k := range []struct {
		action state.Action
		word   string
	}{{state.Create, "create"}, {state.Update, "update"}, {state.Remove, "remove"}} {
		if n := counts[k.action]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d to %s", n, k.word))
		}
	}
	if len(parts) == 0 {
		return "no change on the hosts"
	}
	return strings.Join(parts, ", ")
}

// failedChecks names the checks a plan failed, in order.
func failedChecks(p *api.Plan) string {
	var out []string
	for _, c := range p.Checks {
		if !c.OK {
			out = append(out, c.Name)
		}
	}
	return strings.Join(out, ", ")
}
