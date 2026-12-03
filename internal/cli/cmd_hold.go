package cli

import (
	"fmt"
	"net/http"

	"github.com/spf13/cobra"

	"github.com/alekzonder/onedeploy/internal/api"
)

// holdText is "by <name>: <reason>", or "by <name>" without a reason.
func holdText(by, reason string) string {
	if reason == "" {
		return "by " + by
	}
	return "by " + by + ": " + reason
}

func (a *app) holdCmd() *cobra.Command {
	var reason, output string
	cmd := &cobra.Command{
		Use:   "hold <product> <environment> [--reason text]",
		Short: "Turn automation off for an environment",
		Long: `Puts an environment on hold: automation builds and applies no plans for it.
Releases are still accepted and shown, and manual plans and applies work
as always. The holder is the name of your token. An environment on hold
already stays as it is, with its first holder and reason: the command says
so and exits 0.

Applying by hand a plan that is not automation's (plan -f, --release or
--revision, rollback, retry) puts the environment on hold by itself, with
the reason "manual apply of plan <id>": otherwise automation would take the
environment back to its release at once. A plan made without a source
("onedeploy plan <product> <environment>") has automation's target and
sets no hold when applied.
"onedeploy resume" gives the environment back to automation; "onedeploy
status" shows the hold.

Flags:
  --reason text   why (shown by status); at most 256 characters
  -o, --output    text (default) or json (the API's JSON)

` + clientFileHelp + `

Exit codes: 0 ok (also: on hold already), 1 the call failed, 2 a usage or
configuration error.`,
		Example: "  onedeploy hold crafter production --reason \"db migration\"\n  onedeploy hold crafter testing",
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkOutput(output); err != nil {
				return err
			}
			if err := checkPair(args[0], args[1]); err != nil {
				return err
			}
			s, err := a.session(cmd.Context())
			if err != nil {
				return err
			}
			var raw []byte
			if err := s.do(http.MethodPost, pairPath(args[0], args[1])+"/hold", api.HoldRequest{Reason: reason}, &raw); err != nil {
				return err
			}
			if output == outputJSON {
				return a.printRawJSON(raw)
			}
			var res api.HoldResult
			if err := decodeAnswer(raw, &res); err != nil {
				return err
			}
			verb := "is"
			if res.Already {
				verb = "was already"
			}
			outf(a.stdout, "%s/%s %s on hold (%s)\n", args[0], args[1], verb, holdText(res.By, res.Reason))
			return nil
		},
	}
	cmd.Flags().StringVar(&reason, "reason", "", "why the environment is on hold")
	addOutputFlag(cmd, &output)
	return cmd
}

func (a *app) resumeCmd() *cobra.Command {
	var (
		yes    bool
		output string
	)
	cmd := &cobra.Command{
		Use:   "resume <product> <environment> [--yes]",
		Short: "Give an environment on hold back to automation",
		Long: `Takes an environment off hold, so that automation plans and applies for it
again. First the command shows the plan automation would build now
(rendered as "onedeploy plan" does), or "automation would change nothing",
and asks "resume automation of <product>/<environment>? [y/N]" (on stderr;
the answer is read from stdin); it asks also when the environment deploys
on its own (deploy: auto). Only after a yes is hold cleared, and automation
then reconciles the environment at once. Without --yes the input must be a
terminal. With --yes the command neither shows the plan nor asks.

An environment that is not on hold has nothing to resume: the command says
so and exits 0.

Flags:
  --yes          do not show the plan, do not ask
  -o, --output   text (default) or json: the API's answers, indented (the
                 answer of the question, with its plan, then the answer
                 of the confirmation)

` + clientFileHelp + `

Exit codes: 0 resumed (or nothing to resume), 1 the call failed or the
answer was not yes, 2 a usage or configuration error (also: no --yes and
the input is not a terminal).`,
		Example: "  onedeploy resume crafter production\n  onedeploy resume crafter testing --yes",
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkOutput(output); err != nil {
				return err
			}
			if err := checkPair(args[0], args[1]); err != nil {
				return err
			}
			if !yes && !isTerminal(a.stdin) {
				return usageErrorf("resume asks for confirmation: run it in a terminal or pass --yes")
			}
			s, err := a.session(cmd.Context())
			if err != nil {
				return err
			}
			return a.resume(s, args[0], args[1], yes, output)
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "do not show the plan and do not ask for a confirmation")
	addOutputFlag(cmd, &output)
	return cmd
}

// resume shows what automation would do and asks, unless yes, then clears
// hold.
func (a *app) resume(s *session, product, environment string, yes bool, output string) error {
	pair := product + "/" + environment
	path := pairPath(product, environment) + "/resume"
	if !yes {
		res, err := a.resumeCall(s, path, false, output)
		if err != nil {
			return err
		}
		if !res.Hold {
			if output != outputJSON {
				outf(a.stdout, "%s is not on hold: nothing to resume\n", pair)
			}
			return nil
		}
		if output != outputJSON {
			if res.Plan == nil || len(res.Plan.Actions) == 0 && res.Plan.Status == "ready" {
				fmt.Fprintln(a.stdout, "automation would change nothing")
			} else {
				renderPlanBody(a.stdout, res.Plan)
			}
		}
		if err := a.ask(fmt.Sprintf("resume automation of %s?", pair), "not resumed"); err != nil {
			return err
		}
	}
	res, err := a.resumeCall(s, path, true, output)
	if err != nil || output == outputJSON {
		return err
	}
	if res.Resumed {
		outf(a.stdout, "automation of %s resumed\n", pair)
	} else {
		outf(a.stdout, "%s is not on hold: nothing to resume\n", pair)
	}
	return nil
}

// resumeCall calls resume; with --output json the answer is printed.
func (a *app) resumeCall(s *session, path string, confirm bool, output string) (*api.ResumeResult, error) {
	var raw []byte
	if err := s.do(http.MethodPost, path, api.ResumeRequest{Confirm: confirm}, &raw); err != nil {
		return nil, err
	}
	if output == outputJSON {
		if err := a.printRawJSON(raw); err != nil {
			return nil, err
		}
	}
	var res api.ResumeResult
	if err := decodeAnswer(raw, &res); err != nil {
		return nil, err
	}
	return &res, nil
}
