package planner

import (
	"context"
	"fmt"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/intake"
	"github.com/alekzonder/onedeploy/internal/server/config"
	"github.com/alekzonder/onedeploy/internal/state"
	"github.com/alekzonder/onedeploy/internal/store"
)

// Only the master's plan carries the release link. A revision's exported
// YAML (including any digests written there) cannot establish provenance.
func (p *Planner) revisionRelease(row *store.RevisionRow) (int, error) {
	if row.DeploymentID == 0 {
		return 0, nil
	}
	dep, err := p.st.Deployment(row.DeploymentID)
	if err != nil {
		return 0, err
	}
	plan, err := p.st.Plan(dep.PlanID)
	if err != nil || plan.Target == nil {
		return 0, err
	}
	return plan.Target.VerifiedRelease, nil
}

// Verify the saved release, never latest. Retry and rollback keep their
// original link even if a different release has since become eligible.
func (p *Planner) verifyTarget(ctx context.Context, product, environment string, st *state.State) error {
	if st == nil || st.VerifiedRelease == 0 || st.Product != product || st.Environment != environment {
		return cannotPlan("%s/%s requires a verified deploy-config; build a new plan from a verified release", product, environment)
	}
	row, err := p.st.Release(product, st.VerifiedRelease)
	if err != nil {
		return err
	}
	if row == nil || row.Proof == nil {
		return cannotPlan("release %d has no verified deploy-config", st.VerifiedRelease)
	}
	want, err := p.derive(row, environment)
	if err != nil {
		return err
	}
	if len(want.state.Services) != len(st.Services) {
		return cannotPlan("the target does not match release %d", row.Number)
	}
	for name, svc := range want.state.Services {
		got := st.Services[name].Artifact
		if got.Ref != svc.Artifact.Ref || got.Version != svc.Artifact.Version || got.Digest != svc.Artifact.Digest {
			return cannotPlan("service %s does not match verified release %d", name, row.Number)
		}
	}
	if err := intake.VerifyProof(ctx, p.cfg.Products[product].Registry, *row); err != nil {
		return &Error{kind: ErrRegistry, msg: fmt.Sprintf("cannot verify deploy-config for release %d: %v", row.Number, err)}
	}
	return nil
}

// CheckStart gates both manual and automatic starts before the deployment
// or a hold is written. A resumed deployment already passed admission and
// uses its persisted, immutable actions.
func (p *Planner) CheckStart(ctx context.Context, plan *api.Plan) error {
	env := p.cfg.Products[plan.Product].Environments[plan.Environment]
	if plan.Status != "applying" {
		for _, a := range plan.Actions {
			if a.Instance == "" {
				if env.Retry.Enabled {
					return cannotPlan("plan %d has no instance for agent %s; upgrade the agent and build a new plan", plan.ID, a.Agent)
				}
				continue
			}
			if err := p.sameAgent(a); err != nil {
				return err
			}
		}
	}
	if !env.RequireDeployConfig {
		return nil
	}
	if plan.Target == nil || plan.Target.VerifiedRelease == 0 {
		return cannotPlan("plan %d has no verified deploy-config; build a new plan", plan.ID)
	}
	if plan.Status == "applying" {
		return nil
	}
	timeout := p.cfg.CheckTimeout
	if timeout <= 0 {
		timeout = config.DefaultCheckTimeout
	}
	// Allow one check timeout for the registry and one per sequential status.
	registryCtx, cancel := context.WithTimeout(ctx, timeout)
	err := p.verifyTarget(registryCtx, plan.Product, plan.Environment, plan.Target)
	cancel()
	if err != nil {
		return err
	}
	for _, a := range plan.Actions {
		if a.Action == state.Remove {
			continue
		}
		if err := p.checkAction(ctx, plan, a, timeout); err != nil {
			return err
		}
	}
	return nil
}

// An approval may have waited for days. Unchanged units and digest-only updates must
// still be converged before any other unit is changed.
func (p *Planner) checkAction(ctx context.Context, plan *api.Plan, a api.Action, timeout time.Duration) error {
	name := state.UnitName(a.Service, a.Slot)
	for _, u := range plan.Target.Services[a.Service].Units(a.Service) {
		if u.Slot != a.Slot || a.To == nil || u.Spec.Artifact != a.To.Artifact {
			continue
		}
		if a.Action != state.None {
			if a.To.Artifact.Digest == "" {
				return cannotPlan("service %s on %s has no verified digest", name, a.Agent)
			}
			if a.Action != state.Update || len(a.Fields) != 1 || a.Fields[0] != "digest" {
				return nil
			}
		}
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		res, err := p.run.Run(ctx, a.Agent, api.Task{Kind: taskStatus, Instance: a.Instance, Product: plan.Product, Environment: plan.Environment,
			Service: a.Service, Slot: a.Slot, Spec: a.To, TimeoutMS: timeout.Milliseconds()}, nil)
		if err != nil || !res.OK || res.Status == nil || !res.Status.Converged || !liveMatches(a.To.Artifact, res.Status.Version, res.Status.Digest) {
			return cannotPlan("service %s on %s no longer matches the plan; build a new plan", name, a.Agent)
		}
		return nil
	}
	return cannotPlan("service %s on %s does not match the verified target", name, a.Agent)
}

func liveMatches(a state.Artifact, version, digest string) bool {
	return a.Digest == "" || a.Version == version && a.Digest == digest
}
