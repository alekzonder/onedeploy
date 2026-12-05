package intake

import (
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/release"
	"github.com/alekzonder/onedeploy/internal/store"
)

// decideSet is a ready set of crafter: description 4, api 15, web 32.
func decideSet() *Set {
	return &Set{Product: "crafter", State: SetReady,
		Description: Image{Ref: "r.example/crafter/deploy-config", Version: "4"},
		Images:      []Image{{Ref: "r.example/crafter/api", Version: "15"}, {Ref: "r.example/crafter/web", Version: "32"}}}
}

// lastOf is a release of crafter with the description of version desc
// ("": none, as a document pushed by hand) and the artifacts api and web.
func lastOf(desc, api, web string) *release.Release {
	rel := &release.Release{Product: "crafter", Artifacts: map[string]release.Artifact{
		"r.example/crafter/api": {Version: api}, "r.example/crafter/web": {Version: web}}}
	if desc != "" {
		rel.Description = &release.Description{Ref: "r.example/crafter/deploy-config", Version: desc}
	}
	return rel
}

func TestDecide(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 12, 5, h, m, 0, 0, time.UTC) }
	const commit = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"
	clean := func(received time.Time) *store.BuildReport {
		return &store.BuildReport{Digest: "d1", Received: received, Revision: commit, Subject: "fix login", Clean: true, Complete: true}
	}
	failed := func(build, status string) store.BuildOutcome {
		return store.BuildOutcome{Build: build, Status: status, Revision: commit, Reported: at(10, 12)}
	}
	older := lastOf("4", "14", "32") // the set has a new api
	waiting := decideSet()
	waiting.State, waiting.Reason = SetWaiting, "r.example/crafter/web: the tag latest is missing"
	unusable := decideSet()
	unusable.State, unusable.Reason = SetUnusable, `description: service "web": artifact is required`
	used := clean(at(10, 12))
	used.Used = true
	notClean := clean(at(10, 12))
	notClean.Clean = false
	noCommit := clean(at(10, 12))
	noCommit.Revision = ""
	buildsError := &store.BuildReport{Digest: "d2", Received: at(10, 12), Revision: commit, BuildsError: "the builds could not be read"}
	inForce := clean(at(10, 12))

	base := Input{Set: decideSet(), Last: older, Since: at(10, 12), Now: at(10, 15), Wait: 10 * time.Minute}
	with := func(f func(in *Input)) Input {
		in := base
		f(&in)
		return in
	}
	for _, c := range []struct {
		name              string
		in                Input
		state, rule, held string
		line              string
		report            *store.BuildReport
	}{
		{"unread", with(func(in *Input) { in.Set = nil }), StateUnread, "", "", "the registry has not been read yet", nil},
		{"waiting", with(func(in *Input) { in.Set = waiting }), StateWaiting, "", "",
			"waiting: r.example/crafter/web: the tag latest is missing", nil},
		{"unusable", with(func(in *Input) { in.Set = unusable }), StateUnusable, "", "",
			`cannot be made: description: service "web": artifact is required`, nil},
		{"nothing new", with(func(in *Input) { in.Last = lastOf("4", "15", "32"); in.Report = inForce }), StateNothingNew, "", "",
			"nothing new", nil},
		{"a clean report in force", with(func(in *Input) { in.Report = inForce }), StateReady, RuleReport, "",
			"ready: every build of a1b2c3d is done", inForce},
		{"a clean report without a commit", with(func(in *Input) { in.Report = noCommit }), StateReady, RuleReport, "",
			"ready: every build of the last report is done", noCommit},
		{"no report, within wait", base, StateReady, "", HeldReport,
			"waiting for the report of the build until 10:22 UTC", nil},
		{"no report, after wait", with(func(in *Input) { in.Now = at(10, 22) }), StateReady, RuleRegistry, "",
			"ready: no report named these versions within 10m0s, and no build is recorded as not done", nil},
		{"web failed, a hundred hours on", with(func(in *Input) {
			in.Outcomes = []store.BuildOutcome{{Build: "api", Status: "built", Done: true, Revision: commit, Reported: at(10, 12)}, failed("web", "failed")}
			in.Now = at(10, 12).Add(100 * time.Hour)
		}), StateReady, "", HeldBuild, "waiting: web failed at a1b2c3d (reported 10:12 UTC)", nil},
		{"web failed, a clean report naming only api in force", with(func(in *Input) {
			in.Outcomes = []store.BuildOutcome{{Build: "api", Status: "built", Done: true, Revision: commit, Reported: at(10, 12)}, failed("web", "failed")}
			in.Report = inForce
		}), StateReady, RuleReport, "", "ready: every build of a1b2c3d is done", inForce},
		{"a used clean report", with(func(in *Input) { in.Report = used }), StateReady, "", HeldReport,
			"waiting for the report of the build until 10:22 UTC", nil},
		{"a clean report older than wait", with(func(in *Input) { in.Report = clean(at(10, 0)) }), StateReady, "", HeldReport,
			"waiting for the report of the build until 10:22 UTC", nil},
		{"a clean report exactly wait old", with(func(in *Input) { in.Report = clean(at(10, 5)) }), StateReady, "", HeldReport,
			"waiting for the report of the build until 10:22 UTC", nil},
		{"a report that is not clean", with(func(in *Input) { in.Report = notClean; in.Now = at(10, 30) }), StateReady, RuleRegistry, "",
			"ready: no report named these versions within 10m0s, and no build is recorded as not done", nil},
		{"the builds could not be read", with(func(in *Input) { in.Report = buildsError; in.Now = at(23, 0) }), StateReady, "", HeldBuild,
			"waiting: the builds of a1b2c3d could not be read (reported 10:12 UTC)", nil},
		{"a last release without description", with(func(in *Input) { in.Last = lastOf("", "15", "32"); in.Report = inForce }),
			StateReady, RuleReport, "", "ready: every build of a1b2c3d is done", inForce},
		{"no last release", with(func(in *Input) { in.Last = nil; in.Report = inForce }),
			StateReady, RuleReport, "", "ready: every build of a1b2c3d is done", inForce},
		{"an unknown status", with(func(in *Input) {
			in.Outcomes = []store.BuildOutcome{failed("api", "published")}
			in.Now = at(12, 0)
		}), StateReady, "", HeldBuild, "waiting: api published at a1b2c3d (reported 10:12 UTC)", nil},
		{"more than three builds not done", with(func(in *Input) {
			in.Outcomes = []store.BuildOutcome{failed("e", "failed"), failed("a", "gave_up"), failed("c", "blocked"),
				failed("b", "failed"), failed("d", "failed")}
		}), StateReady, "", HeldBuild,
			"waiting: a gave_up at a1b2c3d (reported 10:12 UTC); b failed at a1b2c3d (reported 10:12 UTC); " +
				"c blocked at a1b2c3d (reported 10:12 UTC) (and 2 more)", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := Decide(c.in)
			if d.State != c.state || d.Rule != c.rule || d.Held != c.held || d.Line() != c.line || d.Report != c.report {
				t.Errorf("Decide = %+v, line %q\nwant %s rule %q held %q, line %q, report %v", d, d.Line(), c.state, c.rule, c.held, c.line, c.report)
			}
		})
	}
}

// TestDecideReasons: waiting and unusable carry the set's reason; times
// are written in UTC whatever the zone of the input.
func TestDecideReasons(t *testing.T) {
	set := decideSet()
	set.State, set.Reason = SetWaiting, "why"
	if d := Decide(Input{Set: set}); d.Reason != "why" || d.Text != "" {
		t.Errorf("%+v", d)
	}
	msk := time.FixedZone("MSK", 3*3600)
	d := Decide(Input{Set: decideSet(), Since: time.Date(2026, 12, 5, 13, 12, 0, 0, msk), Now: time.Date(2026, 12, 5, 13, 13, 0, 0, msk), Wait: 10 * time.Minute})
	if d.Line() != "waiting for the report of the build until 10:22 UTC" {
		t.Errorf("line %q", d.Line())
	}
}
