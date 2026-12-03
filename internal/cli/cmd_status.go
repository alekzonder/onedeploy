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
its source, the sync and how many agents of the environment are online.

The sync is "synced" when every agent the desired revision places a service
on has released that service and reports it converged, and no agent of the
environment has a service the desired revision does not place on it;
"applying" while a deployment runs; "empty" before the first revision; "out
of sync" otherwise.

With a product and an environment, shows the detail: per agent, its
services with the desired and the actual version, how many instances serve
of how many wanted and, when the service is not in sync, why (not released;
released 14, desired 12; not converged: 1 of 2 serving; status unknown:
...; agent offline, last report ...). Then the services no agent matches
and the services still reported by agents that no longer serve the
environment or are disabled (left).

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
				return printEnvironmentStatus(a.stdout, st)
			}
			var list []api.EnvironmentStatus
			if err := decodeAnswer(raw, &list); err != nil {
				return err
			}
			return a.printStatusList(list)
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
	fmt.Fprintln(tw, "PRODUCT\tENVIRONMENT\tDEPLOY\tREVISION\tSOURCE\tSYNC\tAGENTS")
	for _, st := range list {
		rev := "-"
		if st.Revision > 0 {
			rev = strconv.Itoa(st.Revision)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%d/%d\n", st.Product, st.Environment, st.Deploy, rev, orDash(st.Source),
			st.Sync, st.AgentsOnline, st.AgentsTotal)
	}
	return tw.Flush()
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
	tw := newTable(w)
	fmt.Fprintf(tw, "%s/%s  %s  %s  %s\n", st.Product, st.Environment, st.Deploy, head, sync)
	for _, ag := range st.Agents {
		seen := "online"
		if !ag.Online {
			seen = "offline, last seen " + timeText(ag.LastSeen)
		}
		fmt.Fprintf(tw, "  %s  %s\n", ag.Name, seen)
		if len(ag.Services) == 0 {
			fmt.Fprintln(tw, "    no services")
		}
		for _, svc := range ag.Services {
			fmt.Fprintf(tw, "    %s\t%s\t%s\t%d/%d\t%s\n", svc.Service, artifactOrDash(svc.Desired), artifactOrDash(svc.Actual),
				svc.Serving, svc.Wanted, svc.Reason)
		}
	}
	if len(st.Agents) == 0 {
		fmt.Fprintln(tw, "  no agent serves the environment")
	}
	if len(st.Unplaced) > 0 {
		fmt.Fprintf(tw, "  unplaced: %s (no agent of the environment matches)\n", strings.Join(st.Unplaced, ", "))
	}
	if len(st.Left) > 0 {
		fmt.Fprintln(tw, "  left")
		for _, l := range st.Left {
			fmt.Fprintf(tw, "    %s\t%s\t%s\t%s\n", l.Agent, l.Service, artifactOrDash(l.Actual), l.Reason)
		}
	}
	return tw.Flush()
}

// artifactOrDash is "<version> (<commit, 7>)", the version alone, or "-".
func artifactOrDash(a *state.Artifact) string {
	if a == nil {
		return "-"
	}
	return artifactText(&state.Service{Artifact: *a})
}
