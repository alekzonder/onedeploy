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
	KindRecovering    = "apply-recovering"
	KindReleaseFailed = "release-failed"
	KindAgentOffline  = "agent-offline"
	KindAgentOnline   = "agent-online"
)

// Kinds are every kind of notification, in the order of the
// documentation; notify.on of the configuration names some of them.
var Kinds = []string{KindReleaseFailed, reconciler.EventPlanReady, reconciler.EventPlanFailed,
	reconciler.EventApplySucceeded, reconciler.EventApplyFailed, KindRecovering, reconciler.EventApplySuperseded, KindAgentOffline, KindAgentOnline}

// maxText is the longest text, in bytes.
const maxText = 4000

// cutMark ends a text that was cut.
const cutMark = "\n… (cut)"

// maxValue is the longest value from outside (a name, a commit subject, a
// reason, a log line), in characters: a longer one is cut and ends with
// "…".
const maxValue = 300

// maxErrorLines is how many lines of an error a text shows, and
// maxErrorBytes how many bytes they take at most.
const (
	maxErrorLines = 10
	maxErrorBytes = 1000
)

// maxTitle is the longest title, in characters.
const maxTitle = 200

// maxItems is how many entries a list on one line (applied, not applied,
// serves) shows, and maxListBytes how many bytes they take at most.
const (
	maxItems     = 10
	maxListBytes = 800
)

// maxServices is how many changed services a text lists.
const maxServices = 30

// maxImages is how many images of a set a text lists.
const maxImages = 30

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
		if e.Plan != nil && e.Plan.Replaces != 0 {
			b.foot("replaces deployment: %d", e.Plan.Replaces)
		}
		if d.Approve && e.Plan != nil {
			b.foot("apply: onedeploy apply %d", e.Plan.ID)
		} else {
			b.foot("applying now")
		}
		return b.message(e.Kind, LevelInfo, "PLAN "+pair)
	case reconciler.EventPlanFailed:
		b.source(e.Plan, d.Release)
		b.failedChecks(e.Plan)
		b.foot("retry: onedeploy plan %s %s", e.Product, e.Environment)
		return b.message(e.Kind, LevelError, "PLAN FAILED "+pair)
	case reconciler.EventApplySucceeded:
		b.changes(e.Plan)
		b.source(e.Plan, d.Release)
		b.deployment(e.Deployment)
		return b.message(e.Kind, LevelOK, "APPLIED "+pair)
	case reconciler.EventApplySuperseded:
		b.source(e.Plan, d.Release)
		b.deployment(e.Deployment)
		if e.Deployment != nil {
			b.foot("replaced by: %d", e.Deployment.ReplacedBy)
		}
		return b.message(e.Kind, LevelInfo, "SUPERSEDED "+pair)
	case reconciler.EventApplyFailed:
		if dep := e.Deployment; dep != nil && dep.Recovery != nil {
			b.multi("error: ", dep.Error)
			b.progress(dep.Recovery)
			b.deployment(dep)
			b.foot("retry: onedeploy retry %s %s --deployment %d", e.Product, e.Environment, dep.ID)
		} else {
			b.failure(e.Deployment, d.StepLog)
			b.deployment(e.Deployment)
			b.foot("retry: onedeploy retry %s %s", e.Product, e.Environment)
		}
		b.source(e.Plan, d.Release)
		b.foot("rollback: onedeploy rollback %s %s", e.Product, e.Environment)
		return b.message(e.Kind, LevelError, "APPLY FAILED "+pair)
	}
	b.line("%s", e.Text)
	return b.message(e.Kind, LevelInfo, strings.ToUpper(e.Kind)+" "+pair)
}

// Recovery reports one persisted warning. Only confirmed changes count as progress.
func Recovery(d *api.Deployment, p *api.Plan) Message {
	var b text
	r := d.Recovery
	b.source(p, nil)
	b.line("deployment: %d", d.ID)
	b.progress(r)
	if r.NextAttempt != nil {
		b.foot("next retry: %s", r.NextAttempt.UTC().Format("2006-01-02 15:04:05 UTC"))
	} else {
		b.foot("retry in progress")
	}
	if r.Deadline != nil && r.LastNotified != nil {
		b.foot("time left: %s", Took(max(0, r.Deadline.Sub(*r.LastNotified))))
	}
	b.foot("pause: onedeploy hold %s %s", d.Product, d.Environment)
	title := "BLOCKED "
	if slices.ContainsFunc(r.Units, func(u api.UnitProgress) bool { return u.Changed }) {
		title = "PARTIALLY APPLIED "
	}
	return b.message(KindRecovering, LevelWarning, title+d.Product+"/"+d.Environment)
}

func (b *text) progress(r *api.Recovery) {
	b.line("attempt: %d", r.Attempt)
	if r.LastError != "" {
		b.multi("last error: ", r.LastError)
	}
	// Put problems first so a long list of healthy units cannot hide them.
	for _, status := range []string{"failed", "unknown", "pending", "ready"} {
		for _, u := range r.Units {
			if u.Status != status {
				continue
			}
			name := state.UnitName(u.Service, u.Slot)
			if u.Version != "" {
				name += " " + u.Version
			}
			if u.Wanted > 0 {
				name += fmt.Sprintf(" (%d/%d)", u.Serving, u.Wanted)
			}
			reason := ""
			if u.Reason != "" {
				reason = " — " + u.Reason
			} else if status == "ready" && !u.Changed {
				reason = " (unchanged)"
			}
			b.line("%s: %s on %s%s", status, name, u.Agent, reason)
		}
	}
}

// Image is an image of a set of the registry, as the master read it.
type Image struct {
	Ref      string
	Version  string // "" when it was not read
	Revision string
	Modified bool
}

// ReleaseFailed is the notification of a set of the registry that cannot
// make a release: the reason, the description and the images it follows.
func ReleaseFailed(product, reason string, description Image, images []Image) Message {
	var b text
	b.multi("reason: ", reason)
	b.raw("description: " + value(description.Ref) + " " + imageVersion(description))
	for i, im := range images {
		if i == maxImages {
			b.line("… and %d more", len(images)-maxImages)
			break
		}
		b.raw(value(im.Ref) + ": " + imageVersion(im))
	}
	b.foot("look: onedeploy release next %s", product)
	return b.message(KindReleaseFailed, LevelError, "RELEASE FAILED "+product)
}

// imageVersion is "15 (a1b2c3d, modified tree)", or "not read".
func imageVersion(im Image) string {
	if im.Version == "" {
		return "not read"
	}
	if c := value(state.CommitText(im.Revision, im.Modified)); c != "" {
		return value(im.Version) + " (" + c + ")"
	}
	return value(im.Version)
}

// AgentOffline is the notification of an agent that went offline (silent
// for agent_timeout, or disabled).
func AgentOffline(a api.Agent) Message {
	return agentText(a).message(KindAgentOffline, LevelWarning, "AGENT OFFLINE "+value(a.Name))
}

// AgentOnline is the notification of an agent that came online.
func AgentOnline(a api.Agent) Message {
	return agentText(a).message(KindAgentOnline, LevelOK, "AGENT ONLINE "+value(a.Name))
}

func agentText(a api.Agent) *text {
	var b text
	var pairs []string
	for _, p := range a.Serves {
		pairs = append(pairs, value(p.Product+"/"+p.Environment))
	}
	slices.Sort(pairs)
	b.raw("serves: " + list(pairs))
	if !a.LastSeen.IsZero() {
		b.line("last seen: %s", a.LastSeen.UTC().Format("2006-01-02 15:04:05 UTC"))
	}
	return &b
}

// text builds the lines of a message. Every line starts with text of
// this package: a value from outside is kept on one line (see value), and
// the continuation lines of a multi-line one are indented, so that it can
// never pass for a line of its own (such as "apply: ...").
//
// A message is a body and a footer: the footer is the package's own
// short action lines (apply, retry, rollback, revision, took, by), which
// are always kept; only the body is shortened to fit maxText.
type text struct {
	lines []string
	feet  []string
	// tail are the indented lines of a log, put at tailAt: the oldest
	// are left out when the text would be too long.
	tail   []string
	tailAt int
}

// line appends a line; every string argument is a value from outside
// and is kept on one line.
func (b *text) line(format string, args ...any) {
	for i, a := range args {
		if s, ok := a.(string); ok {
			args[i] = value(s)
		}
	}
	b.lines = append(b.lines, fmt.Sprintf(format, args...))
}

// foot appends a line of the footer; string arguments are values from
// outside, as for line.
func (b *text) foot(format string, args ...any) {
	n := len(b.lines)
	b.line(format, args...)
	b.feet = append(b.feet, b.lines[n])
	b.lines = b.lines[:n]
}

// raw appends lines built of values that went through value already.
func (b *text) raw(s string) { b.lines = append(b.lines, s) }

// multi appends a value that may hold several lines: the first after
// the prefix, the others indented, at most maxErrorLines.
func (b *text) multi(prefix, s string) {
	var lines []string
	for _, l := range strings.Split(strings.TrimSpace(clean(s)), "\n") {
		if l = value(l); l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) > maxErrorLines {
		lines = append(lines[:maxErrorLines], "…")
	}
	b.raw(prefix + cutTo(strings.Join(lines, "\n    "), maxErrorBytes, "…"))
}

func (b *text) message(kind, level, title string) Message {
	head, rest := b.lines[:b.tailAt], b.lines[b.tailAt:]
	if b.tail == nil {
		head, rest = b.lines, nil
	}
	footer := clean(strings.Join(b.feet, "\n"))
	room := maxText // what the body may take
	if footer != "" {
		room -= len(footer) + 1
	}
	size := len(clean(strings.Join(b.lines, "\n"))) + 1
	tail := b.tail
	dropped := false
	for len(tail) > 0 && size+len(clean(strings.Join(tail, "\n")))+len("\n  …") > room {
		tail, dropped = tail[1:], true
	}
	if dropped {
		tail = append([]string{"  …"}, tail...)
	}
	all := append(append(slices.Clone(head), tail...), rest...)
	body := cutTo(clean(strings.Join(all, "\n")), room, cutMark)
	text := body
	switch {
	case footer != "" && body != "":
		text = body + "\n" + footer
	case footer != "":
		text = footer
	}
	return Message{Kind: kind, Level: level, Title: valueOf(title, maxTitle), Text: text}
}

// value keeps a value from outside on one line (control and format
// characters become spaces) and cuts it to maxValue characters.
func value(s string) string { return valueOf(s, maxValue) }

// valueOf is value with another limit.
func valueOf(s string, limit int) string {
	s = strings.TrimSpace(oneLine(s))
	if utf8.RuneCountInString(s) > limit {
		r := []rune(s)
		s = string(r[:limit-1]) + "…"
	}
	return s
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

// changes lists the actions of a plan that are not none, one unit each
// (the same change on several agents once).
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
		b.raw(block)
	}
}

// change is the line of one action, with a line of its secrets when they
// change.
func change(a api.Action) string {
	var line string
	svc := value(state.UnitName(a.Service, a.Slot))
	switch {
	case a.Action == state.Create:
		line = fmt.Sprintf("%s: - -> %s", svc, artifact(a.To))
	case a.Action == state.Remove:
		line = fmt.Sprintf("%s: %s -> -", svc, artifact(a.From))
	case slices.Equal(a.Fields, []string{"record"}):
		return fmt.Sprintf("%s: record of %s is refreshed", svc, version(a.To))
	case a.From == nil:
		line = fmt.Sprintf("%s: unknown -> %s", svc, artifact(a.To))
	case a.From.Artifact.Version != a.To.Artifact.Version || a.From.Artifact.Ref != a.To.Artifact.Ref:
		line = fmt.Sprintf("%s: %s -> %s", svc, artifact(a.From), artifact(a.To))
	default:
		line = fmt.Sprintf("%s: %s", svc, artifact(a.To))
	}
	var other []string
	for _, f := range a.Fields {
		if f != "version" && f != "secrets" {
			other = append(other, value(f))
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

// artifact is "14 (9f8e7d6)" or "16 (a1b2c3d, modified tree)": the version
// and the short commit and the mark.
func artifact(s *state.Service) string {
	if s == nil {
		return "-"
	}
	if c := value(state.CommitText(s.Artifact.Revision, s.Artifact.Modified)); c != "" {
		return value(s.Artifact.Version) + " (" + c + ")"
	}
	return value(s.Artifact.Version)
}

func version(s *state.Service) string {
	if s == nil {
		return "-"
	}
	return value(s.Artifact.Version)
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
			out = append(out, fmt.Sprintf("%s %s -> %s", value(n), a, b))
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
	b.foot("deployment: %d", d.ID)
	if d.Revision > 0 {
		b.foot("revision: %d", d.Revision)
	}
	if d.Finished != nil {
		b.foot("took: %s", Took(d.Finished.Sub(d.Started)))
	}
	b.foot("by: %s", d.By)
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
		b.line("failed at: %s %s on %s", failed.Kind, state.UnitName(failed.Service, failed.Slot), failed.Agent)
		if failed.Error != "" {
			errText = failed.Error
		}
	} else {
		b.line("failed at: %s", d.Stage)
	}
	b.multi("error: ", errText)
	if len(stepLog) > 0 {
		b.line("log of the step:")
		b.tailAt = len(b.lines)
		b.tail = []string{}
		for _, l := range stepLog {
			b.tail = append(b.tail, "  "+value(l))
		}
	}
	var applied, not []string
	for _, st := range d.Steps {
		if st.Stage != "release" {
			continue
		}
		what := value(state.UnitName(st.Service, st.Slot)) + " on " + value(st.Agent)
		if st.Kind == "remove" {
			what = "remove " + what
		}
		if st.Status == "done" {
			applied = append(applied, what)
		} else {
			not = append(not, what)
		}
	}
	b.raw("applied: " + list(applied))
	b.raw("not applied: " + list(not))
}

// list is the entries, at most maxItems of them in at most maxListBytes
// (the first always), then "… and <k> more"; "nothing" when there is none.
func list(items []string) string {
	if len(items) == 0 {
		return "nothing"
	}
	n, size := 1, len(items[0])
	for n < len(items) && n < maxItems && size+2+len(items[n]) <= maxListBytes {
		size += 2 + len(items[n])
		n++
	}
	out := strings.Join(items[:n], ", ")
	if n < len(items) {
		out += fmt.Sprintf(", … and %d more", len(items)-n)
	}
	return out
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
// tab (a carriage return is dropped too), the format characters (such as
// U+202E, which reorders what follows) and invalid UTF-8.
func clean(s string) string {
	s = strings.ToValidUTF8(s, "")
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.In(r, unicode.Zl, unicode.Zp) {
			return ' '
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
}

// oneLine keeps a value on one line: control characters become spaces,
// format characters are dropped.
func oneLine(s string) string {
	s = strings.ToValidUTF8(s, "")
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Zl, unicode.Zp) {
			return ' '
		}
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
}

// cutTo cuts s to limit bytes, never inside a character, ending with
// mark when it was cut.
func cutTo(s string, limit int, mark string) string {
	if len(s) <= limit {
		return s
	}
	n := max(limit-len(mark), 0)
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + mark
}

// ManifestWait shares the release-failed subscription with the corresponding recovery.
func ManifestWait(product, reason string, interval time.Duration) Message {
	var b text
	if reason == "" {
		b.line("The complete deploy-config is available again.")
		return b.message(KindReleaseFailed, LevelOK, "DEPLOY-CONFIG READY "+product)
	}
	b.multi("reason: ", reason)
	b.foot("next check in %s", interval)
	b.foot("look: onedeploy release next %s", product)
	return b.message(KindReleaseFailed, LevelWarning, "RELEASE WAITING "+product)
}
