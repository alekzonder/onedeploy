package cli

import (
	"fmt"
	"net/http"

	"github.com/spf13/cobra"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/names"
)

// checkPair checks the names of a product, an environment and, when
// given, a service.
func checkPair(product, environment string, service ...string) error {
	if err := checkNames(product, environment); err != nil {
		return err
	}
	for _, s := range service {
		if err := names.Check("service", s); err != nil {
			return usageErrorf("%v", err)
		}
	}
	return nil
}

func (a *app) pinCmd() *cobra.Command {
	var output string
	cmd := &cobra.Command{
		Use:   "pin <product> <environment> <service> <version>",
		Short: "Pin a service of an environment to a version",
		Long: `Pins a service of an environment to an artifact version: a rule the master
keeps for the environment, not part of any state. Whenever the target of
the environment is derived from a release (a plan from the latest release
or from --release, and automation), the service gets the pinned version
instead of the release's; the plan says so with a warning "service <name>:
pinned to version <v>". A pin of a service the release does not have is
ignored, with a warning. Plans from a state file, a revision, a retry or a
rollback name exact versions and are not affected.

A pin replaces the service's earlier pin. The service need not be in any
release yet. Setting a pin makes automation reconcile the environment, so
a pin is also a short way to set a version without a file. "onedeploy
unpin" removes it.

The version is checked as an artifact version: not empty, no whitespace or
control characters, at most 128 characters; one that begins with "-"
(refused by the master) must follow "--" to be taken as an argument.

Flags:
  -o, --output   text (default) or json (the API's JSON)

` + clientFileHelp + `

Exit codes: 0 ok, 1 the call failed (also: a bad version, an environment
the master does not know), 2 a usage or configuration error.`,
		Example: "  onedeploy pin crafter production web 12\n  onedeploy pin crafter testing web 1.4.2 --output json",
		Args:    cobra.ExactArgs(4),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkOutput(output); err != nil {
				return err
			}
			if err := checkPair(args[0], args[1], args[2]); err != nil {
				return err
			}
			s, err := a.session(cmd.Context())
			if err != nil {
				return err
			}
			var raw []byte
			path := pairPath(args[0], args[1]) + "/pins/" + args[2]
			if err := s.do(http.MethodPut, path, api.PinRequest{Version: args[3]}, &raw); err != nil {
				return err
			}
			if output == outputJSON {
				return a.printRawJSON(raw)
			}
			var p api.Pin
			if err := decodeAnswer(raw, &p); err != nil {
				return err
			}
			outf(a.stdout, "pinned %s of %s/%s to version %s\n", p.Service, args[0], args[1], p.Version)
			return nil
		},
	}
	addOutputFlag(cmd, &output)
	return cmd
}

func (a *app) unpinCmd() *cobra.Command {
	var output string
	cmd := &cobra.Command{
		Use:   "unpin <product> <environment> <service>",
		Short: "Remove the pin of a service",
		Long: `Removes the pin of a service of an environment: targets derived from a
release take the release's version of the service again, and automation
reconciles the environment. A service that was not pinned is not an error:
the command says so and exits 0.

Flags:
  -o, --output   text (default) or json (the API's JSON)

` + clientFileHelp + `

Exit codes: 0 ok, 1 the call failed, 2 a usage or configuration error.`,
		Example: "  onedeploy unpin crafter production web",
		Args:    cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkOutput(output); err != nil {
				return err
			}
			if err := checkPair(args[0], args[1], args[2]); err != nil {
				return err
			}
			s, err := a.session(cmd.Context())
			if err != nil {
				return err
			}
			var raw []byte
			if err := s.do(http.MethodDelete, pairPath(args[0], args[1])+"/pins/"+args[2], nil, &raw); err != nil {
				return err
			}
			if output == outputJSON {
				return a.printRawJSON(raw)
			}
			var res api.UnpinResult
			if err := decodeAnswer(raw, &res); err != nil {
				return err
			}
			if res.Removed {
				outf(a.stdout, "unpinned %s of %s/%s\n", args[2], args[0], args[1])
			} else {
				outf(a.stdout, "%s of %s/%s was not pinned\n", args[2], args[0], args[1])
			}
			return nil
		},
	}
	addOutputFlag(cmd, &output)
	return cmd
}

func (a *app) pinsCmd() *cobra.Command {
	var output string
	cmd := &cobra.Command{
		Use:   "pins <product> <environment>",
		Short: "List the pins of an environment",
		Long: `Lists the pins of an environment by service: the version, the name of the
token that set the pin and when (UTC).

Flags:
  -o, --output   text (default) or json (the API's JSON)

` + clientFileHelp + `

Exit codes: 0 ok, 1 the call failed, 2 a usage or configuration error.`,
		Example: "  onedeploy pins crafter production\n  onedeploy pins crafter production --output json",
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
			if err := s.do(http.MethodGet, pairPath(args[0], args[1])+"/pins", nil, &raw); err != nil {
				return err
			}
			if output == outputJSON {
				return a.printRawJSON(raw)
			}
			var list []api.Pin
			if err := decodeAnswer(raw, &list); err != nil {
				return err
			}
			if len(list) == 0 {
				fmt.Fprintln(a.stdout, "no pins")
				return nil
			}
			tw := newTable(a.stdout)
			tw.row("SERVICE", "VERSION", "BY", "PINNED")
			for _, p := range list {
				tw.row(p.Service, p.Version, p.By, timeText(p.Created))
			}
			return tw.flush()
		},
	}
	addOutputFlag(cmd, &output)
	return cmd
}
