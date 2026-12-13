package cli

import (
	"context"
	"net/http"

	"github.com/spf13/cobra"

	"github.com/alekzonder/onedeploy/internal/api"
)

func (a *app) rollbackCmd() *cobra.Command {
	var to int
	var yes, detach bool
	var replace int64
	cmd := &cobra.Command{
		Use:   "rollback <product> <environment> [--to N] [--replace ID] [--yes] [--detach]",
		Short: "Plan the return to a past revision, apply it and follow it",
		Long: `Asks the master for a plan whose target is the content of a past revision of
the environment, shows it, asks for a confirmation, applies it and follows
the deployment, as "onedeploy apply" does. The result is a new revision
with the source "rollback to N": the history stays linear. The versions of
the secrets are those of revision N.

Without --to the master picks N: the newest revision that a deployment
applied with success, whose content differs from the desired one, and that
is older than the desired revision, or, when the desired revision is itself
a "rollback to M", older than M. A revision whose deployment failed or still
runs, or that no deployment recorded, is skipped. So after a failed apply
the rollback goes to the last state that worked, and each further rollback
goes one applied state further back, until there is none: then the command
fails with "nothing to roll back to". Any other new revision (a release, a
manual change) starts the walk again from itself. With --to N any revision
of the environment can be named, also a newer one.

When the target is what the environment already has, no plan is made and
the command prints "nothing to change". A plan that failed its checks is
shown and not applied.

The command asks "Apply plan <id> to <product>/<env>? [y/N]" (on stderr;
the answer is read from stdin) unless --yes is given; without --yes the
input must be a terminal. Stopping the command (Ctrl-C) while it follows
stops only the following: the deployment goes on, and "onedeploy logs <id>
-f" follows it again.

If another deployment is active, confirm its ID at the prompt. With
--yes, also give --replace ID to authorize replacing that deployment.
The master checks the plan again before replacing it.

Flags:
  --replace ID   confirm which deployment to replace
  --to N     roll back to revision N (a number from 1)
  --yes      do not ask
  --detach   print the id of the deployment and do not follow its log

` + clientFileHelp + `

Exit codes: 0 the deployment applied (or started, with --detach) or there
is nothing to change, 1 it failed, there is nothing to roll back to, the
plan failed its checks, the answer was not yes or the following stopped,
2 a usage or configuration error (also: no --yes and the input is not a
terminal).`,
		Example: `  onedeploy rollback crafter production
  onedeploy rollback crafter production --to 40
  onedeploy rollback crafter testing --yes --replace 44
  onedeploy rollback crafter testing --yes --detach`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("replace") && replace < 1 {
				return usageErrorf("--replace must be a number from 1")
			}
			if cmd.Flags().Changed("to") && to < 1 {
				return usageErrorf("--to %d: must be a revision number from 1", to)
			}
			req := api.PlanRequest{Source: "rollback", Revision: to}
			return a.planAndDeploy(cmd.Context(), args[0], args[1], req, replace, yes, detach)
		},
	}
	cmd.Flags().IntVar(&to, "to", 0, "roll back to this revision (default: the master picks the last one that worked)")
	cmd.Flags().Int64Var(&replace, "replace", 0, "confirm the deployment to replace (required with --yes for replacement)")
	cmd.Flags().BoolVar(&yes, "yes", false, "do not ask for a confirmation")
	cmd.Flags().BoolVar(&detach, "detach", false, "print the id of the deployment and do not follow its log")
	return cmd
}

// planAndDeploy asks for the plan of the request and deploys it; "nothing
// to change" is printed and is a success.
func (a *app) planAndDeploy(ctx context.Context, product, environment string, req api.PlanRequest, replace int64, yes, detach bool) error {
	if err := checkNames(product, environment); err != nil {
		return err
	}
	if !yes && !isTerminal(a.stdin) {
		return usageErrorf("refusing to apply without --yes: the input is not a terminal")
	}
	s, err := a.session(ctx)
	if err != nil {
		return err
	}
	var raw []byte
	if err := s.do(http.MethodPost, pairPath(product, environment)+"/plans", req, &raw); err != nil {
		return err
	}
	p, nothing, err := decodeNewPlan(raw)
	if err != nil {
		return err
	}
	if nothing != nil {
		a.printNothingToChange(product+"/"+environment, nothing)
		return nil
	}
	return a.deploy(s, p, replace, yes, detach)
}
