package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/alekzonder/onedeploy/internal/agent"
	"github.com/alekzonder/onedeploy/internal/client"
	"github.com/alekzonder/onedeploy/internal/modules"
	"github.com/alekzonder/onedeploy/internal/secrets"
	"github.com/alekzonder/onedeploy/internal/state"
)

func (a *app) agentCmd() *cobra.Command {
	var configPath string
	cmd := &cobra.Command{
		Use:   "agent",
		Short: "Run the agent of this host",
		Long: `The agent runs on every host that services are deployed to. It registers
with the master, waits for tasks by long poll, runs them one at a time with
the deploy modules of the host, keeps its own state on disk and reports the
state of its services. It runs until it gets SIGINT or SIGTERM; a task that
runs then is stopped and reported as failed.

Its configuration is a YAML file, by default /etc/onedeploy/agent.yaml for
root and $HOME/.config/onedeploy/agent.yaml for anybody else. It logs to
stderr and, when log.dir is set, also to <log.dir>/onedeploy-agent.log.

Flags:
  -c, --config   the agent's configuration file

Exit codes: 0 stopped by a signal, 1 the agent failed, 2 the configuration
is invalid.`,
		Example: "  onedeploy agent\n  onedeploy agent -c ./agent.yaml\n  onedeploy agent validate\n  onedeploy agent history --limit 20",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.runAgent(cmd.Context(), configPath)
		},
	}
	cmd.PersistentFlags().StringVarP(&configPath, "config", "c", agent.DefaultConfigPath(), "path of the agent's configuration file")
	cmd.AddCommand(a.agentValidateCmd(&configPath), a.agentHistoryCmd(&configPath))
	return cmd
}

// loadAgentConfig reads the configuration and builds the client of the
// master; any error is a configuration error.
func loadAgentConfig(path string) (*agent.Config, *client.Client, error) {
	cfg, err := agent.LoadConfig(path)
	if err != nil {
		return nil, nil, &exitError{code: exitUsage, msg: err.Error()}
	}
	c, err := client.New(cfg.Master, cfg.Token(), cfg.CAFile)
	if err != nil {
		return nil, nil, &exitError{code: exitUsage, msg: fmt.Sprintf("%s: %v", path, err)}
	}
	return cfg, c, nil
}

// agentSecrets builds the agent's secrets provider of the configuration,
// reading its token; nil without a provider. Any error is a configuration
// error.
func agentSecrets(cfg *agent.Config, path string) (secrets.Reader, error) {
	if cfg.Secrets.Provider == "" {
		return nil, nil
	}
	o, err := secrets.NewOpenBao(cfg.Secrets.Params)
	if err != nil {
		return nil, &exitError{code: exitUsage, msg: fmt.Sprintf("%s: secrets: %v", path, err)}
	}
	return o, nil
}

func (a *app) runAgent(ctx context.Context, path string) error {
	cfg, c, err := loadAgentConfig(path)
	if err != nil {
		return err
	}
	reader, err := agentSecrets(cfg, path)
	if err != nil {
		return err
	}
	log, closeLog, err := agentLogger(cfg.Log, a.stderr)
	if err != nil {
		return &exitError{code: exitFailed, msg: err.Error()}
	}
	defer closeLog()
	log.Info("the agent starts", "name", cfg.Name, "master", cfg.Master, "serves", pairsText(cfg),
		"modules", cfg.Paths.Modules, "state", cfg.Paths.State, "secrets", secretsText(cfg.Secrets.Provider))
	for _, w := range cfg.Warnings() {
		log.Warn(w)
	}
	ag := agent.New(cfg, c, log)
	if reader != nil {
		ag.WithSecrets(reader)
	}
	if err := ag.Run(ctx); err != nil {
		log.Error("the agent failed", "error", err)
		return &exitError{code: exitFailed, msg: err.Error()}
	}
	log.Info("the agent stopped")
	return nil
}

// agentLogger logs to stderr and, with a log directory, also to
// <dir>/onedeploy-agent.log.
func agentLogger(cfg agent.Log, stderr io.Writer) (*slog.Logger, func(), error) {
	return newLogger(logSetup{level: cfg.Level, format: cfg.Format, dir: cfg.Dir, file: "onedeploy-agent.log", dirMode: 0o755}, stderr)
}

func pairsText(cfg *agent.Config) string {
	out := make([]string, len(cfg.Serves))
	for i, p := range cfg.Serves {
		out[i] = p.Product + "/" + p.Environment
	}
	return strings.Join(out, ", ")
}

func (a *app) agentValidateCmd(configPath *string) *cobra.Command {
	return &cobra.Command{
		Use:   "validate",
		Short: "Check the configuration of the agent and list its modules",
		Long: `Reads the agent's configuration file (-c, default: the standard place for
the current user) as a strict document and the token file it names, then
prints OK, the file, the name of the agent, the products and environments
it serves, its secrets provider, and every module found in the modules
directory with its version. A token file of the secrets provider that is
missing or cannot be read is an error. A file in the modules directory that
is not a usable module is listed as a warning, and so are a token file (the
agent's or the secrets provider's) that its group or anybody can read and
the number of task results the master refused for good (kept as
<paths.state>/tasks/<id>.refused for a person to look at). Neither the
master nor the secrets provider is contacted and no token is ever printed.

Exit codes: 0 the configuration is valid, 2 it is not or cannot be read.`,
		Example: "  onedeploy agent validate\n  onedeploy agent validate -c ./agent.yaml",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, _, err := loadAgentConfig(*configPath)
			if err != nil {
				return err
			}
			if _, err := agentSecrets(cfg, *configPath); err != nil {
				return err
			}
			fmt.Fprintf(a.stdout, "OK %s\n", *configPath)
			fmt.Fprintf(a.stdout, "  name: %s\n  master: %s\n  serves: %s\n  modules: %s\n  state: %s\n  secrets: %s\n",
				cfg.Name, cfg.Master, pairsText(cfg), cfg.Paths.Modules, cfg.Paths.State, secretsText(cfg.Secrets.Provider))
			infos, errs := modules.List(cmd.Context(), cfg.Paths.Modules)
			for _, i := range infos {
				if err := i.CompatError(); err != nil {
					errs = append(errs, err)
					continue
				}
				fmt.Fprintf(a.stdout, "  module %s %s\n", i.Name, i.Version)
			}
			if len(infos) == 0 && len(errs) == 0 {
				fmt.Fprintln(a.stdout, "  no modules found")
			}
			for _, err := range errs {
				fmt.Fprintf(a.stdout, "  warning: %v\n", err)
			}
			for _, w := range cfg.Warnings() {
				fmt.Fprintf(a.stdout, "  warning: %s\n", w)
			}
			if n, err := agent.RefusedResults(cfg.Paths.State); err != nil {
				fmt.Fprintf(a.stdout, "  warning: the tasks of the state directory: %v\n", err)
			} else if n > 0 {
				fmt.Fprintf(a.stdout, "  warning: %d results the master refused are kept in %s (*.refused)\n",
					n, filepath.Join(cfg.Paths.State, "tasks"))
			}
			return nil
		},
	}
}

func (a *app) agentHistoryCmd(configPath *string) *cobra.Command {
	var limit int
	var output string
	cmd := &cobra.Command{
		Use:   "history",
		Short: "Show the journal of the releases and removals on this host",
		Long: `Prints the agent's journal, <paths.state>/journal.log, newest first: one line
for every release and remove the agent carried out, successful or not, with
the version and commit before and after and the deployment it belonged to.
The journal is read from disk; the agent does not have to be running. When
the journal exceeds 10 MB it is renamed to journal.log.1 (one generation is
kept); both files are read.

Flags:
  -c, --config   the agent's configuration file
  --limit N      show at most N entries; 0 shows all (default 50)
  --output       table (default) or json

Exit codes: 0 ok, 1 the journal cannot be read, 2 a usage or configuration
error.`,
		Example: "  onedeploy agent history\n  onedeploy agent history --limit 10\n  onedeploy agent history --output json",
		Args:    cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			if output != "table" && output != "json" {
				return usageErrorf("--output %q: want table or json", output)
			}
			if limit < 0 {
				return usageErrorf("--limit %d: must be 0 or more", limit)
			}
			cfg, err := agent.LoadConfig(*configPath)
			if err != nil {
				return &exitError{code: exitUsage, msg: err.Error()}
			}
			entries, err := agent.ReadJournal(cfg.Paths.State, limit)
			if err != nil {
				return &exitError{code: exitFailed, msg: err.Error()}
			}
			if output == "json" {
				if entries == nil {
					entries = []agent.JournalEntry{}
				}
				return a.printJSON(entries)
			}
			return a.printJournal(entries)
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 50, "show at most this many entries; 0 shows all")
	cmd.Flags().StringVar(&output, "output", "table", "table or json")
	return cmd
}

func (a *app) printJSON(v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	fmt.Fprintln(a.stdout, string(data))
	return nil
}

func (a *app) printJournal(entries []agent.JournalEntry) error {
	tw := newTable(a.stdout)
	tw.row("TIME", "SERVICE", "ACTION", "FROM", "TO", "RESULT", "DEPLOYMENT")
	for _, e := range entries {
		result := "ok"
		if !e.OK {
			result = "failed: " + e.Error
		}
		depl := "-"
		if e.Deployment != 0 {
			depl = fmt.Sprint(e.Deployment)
		}
		tw.row(e.Time.UTC().Format(time.RFC3339), e.Product+"/"+e.Environment+"/"+state.UnitName(e.Service, e.Slot), e.Action,
			versionText(e.From), versionText(e.To), result, depl)
	}
	return tw.flush()
}

// versionText is "<version> (<commit, 12 characters>, modified tree)", or
// "-" for none.
func versionText(v *agent.Version) string {
	if v == nil {
		return "-"
	}
	var parts []string
	if v.Revision != "" {
		parts = append(parts, fmt.Sprintf("%.12s", v.Revision))
	}
	if v.Modified {
		parts = append(parts, "modified tree")
	}
	if len(parts) == 0 {
		return v.Version
	}
	return v.Version + " (" + strings.Join(parts, ", ") + ")"
}
