package cli

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/names"
)

func (a *app) agentsCmd() *cobra.Command {
	var output string
	cmd := &cobra.Command{
		Use:   "agents",
		Short: "List the agents; disable or enable one",
		Long: `Lists the agents registered with the master, by name: online or offline
(and disabled), when each was last seen, the version of its onedeploy, the
environments it serves, its labels and its modules.

Flags:
  -o, --output   text (default) or json (the API's JSON)

` + clientFileHelp + `

Exit codes: 0 ok, 1 the call failed, 2 a usage or configuration error.`,
		Example: "  onedeploy agents\n  onedeploy agents --output json\n  onedeploy agents disable web-1\n  onedeploy agents enable web-1",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkOutput(output); err != nil {
				return err
			}
			s, err := a.session(cmd.Context())
			if err != nil {
				return err
			}
			var raw []byte
			if err := s.do(http.MethodGet, "/api/v1/agents", nil, &raw); err != nil {
				return err
			}
			if output == outputJSON {
				return a.printRawJSON(raw)
			}
			var list []api.Agent
			if err := decodeAnswer(raw, &list); err != nil {
				return err
			}
			return a.printAgents(list)
		},
	}
	addOutputFlag(cmd, &output)
	cmd.AddCommand(a.agentsSetCmd(true), a.agentsSetCmd(false))
	return cmd
}

func (a *app) printAgents(list []api.Agent) error {
	if len(list) == 0 {
		fmt.Fprintln(a.stdout, "no agents")
		return nil
	}
	tw := newTable(a.stdout)
	fmt.Fprintln(tw, "NAME\tSTATUS\tLAST SEEN\tVERSION\tSERVES\tLABELS\tMODULES")
	for _, ag := range list {
		status := "offline"
		if ag.Online {
			status = "online"
		}
		if ag.Disabled {
			status += ", disabled"
		}
		serves := make([]string, 0, len(ag.Serves))
		for _, p := range ag.Serves {
			serves = append(serves, p.Product+"/"+p.Environment)
		}
		labels := make([]string, 0, len(ag.Labels))
		for _, k := range slices.Sorted(maps.Keys(ag.Labels)) {
			labels = append(labels, k+"="+ag.Labels[k])
		}
		mods := make([]string, 0, len(ag.Modules))
		for _, m := range ag.Modules {
			mods = append(mods, m.Name+" "+m.Version)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", ag.Name, status, timeText(ag.LastSeen), orDash(ag.Version),
			orDash(strings.Join(serves, ",")), orDash(strings.Join(labels, ",")), orDash(strings.Join(mods, ", ")))
	}
	return tw.Flush()
}

// agentsSetCmd is agents disable (disable true) or agents enable.
func (a *app) agentsSetCmd(disable bool) *cobra.Command {
	verb, done, long := "enable", "enabled", `Enables a disabled agent: it is again part of the environments it serves,
gets tasks and counts in plans.`
	if disable {
		verb, done, long = "disable", "disabled", `Disables an agent: it is left out of plans and gets no tasks, as if it
served no environment; what it still reports is shown as left by
"onedeploy status". The agent keeps running and can be enabled again.`
	}
	return &cobra.Command{
		Use:   verb + " <name>",
		Short: strings.ToUpper(verb[:1]) + verb[1:] + " an agent",
		Long: long + `

` + clientFileHelp + `

Exit codes: 0 ok, 1 the call failed (also: no such agent), 2 a usage or
configuration error.`,
		Example: "  onedeploy agents " + verb + " web-1",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := names.Check("agent", args[0]); err != nil {
				return usageErrorf("%v", err)
			}
			s, err := a.session(cmd.Context())
			if err != nil {
				return err
			}
			if err := s.do(http.MethodPost, "/api/v1/agents/"+args[0]+"/"+verb, nil, nil); err != nil {
				return err
			}
			fmt.Fprintf(a.stdout, "agent %s %s\n", args[0], done)
			return nil
		},
	}
}
