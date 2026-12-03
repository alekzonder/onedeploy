package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/alekzonder/onedeploy/internal/version"
)

// protocolVersion is the module protocol this onedeploy speaks; it becomes
// module.ProtocolVersion once pkg/module exists.
const protocolVersion = 1

func (a *app) versionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the onedeploy version and the module protocol it supports",
		Args:  cobra.NoArgs,
		Run: func(*cobra.Command, []string) {
			fmt.Fprintf(a.stdout, "onedeploy %s\nmodule protocol %d\n", version.String(), protocolVersion)
		},
	}
}
