package cli

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/state"
)

func (a *app) statusCmd() *cobra.Command {
	var output string
	cmd := &cobra.Command{
		Use:   "status [product [environment]]",
		Short: "Show whether the environments are as their desired revision says",
		Long: `Without arguments, lists every environment the master knows; with a product,
the environments of that product: the deploy mode, the desired revision and
its source, the sync ("on hold" added when the environment is on hold) and
how many agents of the environment are online.

The sync is "synced" when every agent the desired revision places a service
on has released that service and reports it converged, and no agent of the
environment has a service the desired revision does not place on it;
"applying" while a deployment runs; "empty" before the first revision; "out
of sync" otherwise.

An active deployment shows its attempt, retry wait or pause. With a
product and environment, status also shows the last error, retry time,
time left and progress by unit. Other details include the head line with
the last verified release, when there is one, and "HOLD (by <name>:
<reason>)" when the environment is on hold; the line "automation: <outcome>:
..." with what automation did last (applied, waiting for an apply,
plan-failed, deploy-failed), so that you can see why it does nothing, or
"automation: at release <n>; the hosts differ from revision <r> ..." when the
environment is at automation's target but out of sync (automation acts on a
new release only), "automation: waiting; <reason>" when automation can
build no plan (no release verified yet on the environment its after names,
a target the planner refuses), or "automation: off (hold)" on hold; per agent, its services with
the desired and the actual version, how many instances serve of how many
wanted, "pinned <version>" for a pinned service and, when the service is
not in sync, why (not released; released 14, desired 12; not converged: 1
of 2 serving; status unknown: ...; agent offline, last report ...). Then
the services no agent matches and the services still reported by agents
that no longer serve the environment or are disabled (left). A service
with keep_versions has a row for each of its slots, "<service>@<slot>", and
"pinned <version>" only on the row of the pinned version.

After the text output, for every product shown, it says on stderr when the
registry holds versions newer than the last release ("crafter: the registry
holds versions newer than release 8: onedeploy release next crafter"; "...
holds versions and no release is made yet: ..." before the first release),
by the last look the master remembers: the registry is not asked, and a
product without a registry section, a registry not read yet or a failed
call gives no line. --output json prints none.

Flags:
  -o, --output   text (default) or json (the API's JSON)

` + clientFileHelp + `

Exit codes: 0 ok, 1 the call failed, 2 a usage or configuration error.`,
		Example: "  onedeploy status\n  onedeploy status crafter\n  onedeploy status crafter testing\n  onedeploy status crafter testing --output json",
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
			s, err := a.session(cmd.Context())
			if err != nil {
				return err
			}
			path := "/api/v1/status"
			switch len(args) {
			case 1:
				path += "?" + url.Values{"product": {args[0]}}.Encode()
			case 2:
				path = pairPath(args[0], args[1])
			}
			var raw []byte
			if err := s.do(http.MethodGet, path, nil, &raw); err != nil {
				return err
			}
			if output == outputJSON {
				return a.printRawJSON(raw)
			}
			if len(args) == 2 {
				var st api.EnvironmentStatus
				if err := decodeAnswer(raw, &st); err != nil {
					return err
				}
				err := printEnvironmentStatus(a.stdout, st)
				a.hintNewVersions(s, args[0])
				return err
			}
			var list []api.EnvironmentStatus
			if err := decodeAnswer(raw, &list); err != nil {
				return err
			}
			err = a.printStatusList(list)
			seen := map[string]bool{}
			for _, st := range list {
				if !seen[st.Product] {
					seen[st.Product] = true
					a.hintNewVersions(s, st.Product)
				}
			}
			return err
		},
	}
	addOutputFlag(cmd, &output)
	return cmd
}

func (a *app) printStatusList(list []api.EnvironmentStatus) error {
	if len(list) == 0 {
		fmt.Fprintln(a.stdout, "no environments")
		return nil
	}
	tw := newTable(a.stdout)
	tw.row("PRODUCT", "ENVIRONMENT", "DEPLOY", "REVISION", "SOURCE", "SYNC", "AGENTS")
	for _, st := range list {
		rev := "-"
		if st.Revision > 0 {
			rev = strconv.Itoa(st.Revision)
		}
		sync := st.Sync + recoveryState(st.Recovery)
		if st.Hold != nil {
			sync += ", on hold"
		}
		tw.row(st.Product, st.Environment, st.Deploy, rev, orDash(st.Source), sync,
			fmt.Sprintf("%d/%d", st.AgentsOnline, st.AgentsTotal))
	}
	return tw.flush()
}

// printEnvironmentStatus writes the detail of one environment.
func printEnvironmentStatus(w io.Writer, st api.EnvironmentStatus) error {
	head := "no revision yet"
	if st.Revision > 0 {
		head = fmt.Sprintf("revision %d (%s)", st.Revision, st.Source)
	}
	sync := strings.ToUpper(st.Sync)
	if st.DeploymentID != 0 {
		sync += fmt.Sprintf(" (deployment %d)", st.DeploymentID)
	}
	if st.Hold != nil {
		sync += "  HOLD (" + holdText(st.Hold.By, st.Hold.Reason) + ")"
	}
	if st.VerifiedRelease > 0 {
		head += fmt.Sprintf(", verified release %d", st.VerifiedRelease)
	}
	tw := newTable(w)
	tw.line("%s/%s  %s  %s  %s", st.Product, st.Environment, st.Deploy, head, sync)
	if st.Automation != nil || st.AutomationWaiting != "" || st.Hold != nil {
		tw.line("  automation: %s", automationLine(st))
	}
	if st.Recovery != nil {
		printRecovery(tw, st.Recovery, true)
	}
	slotted := map[string]bool{}
	for _, ag := range st.Agents {
		for _, svc := range ag.Services {
			slotted[svc.Service] = slotted[svc.Service] || svc.Slot != ""
		}
	}
	for _, ag := range st.Agents {
		seen := "online"
		if !ag.Online {
			seen = "offline, last seen " + timeText(ag.LastSeen)
		}
		tw.line("  %s  %s", ag.Name, seen)
		if len(ag.Services) == 0 {
			tw.line("    no services")
		}
		for _, svc := range ag.Services {
			tw.row("    "+state.UnitName(svc.Service, svc.Slot), artifactOrDash(svc.Desired), artifactOrDash(svc.Actual),
				fmt.Sprintf("%d/%d", svc.Serving, svc.Wanted), serviceNote(svc, st.Pins, slotted[svc.Service]))
		}
	}
	if len(st.Agents) == 0 {
		tw.line("  no agent serves the environment")
	}
	if len(st.Unplaced) > 0 {
		tw.line("  unplaced: %s (no agent of the environment matches)", strings.Join(st.Unplaced, ", "))
	}
	if len(st.Left) > 0 {
		tw.line("  left")
		for _, l := range st.Left {
			tw.row("    "+l.Agent, state.UnitName(l.Service, l.Slot), artifactOrDash(l.Actual), l.Reason)
		}
	}
	return tw.flush()
}

// automationLine is what follows "automation: ": the outcome and what it
// means, or, when the environment is at automation's target but out of
// sync, that automation will not repair it; "waiting; <reason>" when it
// can build no plan (the reason escaped); "off (hold)" on hold, where
// automation does nothing, also when it never acted.
func automationLine(st api.EnvironmentStatus) string {
	a := st.Automation
	if st.Hold != nil {
		return "off (hold)"
	}
	if st.AutomationWaiting != "" {
		return "waiting; " + safe(st.AutomationWaiting)
	}
	if a.AtTarget && st.Sync == api.SyncOutOfSync {
		at := "the target"
		if a.TargetRelease > 0 {
			at = fmt.Sprintf("release %d", a.TargetRelease)
		}
		return fmt.Sprintf("at %s; the hosts differ from revision %d; automation acts on a new release only: onedeploy plan %s %s",
			at, st.Revision, st.Product, st.Environment)
	}
	return a.Outcome + ": " + automationText(a, st)
}

// automationText says what the last attempt of automation means. An
// environment at automation's target whose desired revision came from
// another source than the target's release (a release that changes
// nothing here) says what runs.
func automationText(a *api.AutomationStatus, st api.EnvironmentStatus) string {
	target := "the target"
	if a.TargetRelease > 0 {
		target = fmt.Sprintf("release %d", a.TargetRelease)
	}
	switch a.Outcome {
	case "applied":
		if a.AtTarget && a.TargetRelease > 0 && st.Revision > 0 && st.Source != target {
			return fmt.Sprintf("%s changes nothing here; revision %d (%s) runs", target, st.Revision, safe(st.Source))
		}
		return target + " is applied"
	case "waiting":
		return "the plan of " + target + ` waits for "onedeploy apply"`
	case "plan-failed":
		return "the plan of " + target + " failed its checks; automation builds it again when the target, the online agents or its secrets change"
	case "deploy-failed":
		return target + " failed on this environment; automation waits for a new release, a rollback or a retry"
	}
	return "the last attempt of automation"
}

// serviceNote is why a unit is not in sync, after "pinned <version>"
// when the service is pinned; a row of a service with slots (slotted)
// shows the pin only when its desired version is the pinned one.
func serviceNote(svc api.ServiceSync, pins map[string]string, slotted bool) string {
	v, pinned := pins[svc.Service]
	if slotted && (svc.Desired == nil || svc.Desired.Version != v) {
		pinned = false
	}
	switch {
	case !pinned:
		return svc.Reason
	case svc.Reason == "":
		return "pinned " + v
	}
	return "pinned " + v + "; " + svc.Reason
}

// artifactOrDash is "<version> (<commit, 7>)", the version alone, or "-".
func artifactOrDash(a *state.Artifact) string {
	if a == nil {
		return "-"
	}
	return artifactText(&state.Service{Artifact: *a})
}
