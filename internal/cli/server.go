package cli

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/alekzonder/onedeploy/internal/server/config"
)

func (a *app) serverCmd() *cobra.Command {
	var configPath string
	cmd := &cobra.Command{
		Use:   "server",
		Short: "The master: the configuration and, later, the service itself",
		Long: `The master keeps the state of every environment, decides what is deployed
and tells the agents what to do. Its configuration is a YAML file, by
default /etc/onedeploy/server.yaml for root and
$HOME/.config/onedeploy/server.yaml for anybody else.

The subcommands of server are described as they arrive.`,
		Example: "  onedeploy server validate\n  onedeploy server validate -c ./server.yaml\n  onedeploy server token list",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	cmd.PersistentFlags().StringVarP(&configPath, "config", "c", config.DefaultPath(), "path of the master's configuration file")
	cmd.AddCommand(a.serverValidateCmd(&configPath))
	cmd.AddCommand(a.serverTokenCmd(&configPath))
	return cmd
}

func (a *app) serverValidateCmd(configPath *string) *cobra.Command {
	return &cobra.Command{
		Use:   "validate",
		Short: "Check the configuration of the master",
		Long: `Reads the configuration file (-c, default: the standard place for the
current user) as a strict document and prints OK, the file, and the products
with their environments. Unknown keys, a missing tls, a bad duration, a bad
name, a wrong "after" are errors. The files named by tls are not opened.

Exit codes: 0 the configuration is valid, 2 it is not or cannot be read.`,
		Example: "  onedeploy server validate\n  onedeploy server validate -c ./server.yaml",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := config.Load(*configPath)
			if err != nil {
				return &exitError{code: exitUsage, msg: err.Error()}
			}
			fmt.Fprintf(a.stdout, "OK %s\n", *configPath)
			for _, pn := range slices.Sorted(maps.Keys(c.Products)) {
				envs := slices.Sorted(maps.Keys(c.Products[pn].Environments))
				fmt.Fprintf(a.stdout, "  product %s: %s\n", pn, strings.Join(envs, ", "))
			}
			return nil
		},
	}
}
