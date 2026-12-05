package intake

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/alekzonder/onedeploy/internal/release"
	"github.com/alekzonder/onedeploy/internal/state"
	"github.com/alekzonder/onedeploy/internal/store"
)

// The states of a set against the last release (Decision.State).
const (
	StateReady      = "ready"       // a release can be made of it
	StateNothingNew = "nothing-new" // the last release has these versions
	StateWaiting    = "waiting"     // SetWaiting
	StateUnusable   = "unusable"    // SetUnusable
	StateUnread     = "unread"      // the registry has not been read yet
)

// Why automation may release a ready set (Decision.Rule).
const (
	RuleReport   = "report"   // a clean report is in force
	RuleRegistry = "registry" // no report named the versions within wait, and every build is done
)

// Why automation may not release a ready set (Decision.Held).
const (
	HeldBuild  = "build"  // a build is recorded as not done, or the builds could not be read
	HeldReport = "report" // the report of the build may still come
)

// heldBuildsShown is how many builds not done a decision names.
const heldBuildsShown = 3

// Input is what a decision on a set is made of.
type Input struct {
	Set        *Set
	Last       *release.Release // the last release; nil when none
	Outcomes   []store.BuildOutcome
	Report     *store.BuildReport
	Since, Now time.Time
	Wait       time.Duration
}

// Decision is what may happen to a set.
type Decision struct {
	State  string             // the set against the last release
	Reason string             // StateWaiting, StateUnusable: Set.Reason
	Rule   string             // StateReady: RuleReport or RuleRegistry; "" when held
	Held   string             // StateReady without a rule: HeldBuild or HeldReport
	Text   string             // StateReady: what the rule or the hold says
	Report *store.BuildReport // RuleReport: the report whose commit the release carries
}

// Decide judges a set against the last release, the outcomes of the
// builds and the last report:
//  1. a clean report, not used, received less than Wait ago releases it
//     (also while a build is recorded as not done: the report says what
//     it built);
//  2. otherwise a build recorded as not done, or a report whose builds
//     could not be read, holds it, for as long as that stays recorded;
//  3. otherwise a set that has not changed for Wait releases it;
//  4. otherwise it waits for the report until Since + Wait.
func Decide(in Input) Decision {
	switch {
	case in.Set == nil:
		return Decision{State: StateUnread}
	case in.Set.State == SetWaiting:
		return Decision{State: StateWaiting, Reason: in.Set.Reason}
	case in.Set.State != SetReady:
		return Decision{State: StateUnusable, Reason: in.Set.Reason}
	case in.Last != nil && in.Set.Key() == KeyOf(in.Last):
		return Decision{State: StateNothingNew}
	}
	if r := in.Report; r != nil && r.Clean && r.BuildsError == "" && !r.Used && in.Now.Sub(r.Received) < in.Wait {
		what := "the last report"
		if r.Revision != "" {
			what = short(r.Revision)
		}
		return Decision{State: StateReady, Rule: RuleReport, Report: r, Text: "every build of " + what + " is done"}
	}
	if notDone := notDone(in.Outcomes, in.Report); len(notDone) > 0 {
		text := strings.Join(notDone[:min(len(notDone), heldBuildsShown)], "; ")
		if more := len(notDone) - heldBuildsShown; more > 0 {
			text += fmt.Sprintf(" (and %d more)", more)
		}
		return Decision{State: StateReady, Held: HeldBuild, Text: text}
	}
	if in.Now.Sub(in.Since) >= in.Wait {
		return Decision{State: StateReady, Rule: RuleRegistry,
			Text: fmt.Sprintf("no report named these versions within %s, and no build is recorded as not done", in.Wait)}
	}
	return Decision{State: StateReady, Held: HeldReport, Text: "the report of the build until " + hhmm(in.Since.Add(in.Wait))}
}

// notDone lists what holds a set by a build: the builds of a report that
// could not be read, then every build recorded as not done, by name.
func notDone(outcomes []store.BuildOutcome, rep *store.BuildReport) []string {
	var out []string
	if rep != nil && rep.BuildsError != "" {
		what := "the last report"
		if rep.Revision != "" {
			what = short(rep.Revision)
		}
		out = append(out, fmt.Sprintf("the builds of %s could not be read (reported %s)", what, hhmm(rep.Received)))
	}
	var builds []store.BuildOutcome
	for _, o := range outcomes {
		if !o.Done {
			builds = append(builds, o)
		}
	}
	slices.SortFunc(builds, func(a, b store.BuildOutcome) int { return strings.Compare(a.Build, b.Build) })
	for _, o := range builds {
		at := ""
		if o.Revision != "" {
			at = " at " + short(o.Revision)
		}
		out = append(out, fmt.Sprintf("%s %s%s (reported %s)", o.Build, o.Status, at, hhmm(o.Reported)))
	}
	return out
}

// short is a commit as it is shown: its first 7 characters.
func short(commit string) string { return state.ShortCommit(commit) }

// hhmm is a time as a decision shows it: "10:22 UTC".
func hhmm(t time.Time) string { return t.UTC().Format("15:04") + " UTC" }

// Line is the decision in one line, as a person reads it.
func (d Decision) Line() string {
	switch d.State {
	case StateReady:
		switch d.Held {
		case HeldBuild:
			return "waiting: " + d.Text
		case HeldReport:
			return "waiting for " + d.Text
		}
		return "ready: " + d.Text
	case StateWaiting:
		return "waiting: " + d.Reason
	case StateUnusable:
		return "cannot be made: " + d.Reason
	case StateNothingNew:
		return "nothing new"
	}
	return "the registry has not been read yet"
}

// The refusals of Create; the error returned wraps one of them and says
// it for a person.
var (
	ErrNoRegistry   = errors.New("the product has no registry section")
	ErrNotRead      = errors.New("the registry has not been read yet")
	ErrSetChanged   = errors.New("the registry changed since it was shown")
	ErrNothingNew   = errors.New("nothing new")
	ErrCannotBeMade = errors.New("a release cannot be made of the set")
)

// refusal is a refusal of Create: its kind and the text for a person.
type refusal struct {
	kind error
	text string
}

func (r *refusal) Error() string { return r.text }
func (r *refusal) Unwrap() error { return r.kind }

func refuse(kind error, format string, args ...any) error {
	return &refusal{kind: kind, text: fmt.Sprintf(format, args...)}
}

// noRegistry is the refusal of a product without a registry section.
func noRegistry(product string) error {
	return refuse(ErrNoRegistry, `product %s has no registry section: releases come only by "onedeploy release push"`, product)
}
