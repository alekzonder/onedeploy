package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/state"
)

func (a *app) planCmd() *cobra.Command {
	var (
		file, output, release string
		revision              int
		latestSecrets         bool
	)
	cmd := &cobra.Command{
		Use:   "plan <product> <environment> [-f file | --release N|latest | --revision N]",
		Short: "Make a plan: what an apply would change, checked",
		Long: `Asks the master for a plan of an environment: the target state, what every
agent would do to every service (+ create, ~ update, - remove, = nothing;
"(stops the service)" when the module says the release stops it) and the
checks the plan went through (state, placement, artifact, secrets). The
master asks the agents to check the artifacts and the state of the hosts,
so a plan may take up to check_timeout plus 30 seconds. An agent runs one
task at a time: a plan waits behind a long release the agent runs for
another environment, and when an agent does not answer in time the error
names it and what it runs. A service with keep_versions has a line for
each of its slots, "<service>@<slot>": the slot of the current version, those
of the kept versions, then the slots that drop out.

Without a flag the target is the one automation would bring: the eligible
release (the latest accepted release of the product, or, for an
environment with after, the last release verified on that environment)
with the pins of the environment and the latest versions of the secrets.
Applying such a plan does not put the environment on hold. Such a plan is
automation's: while it waits, automation's next plan of the environment
(a new release, a pin, a new secret version) supersedes it. The target may
also come from a release (--release N, or --release latest for the latest
accepted release, pins applied), from a past revision (--revision) or from
a state file (-f, for example one written by "onedeploy state get"; -
reads stdin); applying one of those puts the environment on hold.

A plan that passed its checks is ready and is applied with "onedeploy apply
<id>"; one that failed is kept, with what failed. When the target is what
the environment has, no plan is made: "nothing to change". For an
environment with after, a service whose version is not the one in the
desired revision of the after environment is warned about ("version 14 is
not what testing runs now").

After the text output, also after "nothing to change", it says on stderr
when the registry holds versions newer than the last release of the
product ("crafter: the registry holds versions newer than release 8:
onedeploy release next crafter"), by the last look the master remembers.
Nothing is printed with --output json, for a product without a registry
section or when the call fails.

Flags:
  -f, --file F        the target is the state file F; - reads stdin
  --release N|latest  the target is release N, or the latest accepted one
  --revision N        the target is revision N of the environment
  --latest-secrets    take the latest versions of the secrets instead of
                      those of the file or the revision
  -o, --output        text (default) or json (the API's JSON)

` + clientFileHelp + `

Exit codes: 0 the plan is ready or there is nothing to change, 1 the plan
failed its checks or the call failed, 2 a usage or configuration error.`,
		Example: `  onedeploy plan crafter testing
  onedeploy plan crafter production --release 118
  onedeploy plan crafter testing --release latest
  onedeploy plan crafter testing --revision 40
  onedeploy plan crafter testing -f state.yaml`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkOutput(output); err != nil {
				return err
			}
			if err := checkNames(args[0], args[1]); err != nil {
				return err
			}
			req, err := a.planRequest(file, release, revision, latestSecrets)
			if err != nil {
				return err
			}
			s, err := a.session(cmd.Context())
			if err != nil {
				return err
			}
			var raw []byte
			if err := s.do(http.MethodPost, pairPath(args[0], args[1])+"/plans", req, &raw); err != nil {
				return err
			}
			err = a.showNewPlan(raw, output, args[0]+"/"+args[1])
			if output != outputJSON {
				a.hintNewVersions(s, args[0])
			}
			return err
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "the target is this state file; - reads stdin")
	cmd.Flags().StringVar(&release, "release", "", "the target is this release (a number, or latest)")
	cmd.Flags().IntVar(&revision, "revision", 0, "the target is this revision of the environment")
	cmd.Flags().BoolVar(&latestSecrets, "latest-secrets", false, "take the latest versions of the secrets")
	addOutputFlag(cmd, &output)
	return cmd
}

// planRequest builds the request of the flags; at most one source. No
// source is automation's target (source auto); --release takes a number
// or latest.
func (a *app) planRequest(file, release string, revision int, latestSecrets bool) (api.PlanRequest, error) {
	req := api.PlanRequest{Source: "auto", LatestSecrets: latestSecrets}
	given := 0
	for _, set := range []bool{file != "", release != "", revision != 0} {
		if set {
			given++
		}
	}
	number := 0
	if release != "" && release != "latest" {
		n, err := strconv.Atoi(release)
		if err != nil || n < 1 || strconv.Itoa(n) != release {
			return req, usageErrorf("--release %q: want a number from 1 or latest", release)
		}
		number = n
	}
	switch {
	case given > 1:
		return req, usageErrorf("give only one of -f, --release and --revision")
	case revision < 0:
		return req, usageErrorf("--revision must be a number from 1")
	case release == "latest":
		req.Source = "latest"
	case number > 0:
		req.Source, req.Release = "release", number
	case revision > 0:
		req.Source, req.Revision = "revision", revision
	case file != "":
		doc, err := a.readInput(file)
		if err != nil {
			return req, err
		}
		req.Source, req.State = "file", string(doc)
	}
	return req, nil
}

// decodeNewPlan decodes the answer to a plan request: a plan, or nothing
// to change (the plan is then nil).
func decodeNewPlan(raw []byte) (*api.Plan, *api.NothingToChange, error) {
	var probe map[string]json.RawMessage
	if err := decodeAnswer(raw, &probe); err != nil {
		return nil, nil, err
	}
	if _, nothing := probe["plan"]; nothing {
		var n api.NothingToChange
		if err := decodeAnswer(raw, &n); err != nil {
			return nil, nil, err
		}
		return nil, &n, nil
	}
	var p api.Plan
	if err := decodeAnswer(raw, &p); err != nil {
		return nil, nil, err
	}
	return &p, nil, nil
}

// printNothingToChange prints the line of a plan request that made no plan.
func (a *app) printNothingToChange(pair string, n *api.NothingToChange) {
	outf(a.stdout, "nothing to change: %s is at revision %d\n", pair, n.Revision)
}

// showNewPlan prints the answer to a plan request; a failed plan is exit 1.
func (a *app) showNewPlan(raw []byte, output, pair string) error {
	p, nothing, err := decodeNewPlan(raw)
	if err != nil {
		return err
	}
	if nothing != nil {
		if output == outputJSON {
			return a.printRawJSON(raw)
		}
		a.printNothingToChange(pair, nothing)
		return nil
	}
	if output == outputJSON {
		if err := a.printRawJSON(raw); err != nil {
			return err
		}
	} else {
		renderPlan(a.stdout, p)
	}
	if p.Status == "failed" {
		return &exitError{code: exitFailed}
	}
	return nil
}

// renderPlan writes a plan as text, every string of the plan escaped by
// outf: the header, the actions by agent, the
// checks, the warnings and, for a ready plan, how to apply it. plan, plans
// show and apply print plans with it.
func renderPlan(w io.Writer, p *api.Plan) {
	renderPlanBody(w, p)
	if p.Status == "ready" {
		outf(w, "apply with: onedeploy apply %d\n", p.ID)
	}
}

// renderPlanBody is renderPlan without the line that says how to apply.
func renderPlanBody(w io.Writer, p *api.Plan) {
	src := p.Source
	if p.BaseRevision > 0 {
		src += fmt.Sprintf(", from revision %d", p.BaseRevision)
	}
	outf(w, "plan %d  %s/%s  (%s)  %s\n", p.ID, p.Product, p.Environment, src, strings.ToUpper(p.Status))
	if p.Replaces != 0 {
		outf(w, "  replaces deployment %d\n", p.Replaces)
	}
	if p.RetryOf != 0 {
		outf(w, "  retry of deployment %d\n", p.RetryOf)
	}
	actions := slices.Clone(p.Actions)
	slices.SortStableFunc(actions, func(x, y api.Action) int {
		if c := strings.Compare(x.Agent, y.Agent); c != 0 {
			return c
		}
		return strings.Compare(x.Service, y.Service)
	})
	width := 0
	for _, act := range actions {
		width = max(width, len(safe(state.UnitName(act.Service, act.Slot))))
	}
	agent := ""
	for i, act := range actions {
		if i == 0 || act.Agent != agent {
			agent = act.Agent
			outf(w, "  %s\n", agent)
		}
		outf(w, "    %s %-*s%s\n", actionSign(act.Action), width+2, state.UnitName(act.Service, act.Slot), actionLine(act))
		if changed := changedText(act); changed != "" {
			outf(w, "      changed: %s\n", changed)
		}
	}
	renderChecks(w, p.Checks)
	for _, warning := range p.Warnings {
		outf(w, "  warning: %s\n", warning)
	}
}

func actionSign(a state.Action) string {
	switch a {
	case state.Create:
		return "+"
	case state.Update:
		return "~"
	case state.Remove:
		return "-"
	}
	return "="
}

// actionLine is the versions of an action: from -> to for an update, the
// version it ends with or removes otherwise, and the mark of a release
// that stops the service.
func actionLine(act api.Action) string {
	var line string
	switch act.Action {
	case state.Update:
		line = artifactText(act.From) + " -> " + artifactText(act.To)
	case state.Remove:
		line = artifactText(act.From)
	default:
		line = artifactText(act.To)
	}
	if act.Downtime && (act.Action == state.Create || act.Action == state.Update) {
		line += " (stops the service)"
	}
	return line
}

// artifactText is "<version> (<first 7 characters of the commit>, modified
// tree)" as state.Artifact.Text has it, "?" when unknown.
func artifactText(svc *state.Service) string {
	if svc == nil {
		return "?"
	}
	return svc.Artifact.Text()
}

// changedText names what an update changes besides the version: params,
// replicas, secrets, module, health (only the state of the host differs),
// unknown (the agent remembers no release) or record (the host runs the
// target, the agent recorded no release); "" when only the
// version changes.
func changedText(act api.Action) string {
	if act.Action != state.Update {
		return ""
	}
	var out []string
	for _, f := range act.Fields {
		switch {
		case f == "version":
			continue
		case f == "params.replicas":
			f = "replicas"
		case strings.HasPrefix(f, "params."):
			f = "params"
		}
		if !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return strings.Join(out, ", ")
}

// renderChecks writes the checks: one line when every check passed, else
// every check on its own line with the details of a failed one under it.
func renderChecks(w io.Writer, checks []api.Check) {
	ok := true
	parts := make([]string, 0, len(checks))
	for _, c := range checks {
		ok = ok && c.OK
		parts = append(parts, c.Name+" ok")
	}
	if ok {
		outf(w, "  checks: %s\n", strings.Join(parts, ", "))
		return
	}
	outf(w, "  checks:\n")
	for _, c := range checks {
		if c.OK {
			outf(w, "    %s ok\n", c.Name)
			continue
		}
		outf(w, "    %s FAILED\n", c.Name)
		for _, d := range c.Details {
			outf(w, "      %s\n", d)
		}
	}
}

func (a *app) plansCmd() *cobra.Command {
	var output string
	var limit int
	cmd := &cobra.Command{
		Use:   "plans [product [environment]]",
		Short: "List plans; show or cancel one",
		Long: `Lists the plans the master keeps, newest first, of every environment, of
one product or of one environment: the id, when it was made, the product
and environment, its source, its status (ready, failed, applying, applied,
stale, superseded or cancelled) and who asked for it ("automation" for a
plan automation built).

Flags:
  --limit N      show at most N plans (default 50)
  -o, --output   text (default) or json (the API's JSON)

` + clientFileHelp + `

Exit codes: 0 ok, 1 the call failed, 2 a usage or configuration error.`,
		Example: "  onedeploy plans\n  onedeploy plans crafter testing\n  onedeploy plans show 57\n  onedeploy plans cancel 57",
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
			if err := s.do(http.MethodGet, "/api/v1/plans?"+q.Encode(), nil, &raw); err != nil {
				return err
			}
			if output == outputJSON {
				return a.printRawJSON(raw)
			}
			var list []api.Plan
			if err := decodeAnswer(raw, &list); err != nil {
				return err
			}
			return a.printPlans(list)
		},
	}
	addOutputFlag(cmd, &output)
	cmd.Flags().IntVar(&limit, "limit", 50, "show at most this many plans")
	cmd.AddCommand(a.plansShowCmd(), a.plansCancelCmd())
	return cmd
}

func (a *app) printPlans(list []api.Plan) error {
	if len(list) == 0 {
		fmt.Fprintln(a.stdout, "no plans")
		return nil
	}
	tw := newTable(a.stdout)
	tw.row("ID", "CREATED", "PRODUCT", "ENVIRONMENT", "SOURCE", "STATUS", "BY")
	for _, p := range list {
		tw.row(p.ID, timeText(p.Created), p.Product, p.Environment, p.Source, p.Status, p.By)
	}
	return tw.flush()
}

// planID reads the id of a plan argument.
func planID(v string) (int64, error) {
	id, err := strconv.ParseInt(v, 10, 64)
	if err != nil || id < 1 {
		return 0, usageErrorf("plan %q: want a number from 1", v)
	}
	return id, nil
}

func (a *app) plansShowCmd() *cobra.Command {
	var output string
	cmd := &cobra.Command{
		Use:   "show <id>",
		Short: "Show a plan",
		Long: `Shows a plan as "onedeploy plan" printed it, with its current status: the
actions by agent, the checks and the warnings.

Flags:
  -o, --output   text (default) or json (the API's JSON, with the target)

` + clientFileHelp + `

Exit codes: 0 ok (whatever the status of the plan), 1 the call failed, 2 a
usage or configuration error.`,
		Example: "  onedeploy plans show 57\n  onedeploy plans show 57 --output json",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkOutput(output); err != nil {
				return err
			}
			id, err := planID(args[0])
			if err != nil {
				return err
			}
			s, err := a.session(cmd.Context())
			if err != nil {
				return err
			}
			var raw []byte
			if err := s.do(http.MethodGet, fmt.Sprintf("/api/v1/plans/%d", id), nil, &raw); err != nil {
				return err
			}
			if output == outputJSON {
				return a.printRawJSON(raw)
			}
			var p api.Plan
			if err := decodeAnswer(raw, &p); err != nil {
				return err
			}
			renderPlan(a.stdout, &p)
			return nil
		},
	}
	addOutputFlag(cmd, &output)
	return cmd
}

func (a *app) plansCancelCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "cancel <id>",
		Short: "Cancel a ready plan",
		Long: `Cancels a plan that is ready, so that it can no longer be applied. A plan
in any other status cannot be cancelled.

` + clientFileHelp + `

Exit codes: 0 cancelled, 1 the plan is not ready or the call failed, 2 a
usage or configuration error.`,
		Example: "  onedeploy plans cancel 57",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := planID(args[0])
			if err != nil {
				return err
			}
			s, err := a.session(cmd.Context())
			if err != nil {
				return err
			}
			if err := s.do(http.MethodPost, fmt.Sprintf("/api/v1/plans/%d/cancel", id), nil, nil); err != nil {
				return err
			}
			fmt.Fprintf(a.stdout, "plan %d cancelled\n", id)
			return nil
		},
	}
}
