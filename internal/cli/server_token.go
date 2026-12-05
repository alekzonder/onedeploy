package cli

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/intake"
	"github.com/alekzonder/onedeploy/internal/names"
	"github.com/alekzonder/onedeploy/internal/reconciler"
	"github.com/alekzonder/onedeploy/internal/server/config"
	"github.com/alekzonder/onedeploy/internal/store"
)

func (a *app) serverTokenCmd(configPath *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "token",
		Short: "Create, list and revoke the tokens of the master",
		Long: `Tokens authenticate people (user), agents (agent) and the builder of a
product, which may only send its reports of builds (publisher). The
commands open the database of the master, <paths.data>/onedeploy.db of its
configuration, directly: the master does not have to be running. A token is shown once, when it is created; only its
SHA-256 hash is stored.`,
		Example: "  onedeploy server token create --kind user --name alice\n  onedeploy server token list\n  onedeploy server token revoke 3",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	cmd.AddCommand(a.tokenCreateCmd(configPath), a.tokenListCmd(configPath), a.tokenRevokeCmd(configPath))
	return cmd
}

func openStore(configPath string) (*config.Config, *store.Store, error) {
	c, err := config.Load(configPath)
	if err != nil {
		return nil, nil, &exitError{code: exitUsage, msg: err.Error()}
	}
	s, err := store.Open(filepath.Join(c.Paths.Data, "onedeploy.db"))
	if err != nil {
		return nil, nil, &exitError{code: exitFailed, msg: err.Error()}
	}
	return c, s, nil
}

func usageErrorf(format string, args ...any) error {
	return &exitError{code: exitUsage, msg: fmt.Sprintf(format, args...)}
}

// parseServe turns <product>/<environment> into a pair of the config.
func parseServe(c *config.Config, v string) (api.Pair, error) {
	prod, env, ok := strings.Cut(v, "/")
	if !ok || prod == "" || env == "" {
		return api.Pair{}, usageErrorf("--serve %q: want <product>/<environment>", v)
	}
	if _, ok := c.Products[prod].Environments[env]; !ok {
		return api.Pair{}, usageErrorf("--serve %q: the configuration has no environment %s of product %s", v, env, prod)
	}
	return api.Pair{Product: prod, Environment: env}, nil
}

func (a *app) tokenCreateCmd(configPath *string) *cobra.Command {
	var kind, name string
	var serve []string
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a token and print it",
		Long: `Creates a token and prints its plain text alone on stdout, so that a script
can capture it; a note on stderr says it is shown only once. Only the hash is
stored.

Flags:
  --kind    user, agent or publisher (required); a publisher token may only
            send the builder's reports of its product
            (POST /api/v1/products/<product>/builds/report); pushing a
            release and "release check" take a user token
  --name    a user name, an agent name, or, for a publisher, a product of the
            configuration (required); no token of any kind can be named
            automation, the name plans and deployments of automation
            carry, nor registry, the name of the releases taken from the
            registry (so a product of these names gets no publisher token)
  --serve   <product>/<environment> an agent may serve; required for and only
            allowed with --kind agent; may be repeated. It must name an
            environment of the configuration.
  -c        the master's configuration file

Exit codes: 0 ok, 1 the database failed, 2 a usage or configuration error.`,
		Example: `  onedeploy server token create --kind user --name alice
  onedeploy server token create --kind agent --name web-1 --serve crafter/testing --serve crafter/production
  onedeploy server token create --kind publisher --name crafter`,
		Args: cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			c, err := config.Load(*configPath)
			if err != nil {
				return &exitError{code: exitUsage, msg: err.Error()}
			}
			pairs, err := a.checkTokenFlags(c, store.TokenKind(kind), name, serve)
			if err != nil {
				return err
			}
			_, s, err := openStore(*configPath)
			if err != nil {
				return err
			}
			defer func() { _ = s.Close() }()
			plain, _, err := s.CreateToken(store.TokenKind(kind), name, pairs)
			if err != nil {
				return &exitError{code: exitFailed, msg: err.Error()}
			}
			fmt.Fprintln(a.stdout, plain)
			fmt.Fprintln(a.stderr, "this token is shown only once; only its hash is stored")
			return nil
		},
	}
	cmd.Flags().StringVar(&kind, "kind", "", "kind of the token: user, agent or publisher")
	cmd.Flags().StringVar(&name, "name", "", "user name, agent name, or product of a publisher")
	cmd.Flags().StringArrayVar(&serve, "serve", nil, "<product>/<environment> the agent may serve (agent only, repeatable)")
	return cmd
}

func (a *app) checkTokenFlags(c *config.Config, kind store.TokenKind, name string, serve []string) ([]api.Pair, error) {
	switch kind {
	case store.KindUser, store.KindAgent, store.KindPublisher:
	default:
		return nil, usageErrorf("--kind %q: want user, agent or publisher", kind)
	}
	if name == "" {
		return nil, usageErrorf("--name is required")
	}
	if kind == store.KindPublisher {
		if _, ok := c.Products[name]; !ok {
			return nil, usageErrorf("--name %q: a publisher token names a product of the configuration", name)
		}
	} else if err := names.Check(string(kind), name); err != nil {
		return nil, &exitError{code: exitUsage, msg: err.Error()}
	}
	if name == reconciler.By {
		return nil, usageErrorf("--name %q is reserved: plans and deployments of automation carry it", name)
	}
	if name == intake.By {
		return nil, usageErrorf("--name %q is reserved: the audit log names the releases taken from the registry by it", name)
	}
	if kind != store.KindAgent {
		if len(serve) > 0 {
			return nil, usageErrorf("--serve is only allowed with --kind agent")
		}
		return nil, nil
	}
	if len(serve) == 0 {
		return nil, usageErrorf("--kind agent needs at least one --serve <product>/<environment>")
	}
	var pairs []api.Pair
	for _, v := range serve {
		p, err := parseServe(c, v)
		if err != nil {
			return nil, err
		}
		pairs = append(pairs, p)
	}
	return pairs, nil
}

type tokenRow struct {
	ID      int64      `json:"id"`
	Kind    string     `json:"kind"`
	Name    string     `json:"name"`
	Pairs   []api.Pair `json:"pairs"`
	Created string     `json:"created"`
	Revoked *string    `json:"revoked"`
}

func (a *app) tokenListCmd(configPath *string) *cobra.Command {
	var output string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the tokens",
		Long: `Lists every token, revoked ones included: id, kind, name, the pairs an agent
may serve, when it was created and when it was revoked. Neither the plain text
of a token nor its hash is ever shown.

Flags:
  --output  text (default) or json
  -c        the master's configuration file`,
		Example: "  onedeploy server token list\n  onedeploy server token list --output json",
		Args:    cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			if output != "text" && output != "json" {
				return usageErrorf("--output %q: want text or json", output)
			}
			_, s, err := openStore(*configPath)
			if err != nil {
				return err
			}
			defer func() { _ = s.Close() }()
			toks, err := s.ListTokens()
			if err != nil {
				return &exitError{code: exitFailed, msg: err.Error()}
			}
			rows := make([]tokenRow, 0, len(toks))
			for _, t := range toks {
				r := tokenRow{ID: t.ID, Kind: string(t.Kind), Name: t.Name, Pairs: t.Pairs,
					Created: t.Created.UTC().Format(time.RFC3339)}
				if r.Pairs == nil {
					r.Pairs = []api.Pair{}
				}
				if t.Revoked != nil {
					v := t.Revoked.UTC().Format(time.RFC3339)
					r.Revoked = &v
				}
				rows = append(rows, r)
			}
			if output == "json" {
				enc := json.NewEncoder(a.stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(rows)
			}
			tw := tabwriter.NewWriter(a.stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tKIND\tNAME\tPAIRS\tCREATED\tREVOKED")
			for _, r := range rows {
				var ps []string
				for _, p := range r.Pairs {
					ps = append(ps, p.Product+"/"+p.Environment)
				}
				pairs, revoked := "-", "-"
				if len(ps) > 0 {
					pairs = strings.Join(ps, ",")
				}
				if r.Revoked != nil {
					revoked = *r.Revoked
				}
				fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\n", r.ID, r.Kind, r.Name, pairs, r.Created, revoked)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&output, "output", "text", "output format: text or json")
	return cmd
}

func (a *app) tokenRevokeCmd(configPath *string) *cobra.Command {
	return &cobra.Command{
		Use:   "revoke <id>",
		Short: "Revoke a token",
		Long: `Revokes the token with the id that "token list" shows. The token stops
working at once. Revoking an agent token also deletes the agent of that name
and the services it reported. An unknown or already revoked id is an error.

Exit codes: 0 ok, 1 the id is unknown or already revoked, 2 a usage error.`,
		Example: "  onedeploy server token revoke 3",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 1 {
				return usageErrorf("revoke takes exactly one argument, the id of a token")
			}
			return nil
		},
		RunE: func(_ *cobra.Command, args []string) error {
			id, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil || id < 1 {
				return usageErrorf("token id %q: want a positive number", args[0])
			}
			_, s, err := openStore(*configPath)
			if err != nil {
				return err
			}
			defer func() { _ = s.Close() }()
			if err := s.RevokeToken(id); err != nil {
				return &exitError{code: exitFailed, msg: err.Error()}
			}
			fmt.Fprintf(a.stdout, "revoked token %d\n", id)
			return nil
		},
	}
}
