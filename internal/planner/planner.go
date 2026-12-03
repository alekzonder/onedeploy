// Package planner builds plans: it turns a source (the latest release, a
// release, a past revision, a state file or a retry) into the target state
// of one product and environment, checks it through the agents and decides
// the action of every agent and service. It talks to agents only through a
// TaskRunner.
package planner

import (
	"context"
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
	// ErrCannotPlan: the source cannot be planned (no release, a rejected
	// release, a bad or foreign file, nothing to retry, …).
	ErrCannotPlan = errors.New("cannot be planned")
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
	b, err := p.newBuild(product, environment, t.state)
	if err != nil {
		return nil, err
	}
	var running *state.State
	if desired != nil {
		running = desired.State
	}
	b.checkSecrets(ctx, p.meta, p.secretsPath, src.LatestSecrets, running)
	b.checkModules()
	b.checkPlacement()
	silent := b.ask(ctx, p.run)
	if err := ctx.Err(); err != nil {
		return nil, &NoAnswerError{Agents: silent, err: fmt.Errorf("build the plan of %s/%s: %w", product, environment, err)}
	}
	b.checkRevisions()
	reports, err := p.st.AgentServices(product, environment)
	if err != nil {
		return nil, err
	}
	plan := &api.Plan{
		Product: product, Environment: environment, Source: t.source, Target: t.state,
		Actions: b.actions(reports), Checks: b.checks(), Created: p.now(), By: by, Auto: src.Kind == SourceAuto,
		SecretsUnread: b.unread,
	}
	slices.Sort(b.warnings)
	plan.Warnings = append(t.warnings, emptyTargetWarning(t.state, plan.Actions)...)
	plan.Warnings = append(plan.Warnings, b.warnings...)
	if desired != nil {
		plan.BaseRevision = desired.Number
	}
	ok := allOK(plan.Checks)
	if ok && allNone(plan.Actions) && desired != nil && desired.ContentHash == t.state.ContentHash() {
		return nil, nil
	}
	plan.Status = StatusFailed
	if ok {
		plan.Status = StatusReady
	}
	return plan, nil
}

func (p *Planner) newBuild(product, environment string, target *state.State) (*build, error) {
	agents, err := p.pairAgents(product, environment)
	if err != nil {
		return nil, err
	}
	online := map[string]bool{}
	for _, a := range agents {
		online[a.Name] = p.online(a)
	}
	return &build{
		product: product, environment: environment, target: target,
		agents: agents, online: online, placed: Place(target, agents),
		runnable: map[string][]string{}, timeoutMS: p.cfg.CheckTimeout.Milliseconds(),
		details: map[string][]string{}, answers: map[key]*answers{}, unresolved: map[string]bool{},
	}, nil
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

// actions decides the action of every agent of the pair and service, sorted
// by agent and service. reports is what the agents last reported for the
// pair, by agent.
func (b *build) actions(reports map[string][]api.ServiceStatus) []api.Action {
	out := []api.Action{}
	for _, a := range b.agents {
		released := map[string]*api.ServiceStatus{}
		for i := range reports[a.Name] {
			released[reports[a.Name][i].Service] = &reports[a.Name][i]
		}
		var mine []api.Action
		placedHere := map[string]bool{}
		for _, name := range slices.Sorted(maps.Keys(b.target.Services)) {
			if !slices.Contains(b.placed[name], a.Name) {
				continue
			}
			placedHere[name] = true
			var from *state.Service
			if r := released[name]; r != nil {
				from = r.Released
			}
			if act, ok := b.action(a.Name, name, from); ok {
				mine = append(mine, act)
			}
		}
		for name, r := range released {
			if !placedHere[name] {
				mine = append(mine, api.Action{Agent: a.Name, Service: name, Action: state.Remove, From: r.Released})
			}
		}
		slices.SortFunc(mine, func(x, y api.Action) int { return strings.Compare(x.Service, y.Service) })
		out = append(out, mine...)
	}
	return out
}

// action decides from the status answer what the agent does to a service
// the target places on it; false when the agent could not be asked. The
// host's answer decides whether anything must be done to the service; a
// converged service whose agent recorded another release, or none, is
// still an update, so that the agent records it (for the module it is a
// release of what already runs, a no-op).
func (b *build) action(agent, name string, from *state.Service) (api.Action, bool) {
	got := b.answers[key{agent, name}]
	if got == nil || got.status == nil {
		return api.Action{}, false
	}
	to := b.target.Services[name]
	act := api.Action{Agent: agent, Service: name, To: &to, From: from}
	if got.check != nil {
		act.Downtime, act.ReleaseTimeoutMS = got.check.Downtime, got.check.ReleaseTimeoutMS
	}
	switch {
	case got.status.Converged && from != nil && from.SameRelease(to):
		act.Action = state.None
	case got.status.Converged:
		act.Action, act.Fields = state.Update, recordFields(name, from, to)
	case !got.status.Present:
		act.Action, act.From = state.Create, nil
	default:
		act.Action, act.Fields = state.Update, updateFields(name, from, to)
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
