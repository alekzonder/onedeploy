package cli

import (
	"net/http"
	"net/url"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/alekzonder/onedeploy/internal/api"
)

func (a *app) auditCmd() *cobra.Command {
	var output string
	var limit int
	cmd := &cobra.Command{
		Use:   "audit [product [environment]]",
		Short: "Show the audit log: who changed what, and when",
		Long: `Lists the audit log of the master, newest first, of every environment, of
one product or of one environment. Every call that changes something is in
it: a release push, a plan made or cancelled, a plan applied, an agent
registered, disabled or enabled, also the calls the master refused. The
columns are the time (UTC), who made the call (the name of the token and
its kind: user, agent or publisher), the action (such as plan.apply), the
product/environment ("-" when the call concerned none), the result (ok or
refused) and a detail. Reading the audit log is not itself recorded.

Flags:
  --limit N      show at most N entries, from 1 to 1000 (default 50)
  -o, --output   text (default) or json (the API's JSON)

` + clientFileHelp + `

Exit codes: 0 ok, 1 the call failed, 2 a usage or configuration error.`,
		Example: "  onedeploy audit\n  onedeploy audit crafter production --limit 20\n  onedeploy audit crafter -o json",
		Args:    cobra.MaximumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkOutput(output); err != nil {
				return err
			}
			if len(args) > 0 {
				if err := checkNames(args[0], args[1:]...); err != nil {
					return err
				}
			}
			if err := checkLimit(limit); err != nil {
				return err
			}
			s, err := a.session(cmd.Context())
			if err != nil {
				return err
			}
			q := url.Values{"limit": {strconv.Itoa(limit)}}
			if len(args) > 0 {
				q.Set("product", args[0])
			}
			if len(args) > 1 {
				q.Set("environment", args[1])
			}
			var raw []byte
			if err := s.do(http.MethodGet, "/api/v1/audit?"+q.Encode(), nil, &raw); err != nil {
				return err
			}
			if output == outputJSON {
				return a.printRawJSON(raw)
			}
			var list []api.AuditEntry
			if err := decodeAnswer(raw, &list); err != nil {
				return err
			}
			return a.printAudit(list)
		},
	}
	addOutputFlag(cmd, &output)
	cmd.Flags().IntVar(&limit, "limit", 50, "show at most this many entries")
	return cmd
}

func (a *app) printAudit(list []api.AuditEntry) error {
	if len(list) == 0 {
		outf(a.stdout, "no audit entries\n")
		return nil
	}
	t := newTable(a.stdout)
	t.row("TIME", "WHO", "ACTION", "ENVIRONMENT", "RESULT", "DETAIL")
	for _, e := range list {
		who := e.Token
		if e.TokenKind != "" {
			who += " (" + e.TokenKind + ")"
		}
		where := e.Product
		if e.Environment != "" {
			where += "/" + e.Environment
		}
		result := "ok"
		if !e.OK {
			result = "refused"
		}
		t.row(timeText(e.Time), who, e.Action, orDash(where), result, orDash(e.Detail))
	}
	return t.flush()
}
