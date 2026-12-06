package cli

import (
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/client"
	"github.com/alekzonder/onedeploy/internal/names"
)

func (a *app) stateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "state",
		Short: "Get the state of an environment",
		Long: `A state is the full desired state of one environment of a product: every
service with its module, artifact, placement, secrets and params. Every
apply records one as the next revision of the environment.

` + clientFileHelp,
		Example: "  onedeploy state get crafter testing\n  onedeploy state get crafter testing --release 118 > state.yaml",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	cmd.AddCommand(a.stateGetCmd())
	return cmd
}

func (a *app) stateGetCmd() *cobra.Command {
	var revision, release int
	cmd := &cobra.Command{
		Use:   "get <product> <environment>",
		Short: "Print the state document of an environment",
		Long: `Prints a state document as YAML: by default the desired revision of the
environment, with --revision a past one, with --release the state the
release would give the environment, without a revision: a draft to edit and
plan with "onedeploy plan -f". A service with keep_versions has its
keep_versions and its kept versions in it.

The state of a release takes the pins of the environment, as a plan from
the release does. Each pin it took is said on stderr, never in the
document on stdout (so "> state.yaml" stays a clean state):
  service web: pinned to version 12 (release 118 has 14)
  the state holds the pinned versions; run "onedeploy unpin <product>
  <environment> <service>" first to get the release's own
A file planned with "plan -f" keeps the pinned versions as exact ones: a
later unpin does not change them.

Flags:
  --revision N   the state of revision N
  --release N    the state release N would give (a draft)

` + clientFileHelp + `

Exit codes: 0 ok, 1 the call failed (also: nothing applied yet), 2 a usage
or configuration error.`,
		Example: "  onedeploy state get crafter testing\n  onedeploy state get crafter testing --revision 40\n  onedeploy state get crafter testing --release 118 > state.yaml",
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkNames(args[0], args[1]); err != nil {
				return err
			}
			q := url.Values{}
			switch {
			case revision != 0 && release != 0:
				return usageErrorf("give --revision or --release, not both")
			case revision < 0 || release < 0:
				return usageErrorf("--revision and --release must be numbers from 1")
			case revision > 0:
				q.Set("revision", strconv.Itoa(revision))
			case release > 0:
				q.Set("release", strconv.Itoa(release))
			}
			s, err := a.session(cmd.Context())
			if err != nil {
				return err
			}
			path := pairPath(args[0], args[1]) + "/state"
			if len(q) > 0 {
				path += "?" + q.Encode()
			}
			var ans client.Answer
			if err := s.do(http.MethodGet, path, nil, &ans); err != nil {
				return err
			}
			if _, err := io.WriteString(a.stdout, safeText(string(ans.Body))); err != nil {
				return err
			}
			a.printPinned(ans.Header, args[0], args[1], release)
			return nil
		},
	}
	cmd.Flags().IntVar(&revision, "revision", 0, "print the state of this revision")
	cmd.Flags().IntVar(&release, "release", 0, "print the state this release would give (a draft without a revision)")
	return cmd
}

func (a *app) historyCmd() *cobra.Command {
	var output, service string
	var limit int
	cmd := &cobra.Command{
		Use:   "history <product> <environment>",
		Short: "Show the revisions of an environment",
		Long: `Shows the revisions of an environment, newest first: the number, when it was
recorded, its source, who applied it, the deployment that recorded it and
how it ended, then one line per service that changed from the previous
revision (+ created, ~ updated, - removed; a version with the first 7
characters of its commit; for a service with keep_versions, the kept
versions when they changed: "kept 7, 6 (was 6, 5)").

With --service only the revisions that changed that service are shown, with
only its line: which versions and commits of the service were here, and
when.

Flags:
  --service S    only the revisions that changed service S
  --limit N      show at most N revisions (default 50)
  -o, --output   text (default) or json (the API's JSON)

` + clientFileHelp + `

Exit codes: 0 ok, 1 the call failed, 2 a usage or configuration error.`,
		Example: "  onedeploy history crafter testing\n  onedeploy history crafter testing --service dev\n  onedeploy history crafter testing --output json",
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkOutput(output); err != nil {
				return err
			}
			if err := checkNames(args[0], args[1]); err != nil {
				return err
			}
			if err := checkLimit(limit); err != nil {
				return err
			}
			if service != "" {
				if err := names.Check("service", service); err != nil {
					return usageErrorf("--service: %v", err)
				}
			}
			s, err := a.session(cmd.Context())
			if err != nil {
				return err
			}
			q := url.Values{"limit": {strconv.Itoa(limit)}}
			if service != "" {
				q.Set("service", service)
			}
			var raw []byte
			if err := s.do(http.MethodGet, pairPath(args[0], args[1])+"/revisions?"+q.Encode(), nil, &raw); err != nil {
				return err
			}
			if output == outputJSON {
				return a.printRawJSON(raw)
			}
			var list []api.Revision
			if err := decodeAnswer(raw, &list); err != nil {
				return err
			}
			a.printHistory(list)
			return nil
		},
	}
	addOutputFlag(cmd, &output)
	cmd.Flags().StringVar(&service, "service", "", "only the revisions that changed this service")
	cmd.Flags().IntVar(&limit, "limit", 50, "show at most this many revisions")
	return cmd
}

func (a *app) printHistory(list []api.Revision) {
	if len(list) == 0 {
		fmt.Fprintln(a.stdout, "no revisions")
		return
	}
	for _, r := range list {
		outf(a.stdout, "revision %d  %s  %s  by %s", r.Number, timeText(r.Created), r.Source, r.By)
		if r.DeploymentID != 0 {
			outf(a.stdout, "  deployment %d %s", r.DeploymentID, r.DeploymentStatus)
		}
		fmt.Fprintln(a.stdout)
		for _, c := range r.Changes {
			outf(a.stdout, "  %s\n", c)
		}
	}
}

// printPinned says on stderr which pins a state of a release took, from
// the headers of the answer; nothing when it took none.
func (a *app) printPinned(h http.Header, product, environment string, release int) {
	pinned, err := url.ParseQuery(h.Get(api.PinnedHeader))
	if err != nil || len(pinned) == 0 {
		return
	}
	own, _ := url.ParseQuery(h.Get(api.ReleaseVersionsHeader))
	for _, svc := range slices.Sorted(maps.Keys(pinned)) {
		if v := own.Get(svc); v != "" {
			outf(a.stderr, "service %s: pinned to version %s (release %d has %s)\n", svc, pinned.Get(svc), release, v)
		} else {
			outf(a.stderr, "service %s: pinned to version %s\n", svc, pinned.Get(svc))
		}
	}
	outf(a.stderr, "the state holds the pinned versions; run \"onedeploy unpin %s %s <service>\" first to get the release's own\n",
		product, environment)
}
