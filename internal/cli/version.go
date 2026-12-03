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
		Args:  cobra.NoArgs,
		Run: func(*cobra.Command, []string) {
			fmt.Fprintf(a.stdout, "onedeploy %s\nmodule protocol %d\n", version.String(), module.ProtocolVersion)
		},
	}
}
