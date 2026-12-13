package cli

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/state"
)

// nextReady is the state of a set a release can be made of.
const nextReady = "ready"

func (a *app) releaseNextCmd() *cobra.Command {
	var output string
	cmd := &cobra.Command{
		Use:   "next <product>",
		Short: "Show the release the registry would make now",
		Long: `Looks at the registry through the master and shows the set of the product
(the images its services follow and the description image) beside the last
release: for every image its version and commit in the release and in the
registry, "new" where they differ or the release lacks the image. A row is
named by the last element of the image's path; rows that would share a name
show the whole ref. "NO RELEASE" stands for a product without a release.
The description is the last row.

After an empty line comes why the set cannot be read now, when the look
failed ("registry: <error>; this is the look of <time> UTC": the set shown
is the one read before), and the state of the set in one line: "ready: ..."
(a release can be made), "nothing new", "waiting: ..." (an image or a build
is not there yet) or "cannot be made: ..." (the set is unusable). A ready
set ends with the command that makes the release: "onedeploy release
create"; "create it anyway" when automation would not make it now (a build
is recorded as not done, or its report may still come).

Flags:
  -o, --output   text (default) or json (the API's JSON)

` + clientFileHelp + `

Exit codes: 0 the master answered (whatever the state of the set), 1 the
call failed (also: an unknown product, one without a registry section), 2 a
usage or configuration error.`,
		Example: "  onedeploy release next crafter\n  onedeploy release next crafter --output json",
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
			if err := s.do(http.MethodGet, nextPath(args[0]), nil, &raw); err != nil {
				return err
			}
			if output == outputJSON {
				return a.printRawJSON(raw)
			}
			var n api.NextRelease
			if err := decodeAnswer(raw, &n); err != nil {
				return err
			}
			printNextTable(a.stdout, n)
			outf(a.stdout, "\n")
			printRegistryError(a.stdout, n)
			if n.ManifestWait != "" {
				outf(a.stdout, "%s\n", safe(n.ManifestWait))
			} else {
				outf(a.stdout, "%s\n", n.Line)
			}
			if n.State == nextReady {
				anyway := ""
				if n.Held != "" {
					anyway = " anyway"
				}
				outf(a.stdout, "create it%s:  onedeploy release create %s\n", anyway, n.Product)
			}
			return nil
		},
	}
	addOutputFlag(cmd, &output)
	return cmd
}

func (a *app) releaseCreateCmd() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "create <product> [--yes]",
		Short: "Make a release of the versions the registry holds now",
		Long: `Asks the master to look at the registry, shows what "release next" shows
(without the line that says how to create it) and, after a confirmation,
makes the release of exactly the set shown: when the registry changed in the
meantime the master refuses and says so. It works in either release mode.

A set that is not ready ("nothing new", "waiting: ...", "cannot be made:
...") makes no release and takes no number: the command prints "no release
made: <reason>" and exits 1. A ready set that automation would not make now
(a build is recorded as not done, or its report may still come) is made
after "automation would not make this release: <reason>" and the question:
the person decides.

Without --yes the input must be a terminal and the command asks on stderr
"Make a release of <product> from these versions? [y/N]"; anything but y or
yes is exit 1 and nothing is made. With --yes, when the newest look at the
registry failed (the "registry:" line), nothing is made and the command
exits 1: run it without --yes to decide from the set of the last look that
worked. It prints "release <n> of <product>
made". The release is recorded as made by "create" with the name of the
token.

Flags:
  --yes   do not ask for a confirmation

` + clientFileHelp + `

Exit codes: 0 the release was made, 1 no release was made (the set is not
ready, the answer was not yes, the registry changed, the newest look failed
with --yes, the call failed), 2 a
usage or configuration error (also: no --yes and the input is not a
terminal).`,
		Example: "  onedeploy release create crafter\n  onedeploy release create crafter --yes",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkNames(args[0]); err != nil {
				return err
			}
			if !yes && !isTerminal(a.stdin) {
				return usageErrorf("refusing to make a release without --yes: the input is not a terminal")
			}
			s, err := a.session(cmd.Context())
			if err != nil {
				return err
			}
			return a.createRelease(s, args[0], yes)
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "do not ask for a confirmation")
	return cmd
}

func nextPath(product string) string {
	return "/api/v1/products/" + product + "/releases/next"
}

// createRelease shows the next set, asks unless yes and makes the release
// of the set shown (by its key).
func (a *app) createRelease(s *session, product string, yes bool) error {
	var n api.NextRelease
	if err := s.do(http.MethodGet, nextPath(product), nil, &n); err != nil {
		return err
	}
	printNextTable(a.stdout, n)
	outf(a.stdout, "\n")
	printRegistryError(a.stdout, n)
	if n.State != nextReady {
		outf(a.stdout, "%s\n", n.Line)
		return &exitError{code: exitFailed, msg: safe("no release made: " + n.Line)}
	}
	if yes && n.RegistryError != "" {
		// A script cannot weigh the registry line: only a person decides
		// from the set of a look before the newest one.
		return &exitError{code: exitFailed, msg: safe("no release made: the newest look at the registry failed: " + n.RegistryError +
			"; run without --yes to decide from the set of the last look that worked")}
	}
	if n.Held != "" {
		outf(a.stdout, "automation would not make this release: %s\n", n.Line)
	} else {
		outf(a.stdout, "%s\n", n.Line)
	}
	if !yes {
		if err := a.ask("Make a release of "+product+" from these versions?", "no release made"); err != nil {
			return err
		}
	}
	var made api.CreatedRelease
	if err := s.do(http.MethodPost, nextPath(product), api.CreateRequest{Key: n.Key}, &made); err != nil {
		return err
	}
	outf(a.stdout, "release %d of %s made\n", made.Number, product)
	return nil
}

func printRegistryError(w io.Writer, n api.NextRelease) {
	if n.RegistryError == "" {
		return
	}
	if n.Looked == nil {
		outf(w, "registry: %s\n", n.RegistryError)
		return
	}
	outf(w, "registry: %s; this is the look of %s UTC\n", n.RegistryError, timeText(*n.Looked))
}

// nextRow is a line of the table of "release next".
type nextRow struct {
	name           string
	relVer, relCom string
	regVer, regCom string
	mark           string
}

// printNextTable writes the images of the next release beside the last
// release: name, version and commit in the release, version and commit in
// the registry, "new". Every cell is escaped.
func printNextTable(w io.Writer, n api.NextRelease) {
	counts := map[string]int{}
	for _, im := range n.Images {
		counts[lastElement(im.Ref)]++
	}
	rows := make([]nextRow, 0, len(n.Images))
	for _, im := range n.Images {
		name := lastElement(im.Ref)
		if counts[name] > 1 {
			name = im.Ref
		}
		r := nextRow{name: safe(name)}
		r.relVer, r.relCom = imageCells(im.Release)
		r.regVer, r.regCom = imageCells(im.Registry)
		if im.New {
			r.mark = "new"
		}
		rows = append(rows, r)
	}
	head := "NO RELEASE"
	if n.Last > 0 {
		head = fmt.Sprintf("RELEASE %d", n.Last)
	}
	var wName, wRelVer, wRelCom, wRegVer, wRegCom int
	for _, r := range rows {
		wName = max(wName, width(r.name))
		wRelVer, wRelCom = max(wRelVer, width(r.relVer)), max(wRelCom, width(r.relCom))
		wRegVer, wRegCom = max(wRegVer, width(r.regVer)), max(wRegCom, width(r.regCom))
	}
	wName += 2
	wRelVer += 2
	wRelCom += 4
	if wRelVer+wRelCom < len(head)+2 {
		wRelCom = len(head) + 2 - wRelVer
	}
	var b strings.Builder
	b.WriteString(pad("", wName) + pad(head, wRelVer+wRelCom) + "IN REGISTRY\n")
	for _, r := range rows {
		line := pad(r.name, wName) + pad(r.relVer, wRelVer) + pad(r.relCom, wRelCom) + pad(r.regVer, wRegVer+2)
		if r.mark != "" {
			line += pad(r.regCom, wRegCom+3) + r.mark
		} else {
			line += r.regCom
		}
		b.WriteString(strings.TrimRight(line, " ") + "\n")
	}
	_, _ = io.WriteString(w, b.String())
}

// imageCells are the version and the commit text of an image, escaped;
// "-" and nothing when the image is absent.
func imageCells(im *api.ReleaseImage) (version, commit string) {
	if im == nil || im.Version == "" {
		return "-", ""
	}
	return safe(im.Version), safe(state.CommitText(im.Revision, im.Modified))
}

func lastElement(ref string) string {
	return ref[strings.LastIndex(ref, "/")+1:]
}

func width(s string) int { return utf8.RuneCountInString(s) }

func pad(s string, w int) string {
	if n := w - width(s); n > 0 {
		return s + strings.Repeat(" ", n)
	}
	return s
}

// hintNewVersions says on stderr that the registry holds versions newer
// than the last release of the product, by what the master remembers of
// its last look (the registry is not asked). Any failure, a product
// without a registry section included, prints nothing.
func (a *app) hintNewVersions(s *session, product string) {
	var n api.NextRelease
	path := nextPath(product) + "?" + url.Values{"remembered": {"true"}}.Encode()
	if err := s.c.Do(s.ctx, http.MethodGet, path, nil, &n); err != nil {
		return
	}
	if n.ManifestWait != "" {
		outf(a.stderr, "%s: %s\n", product, safe(n.ManifestWait))
		return
	}
	if !n.New {
		return
	}
	if n.Last == 0 {
		outf(a.stderr, "%s: the registry holds versions and no release is made yet: onedeploy release next %s\n", product, product)
		return
	}
	outf(a.stderr, "%s: the registry holds versions newer than release %d: onedeploy release next %s\n", product, n.Last, product)
}
