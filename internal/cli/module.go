package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/alekzonder/onedeploy/internal/modules"
)

func (a *app) moduleCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "module",
		Short: "Look at the installed modules",
		Long: `A module is an executable named onedeploy-<name> in the modules directory.
It knows one kind of target and does the actual deployment. onedeploy looks
into the directory on every run: copy a module there and the next run can
use it.`,
	}
	cmd.AddCommand(a.moduleListCmd())
	return cmd
}

// defaultModulesDir is where modules live unless --modules says otherwise.
func defaultModulesDir() string {
	if os.Geteuid() == 0 {
		return "/usr/lib/onedeploy/modules"
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".local", "lib", "onedeploy", "modules")
	}
	return filepath.Join(home, ".local", "lib", "onedeploy", "modules")
}

func (a *app) moduleListCmd() *cobra.Command {
	var dir string
	cmd := &cobra.Command{
		Use:     "list",
		Short:   "List the installed modules",
		Example: "  onedeploy module list\n  onedeploy module list --modules ./modules",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			explicit := cmd.Flags().Changed("modules")
			if explicit {
				if _, err := os.Stat(dir); err != nil {
					return err
				}
			}
			infos, errs := modules.List(cmd.Context(), dir)
			tw := tabwriter.NewWriter(a.stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "NAME\tVERSION\tPROTOCOL\tDESCRIPTION")
			for _, i := range infos {
				desc := i.Description.Description
				if err := i.CompatError(); err != nil {
					desc = "incompatible: " + err.Error()
				}
				fmt.Fprintf(tw, "%s\t%s\t%d\t%s\n", i.Name, i.Version, i.Protocol, desc)
			}
			if err := tw.Flush(); err != nil {
				return err
			}
			for _, err := range errs {
				fmt.Fprintf(a.stderr, "onedeploy: %v\n", err)
			}
			if len(errs) > 0 {
				return &exitError{code: exitFailed}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&dir, "modules", defaultModulesDir(), "directory with the modules")
	return cmd
}
