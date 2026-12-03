package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/alekzonder/onedeploy/internal/version"
	"github.com/alekzonder/onedeploy/pkg/module"
)

func (a *app) versionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the onedeploy version and the module protocol it supports",
		Long: `Prints the version of this onedeploy program on the first line and the
version of the module protocol it speaks on the second. A module must speak
the same protocol version to be used.

Exit codes: 0 always.`,
		Example: "  onedeploy version",
		Args:    cobra.NoArgs,
		Run: func(*cobra.Command, []string) {
			fmt.Fprintf(a.stdout, "onedeploy %s\nmodule protocol %d\n", version.String(), module.ProtocolVersion)
		},
	}
}
