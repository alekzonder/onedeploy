package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/client"
)

func (a *app) releaseCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "release",
		Short: "Push a release to the master, ask it to check the registry, or show one",
		Long: `A release is the document onebuilder publishes for a commit of a product:
the product file of that commit and the artifacts built from it. The master
keeps every release it is given, numbered per product; one that cannot be
used is kept as rejected, with the reason.

A product with release.ref in the master's configuration has its releases
taken from the registry: the image <ref>:latest holds /release.yaml, and the
master looks at it every release.interval and when asked by "release
check". "release push" gives the master a document directly.

` + clientFileHelp,
		Example: "  onedeploy release push -f release.yaml\n  onedeploy release check crafter\n  onedeploy release show crafter latest",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	cmd.AddCommand(a.releasePushCmd(), a.releaseCheckCmd(), a.releaseShowCmd())
	return cmd
}

func (a *app) releasePushCmd() *cobra.Command {
	var file string
	cmd := &cobra.Command{
		Use:   "push -f <file> [product]",
		Short: "Send a release document to the master",
		Long: `Sends a release document to the master, which checks it and stores it as
the next release of the product. The product is the argument, else the
product key of the document. A document the master already has (the same
content) is not stored again.

Prints "release <n> of <product> accepted", or "already known as release
<n>". A release the master rejects is stored as rejected; the command prints
the reason and exits 1.

Flags:
  -f, --file   the release document; - reads it from stdin (required)

` + clientFileHelp + `

Exit codes: 0 accepted or already known, 1 rejected or the call failed,
2 a usage or configuration error.`,
		Example: "  onedeploy release push -f release.yaml\n  cat release.yaml | onedeploy release push -f - crafter",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if file == "" {
				return usageErrorf("give the release document with -f <file>, or -f - for stdin")
			}
			doc, err := a.readInput(file)
			if err != nil {
				return err
			}
			product, err := releaseProduct(doc, args)
			if err != nil {
				return err
			}
			s, err := a.session(cmd.Context())
			if err != nil {
				return err
			}
			return a.pushRelease(s, product, doc)
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "the release document; - reads stdin")
	return cmd
}

// readInput reads a file, or stdin for "-"; a file that cannot be read is
// a usage error.
func (a *app) readInput(file string) ([]byte, error) {
	var (
		data []byte
		err  error
	)
	if file == "-" {
		data, err = io.ReadAll(a.stdin)
	} else {
		data, err = os.ReadFile(file)
	}
	if err != nil {
		return nil, usageErrorf("read %s: %v", file, err)
	}
	return data, nil
}

// releaseProduct is the product of the argument, else the product key of
// the document, read leniently for just that key.
func releaseProduct(doc []byte, args []string) (string, error) {
	product := ""
	if len(args) == 1 {
		product = args[0]
	} else {
		var head struct {
			Product string `yaml:"product"`
		}
		_ = yaml.Unmarshal(doc, &head)
		product = head.Product
	}
	if product == "" {
		return "", usageErrorf("the document names no product: give the product as an argument")
	}
	return product, checkNames(product)
}

func (a *app) pushRelease(s *session, product string, doc []byte) error {
	var res api.PushResult
	err := s.c.Send(s.ctx, http.MethodPost, "/api/v1/products/"+product+"/releases", "application/yaml", bytes.NewReader(doc), &res)
	var ce *client.Error
	if errors.As(err, &ce) && ce.Status == http.StatusUnprocessableEntity {
		var body api.Error
		if json.Unmarshal(ce.Body, &body) == nil && body.Number > 0 {
			return &exitError{code: exitFailed, msg: safe(fmt.Sprintf("release %d of %s rejected: %s", body.Number, product, body.Error))}
		}
	}
	if err != nil {
		return s.fail(err)
	}
	if res.Added {
		outf(a.stdout, "release %d of %s accepted\n", res.Number, product)
	} else {
		outf(a.stdout, "already known as release %d\n", res.Number)
	}
	return nil
}

func (a *app) releaseCheckCmd() *cobra.Command {
	var output string
	cmd := &cobra.Command{
		Use:   "check <product>",
		Short: "Ask the master to look at the release image in the registry now",
		Long: `Asks the master to look at the image <release.ref>:latest of the product now,
instead of at its next release.interval (the "ping" a build system sends
after it published a release image). The master answers at once and looks
in the background: a new /release.yaml is taken as "release push" would
take it; "onedeploy releases <product>" shows it a moment later. Nothing
is lost if the ping is: the master looks every release.interval anyway.

A product without release.ref takes releases only by "release push": the
master answers 409. A user token or the publisher token of the product may
ask.

Prints "asked the master to check <ref> now".

Flags:
  -o, --output   text (default) or json (the API's JSON)

` + clientFileHelp + `

Exit codes: 0 asked, 1 the call failed (also: an unknown product, one
without release.ref), 2 a usage or configuration error.`,
		Example: "  onedeploy release check crafter\n  onedeploy release check crafter --output json",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkOutput(output); err != nil {
				return err
			}
			if err := checkNames(args[0]); err != nil {
				return err
			}
			s, err := a.session(cmd.Context())
			if err != nil {
				return err
			}
			var raw []byte
			if err := s.do(http.MethodPost, "/api/v1/products/"+args[0]+"/releases/check", nil, &raw); err != nil {
				return err
			}
			if output == outputJSON {
				return a.printRawJSON(raw)
			}
			var res api.CheckResult
			if err := decodeAnswer(raw, &res); err != nil {
				return err
			}
			outf(a.stdout, "asked the master to check %s now\n", res.Ref)
			return nil
		},
	}
	addOutputFlag(cmd, &output)
	return cmd
}

func (a *app) releaseShowCmd() *cobra.Command {
	var output string
	var document bool
	cmd := &cobra.Command{
		Use:   "show <product> <number|latest>",
		Short: "Show a release the master keeps",
		Long: `Shows one release of a product: its status (accepted or rejected, with the
reason), the commit, its subject, when it was made and received, and the
digest of its content. latest is the newest accepted release.

Flags:
  --document     print the stored document after the summary
  -o, --output   text (default) or json (the API's JSON, with the document)

` + clientFileHelp + `

Exit codes: 0 ok, 1 the call failed, 2 a usage or configuration error.`,
		Example: "  onedeploy release show crafter latest\n  onedeploy release show crafter 118 --document\n  onedeploy release show crafter 118 --output json",
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkOutput(output); err != nil {
				return err
			}
			if err := checkNames(args[0]); err != nil {
				return err
			}
			number := args[1]
			if number != "latest" {
				n, err := strconv.Atoi(number)
				if err != nil || n < 1 {
					return usageErrorf("release %q: want a number from 1 or latest", number)
				}
				number = strconv.Itoa(n)
			}
			s, err := a.session(cmd.Context())
			if err != nil {
				return err
			}
			var raw []byte
			if err := s.do(http.MethodGet, "/api/v1/products/"+args[0]+"/releases/"+number, nil, &raw); err != nil {
				return err
			}
			if output == outputJSON {
				return a.printRawJSON(raw)
			}
			var r api.Release
			if err := decodeAnswer(raw, &r); err != nil {
				return err
			}
			a.printRelease(r, document)
			return nil
		},
	}
	addOutputFlag(cmd, &output)
	cmd.Flags().BoolVar(&document, "document", false, "print the stored document after the summary")
	return cmd
}

func (a *app) printRelease(r api.Release, document bool) {
	outf(a.stdout, "release %d of %s  %s\n", r.Number, r.Product, r.Status)
	tw := newTable(a.stdout)
	tw.row("  commit", orDash(r.Revision))
	tw.row("  subject", orDash(r.Subject))
	tw.row("  created", timeText(r.Created))
	tw.row("  received", timeText(r.Received))
	tw.row("  digest", orDash(r.Digest))
	if r.Reason != "" {
		tw.row("  reason", r.Reason)
	}
	_ = tw.flush()
	if document {
		fmt.Fprint(a.stdout, safeText(r.Document))
		if !strings.HasSuffix(r.Document, "\n") {
			fmt.Fprintln(a.stdout)
		}
	}
}

func (a *app) releasesCmd() *cobra.Command {
	var output string
	var limit int
	cmd := &cobra.Command{
		Use:   "releases <product>",
		Short: "List the releases of a product",
		Long: `Lists the releases of a product the master keeps, newest first: the number,
accepted or rejected, the commit (first 7 characters), when the release was
made and the subject of the commit.

Flags:
  --limit N      show at most N releases (default 50)
  -o, --output   text (default) or json (the API's JSON)

` + clientFileHelp + `

Exit codes: 0 ok, 1 the call failed, 2 a usage or configuration error.`,
		Example: "  onedeploy releases crafter\n  onedeploy releases crafter --limit 5 --output json",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkOutput(output); err != nil {
				return err
			}
			if err := checkNames(args[0]); err != nil {
				return err
			}
			if err := checkLimit(limit); err != nil {
				return err
			}
			s, err := a.session(cmd.Context())
			if err != nil {
				return err
			}
			var raw []byte
			if err := s.do(http.MethodGet, fmt.Sprintf("/api/v1/products/%s/releases?limit=%d", args[0], limit), nil, &raw); err != nil {
				return err
			}
			if output == outputJSON {
				return a.printRawJSON(raw)
			}
			var list []api.Release
			if err := decodeAnswer(raw, &list); err != nil {
				return err
			}
			return a.printReleases(list)
		},
	}
	addOutputFlag(cmd, &output)
	cmd.Flags().IntVar(&limit, "limit", 50, "show at most this many releases")
	return cmd
}

func (a *app) printReleases(list []api.Release) error {
	if len(list) == 0 {
		fmt.Fprintln(a.stdout, "no releases")
		return nil
	}
	tw := newTable(a.stdout)
	tw.row("NUMBER", "STATUS", "COMMIT", "CREATED", "SUBJECT")
	for _, r := range list {
		tw.row(r.Number, r.Status, orDash(shortRevision(r.Revision)), timeText(r.Created), r.Subject)
	}
	return tw.flush()
}
