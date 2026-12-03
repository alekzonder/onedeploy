// Package notify tells people what the master does, through "onenotify
// send": the texts of the notifications (this file) and the sender. The
// host name in front of a title is added by onenotify.
//
// A text is built from data that partly comes from outside (names,
// versions, commit messages, module errors, log lines): control
// characters are dropped (newlines and tabs stay), a title stays on one
// line, a text is cut to maxText bytes. A text carries versions of
// secrets at most, never a value.
package notify

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/reconciler"
	"github.com/alekzonder/onedeploy/internal/state"
)

// The levels of onenotify.
const (
	LevelInfo    = "info"
	LevelOK      = "ok"
	LevelWarning = "warning"
	LevelError   = "error"
)

// The kinds that are not events of automation (those are the
// reconciler's Event kinds).
const (
	KindReleaseRejected = "release-rejected"
	KindAgentOffline    = "agent-offline"
	KindAgentOnline     = "agent-online"
)

// Kinds are every kind of notification, in the order of the
// documentation; notify.on of the configuration names some of them.
var Kinds = []string{KindReleaseRejected, reconciler.EventPlanReady, reconciler.EventPlanFailed,
	reconciler.EventApplySucceeded, reconciler.EventApplyFailed, KindAgentOffline, KindAgentOnline}

// maxText is the longest text, in bytes.
const maxText = 4000

// cutMark ends a text that was cut.
const cutMark = "\n… (cut)"

// maxServices is how many changed services a text lists.
const maxServices = 30

// Message is one notification.
type Message struct {
	// Kind is one of Kinds; notify.on filters by it.
	Kind  string
	Title string
	Text  string
	Level string
}

// Release is the release a plan's source names, as the store has it.
type Release struct {
	Number  int
	Commit  string // the full commit; may be empty
	Subject string // the first line of its message; may be empty
}

// Details is what the text of an event needs beyond the event: the
// server reads it from the store.
type Details struct {
	// Approve is true when the environment's deploy mode is approve.
	Approve bool
	// Release is the release of the plan's source; nil for another
	// source.
	Release *Release
	// StepLog is the last lines of the log of the failed step
	// (apply-failed), oldest first.
	StepLog []string
}

// Text is the notification of an event of automation. For apply-failed
// the event's deployment carries its steps.
func Text(e reconciler.Event, d Details) Message {
	pair := e.Product + "/" + e.Environment
	var b text
	switch e.Kind {
	case reconciler.EventPlanReady:
		b.changes(e.Plan)
		b.source(e.Plan, d.Release)
		for _, w := range planWarnings(e.Plan) {
			b.line("warning: %s", w)
		}
		if d.Approve && e.Plan != nil {
			b.line("apply: onedeploy apply %d", e.Plan.ID)
		} else {
			b.line("applying now")
		}
		return b.message(e.Kind, LevelInfo, "PLAN "+pair)
	case reconciler.EventPlanFailed:
		b.source(e.Plan, d.Release)
		b.failedChecks(e.Plan)
		b.line("retry: onedeploy plan %s %s", e.Product, e.Environment)
		return b.message(e.Kind, LevelError, "PLAN FAILED "+pair)
	case reconciler.EventApplySucceeded:
		b.changes(e.Plan)
		b.source(e.Plan, d.Release)
		b.deployment(e.Deployment)
		return b.message(e.Kind, LevelOK, "APPLIED "+pair)
	case reconciler.EventApplyFailed:
		b.failure(e.Deployment, d.StepLog)
		b.source(e.Plan, d.Release)
		b.line("retry: onedeploy retry %s %s", e.Product, e.Environment)
		b.line("rollback: onedeploy rollback %s %s", e.Product, e.Environment)
		return b.message(e.Kind, LevelError, "APPLY FAILED "+pair)
	}
	b.line("%s", e.Text)
	return b.message(e.Kind, LevelInfo, strings.ToUpper(e.Kind)+" "+pair)
}

// ReleaseRejected is the notification of a rejected release newly stored;
// rel carries the commit the document names, nil when it names none.
func ReleaseRejected(product string, number int, reason string, rel *Release) Message {
	var b text
	b.line("release: %d", number)
	b.line("reason: %s", reason)
	commit := "unknown"
	if rel != nil && (rel.Commit != "" || rel.Subject != "") {
		commit = strings.TrimSpace(short(rel.Commit) + " " + rel.Subject)
	}
	b.line("commit: %s", commit)
	return b.message(KindReleaseRejected, LevelError, "RELEASE REJECTED "+product)
}

// AgentOffline is the notification of an agent that went offline (silent
// for agent_timeout, or disabled).
func AgentOffline(a api.Agent) Message {
	return agentText(a).message(KindAgentOffline, LevelWarning, "AGENT OFFLINE "+a.Name)
}

// AgentOnline is the notification of an agent that came online.
func AgentOnline(a api.Agent) Message {
	return agentText(a).message(KindAgentOnline, LevelOK, "AGENT ONLINE "+a.Name)
}

func agentText(a api.Agent) *text {
	var b text
	var pairs []string
	for _, p := range a.Serves {
		pairs = append(pairs, p.Product+"/"+p.Environment)
	}
	slices.Sort(pairs)
	serves := strings.Join(pairs, ", ")
	if serves == "" {
		serves = "nothing"
	}
	b.line("serves: %s", serves)
	if !a.LastSeen.IsZero() {
		b.line("last seen: %s", a.LastSeen.UTC().Format("2006-01-02 15:04:05 UTC"))
	}
	return &b
}

// text builds the lines of a message.
type text struct{ lines []string }

func (b *text) line(format string, args ...any) {
	b.lines = append(b.lines, fmt.Sprintf(format, args...))
}

func (b *text) message(kind, level, title string) Message {
	return Message{Kind: kind, Level: level, Title: oneLine(title), Text: cut(clean(strings.Join(b.lines, "\n")))}
}

// source is "source: release 118 (a1b2c3d fix login redirect)", or the
// source of the plan as it is.
func (b *text) source(p *api.Plan, rel *Release) {
	if p == nil {
		return
	}
	src := p.Source
	if rel != nil {
		if about := strings.TrimSpace(short(rel.Commit) + " " + rel.Subject); about != "" {
			src += " (" + about + ")"
		}
	}
	b.line("source: %s", src)
}

// changes lists the actions of a plan that are not none, one service
// each (the same change on several agents once).
func (b *text) changes(p *api.Plan) {
	if p == nil {
		return
	}
	var blocks []string
	for _, a := range p.Actions {
		if a.Action == state.None {
			continue
		}
		if block := change(a); !slices.Contains(blocks, block) {
			blocks = append(blocks, block)
		}
	}
	if len(blocks) == 0 {
		b.line("no change on the hosts")
		return
	}
	for i, block := range blocks {
		if i == maxServices {
			b.line("… and %d more", len(blocks)-maxServices)
			break
		}
		b.line("%s", block)
	}
}

// change is the line of one action, with a line of its secrets when they
// change.
func change(a api.Action) string {
	var line string
	switch {
	case a.Action == state.Create:
		line = fmt.Sprintf("%s: - -> %s", a.Service, artifact(a.To))
	case a.Action == state.Remove:
		line = fmt.Sprintf("%s: %s -> -", a.Service, artifact(a.From))
	case slices.Equal(a.Fields, []string{"record"}):
		return fmt.Sprintf("%s: record of %s is refreshed", a.Service, version(a.To))
	case a.From == nil:
		line = fmt.Sprintf("%s: unknown -> %s", a.Service, artifact(a.To))
	case a.From.Artifact.Version != a.To.Artifact.Version || a.From.Artifact.Ref != a.To.Artifact.Ref:
		line = fmt.Sprintf("%s: %s -> %s", a.Service, artifact(a.From), artifact(a.To))
	default:
		line = fmt.Sprintf("%s: %s", a.Service, artifact(a.To))
	}
	var other []string
	for _, f := range a.Fields {
		if f != "version" && f != "secrets" {
			other = append(other, f)
		}
	}
	if len(other) > 0 {
		line += ", changed: " + strings.Join(other, ", ")
	}
	if sec := secretChanges(a.From, a.To); sec != "" {
		line += "\n  secrets: " + sec
	}
	return line
}

// artifact is "14 (9f8e7d6)": the version and the short commit.
func artifact(s *state.Service) string {
	if s == nil {
		return "-"
	}
	if c := short(s.Artifact.Revision); c != "" {
		return s.Artifact.Version + " (" + c + ")"
	}
	return s.Artifact.Version
}

func version(s *state.Service) string {
	if s == nil {
		return "-"
	}
	return s.Artifact.Version
}

// secretChanges is "api_key - -> 1, db_password 3 -> 4": the versions of
// the secrets that change, by name; never a value.
func secretChanges(from, to *state.Service) string {
	var f, t state.Secrets
	if from != nil {
		f = from.Secrets
	}
	if to != nil {
		t = to.Secrets
	}
	names := map[string]bool{}
	for n := range f {
		names[n] = true
	}
	for n := range t {
		names[n] = true
	}
	ver := func(m state.Secrets, n string) string {
		if v, ok := m[n]; ok {
			return fmt.Sprint(v)
		}
		return "-"
	}
	var out []string
	for _, n := range slices.Sorted(maps.Keys(names)) {
		if a, b := ver(f, n), ver(t, n); a != b {
			out = append(out, fmt.Sprintf("%s %s -> %s", n, a, b))
		}
	}
	return strings.Join(out, ", ")
}

func planWarnings(p *api.Plan) []string {
	if p == nil {
		return nil
	}
	return p.Warnings
}

// failedChecks lists the details of the checks the plan failed.
func (b *text) failedChecks(p *api.Plan) {
	if p == nil {
		return
	}
	b.line("failed checks:")
	for _, c := range p.Checks {
		if c.OK {
			continue
		}
		if len(c.Details) == 0 {
			b.line("- %s: failed", c.Name)
		}
		for _, d := range c.Details {
			b.line("- %s: %s", c.Name, d)
		}
	}
}

// deployment is the revision, how long it took and who applied it.
func (b *text) deployment(d *api.Deployment) {
	if d == nil {
		return
	}
	if d.Revision > 0 {
		b.line("revision: %d", d.Revision)
	}
	if d.Finished != nil {
		b.line("took: %s", Took(d.Finished.Sub(d.Started)))
	}
	b.line("by: %s", d.By)
}

// failure says where a deployment failed and why, with the last lines of
// the log of the failed step, then what was applied and what was not.
func (b *text) failure(d *api.Deployment, stepLog []string) {
	if d == nil {
		return
	}
	var failed *api.Step
	for i := range d.Steps {
		if d.Steps[i].Status == "failed" {
			failed = &d.Steps[i]
			break
		}
	}
	errText := d.Error
	if failed != nil {
		b.line("failed at: %s %s on %s", failed.Kind, failed.Service, failed.Agent)
		if failed.Error != "" {
			errText = failed.Error
		}
	} else {
		b.line("failed at: %s", d.Stage)
	}
	b.line("error: %s", errText)
	if len(stepLog) > 0 {
		b.line("log of the step:")
		for _, l := range stepLog {
			b.line("  %s", l)
		}
	}
	var applied, not []string
	for _, st := range d.Steps {
		if st.Stage != "release" {
			continue
		}
		what := st.Service + " on " + st.Agent
		if st.Kind == "remove" {
			what = "remove " + what
		}
		if st.Status == "done" {
			applied = append(applied, what)
		} else {
			not = append(not, what)
		}
	}
	b.line("applied: %s", orNothing(applied))
	b.line("not applied: %s", orNothing(not))
}

func orNothing(items []string) string {
	if len(items) == 0 {
		return "nothing"
	}
	return strings.Join(items, ", ")
}

// short is the first seven characters of a commit.
func short(commit string) string {
	if len(commit) > 7 {
		return commit[:7]
	}
	return commit
}

// Took is a duration as "45s", "1m 12s" or "2h 3m": the hours, minutes
// and seconds that are not zero (seconds are left out from an hour on).
func Took(d time.Duration) string {
	d = d.Round(time.Second)
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	h, m, s := int(d.Hours()), int(d.Minutes())%60, int(d.Seconds())%60
	var parts []string
	if h > 0 {
		parts = append(parts, fmt.Sprintf("%dh", h))
	}
	if m > 0 {
		parts = append(parts, fmt.Sprintf("%dm", m))
	}
	if s > 0 && h == 0 {
		parts = append(parts, fmt.Sprintf("%ds", s))
	}
	return strings.Join(parts, " ")
}

// clean drops the control characters of a text but the newline and the
// tab; a carriage return is dropped too, and so is invalid UTF-8.
func clean(s string) string {
	s = strings.ToValidUTF8(s, "")
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}

// oneLine keeps a title on one line: control characters become spaces.
func oneLine(s string) string {
	s = strings.ToValidUTF8(s, "")
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

// cut cuts a text to maxText bytes, never inside a character, and says so.
func cut(s string) string {
	if len(s) <= maxText {
		return s
	}
	n := maxText - len(cutMark)
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + cutMark
}
