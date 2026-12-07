package intake

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/release"
	"github.com/alekzonder/onedeploy/internal/server/config"
	"github.com/alekzonder/onedeploy/internal/store"
)

// exampleRelease is examples/release.yaml with another subject: another
// subject is another content.
func exampleRelease(t *testing.T, subject string) []byte {
	t.Helper()
	data, err := os.ReadFile("../../examples/release.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Replace(data, []byte(`subject: "fix login redirect"`), []byte(`subject: "`+subject+`"`), 1)
}

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "onedeploy.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func testConfig(description string, interval time.Duration) *config.Config {
	return &config.Config{Products: map[string]config.Product{
		"crafter": {Release: config.ReleaseApprove, Registry: config.Registry{Description: description, Interval: interval},
			Environments: map[string]config.Environment{"testing": {Deploy: config.DeployAuto}}},
		"flat683": {Release: config.ReleaseApprove, Environments: map[string]config.Environment{"production": {Deploy: config.DeployApprove}}},
	}}
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// harness is a watcher of crafter over the fake registry of a fixture.
type harness struct {
	*fixture
	cfg *config.Config
	log *lockedBuffer
	w   *Watcher
}

// newHarness makes the watcher, without starting it: no first delay, no
// ping floor; a test changes h.w before it runs or asks.
func newHarness(t *testing.T, interval time.Duration) *harness {
	t.Helper()
	f := newFixture(t)
	h := &harness{fixture: f, cfg: testConfig(f.desc, interval), log: &lockedBuffer{}}
	log := slog.New(slog.NewTextHandler(h.log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h.w = NewWatcher(openStore(t), h.cfg, log)
	h.w.maxDelay, h.w.pingFloor = 0, 0
	return h
}

// run starts the watcher's loops; the returned function stops them and
// waits for them.
func (h *harness) run() func() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.w.Run(ctx)
	}()
	stop := func() {
		cancel()
		<-done
	}
	h.t.Cleanup(stop)
	return stop
}

// remembered is what the watcher remembers of crafter.
func (h *harness) remembered() Look {
	h.t.Helper()
	l, ok := h.w.Remembered("crafter")
	if !ok {
		h.t.Fatal("crafter has no registry section")
	}
	return l
}

// look asks the watcher to look at crafter now.
func (h *harness) look() Look {
	h.t.Helper()
	l, ok := h.w.Look(context.Background(), "crafter")
	if !ok {
		h.t.Fatal("crafter has no registry section")
	}
	return l
}

// reads is how many times the registry was asked for the description's
// latest.
func (h *harness) reads() int {
	return h.reg.Count(http.MethodHead, "/"+descRepo+"/manifests/latest")
}

// heads waits until the registry saw n more looks.
func (h *harness) heads(n int) {
	h.t.Helper()
	from := h.reads()
	waitFor(h.t, fmt.Sprintf("%d more looks", n), func() bool { return h.reads() >= from+n })
}

// settledHeads waits until the registry saw no look for a while (a look a
// ping still makes comes at once: the tests have no floor), and returns
// how many it saw.
func (h *harness) settledHeads() int {
	h.t.Helper()
	const quiet = 300 * time.Millisecond
	n, since := h.reads(), time.Now()
	waitFor(h.t, "the looks to settle", func() bool {
		if m := h.reads(); m != n {
			n, since = m, time.Now()
		}
		return time.Since(since) >= quiet
	})
	return n
}

// clock is a fake clock for the watcher: every reading is a second after
// the one before.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(time.Second)
	return c.t
}

// TestAcceptRefusesWithoutStoring: a document that cannot be a release is
// refused with the reason and stored nowhere: it takes no number.
func TestAcceptRefusesWithoutStoring(t *testing.T) {
	st := openStore(t)
	cfg := testConfig("", 0)
	other := bytes.ReplaceAll(exampleRelease(t, "a"), []byte("crafter"), []byte("flat683"))
	for name, c := range map[string]struct {
		doc  []byte
		want string
	}{
		"garbage":       {[]byte("format: 2\n"), ""},
		"other product": {other, "the release is of product flat683, not of crafter"},
	} {
		for range 2 {
			_, added, err := Accept(st, cfg, "crafter", c.doc, "alice")
			var unusable *UnusableError
			if !errors.As(err, &unusable) || added || unusable.Reason == "" || (c.want != "" && unusable.Reason != c.want) ||
				err.Error() != unusable.Reason {
				t.Fatalf("%s: added=%v %v", name, added, err)
			}
		}
	}
	if rows, err := st.Releases("crafter", 0); err != nil || len(rows) != 0 {
		t.Fatalf("stored %+v %v", rows, err)
	}
	doc := exampleRelease(t, "a")
	for i := range 2 {
		row, added, err := Accept(st, cfg, "crafter", doc, "alice")
		if err != nil || row.Number != 1 || added != (i == 0) || row.MadeBy != store.MadeByPush || row.By != "alice" {
			t.Fatalf("accepted %d: %+v %v %v", i, row, added, err)
		}
	}
	var unknown *UnusableError
	if _, _, err := Accept(st, cfg, "nosuch", doc, ""); err == nil || errors.As(err, &unknown) {
		t.Errorf("an unknown product is not an unusable document: %v", err)
	}
	if rows, _ := st.Releases("crafter", 0); len(rows) != 1 {
		t.Errorf("%d rows", len(rows))
	}
}

func TestWatcherRemembersTheSet(t *testing.T) {
	h := newHarness(t, time.Hour)
	if l := h.remembered(); l.Set != nil || !l.At.IsZero() || !l.Since.IsZero() || l.Err != "" {
		t.Errorf("before the first look: %+v", l)
	}
	h.ready()
	h.run()
	waitFor(t, "the first look", func() bool { return h.remembered().Set != nil })
	l := h.remembered()
	want := "description=4\n" + h.api + "=15\n" + h.web + "=32"
	if l.Set.State != SetReady || l.Set.Key() != want || l.At.IsZero() || !l.Since.Equal(l.At) || l.Err != "" {
		t.Errorf("look: %+v, key %q", l, l.Set.Key())
	}
	if l.At.After(h.w.Now()) {
		t.Errorf("At %s is after the watcher's clock", l.At)
	}
	if !strings.Contains(h.log.String(), `level=INFO msg="the registry was read" product=crafter state=ready reason=""`) {
		t.Errorf("log:\n%s", h.log)
	}
	if _, ok := h.w.Remembered("flat683"); ok {
		t.Error("flat683 has no registry section, yet a look is remembered")
	}
}

func TestWatcherSinceMovesOnlyWhenTheSetChanges(t *testing.T) {
	h := newHarness(t, time.Hour)
	c := &clock{t: time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)}
	h.w.now = c.now
	h.ready()
	first := h.look()
	if first.Set == nil || first.Err != "" || !first.Since.Equal(first.At) {
		t.Fatalf("first look: %+v", first)
	}
	var l Look
	for range 2 {
		l = h.look()
		if !l.At.After(first.At) || !l.Since.Equal(first.At) || l.Err != "" {
			t.Errorf("an equal look: %+v, first at %s", l, first.At)
		}
	}
	h.push(apiRepo, labels("16"))
	moved := h.look()
	if !moved.Since.Equal(moved.At) || !moved.At.After(l.At) || !strings.Contains(moved.Set.Key(), h.api+"=16") {
		t.Errorf("a new api version: %+v", moved)
	}
	h.reg.Fail(http.StatusInternalServerError)
	failed := h.look()
	if failed.Set != moved.Set || !failed.At.Equal(moved.At) || !failed.Since.Equal(moved.Since) ||
		!strings.Contains(failed.Err, "500 Internal Server Error") {
		t.Errorf("a failed look: %+v, the look before %+v", failed, moved)
	}
	if r := h.remembered(); r != failed {
		t.Errorf("remembered %+v, want %+v", r, failed)
	}
}

func TestWatcherSurvivesErrors(t *testing.T) {
	h := newHarness(t, 10*time.Millisecond)
	h.ready()
	h.run()
	waitFor(t, "the first look", func() bool { return h.remembered().Set != nil })
	// failWith switches the registry to the status between two looks: the
	// next look is held at its first request meanwhile, so that no look
	// fails halfway on another URL (the warnings are told by text).
	failWith := func(status int) {
		release := h.reg.Hold()
		from := h.reads()
		waitFor(t, "a held look", func() bool { return h.reads() > from })
		h.reg.Fail(status)
		release()
	}
	failWith(http.StatusInternalServerError)
	h.heads(5)
	failWith(http.StatusBadGateway)
	h.heads(5)
	log := h.log.String()
	if n := strings.Count(log, "level=WARN"); n != 2 || strings.Count(log, "500 Internal Server Error") != 1 ||
		strings.Count(log, "502 Bad Gateway") != 1 ||
		!strings.Contains(log, `level=WARN msg="reading the registry failed" product=crafter description=`+h.desc+" error=") {
		t.Errorf("warnings %d:\n%s", n, log)
	}
	if l := h.remembered(); l.Set == nil || l.Set.State != SetReady || !strings.Contains(l.Err, "502 Bad Gateway") {
		t.Errorf("look while failing: %+v", l)
	}
	h.reg.Fail(0)
	waitFor(t, "a look that works", func() bool { return h.remembered().Err == "" })
	h.heads(3)
	log = h.log.String()
	if n := strings.Count(log, "the registry answers again"); n != 1 {
		t.Errorf("recovery said %d times:\n%s", n, log)
	}
	// The same set as before the errors: read once, logged once.
	if n := strings.Count(log, "the registry was read"); n != 1 {
		t.Errorf("the set logged %d times:\n%s", n, log)
	}
}

func TestPingChecksNow(t *testing.T) {
	h := newHarness(t, time.Hour)
	h.run()
	waitFor(t, "the first look", func() bool { return h.remembered().Set != nil })
	if l := h.remembered(); l.Set.State != SetWaiting {
		t.Fatalf("an empty registry: %+v", l.Set)
	}
	h.ready()
	// The interval is an hour: only the ping can bring the set within
	// waitFor's bound.
	h.w.Check("crafter")
	waitFor(t, "the ready set", func() bool { return h.remembered().Set.State == SetReady })
	// Pings while a look runs are coalesced; a ping of a product without
	// a registry section or of no product does nothing.
	before := h.settledHeads()
	for range 20 {
		h.w.Check("crafter")
		h.w.Check("flat683")
		h.w.Check("nosuch")
	}
	// Counted from before the pings: their look may be over by now, and
	// then no further look comes.
	waitFor(t, "the look of the pings", func() bool { return h.reads() > before })
	if n := h.settledHeads() - before; n < 1 || n > 2 {
		t.Errorf("%d looks for 20 pings", n)
	}
}

// Pings right after a look are served by one look at the floor.
func TestPingFloor(t *testing.T) {
	h := newHarness(t, time.Hour)
	h.w.pingFloor = 300 * time.Millisecond
	h.run()
	waitFor(t, "the first look", func() bool { return h.remembered().Set != nil })
	first := h.remembered().At
	for range 10 {
		h.w.Check("crafter")
	}
	waitFor(t, "the look of the pings", func() bool { return h.remembered().At.After(first) })
	if d := h.remembered().At.Sub(first); d < 300*time.Millisecond {
		t.Errorf("the look of the pings ended %s after the first, before the floor", d)
	}
	if n := h.settledHeads(); n != 2 {
		t.Errorf("%d looks, want 2", n)
	}
}

func TestLookReusesAFreshLook(t *testing.T) {
	h := newHarness(t, time.Hour)
	h.w.pingFloor = time.Minute
	h.ready()
	a, b := h.look(), h.look()
	if n := h.reads(); n != 1 {
		t.Errorf("the registry was read %d times, want 1", n)
	}
	if a.Set == nil || a != b {
		t.Errorf("looks %+v and %+v", a, b)
	}
}

func TestLookGivesUpAfterTheAskTimeout(t *testing.T) {
	h := newHarness(t, time.Hour)
	h.ready()
	first := h.look()
	// Set after the first, cold look, which may itself take longer.
	h.w.askTimeout = 50 * time.Millisecond
	release := h.reg.Hold()
	start := time.Now()
	l := h.look()
	if d := time.Since(start); d > time.Second {
		t.Errorf("Look returned after %s", d)
	}
	if l.Set != first.Set || !l.At.Equal(first.At) || l.Err != "the registry did not answer within 50ms" {
		t.Errorf("look: %+v, the look before %+v", l, first)
	}
	if r := h.remembered(); r.Err != "" {
		t.Errorf("the timeout is remembered: %+v", r)
	}
	release()
	waitFor(t, "a look after the registry answered", func() bool {
		l := h.look()
		return l.Err == "" && l.At.After(first.At)
	})
}

func TestLookWithoutARegistrySection(t *testing.T) {
	h := newHarness(t, time.Hour)
	for _, product := range []string{"flat683", "nosuch"} {
		if l, ok := h.w.Look(context.Background(), product); ok || l != (Look{}) {
			t.Errorf("%s: %+v %v", product, l, ok)
		}
		if _, ok := h.w.Remembered(product); ok {
			t.Errorf("%s: remembered", product)
		}
	}
	if n := len(h.reg.Requests()); n != 0 {
		t.Errorf("%d requests to the registry", n)
	}
}

// TestLookWithACancelledContext: a Look whose own context has ended asks
// nothing and answers what is remembered, with the context's error.
func TestLookWithACancelledContext(t *testing.T) {
	h := newHarness(t, time.Hour)
	h.ready()
	first := h.look()
	before := len(h.reg.Requests())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	l, ok := h.w.Look(ctx, "crafter")
	if !ok || l.Set != first.Set || !l.At.Equal(first.At) || l.Err != context.Canceled.Error() {
		t.Errorf("look %+v %v, the look before %+v", l, ok, first)
	}
	if n := len(h.reg.Requests()); n != before {
		t.Errorf("%d requests to the registry", n-before)
	}
}

// lookers is how many Looks at the product wait for a look now.
func (w *Watcher) lookers(product string) int {
	p := w.products[product]
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.asking
}

// TestLooksShareTheRunningLook: Looks that come while a look started by
// Look runs wait for that one instead of starting their own.
func TestLooksShareTheRunningLook(t *testing.T) {
	h := newHarness(t, time.Hour)
	h.ready()
	release := h.reg.Hold()
	defer release()
	var wg sync.WaitGroup
	looks := make([]Look, 5)
	for i := range looks {
		wg.Go(func() { looks[i] = h.look() })
	}
	waitFor(t, "the held look", func() bool { return h.reads() == 1 })
	waitFor(t, "the other Looks to join", func() bool { return h.w.lookers("crafter") == len(looks) })
	release()
	wg.Wait()
	if n := h.reads(); n != 1 {
		t.Errorf("the registry was read %d times for 5 Looks", n)
	}
	for _, l := range looks {
		if l.Set == nil || l != looks[0] {
			t.Errorf("look %+v, want %+v", l, looks[0])
		}
	}
}

// TestRunEndsTheLooks: when Run returns, no look of Look is in flight,
// also one held by the registry; a Look afterwards asks nothing.
func TestRunEndsTheLooks(t *testing.T) {
	h := newHarness(t, time.Hour)
	h.ready()
	h.look()
	release := h.reg.Hold()
	defer release()
	stop := h.run()
	answered := make(chan Look, 1)
	go func() { answered <- h.look() }()
	p := h.w.products["crafter"]
	asked := func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.asked != nil
	}
	// The loop's look is held by the registry; Look's waits for it.
	waitFor(t, "the held looks", func() bool { return h.reads() == 2 && asked() })
	start := time.Now()
	stop()
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("Run returned after %s", d)
	}
	if asked() {
		t.Error("a look of Look is in flight after Run returned")
	}
	select {
	case <-answered:
	case <-time.After(2 * time.Second):
		t.Fatal("Look did not answer after Run returned")
	}
	before := len(h.reg.Requests())
	if l := h.look(); l.Set == nil || l.Err == "" {
		t.Errorf("a look after Run: %+v", l)
	}
	if n := len(h.reg.Requests()); n != before {
		t.Errorf("%d requests after Run returned", n-before)
	}
}

// report stores a report of crafter received now by the watcher's clock.
func (h *harness) report(clean bool, outcomes ...store.BuildOutcome) store.BuildReport {
	h.t.Helper()
	rep := store.BuildReport{Digest: fmt.Sprintf("d%d", time.Now().UnixNano()), Received: h.w.Now().Truncate(time.Second),
		Revision: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", Subject: "fix login", Clean: clean, Complete: true}
	if _, err := h.w.st.RecordBuildReport("crafter", rep, outcomes); err != nil {
		h.t.Fatal(err)
	}
	return rep
}

// releases are the releases of crafter, newest first.
func (h *harness) releases() []store.ReleaseRow {
	h.t.Helper()
	rows, err := h.w.st.Releases("crafter", 0)
	if err != nil {
		h.t.Fatal(err)
	}
	return rows
}

func TestCreateMakesTheRelease(t *testing.T) {
	h := newHarness(t, time.Hour)
	var told []store.ReleaseRow
	h.w.OnRelease(func(product string, row store.ReleaseRow) {
		if product != "crafter" {
			t.Errorf("OnRelease of %s", product)
		}
		told = append(told, row)
	})
	h.ready()
	h.look()
	// No report: held for one, which a person may go around.
	row, d, err := h.w.Create("crafter", "", "alice")
	if err != nil || row.Number != 1 || row.MadeBy != store.MadeByCreate || row.By != "alice" || row.Revision != "" ||
		d.State != StateReady || d.Held != HeldReport {
		t.Fatalf("Create: %+v %+v %v", row, d, err)
	}
	rel, err := release.Parse(row.Doc)
	if err != nil {
		t.Fatalf("the stored document: %v\n%s", err, row.Doc)
	}
	if rel.Revision != "" || rel.Subject != "" || rel.Description.Version != "4" || len(rel.Artifacts) != 2 ||
		rel.Artifacts[h.api] != (release.Artifact{Version: "15", Revision: "a1b2c3d", Modified: true}) || rel.Artifacts[h.web].Version != "32" {
		t.Errorf("release %+v", rel)
	}
	if len(told) != 1 || told[0].Number != 1 {
		t.Errorf("OnRelease told %+v", told)
	}
}

// TestCreateCarriesTheReport: with a clean report in force the release
// carries its commit and subject, and the report is used.
func TestCreateCarriesTheReport(t *testing.T) {
	h := newHarness(t, time.Hour)
	told := 0
	h.w.OnRelease(func(string, store.ReleaseRow) { told++ })
	h.ready()
	h.look()
	rep := h.report(true)
	row, d, err := h.w.Create("crafter", "", "bob")
	if err != nil || row.Number != 1 || row.Revision != rep.Revision || row.Subject != "fix login" || d.Rule != RuleReport || d.Held != "" {
		t.Fatalf("Create with a report: %+v %+v %v", row, d, err)
	}
	if rel, err := release.Parse(row.Doc); err != nil || rel.Revision != rep.Revision || rel.Subject != "fix login" {
		t.Errorf("release %+v %v", rel, err)
	}
	if got, err := h.w.st.LastBuildReport("crafter"); err != nil || !got.Used {
		t.Errorf("the report after the release: %+v %v", got, err)
	}
	if told != 1 {
		t.Errorf("OnRelease told %d times", told)
	}
}

func TestCreateRefusals(t *testing.T) {
	h := newHarness(t, time.Hour)
	if _, _, err := h.w.Create("flat683", "", "alice"); !errors.Is(err, ErrNoRegistry) ||
		err.Error() != `product flat683 has no registry section: releases come only by "onedeploy release push"` {
		t.Errorf("no registry: %v", err)
	}
	if _, _, err := h.w.Create("crafter", "", "alice"); !errors.Is(err, ErrNotRead) ||
		err.Error() != "the registry of crafter has not been read yet" {
		t.Errorf("not read: %v", err)
	}
	h.reg.Fail(http.StatusInternalServerError)
	h.look()
	if _, _, err := h.w.Create("crafter", "", "alice"); !errors.Is(err, ErrNotRead) ||
		!strings.HasPrefix(err.Error(), "the registry of crafter has not been read yet: ") || !strings.Contains(err.Error(), "500") {
		t.Errorf("not read, failing: %v", err)
	}
	h.reg.Fail(0)
	h.pushDescription("4", specOf("crafter", h.api, h.web))
	h.push(apiRepo, labels("15"))
	waiting := h.look()
	_, d, err := h.w.Create("crafter", "", "alice")
	if !errors.Is(err, ErrCannotBeMade) || d.State != StateWaiting || err.Error() != d.Line() || !strings.HasPrefix(err.Error(), "waiting: ") {
		t.Errorf("waiting: %+v %v", d, err)
	}
	if _, _, err := h.w.Create("crafter", "description=1", "alice"); !errors.Is(err, ErrSetChanged) ||
		err.Error() != `the registry changed since it was shown: run "onedeploy release next crafter" again` {
		t.Errorf("another key: %v", err)
	}
	h.pushDescription("5", []byte("product: crafter\ndefaults: {module: docker}\nservices:\n  web: {environments: {testing: {}}}\n"))
	h.look()
	_, d, err = h.w.Create("crafter", "", "alice")
	if !errors.Is(err, ErrCannotBeMade) || d.State != StateUnusable || err.Error() != d.Line() || !strings.HasPrefix(err.Error(), "cannot be made: ") {
		t.Errorf("unusable: %+v %v", d, err)
	}
	if rows := h.releases(); len(rows) != 0 {
		t.Fatalf("a refusal stored %+v", rows)
	}
	// The waiting set's key was the set's: it is refused for being waiting.
	if _, _, err := h.w.Create("crafter", waiting.Set.Key(), "alice"); !errors.Is(err, ErrSetChanged) {
		t.Errorf("the waiting key after a change: %v", err)
	}
	h.pushDescription("4", specOf("crafter", h.api, h.web))
	h.push(webRepo, labels("32"))
	h.look()
	if _, _, err := h.w.Create("crafter", "", "alice"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.w.Create("crafter", "", "alice"); !errors.Is(err, ErrNothingNew) ||
		err.Error() != "nothing new: the registry holds what release 1 of crafter has" {
		t.Errorf("nothing new: %v", err)
	}
	if rows := h.releases(); len(rows) != 1 {
		t.Errorf("releases %+v", rows)
	}
}

// TestCreateWithAnOldKey: a key shown before the set changed is refused;
// the key of the set as it is now makes the release.
func TestCreateWithAnOldKey(t *testing.T) {
	h := newHarness(t, time.Hour)
	h.ready()
	shown := h.look().Set.Key()
	h.push(apiRepo, labels("16"))
	now := h.look().Set.Key()
	if _, _, err := h.w.Create("crafter", shown, "alice"); !errors.Is(err, ErrSetChanged) {
		t.Fatalf("an old key: %v", err)
	}
	if rows := h.releases(); len(rows) != 0 {
		t.Fatalf("stored %+v", rows)
	}
	row, _, err := h.w.Create("crafter", now, "alice")
	if err != nil || row.Number != 1 {
		t.Fatalf("the key of now: %+v %v", row, err)
	}
}

func TestCreateTwiceMakesOneRelease(t *testing.T) {
	h := newHarness(t, time.Hour)
	h.ready()
	h.look()
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() { _, _, errs[i] = h.w.Create("crafter", "", "alice") })
	}
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) {
		t.Fatalf("errors %v", errs)
	}
	for _, err := range errs {
		if err != nil && !errors.Is(err, ErrNothingNew) {
			t.Errorf("the second: %v", err)
		}
	}
	if rows := h.releases(); len(rows) != 1 {
		t.Errorf("releases %+v", rows)
	}
}

// TestSetPingFloor: the floor set is the floor of the watchers made
// afterwards, until it is set back.
func TestSetPingFloor(t *testing.T) {
	cfg := testConfig("127.0.0.1:1/crafter/deploy-config", time.Hour)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	restore := SetPingFloor(100 * time.Millisecond)
	if w := NewWatcher(nil, cfg, log); w.pingFloor != 100*time.Millisecond {
		restore()
		t.Fatalf("floor %s", w.pingFloor)
	}
	restore()
	if w := NewWatcher(nil, cfg, log); w.pingFloor != pingFloor {
		t.Fatalf("floor after restore %s", w.pingFloor)
	}
}

func TestDetail(t *testing.T) {
	for _, c := range []struct {
		row   store.ReleaseRow
		added bool
		want  string
	}{
		{store.ReleaseRow{Number: 3, Revision: "a1b2c3d"}, true, "release 3 added, revision a1b2c3d"},
		{store.ReleaseRow{Number: 3}, true, "release 3 added"},
		{store.ReleaseRow{Number: 3}, false, "release 3 already stored with the same content"},
	} {
		if got := Detail(c.row, c.added); got != c.want {
			t.Errorf("Detail(%+v, %v) = %q, want %q", c.row, c.added, got, c.want)
		}
	}
}
