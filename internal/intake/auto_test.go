package intake

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/server/config"
	"github.com/alekzonder/onedeploy/internal/store"
)

// autoWait is the registry.wait of the tests of automatic releases.
const autoWait = 10 * time.Minute

// advance moves the fake clock on by d.
func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// newModeHarness is a harness whose crafter has the release mode and
// registry.wait autoWait, with a fake clock; nothing is read yet.
func newModeHarness(t *testing.T, mode string) (*harness, *clock) {
	t.Helper()
	h := newHarness(t, time.Hour)
	p := h.cfg.Products["crafter"]
	p.Release = mode
	p.Registry.Wait = autoWait
	h.cfg.Products["crafter"] = p
	c := &clock{t: time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)}
	h.w = h.restart(c)
	return h, c
}

// restart is another watcher of crafter on the same store and clock, as a
// master that restarted has.
func (h *harness) restart(c *clock) *Watcher {
	log := slog.New(slog.NewTextHandler(h.log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	w := NewWatcher(h.w.st, h.cfg, log)
	w.maxDelay, w.pingFloor = 0, 0
	w.now = c.now
	return w
}

// newAutoHarness is newModeHarness of release: auto.
func newAutoHarness(t *testing.T) (*harness, *clock) {
	t.Helper()
	return newModeHarness(t, config.ReleaseAuto)
}

// reportOf stores a report of crafter received now by the watcher's
// clock, with the outcomes given.
func (h *harness) reportOf(clean, complete bool, outcomes ...store.BuildOutcome) store.BuildReport {
	h.t.Helper()
	rep := store.BuildReport{Digest: fmt.Sprintf("d%d", time.Now().UnixNano()), Received: h.w.Now().Truncate(time.Second),
		Revision: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", Subject: "fix login", Clean: clean, Complete: complete}
	if _, err := h.w.st.RecordBuildReport("crafter", rep, outcomes); err != nil {
		h.t.Fatal(err)
	}
	return rep
}

var (
	webFailed = store.BuildOutcome{Build: "web", Status: "failed"}
	apiBuilt  = store.BuildOutcome{Build: "api", Status: "built", Done: true}
)

// wantReleases fails unless crafter has n releases; it returns them,
// newest first.
func (h *harness) wantReleases(n int) []store.ReleaseRow {
	h.t.Helper()
	rows := h.releases()
	if len(rows) != n {
		var got []string
		for _, r := range rows {
			got = append(got, fmt.Sprintf("%d %s %q", r.Number, r.MadeBy, r.Revision))
		}
		h.t.Fatalf("%d releases %q, want %d", len(rows), got, n)
	}
	return rows
}

// wantMadeBy fails unless the newest release is the n-th, made by madeBy
// by no token, with the report's commit when made by a report.
func (h *harness) wantMadeBy(n int, madeBy string) store.ReleaseRow {
	h.t.Helper()
	row := h.wantReleases(n)[0]
	revision, subject := "", ""
	if madeBy == store.MadeByReport {
		revision, subject = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", "fix login"
	}
	if row.Number != n || row.MadeBy != madeBy || row.By != "" || row.Revision != revision || row.Subject != subject {
		h.t.Fatalf("release %+v, want %d made by %s", row, n, madeBy)
	}
	return row
}

// create makes a release by hand, as a person does.
func (h *harness) create() {
	h.t.Helper()
	if _, _, err := h.w.Create("crafter", "", "alice"); err != nil {
		h.t.Fatal(err)
	}
}

func TestAutoReleasesOnACleanReport(t *testing.T) {
	h, _ := newAutoHarness(t)
	var told []int
	h.w.OnRelease(func(product string, row store.ReleaseRow) { told = append(told, row.Number) })
	h.ready()
	h.reportOf(true, true)
	h.look()
	h.wantMadeBy(1, store.MadeByReport)
	if rep, err := h.w.st.LastBuildReport("crafter"); err != nil || !rep.Used {
		t.Errorf("the report: %+v %v", rep, err)
	}
	h.look()
	h.wantReleases(1)
	if len(told) != 1 || told[0] != 1 {
		t.Errorf("OnRelease told %v", told)
	}
	if !strings.Contains(h.log.String(), `level=INFO msg="release made" product=crafter release=1 made_by=report`) {
		t.Errorf("log:\n%s", h.log)
	}
}

func TestAutoWaitsForAnUnreportedVersion(t *testing.T) {
	h, c := newAutoHarness(t)
	h.ready()
	h.look()
	c.advance(autoWait - time.Minute)
	h.look()
	h.wantReleases(0)
	c.advance(time.Minute)
	h.look()
	h.wantMadeBy(1, store.MadeByRegistry)
}

func TestAutoNeverReleasesWhileABuildIsNotDone(t *testing.T) {
	h, c := newAutoHarness(t)
	h.ready()
	h.reportOf(false, true, webFailed)
	for range 10 {
		c.advance(100 * autoWait)
		h.look()
	}
	h.wantReleases(0)
	// A clean report that names only api is in force: it releases.
	h.reportOf(true, false, apiBuilt)
	h.look()
	h.wantMadeBy(1, store.MadeByReport)
	// web is still recorded as failed: a version nobody reported waits.
	h.push(apiRepo, labels("16"))
	h.look()
	c.advance(100 * autoWait)
	h.look()
	h.wantReleases(1)
}

// TestCleanReportCoversALateTag: a clean report that comes before the
// version tag of an image releases the set when the tag comes.
func TestCleanReportCoversALateTag(t *testing.T) {
	h, _ := newAutoHarness(t)
	h.ready()
	h.look()
	h.create()
	h.reportOf(true, true)
	d := h.reg.PushLabelled(apiRepo, Tag, labels("16"))
	if l := h.look(); l.Set.State != SetWaiting {
		t.Fatalf("set %+v", l.Set)
	}
	h.look()
	h.wantReleases(1)
	h.reg.TagAs(apiRepo, "16", d)
	h.look()
	h.wantMadeBy(2, store.MadeByReport)
}

func TestCleanReportExpires(t *testing.T) {
	h, c := newAutoHarness(t)
	h.ready()
	h.look()
	h.create()
	h.reportOf(true, true)
	c.advance(autoWait)
	h.push(apiRepo, labels("16"))
	h.look()
	h.wantReleases(1)
	c.advance(autoWait)
	h.look()
	h.wantMadeBy(2, store.MadeByRegistry)
}

// TestCleanReportIsUsedOnce: a second new version within wait of the
// report is not released by it: it waits for wait without a change.
func TestCleanReportIsUsedOnce(t *testing.T) {
	h, c := newAutoHarness(t)
	h.ready()
	h.look()
	h.create()
	h.reportOf(true, true)
	h.push(apiRepo, labels("16"))
	h.look()
	h.wantMadeBy(2, store.MadeByReport)
	h.push(apiRepo, labels("17"))
	h.look()
	h.wantReleases(2)
	c.advance(autoWait)
	h.look()
	h.wantMadeBy(3, store.MadeByRegistry)
}

func TestNotCleanReportCancelsTheCleanOne(t *testing.T) {
	h, c := newAutoHarness(t)
	h.ready()
	h.look()
	h.create()
	h.reportOf(true, true)
	h.reportOf(false, true, webFailed)
	h.push(apiRepo, labels("16"))
	h.look()
	c.advance(100 * autoWait)
	h.look()
	h.wantReleases(1)
}

// TestCleanReportInForceReleasesWhatAppearsWithinWait: a clean report
// that found nothing new stays in force; a version that appears within
// wait of it is released by it, with its commit (the spec's rule).
func TestCleanReportInForceReleasesWhatAppearsWithinWait(t *testing.T) {
	h, c := newAutoHarness(t)
	h.ready()
	h.look()
	h.create()
	h.reportOf(true, true)
	h.look()
	h.wantReleases(1)
	c.advance(autoWait / 2)
	h.push(apiRepo, labels("16"))
	h.look()
	h.wantMadeBy(2, store.MadeByReport)
}

func TestReportInForceSurvivesARestart(t *testing.T) {
	h, c := newAutoHarness(t)
	h.ready()
	h.look()
	h.create()
	h.push(apiRepo, labels("16"))
	h.reportOf(true, true)
	h.w = h.restart(c)
	h.look()
	h.wantMadeBy(2, store.MadeByReport)
}

func TestApproveNeverReleases(t *testing.T) {
	h, c := newModeHarness(t, config.ReleaseApprove)
	h.ready()
	h.reportOf(true, true)
	h.look()
	if _, d, err := h.w.Judge("crafter"); err != nil || d.State != StateReady || d.Rule != RuleReport {
		t.Fatalf("judge %+v %v", d, err)
	}
	c.advance(100 * autoWait)
	h.look()
	if _, d, err := h.w.Judge("crafter"); err != nil || d.State != StateReady || d.Rule != RuleRegistry {
		t.Fatalf("judge %+v %v", d, err)
	}
	h.wantReleases(0)
}

// badSpec is a product file whose web follows no image.
var badSpec = []byte("product: crafter\ndefaults: {module: docker}\nservices:\n  web: {environments: {testing: {}}}\n")

func TestUnusableSetIsToldOnce(t *testing.T) {
	for _, mode := range []string{config.ReleaseAuto, config.ReleaseApprove} {
		h, c := newModeHarness(t, mode)
		var told []string
		h.w.OnUnusable(func(product string, set *Set) {
			told = append(told, product+" "+set.Description.Version+" "+set.Reason)
		})
		h.pushDescription("5", badSpec)
		for range 5 {
			c.advance(autoWait)
			if l := h.look(); l.Set.State != SetUnusable {
				t.Fatalf("set %+v", l.Set)
			}
		}
		want := 1
		if mode == config.ReleaseApprove {
			want = 0
		}
		if len(told) != want {
			t.Fatalf("%s: told %q", mode, told)
		}
		h.pushDescription("6", badSpec)
		h.look()
		h.look()
		if len(told) != 2*want || (want == 1 && !strings.HasPrefix(told[1], "crafter 6 ")) {
			t.Fatalf("%s: told %q", mode, told)
		}
		if n := strings.Count(h.log.String(), `level=WARN msg="a release cannot be made" product=crafter`); n != 2*want {
			t.Errorf("%s: warned %d times:\n%s", mode, n, h.log)
		}
		h.wantReleases(0)
	}
}

func TestNoFailureNoticeWhileTheVersionTagIsMissing(t *testing.T) {
	h, c := newAutoHarness(t)
	told := 0
	h.w.OnUnusable(func(string, *Set) { told++ })
	h.pushDescription("4", specOf("crafter", h.api, h.web))
	h.push(webRepo, labels("32"))
	d := h.reg.PushLabelled(apiRepo, Tag, labels("15"))
	for range 3 {
		if l := h.look(); l.Set.State != SetWaiting {
			t.Fatalf("set %+v", l.Set)
		}
		c.advance(autoWait)
	}
	h.wantReleases(0)
	h.reg.TagAs(apiRepo, "15", d)
	h.look()
	h.wantMadeBy(1, store.MadeByRegistry)
	if told != 0 {
		t.Errorf("told %d times", told)
	}
}

// TestAutoReleasesTheRegistrySetAfterAPush: a release pushed by hand is
// followed by a release of what the registry holds, unless a build is
// recorded as not done.
func TestAutoReleasesTheRegistrySetAfterAPush(t *testing.T) {
	for _, failed := range []bool{false, true} {
		h, c := newAutoHarness(t)
		if _, _, err := Accept(h.w.st, h.cfg, "crafter", exampleRelease(t, "by hand"), "alice"); err != nil {
			t.Fatal(err)
		}
		if failed {
			h.reportOf(false, true, webFailed)
		}
		h.ready()
		h.look()
		c.advance(autoWait)
		h.look()
		if failed {
			h.wantReleases(1)
			continue
		}
		h.wantMadeBy(2, store.MadeByRegistry)
	}
}

// TestAutoAndCreateMakeOneRelease: a look of release: auto and a person's
// Create at the same time make one release (the product's lock).
func TestAutoAndCreateMakeOneRelease(t *testing.T) {
	for range 5 {
		h, _ := newAutoHarness(t)
		h.ready()
		h.look()
		h.wantReleases(0)
		h.reportOf(true, true)
		var (
			wg  sync.WaitGroup
			err error
		)
		wg.Go(func() { h.look() })
		wg.Go(func() { _, _, err = h.w.Create("crafter", "", "alice") })
		wg.Wait()
		if err != nil && !errors.Is(err, ErrNothingNew) {
			t.Fatal(err)
		}
		h.wantReleases(1)
	}
}

func TestAutoReleaseIsAudited(t *testing.T) {
	h, c := newAutoHarness(t)
	h.ready()
	h.reportOf(true, true)
	h.look()
	h.push(apiRepo, labels("16"))
	h.look()
	c.advance(autoWait)
	h.look()
	h.wantReleases(2)
	entries, err := h.w.st.AuditEntries("crafter", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, fmt.Sprintf("%s %q %s %s %v %s", e.Token, e.TokenKind, e.Action, e.Product, e.OK, e.Detail))
	}
	want := []string{
		`registry "" release.create crafter true release 2 made from the versions in the registry`,
		`registry "" release.create crafter true release 1 made from the report of a1b2c3d`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("audit:\n%s", strings.Join(got, "\n"))
	}
}

// TestReportReceivedLateInASecondStaysInForce: a clean report received at
// 10:00:00.9 is still in force wait - 0.5 s later, as the store gives it
// back to the decision: the fraction of the second is kept.
func TestReportReceivedLateInASecondStaysInForce(t *testing.T) {
	st := openStore(t)
	received := time.Date(2026, 12, 5, 10, 0, 0, 900_000_000, time.UTC)
	rep := store.BuildReport{Digest: "d1", Received: received, Revision: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", Clean: true, Complete: true}
	if _, err := st.RecordBuildReport("crafter", rep, nil); err != nil {
		t.Fatal(err)
	}
	stored, err := st.LastBuildReport("crafter")
	if err != nil || stored == nil {
		t.Fatalf("report %+v %v", stored, err)
	}
	const wait = 5 * time.Second
	now := received.Add(wait - 500*time.Millisecond)
	d := Decide(Input{Set: decideSet(), Report: stored, Since: now, Now: now, Wait: wait})
	if d.State != StateReady || d.Rule != RuleReport {
		t.Fatalf("decision %+v, report received %v", d, stored.Received)
	}
}
