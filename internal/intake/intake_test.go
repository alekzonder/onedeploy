package intake

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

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
	h.reg.Fail(http.StatusInternalServerError)
	h.heads(5)
	h.reg.Fail(http.StatusBadGateway)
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
	h.heads(1)
	if n := h.settledHeads() - before; n < 1 || n > 2 {
		t.Errorf("%d looks for 20 pings", n)
	}
}

// Pings right after a look are served by one look at the floor.
func TestPingFloor(t *testing.T) {
	h := newHarness(t, time.Hour)
	h.w.pingFloor = 300 * time.Millisecond
	h.run()
	h.heads(1)
	waitFor(t, "the first look", func() bool { return h.remembered().Set != nil })
	start := time.Now()
	for range 10 {
		h.w.Check("crafter")
	}
	h.heads(1)
	if d := time.Since(start); d < 250*time.Millisecond {
		t.Errorf("the ping was served after %s, before the floor", d)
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
	h.w.askTimeout = 50 * time.Millisecond
	h.ready()
	first := h.look()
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
