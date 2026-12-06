package cli

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/state"
)

// isTerminal reports whether the input is a terminal (a character
// device); tests replace it.
var isTerminal = func(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

func (a *app) applyCmd() *cobra.Command {
	var yes, detach bool
	cmd := &cobra.Command{
		Use:   "apply <plan> [--yes] [--detach]",
		Short: "Apply a ready plan and follow its deployment",
		Long: `Applies a plan made by "onedeploy plan": the master starts a deployment that
carries out exactly the stored plan. First every agent prepares its
services at once (nothing running is touched; a failure here changes
nothing and the desired revision stays); then the target becomes the new
desired revision; then the services are released one agent and one service
at a time, removed services last. The first failure stops the deployment.

The command shows the plan and asks "Apply plan <id> to <product>/<env>?
[y/N]" (on stderr; the answer is read from stdin) unless --yes is given.
Without --yes the input must be a terminal. A plan that is not ready (it
failed its checks, was applied, cancelled or became stale) is refused.

Then it prints the id of the deployment and follows its log until the end,
with a summary line: the deployment applied, or where it failed and, for a
failed release, what the module says serves. Stopping the command (Ctrl-C)
stops only the following: the deployment goes on, and "onedeploy logs <id>
-f" follows it again. With --detach the command does not follow.

Applying a plan by hand puts the environment on hold, so that automation
does not take it back to its release; when this apply did (the environment
was not on hold), the command says: the environment is now on hold (manual
apply of plan <id>): run "onedeploy resume <product> <environment>" to give
it back to automation.

Flags:
  --yes      do not ask
  --detach   print the id of the deployment and do not follow its log

` + clientFileHelp + `

Exit codes: 0 the deployment applied (or started, with --detach), 1 it
failed, the plan is not ready, the answer was not yes or the following
stopped, 2 a usage or configuration error (also: no --yes and the input is
not a terminal).`,
		Example: "  onedeploy apply 57\n  onedeploy apply 57 --yes\n  onedeploy apply 57 --yes --detach",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := planID(args[0])
			if err != nil {
				return err
			}
			if !yes && !isTerminal(a.stdin) {
				return usageErrorf("refusing to apply without --yes: the input is not a terminal")
			}
			s, err := a.session(cmd.Context())
			if err != nil {
				return err
			}
			return a.apply(s, id, yes, detach)
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "do not ask for a confirmation")
	cmd.Flags().BoolVar(&detach, "detach", false, "print the id of the deployment and do not follow its log")
	return cmd
}

// apply fetches the plan and deploys it.
func (a *app) apply(s *session, id int64, yes, detach bool) error {
	var p api.Plan
	if err := s.do(http.MethodGet, fmt.Sprintf("/api/v1/plans/%d", id), nil, &p); err != nil {
		return err
	}
	return a.deploy(s, &p, yes, detach)
}

// deploy shows the plan, asks unless yes, starts the deployment and, unless
// detach, follows it to its end. A plan that is not ready is refused
// without asking. apply, rollback and retry share it.
func (a *app) deploy(s *session, p *api.Plan, yes, detach bool) error {
	id := p.ID
	renderPlan(a.stdout, p)
	if p.Status != "ready" {
		return &exitError{code: exitFailed, msg: safe(fmt.Sprintf("plan %d is %s: only a ready plan can be applied", p.ID, p.Status))}
	}
	if !yes {
		if err := a.confirm(p); err != nil {
			return err
		}
	}
	var d api.Deployment
	if err := s.do(http.MethodPost, fmt.Sprintf("/api/v1/plans/%d/apply", id), nil, &d); err != nil {
		return err
	}
	outf(a.stdout, "deployment %d started\n", d.ID)
	if d.HoldSet != nil {
		outf(a.stdout, "the environment is now on hold (%s): run \"onedeploy resume %s %s\" to give it back to automation\n",
			d.HoldSet.Reason, p.Product, p.Environment)
	}
	if detach {
		outf(a.stdout, "follow it with: onedeploy logs %d -f\n", d.ID)
		return nil
	}
	if err := a.streamLog(s, d.ID, true); err != nil {
		return err
	}
	return a.summary(s, d.ID)
}

// confirm asks whether to apply the plan.
func (a *app) confirm(p *api.Plan) error {
	q := fmt.Sprintf("Apply plan %d to %s/%s?", p.ID, p.Product, p.Environment)
	return a.ask(q, "not applied")
}

// ask writes the question with " [y/N] " on stderr and reads one line of
// stdin: y or yes, in any case, goes on; anything else is exit 1 with the
// refusal.
func (a *app) ask(question, refusal string) error {
	outf(a.stderr, "%s [y/N] ", question)
	line, err := bufio.NewReader(a.stdin).ReadString('\n')
	if err != nil && line == "" {
		return &exitError{code: exitFailed, msg: refusal}
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return nil
	}
	return &exitError{code: exitFailed, msg: refusal}
}

// summary prints how a finished deployment ended; a failed one is exit 1.
func (a *app) summary(s *session, id int64) error {
	var d api.Deployment
	if err := s.do(http.MethodGet, fmt.Sprintf("/api/v1/deployments/%d", id), nil, &d); err != nil {
		return err
	}
	if d.Status == "applied" {
		outf(a.stdout, "deployment %d applied: %s/%s is at revision %d\n", d.ID, d.Product, d.Environment, d.Revision)
		return nil
	}
	var failed *api.Step
	for i := range d.Steps {
		if d.Steps[i].Status == "failed" {
			failed = &d.Steps[i]
			break
		}
	}
	switch {
	case failed == nil:
		outf(a.stdout, "deployment %d %s in %s: %s\n", d.ID, d.Status, d.Stage, d.Error)
	case failed.Serves != "":
		outf(a.stdout, "deployment %d failed in %s at step %d (%s %s on %s): %s; serves: %s\n",
			d.ID, d.Stage, failed.Seq, failed.Kind, state.UnitName(failed.Service, failed.Slot), failed.Agent, failed.Error, failed.Serves)
	default:
		outf(a.stdout, "deployment %d failed in %s at step %d (%s %s on %s): %s\n",
			d.ID, d.Stage, failed.Seq, failed.Kind, state.UnitName(failed.Service, failed.Slot), failed.Agent, failed.Error)
	}
	return &exitError{code: exitFailed}
}
