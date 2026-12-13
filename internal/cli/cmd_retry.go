package cli

import (
	"github.com/spf13/cobra"

	"github.com/alekzonder/onedeploy/internal/api"
)

func (a *app) retryCmd() *cobra.Command {
	var yes, detach bool
	var deployment int64
	cmd := &cobra.Command{
		Use:   "retry <product> <environment> [--deployment ID] [--yes] [--detach]",
		Short: "Plan the failed target again, apply it and follow it",
		Long: `Asks the master for a new plan with the target of the last plan of the
environment, which must have failed (its checks, or its deployment), shows
it, asks for a confirmation, applies it and follows the deployment, as
"onedeploy apply" does. The plan is checked anew against the agents, so a
target that failed because of a host can be retried once the host is
fixed. When the last plan did not fail, the command fails with "nothing to
retry".

Use --deployment ID to retry a failed deployment even after another plan.
An active deployment or a later successful deployment prevents retry.
Use rollback to return to an earlier revision. A retry of a deployment
checks the target again even if it already runs. Healthy services are
left running. The new deployment has its own recovery window.

The command asks "Apply plan <id> to <product>/<env>? [y/N]" (on stderr;
the answer is read from stdin) unless --yes is given; without --yes the
input must be a terminal. Stopping the command (Ctrl-C) while it follows
stops only the following: the deployment goes on, and "onedeploy logs <id>
-f" follows it again.

Flags:
  --deployment ID   select a failed deployment of this environment
  --yes      do not ask
  --detach   print the id of the deployment and do not follow its log

` + clientFileHelp + `

Exit codes: 0 the deployment applied (or started, with --detach) or there
is nothing to change, 1 it failed, there is nothing to retry, the plan
failed its checks, the answer was not yes or the following stopped, 2 a
usage or configuration error (also: no --yes and the input is not a
terminal).`,
		Example: "  onedeploy retry crafter production\n  onedeploy retry crafter testing --deployment 44\n  onedeploy retry crafter testing --yes --detach",
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("deployment") && deployment < 1 {
				return usageErrorf("--deployment must be a number from 1")
			}
			return a.planAndDeploy(cmd.Context(), args[0], args[1], api.PlanRequest{Source: "retry", Deployment: deployment}, 0, yes, detach)
		},
	}
	cmd.Flags().Int64Var(&deployment, "deployment", 0, "select a failed deployment of this environment")
	cmd.Flags().BoolVar(&yes, "yes", false, "do not ask for a confirmation")
	cmd.Flags().BoolVar(&detach, "detach", false, "print the id of the deployment and do not follow its log")
	return cmd
}
