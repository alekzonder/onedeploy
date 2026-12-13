// Package planner builds plans: it turns a source (the latest release, a
// release, a past revision, a state file or a retry) into the target state
// of one product and environment, checks it through the agents and decides
// the action of every agent and service. It talks to agents only through a
// TaskRunner.
package planner

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/secrets"
	"github.com/alekzonder/onedeploy/internal/server/config"
	"github.com/alekzonder/onedeploy/internal/state"
	"github.com/alekzonder/onedeploy/internal/store"
)

// The statuses a plan is stored with.
const (
	StatusReady  = "ready"
	StatusFailed = "failed"
)

// The kinds of the errors of Build, for errors.Is.
var (
	// ErrNotFound: the pair is not configured, or the release or the
	// revision asked for does not exist.
	ErrNotFound = errors.New("not found")
	// ErrCannotPlan: the source cannot be planned (no release, a bad or
	// foreign file, nothing to retry, …).
	ErrCannotPlan = errors.New("cannot be planned")
	ErrRegistry   = errors.New("cannot verify deploy-config in the registry")
)

// Error is an error of Build that is the caller's, not the master's: its
// text is meant for the person who asked, and errors.Is tells its kind,
// ErrNotFound or ErrCannotPlan.
type Error struct {
	kind error
	msg  string
}

func (e *Error) Error() string { return e.msg }

// Unwrap returns the kind: ErrNotFound or ErrCannotPlan.
func (e *Error) Unwrap() error { return e.kind }

func notFound(format string, a ...any) error {
	return &Error{kind: ErrNotFound, msg: fmt.Sprintf(format, a...)}
}

func cannotPlan(format string, a ...any) error {
	return &Error{kind: ErrCannotPlan, msg: fmt.Sprintf(format, a...)}
}

// NoAnswerError is the error of Build when its context ended before the
// agents answered; errors.Is finds the context's error in it.
type NoAnswerError struct {
	// Agents are the agents that had not answered every task, by name.
	Agents []string
	err    error
}

func (e *NoAnswerError) Error() string { return e.err.Error() }

// Unwrap returns the error that wraps the context's.
func (e *NoAnswerError) Unwrap() error { return e.err }

// TaskRunner runs a task on an agent and waits for its result; it is
// implemented by tasks.Queue.
type TaskRunner interface {
	Run(ctx context.Context, agent string, t api.Task, onLog func([]api.LogLine)) (api.TaskResult, error)
}

// Planner builds plans. It keeps no state of its own: Build may be called
// concurrently, for the same pair or different ones.
type Planner struct {
	st     *store.Store
	cfg    *config.Config
	run    TaskRunner
	online func(api.Agent) bool
	now    func() time.Time

	meta        secrets.Meta // nil: no secrets provider
	secretsPath string       // the template of a secret's path
}

// New returns a planner over the store and the configuration. online tells
// whether an agent is online; now is the clock of the plans.
func New(st *store.Store, cfg *config.Config, run TaskRunner, online func(api.Agent) bool, now func() time.Time) *Planner {
	return &Planner{st: st, cfg: cfg, run: run, online: online, now: now}
}

// WithSecrets gives the planner the secrets provider, which it asks only
// what versions exist, and the template of a secret's path (see
// secrets.Path). Without one, a service with secrets cannot be planned.
func (p *Planner) WithSecrets(meta secrets.Meta, template string) *Planner {
	p.meta, p.secretsPath = meta, template
	return p
}

// Build builds and stores a plan: Prepare, then Save.
func (p *Planner) Build(ctx context.Context, product, environment string, src Source, by string) (*api.Plan, error) {
	plan, err := p.Prepare(ctx, product, environment, src, by)
	if err != nil || plan == nil {
		return nil, err
	}
	if err := p.Save(plan); err != nil {
		return nil, err
	}
	return plan, nil
}

// Save stores a plan Prepare built and sets its ID.
func (p *Planner) Save(plan *api.Plan) error {
	_, err := p.st.AddPlan(plan)
	return err
}

// Prepare builds a plan without storing it (its ID is 0). plan == nil with
// no error means "nothing to change". An error of the source is an *Error
// (ErrNotFound or ErrCannotPlan); when ctx ends before the agents
// answered, Prepare returns a *NoAnswerError wrapping ctx.Err(). A plan
// of source auto is automation's (Plan.Auto).
func (p *Planner) Prepare(ctx context.Context, product, environment string, src Source, by string) (*api.Plan, error) {
	if _, ok := p.cfg.Products[product].Environments[environment]; !ok {
		return nil, notFound("%s/%s is not configured on this master", product, environment)
	}
	desired, err := p.st.Desired(product, environment)
	if err != nil {
		return nil, err
	}
	t, err := p.target(product, environment, src, desired)
	if err != nil {
		return nil, err
	}
	if p.cfg.Products[product].Environments[environment].RequireDeployConfig {
		if err := p.verifyTarget(ctx, product, environment, t.state); err != nil {
			return nil, err
		}
		if desired != nil {
			n, err := p.revisionRelease(desired)
			if err != nil {
				return nil, err
			}
			desired.State.VerifiedRelease = n
		}
	}
	reports, err := p.st.AgentServices(product, environment)
	if err != nil {
		return nil, err
	}
	agents, err := p.pairAgents(product, environment)
	if err != nil {
		return nil, err
	}
	keptWarnings := p.keep(t, src.Kind, desired, reports, agents)
	b := p.newBuild(product, environment, t.state, agents)
	b.warnings = append(b.warnings, keptWarnings...)
	var running *state.State
	if desired != nil {
		running = desired.State
	}
	b.checkSecrets(ctx, p.meta, p.secretsPath, src.LatestSecrets, running)
	b.checkModules()
	b.checkPlacement()
	if err := p.pinAgents(b); err != nil {
		return nil, err
	}
	silent := b.ask(ctx, p.run)
	if err := ctx.Err(); err != nil {
		return nil, &NoAnswerError{Agents: silent, err: fmt.Errorf("build the plan of %s/%s: %w", product, environment, err)}
	}
	if t.state.VerifiedRelease == 0 {
		b.dropGone(reports)
	}
	b.checkRevisions()
	if reports, err = p.st.AgentServices(product, environment); err != nil {
		return nil, err
	}
	actions := b.actions(reports)
	plan := &api.Plan{
		Product: product, Environment: environment, Source: t.source, Target: t.state,
		Actions: actions, Checks: b.checks(), Created: p.now(), By: by, Auto: src.Kind == SourceAuto,
		SecretsUnread: b.unread, RetryOf: t.retryOf, Replaces: src.Replaces,
	}
	slices.Sort(b.warnings)
	plan.Warnings = append(t.warnings, emptyTargetWarning(t.state, plan.Actions)...)
	plan.Warnings = append(plan.Warnings, b.warnings...)
	if desired != nil {
		plan.BaseRevision = desired.Number
	}
	ok := allOK(plan.Checks)
	if plan.Replaces == 0 && plan.RetryOf == 0 && ok && allNone(plan.Actions) && desired != nil && desired.ContentHash == t.state.ContentHash() {
		return nil, nil
	}
	plan.Status = StatusFailed
	if ok {
		plan.Status = StatusReady
	}
	return plan, nil
}

func (p *Planner) newBuild(product, environment string, target *state.State, agents []api.Agent) *build {
	online := map[string]bool{}
	for _, a := range agents {
		online[a.Name] = p.online(a)
	}
	return &build{
		product: product, environment: environment, target: target,
		agents: agents, online: online, placed: Place(target, agents), units: units(target),
		runnable: map[string][]state.Unit{}, timeoutMS: p.cfg.CheckTimeout.Milliseconds(),
		details: map[string][]string{}, answers: map[key]*answers{}, unresolved: map[string]bool{},
	}
}

// units are the units of every service of the target, by service.
func units(target *state.State) map[string][]state.Unit {
	out := make(map[string][]state.Unit, len(target.Services))
	for name, svc := range target.Services {
		out[name] = svc.Units(name)
	}
	return out
}

// emptyTargetWarning warns when a target without services removes
// something: every service of the pair goes.
func emptyTargetWarning(target *state.State, actions []api.Action) []string {
	if len(target.Services) > 0 || !slices.ContainsFunc(actions, func(a api.Action) bool { return a.Action == state.Remove }) {
		return nil
	}
	return []string{fmt.Sprintf("the target has no services: every service of %s/%s is removed", target.Product, target.Environment)}
}

func allOK(checks []api.Check) bool {
	for _, c := range checks {
		if !c.OK {
			return false
		}
	}
	return true
}

func allNone(actions []api.Action) bool {
	for _, a := range actions {
		if a.Action != state.None {
			return false
		}
	}
	return true
}

// actions decides the action of every agent of the pair and unit, sorted
// by agent; within an agent by service, then the target's units in their
// order (current, kept), then the units to remove by slot. reports is what
// the agents last reported for the pair, by agent.
func (b *build) actions(reports map[string][]api.ServiceStatus) []api.Action {
	out := []api.Action{}
	for _, a := range b.agents {
		own := b.agentActions(a.Name, reports[a.Name])
		for i := range own {
			own[i].Instance = b.instances[a.Name]
		}
		out = append(out, own...)
	}
	return out
}

// agentActions decides the actions of one agent: one for every unit the
// target places on it, a removal for every unit it reported that the
// target does not place on it.
func (b *build) agentActions(agent string, reports []api.ServiceStatus) []api.Action {
	released := map[key]*api.ServiceStatus{}
	for i := range reports {
		released[key{agent, reports[i].Service, reports[i].Slot}] = &reports[i]
	}
	var mine []api.Action
	for _, name := range slices.Sorted(maps.Keys(b.target.Services)) {
		if !slices.Contains(b.placed[name], agent) {
			continue
		}
		for _, u := range b.units[name] {
			k := key{agent, u.Service, u.Slot}
			var from *state.Service
			if r := released[k]; r != nil {
				from = r.Released
			}
			delete(released, k)
			if act, ok := b.action(agent, u, from); ok {
				mine = append(mine, act)
			}
		}
	}
	mine = append(mine, removals(released)...)
	slices.SortStableFunc(mine, func(x, y api.Action) int { return strings.Compare(x.Service, y.Service) })
	return mine
}

// removals are the removals of the reported units, sorted by service and
// slot.
func removals(released map[key]*api.ServiceStatus) []api.Action {
	keys := slices.SortedFunc(maps.Keys(released), func(x, y key) int {
		return cmp.Or(strings.Compare(x.service, y.service), strings.Compare(x.slot, y.slot))
	})
	out := make([]api.Action, 0, len(keys))
	for _, k := range keys {
		out = append(out, api.Action{Agent: k.agent, Service: k.service, Slot: k.slot, Action: state.Remove,
			Module: released[k].Module, From: released[k].Released})
	}
	return out
}

// action decides from the status answer what the agent does to a unit the
// target places on it; false when the agent could not be asked. The host's
// answer decides whether anything must be done to the unit; a converged
// unit whose agent recorded another release, or none, is still an update,
// so that the agent records it (for the module it is a release of what
// already runs, a no-op). To is the unit's spec.
func (b *build) action(agent string, u state.Unit, from *state.Service) (api.Action, bool) {
	got := b.answers[key{agent, u.Service, u.Slot}]
	if got == nil || got.status == nil {
		return api.Action{}, false
	}
	to, name := u.Spec, u.Name()
	act := api.Action{Agent: agent, Service: u.Service, Slot: u.Slot, To: &to, From: from}
	if got.check != nil {
		act.Downtime, act.ReleaseTimeoutMS = got.check.Downtime, got.check.ReleaseTimeoutMS
	}
	switch {
	case got.status.Converged && from != nil && from.SameRelease(to):
		act.Action = state.None
		// Record the pinned recovery configuration even when the live image already matches.
		if to.Artifact.Digest != "" && from.Artifact.Digest != to.Artifact.Digest {
			act.Action, act.Fields, act.Downtime = state.Update, []string{"digest"}, false
		}
	case got.status.Converged:
		act.Action, act.Fields = state.Update, recordFields(name, from, to)
	case !got.status.Present:
		act.Action, act.From = state.Create, nil
	default:
		act.Action, act.Fields = state.Update, updateFields(name, from, to)
	}
	if b.target.VerifiedRelease != 0 && !u.Current && to.Artifact.Digest == "" && act.Action != state.None {
		b.detail(CheckArtifact, "service %s on %s: cannot recreate a kept slot without a verified digest", name, agent)
	}
	return act, true
}

// recordFields names what an update of a converged service changes in the
// agent's record: the fields of the release that differ, "record" when the
// agent recorded no release.
func recordFields(name string, from *state.Service, to state.Service) []string {
	if from == nil {
		return []string{"record"}
	}
	return state.ReleaseFields(name, *from, to)
}

// updateFields names what an update changes: the fields of the release
// that differ between what the agent released last and the target (where
// is not one of them), "unknown" when the agent released nothing it
// remembers, "health" when none differs.
func updateFields(name string, from *state.Service, to state.Service) []string {
	if from == nil {
		return []string{"unknown"}
	}
	if fields := state.ReleaseFields(name, *from, to); len(fields) > 0 {
		return fields
	}
	return []string{"health"}
}

// ChangedPlanError points to the checked plan that needs fresh approval.
type ChangedPlanError struct{ PlanID int64 }

func (e *ChangedPlanError) Error() string {
	return fmt.Sprintf("the plan changed; review and approve the new plan with onedeploy apply %d", e.PlanID)
}

// Revalidate repeats the checks at the step boundary. Compare the wire
// representation so omitted fields have the same meaning after storage.
func (p *Planner) Revalidate(ctx context.Context, plan *api.Plan) error {
	var src Source
	release, fromRelease := ReleaseOf(plan.Source)
	revision, rollback := RollbackOf(plan.Source)
	switch {
	case plan.RetryOf != 0:
		src = Source{Kind: SourceRetry, Deployment: plan.RetryOf}
	case plan.Auto:
		src = Source{Kind: SourceAuto}
	case fromRelease:
		if err := p.checkAfter(plan.Product, plan.Environment, release); err != nil {
			return err
		}
		src = Source{Kind: SourceRelease, Release: release}
	case rollback:
		src = Source{Kind: SourceRevision, Revision: revision}
	case plan.Source == "manual" && plan.Target != nil:
		doc, err := plan.Target.YAML()
		if err != nil {
			return err
		}
		src = Source{Kind: SourceFile, State: doc}
	default:
		return cannotPlan("cannot recheck plan %d", plan.ID)
	}
	src.Replaces = plan.Replaces
	fresh, err := p.Prepare(ctx, plan.Product, plan.Environment, src, plan.By)
	if err != nil {
		return err
	}
	if fresh == nil || fresh.Status != StatusReady {
		return cannotPlan("plan %d is no longer ready; build a new plan", plan.ID)
	}
	approved, err := json.Marshal(plan.Actions)
	if err != nil {
		return err
	}
	actions, err := json.Marshal(fresh.Actions)
	if err != nil {
		return err
	}
	if fresh.Source != plan.Source || fresh.BaseRevision != plan.BaseRevision || fresh.Target.ContentHash() != plan.Target.ContentHash() || !bytes.Equal(approved, actions) {
		if err := p.Save(fresh); err != nil {
			return err
		}
		return &ChangedPlanError{PlanID: fresh.ID}
	}
	if slices.ContainsFunc(plan.Actions, func(a api.Action) bool { return a.Action == state.Remove }) {
		_, _, err = p.Recovery(ctx, plan, false)
		return err
	}
	return nil
}
