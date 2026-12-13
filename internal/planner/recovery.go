package planner

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/server/config"
	"github.com/alekzonder/onedeploy/internal/state"
	"github.com/alekzonder/onedeploy/pkg/module"
)

// A new process on the same host keeps its instance. Reusing an agent name
// on a different host cannot transfer the approval to that host.
func (p *Planner) pinAgents(b *build) error {
	b.instances = map[string]string{}
	for _, a := range b.agents {
		session, err := p.st.AgentSession(a.Name)
		if err != nil {
			return err
		}
		b.instances[a.Name] = session.Instance
	}
	return nil
}

// Recovery observes every approved unit, including no-ops and removals. A
// status task on the original serial executor also waits behind a release
// whose reply was lost. Cached agent reports cannot confirm success.
func (p *Planner) Recovery(ctx context.Context, plan *api.Plan, retry bool) ([]api.Action, []api.UnitProgress, error) {
	if plan.Target == nil {
		return nil, nil, cannotPlan("plan %d has no target", plan.ID)
	}
	agents, err := p.pairAgents(plan.Product, plan.Environment)
	if err != nil {
		return nil, nil, err
	}
	target := *plan.Target
	target.Services = maps.Clone(target.Services)
	b := p.newBuild(plan.Product, plan.Environment, &target, agents)
	timeout := p.cfg.CheckTimeout
	if timeout <= 0 {
		timeout = config.DefaultCheckTimeout
	}
	b.timeoutMS = timeout.Milliseconds()
	b.checkModules()
	b.checkPlacement()
	var remaining []api.Action
	var progress []api.UnitProgress
	for _, a := range plan.Actions {
		u, err := p.observe(ctx, b, a, timeout)
		progress = append(progress, u)
		if err != nil {
			b.detail(CheckState, "%s on %s: %v", state.UnitName(a.Service, a.Slot), a.Agent, err)
			continue
		}
		if u.Status == "ready" {
			continue
		}
		if a.Action == state.None {
			a.Action = state.Update
		}
		remaining = append(remaining, a)
	}
	if err := p.scope(plan, b); err != nil {
		return nil, progress, err
	}
	if err := ctx.Err(); err != nil {
		return nil, progress, err
	}
	if retry {
		if err := p.recheck(ctx, plan, b, timeout); err != nil {
			return nil, progress, err
		}
	}
	// An earlier agent may have been replaced while a later one answered.
	for i, a := range plan.Actions {
		if err := p.sameAgent(a); err != nil {
			u := &progress[i]
			u.Status, u.Reason, u.Changed, u.Serving = "unknown", err.Error(), false, 0
			b.detail(CheckState, "%v", err)
		}
	}
	for _, c := range b.checks() {
		if !c.OK {
			return nil, progress, cannotPlan("%s", c.Details[0])
		}
	}
	return remaining, progress, nil
}

// Require exactly the original placement. Reports can reveal extra units,
// but never establish the presence or absence of an approved one.
func (p *Planner) scope(plan *api.Plan, b *build) error {
	expected := map[key]state.Unit{}
	for agent, units := range b.runnable {
		for _, u := range units {
			expected[key{agent, u.Service, u.Slot}] = u
		}
	}
	approved := map[key]bool{}
	for _, a := range plan.Actions {
		k := key{a.Agent, a.Service, a.Slot}
		u, placed := expected[k]
		if approved[k] || placed != (a.Action != state.Remove) || placed && (a.To == nil || !u.Spec.Equal(*a.To) || u.Spec.Artifact != a.To.Artifact) {
			return cannotPlan("placement or target changed for %s on %s; build a new plan", state.UnitName(a.Service, a.Slot), a.Agent)
		}
		approved[k] = true
		delete(expected, k)
	}
	if len(expected) != 0 {
		return cannotPlan("placement changed; build a new plan")
	}
	reports, err := p.st.AgentServices(plan.Product, plan.Environment)
	if err != nil {
		return err
	}
	for _, agent := range b.agents {
		for _, r := range reports[agent.Name] {
			if !approved[key{agent.Name, r.Service, r.Slot}] {
				return cannotPlan("unapproved service %s on %s; build a new plan", state.UnitName(r.Service, r.Slot), agent.Name)
			}
		}
	}
	return nil
}

func (p *Planner) observe(ctx context.Context, b *build, a api.Action, timeout time.Duration) (api.UnitProgress, error) {
	u := api.UnitProgress{Agent: a.Agent, Service: a.Service, Slot: a.Slot}
	spec := a.To
	if a.Action == state.Remove {
		spec = a.From
		if spec == nil {
			spec = &state.Service{Module: a.Module}
		}
	}
	if spec == nil || spec.Module == "" {
		return unknown(u, "missing approved module")
	}
	u.Version = spec.Artifact.Version
	if !b.online[a.Agent] {
		return unknown(u, "agent unavailable")
	}
	if err := p.sameAgent(a); err != nil {
		return unknown(u, err.Error())
	}
	task, err := p.st.RunningTask(a.Agent)
	if err != nil {
		return unknown(u, err.Error())
	}
	if task != nil && task.Task.DeploymentID != 0 {
		return unknown(u, fmt.Sprintf("task %d is still running", task.ID))
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := p.run.Run(ctx, a.Agent, api.Task{Kind: taskStatus, Instance: a.Instance, Product: b.product, Environment: b.environment, Service: a.Service, Slot: a.Slot, Spec: spec, TimeoutMS: b.timeoutMS}, nil)
	if err != nil || !res.OK || res.Status == nil || res.Status.Error != nil {
		return unknown(u, "agent could not verify live status")
	}
	if res.Released != nil && !recordMatches(res.Released, a.From) && !recordMatches(res.Released, a.To) {
		return unknown(u, "agent recorded a different release")
	}
	if a.Action == state.Remove {
		return removalProgress(u, a, res)
	}
	return releaseProgress(u, a, res, b.target.VerifiedRelease != 0)
}

func unknown(u api.UnitProgress, reason string) (api.UnitProgress, error) {
	u.Status, u.Reason = "unknown", reason
	return u, fmt.Errorf("%s", reason)
}

func removalProgress(u api.UnitProgress, a api.Action, res api.TaskResult) (api.UnitProgress, error) {
	s := res.Status

	u.Status = "pending"
	if s.Absent() && !res.Recorded && res.Released == nil {
		u.Status, u.Changed = "ready", true
	} else if s.InProgress || a.From == nil && !s.Absent() || !res.Recorded || !recordMatches(res.Released, a.From) || a.From != nil && s.Version != "" && s.Version != u.Version {
		return unknown(u, "cannot confirm the release approved for removal")
	}
	return u, nil
}

func releaseProgress(u api.UnitProgress, a api.Action, res api.TaskResult, strict bool) (api.UnitProgress, error) {
	s := res.Status
	if s.Converged && (s.Version != u.Version || !liveMatches(a.To.Artifact, s.Version, s.Digest)) {
		return unknown(u, "live version or digest differs from the target")
	}
	u.Status = "pending"
	u.Wanted = s.Wanted
	if s.TargetServing != nil {
		u.Serving = *s.TargetServing
	} else if s.Converged {
		u.Serving = s.Serving
	}
	if recordMatches(res.Released, a.To) && u.Serving == u.Wanted && allServing(s) {
		u.Status = "ready"
	} else if strict && a.To.Artifact.Digest == "" {
		return unknown(u, "cannot recreate a kept slot without a verified digest")
	} else if s.Present && (s.Version == u.Version || u.Serving > 0 || s.InProgress) {
		u.Status = "failed"
		u.Reason = "not all replicas are ready"
	}
	u.Changed = a.Action != state.None && u.Serving > 0 && (u.Status == "ready" || !recordMatches(a.From, a.To))
	return u, nil
}

func (p *Planner) sameAgent(a api.Action) error {
	session, err := p.st.AgentSession(a.Agent)
	if err != nil {
		return err
	}
	if session.Instance != a.Instance {
		return cannotPlan("agent %s was replaced; build a new plan", a.Agent)
	}
	return nil
}

func recordMatches(got, want *state.Service) bool {
	if got == nil || want == nil {
		return got == want
	}
	return got.SameRelease(*want) && got.Artifact.Digest == want.Artifact.Digest
}

func allServing(s *module.StatusResponse) bool {
	if !s.Present || s.InProgress || !s.Converged || s.Wanted <= 0 || s.Serving != s.Wanted || len(s.Instances) != s.Wanted {
		return false
	}
	seen := map[string]bool{}
	for _, r := range s.Instances {
		if !r.Serving || r.ID == "" || seen[r.ID] || r.Version != s.Version || r.ConfigHash != "" && r.ConfigHash != s.ConfigHash {
			return false
		}
		seen[r.ID] = true
	}
	return true
}

func (p *Planner) recheck(ctx context.Context, plan *api.Plan, b *build, timeout time.Duration) error {
	check, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if b.target.VerifiedRelease != 0 || p.cfg.Products[plan.Product].Environments[plan.Environment].RequireDeployConfig {
		if err := p.verifyTarget(check, b.product, b.environment, b.target); err != nil {
			return err
		}
	}
	b.checkSecrets(check, p.meta, p.secretsPath, false, nil)
	if !allOK(b.checks()) {
		return nil
	}
	for _, a := range plan.Actions {
		if a.Action == state.Remove || b.target.VerifiedRelease != 0 && a.To.Artifact.Digest == "" {
			continue
		}
		units := b.units[a.Service]
		i := slices.IndexFunc(units, func(u state.Unit) bool { return u.Slot == a.Slot })
		u := units[i]
		check, cancel := context.WithTimeout(ctx, timeout)
		res, err := p.run.Run(check, a.Agent, api.Task{Kind: taskCheck, Instance: a.Instance, Product: b.product, Environment: b.environment, Service: a.Service, Slot: a.Slot, Spec: a.To, TimeoutMS: b.timeoutMS}, nil)
		cancel()
		answer, missing := b.checkAnswer(a.Agent, u, *a.To, res, err)
		if missing || answer == nil || answer.Artifact == nil || answer.Artifact.Ref != a.To.Artifact.Ref || answer.Artifact.Version != a.To.Artifact.Version {
			return cannotPlan("cannot confirm artifact for %s on %s", u.Name(), a.Agent)
		}
		b.answers[key{a.Agent, a.Service, a.Slot}] = &answers{check: answer}
	}
	b.checkRevisions()
	return ctx.Err()
}
