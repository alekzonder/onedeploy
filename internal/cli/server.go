package cli

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/alekzonder/onedeploy/internal/server"
	"github.com/alekzonder/onedeploy/internal/server/config"
	"github.com/alekzonder/onedeploy/internal/store"
	"github.com/alekzonder/onedeploy/internal/version"
)

func (a *app) serverCmd() *cobra.Command {
	var configPath string
	cmd := &cobra.Command{
		Use:   "server [-c file]",
		Short: "Run the master; check its configuration; manage its tokens",
		Long: `The master keeps the state of every environment, decides what is deployed
and tells the agents what to do. "onedeploy server" runs it: it reads the
configuration, opens the database <paths.data>/onedeploy.db, fails the
tasks a previous run left without an answer, listens on the listen address
(with TLS unless tls is off), continues the deployments a previous run
left running, and serves the API until it gets SIGINT or SIGTERM. Then it
stops gracefully: it waits for the calls in flight and leaves a deployment
that runs as running, to be continued by the next start.

Its configuration is a YAML file, by default /etc/onedeploy/server.yaml for
root and $HOME/.config/onedeploy/server.yaml for anybody else. It logs to
stderr and, when log.dir is set, also to <log.dir>/onedeploy-server.log
(text or json, as log.format says). Tokens and Authorization headers are
never logged.

One master per database: while it runs, it holds a lock on
<paths.data>/onedeploy.db.lock, and a second "onedeploy server" on the same
database does not start. "server validate" and "server token ..." do not
take the lock: tokens can be made while the master runs.

Flags:
  -c, --config   the master's configuration file

Exit codes: 0 stopped by a signal, 1 the master cannot start (the log
directory, the lock, the database, the listen address or the TLS files) or
failed, 2 a usage error or a configuration file that is missing, cannot be
read or is invalid.`,
		Example: `  onedeploy server
  onedeploy server -c ./server.yaml
  onedeploy server validate -c ./server.yaml
  onedeploy server token create --kind user --name alice`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.runServer(cmd.Context(), configPath)
		},
	}
	cmd.PersistentFlags().StringVarP(&configPath, "config", "c", config.DefaultPath(), "path of the master's configuration file")
	cmd.AddCommand(a.serverValidateCmd(&configPath))
	cmd.AddCommand(a.serverTokenCmd(&configPath))
	return cmd
}

// runServer runs the master until ctx ends. A configuration that is
// missing, unreadable or invalid is exit 2; any other error that keeps it
// from starting is exit 1.
func (a *app) runServer(ctx context.Context, path string) error {
	fail := func(err error) error { return &exitError{code: exitFailed, msg: err.Error()} }
	cfg, err := config.Load(path)
	if err != nil {
		return &exitError{code: exitUsage, msg: err.Error()}
	}
	log, closeLog, err := newLogger(logSetup{level: cfg.Log.Level, format: cfg.Log.Format, dir: cfg.Log.Dir,
		file: "onedeploy-server.log", dirMode: 0o750}, a.stderr)
	if err != nil {
		return fail(err)
	}
	defer closeLog()
	db := filepath.Join(cfg.Paths.Data, "onedeploy.db")
	unlock, err := lockDatabase(db)
	if err != nil {
		return fail(err)
	}
	defer unlock()
	envs := 0
	for _, p := range cfg.Products {
		envs += len(p.Environments)
	}
	log.Info("the master starts", "version", version.String(), "config", path, "database", db,
		"listen", cfg.Listen, "tls", !cfg.TLS.Off, "products", len(cfg.Products), "environments", envs)
	st, err := store.Open(db)
	if err != nil {
		log.Error("the master cannot start", "error", err)
		return fail(err)
	}
	defer func() { _ = st.Close() }()
	if err := server.New(cfg, st, log).Run(ctx); err != nil {
		log.Error("the master failed", "error", err)
		return fail(err)
	}
	running, err := st.RunningDeployments()
	if err != nil {
		log.Error("count the running deployments", "error", err)
	}
	log.Info("the master stopped", "running_deployments", len(running))
	return nil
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
