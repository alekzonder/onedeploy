package cli

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/state"
)

func (a *app) deploymentsCmd() *cobra.Command {
	var output string
	var limit int
	cmd := &cobra.Command{
		Use:   "deployments [product [environment]]",
		Short: "List deployments; show one with its steps",
		Long: `Lists the deployments the master keeps, newest first, of every environment,
of one product or of one environment: the id, the product/environment, the
plan it applied, its status (running, applied, failed or superseded), the stage it is
in or failed in (prepare or release), the revision it recorded ("-" when
none: it failed while preparing), who applied it, when it started and when
it finished.

"onedeploy deployments show <id>" shows one deployment with its steps.

Flags:
  --limit N      show at most N deployments (default 50)
  -o, --output   text (default) or json (the API's JSON)

` + clientFileHelp + `

Exit codes: 0 ok, 1 the call failed, 2 a usage or configuration error.`,
		Example: "  onedeploy deployments\n  onedeploy deployments crafter testing --limit 10\n  onedeploy deployments show 12",
		Args:    cobra.MaximumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkOutput(output); err != nil {
				return err
			}
			if len(args) > 0 {
				if err := checkNames(args[0], args[1:]...); err != nil {
					return err
				}
			}
			if err := checkLimit(limit); err != nil {
				return err
			}
			s, err := a.session(cmd.Context())
			if err != nil {
				return err
			}
			q := url.Values{"limit": {strconv.Itoa(limit)}}
			if len(args) > 0 {
				q.Set("product", args[0])
			}
			if len(args) > 1 {
				q.Set("environment", args[1])
			}
			var raw []byte
			if err := s.do(http.MethodGet, "/api/v1/deployments?"+q.Encode(), nil, &raw); err != nil {
				return err
			}
			if output == outputJSON {
				return a.printRawJSON(raw)
			}
			var list []api.Deployment
			if err := decodeAnswer(raw, &list); err != nil {
				return err
			}
			return a.printDeployments(list)
		},
	}
	addOutputFlag(cmd, &output)
	cmd.Flags().IntVar(&limit, "limit", 50, "show at most this many deployments")
	cmd.AddCommand(a.deploymentsShowCmd())
	return cmd
}

func (a *app) printDeployments(list []api.Deployment) error {
	if len(list) == 0 {
		fmt.Fprintln(a.stdout, "no deployments")
		return nil
	}
	tw := newTable(a.stdout)
	tw.row("ID", "ENVIRONMENT", "PLAN", "STATUS", "STAGE", "REVISION", "BY", "STARTED", "FINISHED")
	for _, d := range list {
		status := d.Status
		if d.Status == "running" {
			status += recoveryState(d.Recovery)
		}
		tw.row(d.ID, d.Product+"/"+d.Environment, d.PlanID, status, orDash(d.Stage), revisionText(d.Revision), d.By,
			timeText(d.Started), timePtrText(d.Finished))
	}
	return tw.flush()
}

// revisionText is a revision number, "-" for none.
func revisionText(n int) string {
	if n == 0 {
		return "-"
	}
	return strconv.Itoa(n)
}

func timePtrText(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return timeText(*t)
}

func (a *app) deploymentsShowCmd() *cobra.Command {
	var output string
	cmd := &cobra.Command{
		Use:   "show <id>",
		Short: "Show a deployment with its steps",
		Long: `Shows a deployment: the environment, the plan, the status and the stage, the
revision it recorded, who applied it and when, the error when it failed;
then each attempt with its steps and task IDs. A running deployment can
be waiting for a retry or paused. The detail includes its last error,
next retry, time left and progress by unit. Each step shows the stage, the kind (prepare, release or
remove), the agent and the service ("<service>@<slot>" for a slot of a
service with keep_versions), the status (pending, running, done,
failed or skipped), what serves after a failed release (previous, target,
mixed or none, as the module said) and the error.

Flags:
  -o, --output   text (default) or json (the API's JSON)

` + clientFileHelp + `

Exit codes: 0 ok (whatever the status of the deployment), 1 the call
failed, 2 a usage or configuration error.`,
		Example: "  onedeploy deployments show 12\n  onedeploy deployments show 12 --output json",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkOutput(output); err != nil {
				return err
			}
			id, err := deploymentID(args[0])
			if err != nil {
				return err
			}
			s, err := a.session(cmd.Context())
			if err != nil {
				return err
			}
			var raw []byte
			if err := s.do(http.MethodGet, fmt.Sprintf("/api/v1/deployments/%d", id), nil, &raw); err != nil {
				return err
			}
			if output == outputJSON {
				return a.printRawJSON(raw)
			}
			var d api.Deployment
			if err := decodeAnswer(raw, &d); err != nil {
				return err
			}
			return a.printDeployment(&d)
		},
	}
	addOutputFlag(cmd, &output)
	return cmd
}

// printDeployment writes a deployment: a header, then its steps.
func (a *app) printDeployment(d *api.Deployment) error {
	status := strings.ToUpper(d.Status)
	if d.Status != "applied" && d.Stage != "" {
		status += " in " + d.Stage
	}
	rev := "no revision"
	if d.Revision != 0 {
		rev = fmt.Sprintf("revision %d", d.Revision)
	}
	outf(a.stdout, "deployment %d  %s/%s  plan %d  %s  %s\n", d.ID, d.Product, d.Environment, d.PlanID, status, rev)
	outf(a.stdout, "  by %s, started %s, finished %s\n", d.By, timeText(d.Started), timePtrText(d.Finished))
	if d.Error != "" {
		outf(a.stdout, "  error: %s\n", d.Error)
	}
	tw := newTable(a.stdout)
	if d.RetryOf != 0 {
		tw.line("  retry of %d", d.RetryOf)
	}
	if d.Replaces != 0 {
		tw.line("  replaces %d", d.Replaces)
	}
	if d.ReplacedBy != 0 {
		tw.line("  replaced by %d", d.ReplacedBy)
	}
	if r := d.Recovery; r != nil {
		for _, h := range r.History {
			tw.line("  attempt %d, started %s, finished %s, error: %s", h.Number, timeText(h.Started), timeText(h.Finished), h.Error)
			printSteps(tw, h.Steps)
		}
		printRecovery(tw, r, d.Status == "running")
	}
	printSteps(tw, d.Steps)
	return tw.flush()
}

func printSteps(tw *table, steps []api.Step) {
	if len(steps) == 0 {
		tw.line("  no steps")
		return
	}
	tw.row("SEQ", "STAGE", "KIND", "AGENT", "SERVICE", "STATUS", "SERVES", "ERROR", "TASK")
	for _, st := range steps {
		task := "-"
		if st.TaskID != 0 {
			task = strconv.FormatInt(st.TaskID, 10)
		}
		tw.row(st.Seq, st.Stage, st.Kind, st.Agent, state.UnitName(st.Service, st.Slot), st.Status, orDash(st.Serves), orDash(st.Error), task)
	}
}

func recoveryState(r *api.Recovery) string {
	switch {
	case r == nil:
		return ""
	case r.PausedAt != nil:
		return ", paused"
	case r.Checking:
		return ", checking retry"
	case r.NextAttempt != nil:
		return ", waiting for retry"
	default:
		return fmt.Sprintf(", attempt %d", r.Attempt)
	}
}

func printRecovery(tw *table, r *api.Recovery, running bool) {
	tw.line("  attempt %d, started %s", r.Attempt, timeText(r.Started))
	if r.AttemptFinished != nil {
		tw.line("  attempt finished %s", timeText(*r.AttemptFinished))
	}
	if r.Checking && running {
		tw.line("  checking live status before retry")
	}
	if r.LastError != "" {
		tw.line("  last error: %s", r.LastError)
	}
	now := time.Now()
	if running && r.PausedAt != nil {
		now = *r.PausedAt
		tw.line("  paused %s (%s)", timeText(now), holdText(r.PauseBy, r.PauseReason))
		if r.KeepHold {
			tw.line("  automation stays on hold after resuming this deployment")
		}
	}
	if running && r.NextAttempt != nil {
		if r.PausedAt != nil {
			tw.line("  next retry in %s", max(0, r.NextAttempt.Sub(now)))
		} else {
			tw.line("  next retry %s UTC", timeText(*r.NextAttempt))
		}
	}
	if running && r.Deadline != nil {
		tw.line("  time left %s", max(0, r.Deadline.Sub(now).Round(time.Second)))
	}
	for _, u := range r.Units {
		replicas := "-"
		if u.Wanted > 0 {
			replicas = fmt.Sprintf("%d/%d", u.Serving, u.Wanted)
		}
		tw.row("    "+u.Status, u.Agent, state.UnitName(u.Service, u.Slot), orDash(u.Version), replicas, u.Reason)
	}
}
