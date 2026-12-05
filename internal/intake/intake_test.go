package intake

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	rt "github.com/alekzonder/onedeploy/internal/registry/registrytest"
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

func testConfig(ref string, interval time.Duration) *config.Config {
	return &config.Config{Products: map[string]config.Product{
		"crafter": {Release: config.Release{Ref: ref, Interval: interval},
			Environments: map[string]config.Environment{"testing": {Deploy: config.DeployAuto}}},
		"flat683": {Environments: map[string]config.Environment{"production": {Deploy: config.DeployApprove}}},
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

// harness is a watcher over a fake registry and a store, with what its
// callbacks were called with.
type harness struct {
	t   *testing.T
	st  *store.Store
	cfg *config.Config
	reg *rt.Registry
	log *lockedBuffer

	// configure changes the watcher before it runs; may be nil.
	configure func(*Watcher)

	mu       sync.Mutex
	accepted []string
	rejected []string
}

func newHarness(t *testing.T, interval time.Duration) *harness {
	t.Helper()
	h := &harness{t: t, st: openStore(t), reg: rt.New(t, "crafter/onedeploy-release"), log: &lockedBuffer{}}
	h.cfg = testConfig(h.reg.Ref(), interval)
	return h
}

// run starts a watcher; the returned function stops it and waits for it.
func (h *harness) run() (*Watcher, func()) {
	log := slog.New(slog.NewTextHandler(h.log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	w := NewWatcher(h.st, h.cfg,
		func(product string, number int) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.accepted = append(h.accepted, fmt.Sprintf("%s %d", product, number))
		},
		func(product string, row store.ReleaseRow) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.rejected = append(h.rejected, fmt.Sprintf("%s %d", product, row.Number))
		}, log)
	w.maxDelay, w.pingFloor = 0, 0
	if h.configure != nil {
		h.configure(w)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Run(ctx)
	}()
	stop := func() {
		cancel()
		<-done
	}
	h.t.Cleanup(stop)
	return w, stop
}

func (h *harness) calls() (accepted, rejected []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.accepted...), append([]string(nil), h.rejected...)
}

func (h *harness) releases() []store.ReleaseRow {
	h.t.Helper()
	rows, err := h.st.Releases("crafter", 0)
	if err != nil {
		h.t.Fatal(err)
	}
	return rows
}

func (h *harness) audit() []string {
	h.t.Helper()
	entries, err := h.st.AuditEntries("crafter", "", 0)
	if err != nil {
		h.t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, fmt.Sprintf("%s/%s %s ok=%v %s", e.Token, e.TokenKind, e.Action, e.OK, e.Detail))
	}
	return out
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

// heads waits until the registry saw n more looks at latest.
func (h *harness) heads(n int) {
	h.t.Helper()
	from := h.reg.Count(http.MethodHead, "/manifests/latest")
	waitFor(h.t, fmt.Sprintf("%d more checks", n), func() bool {
		return h.reg.Count(http.MethodHead, "/manifests/latest") >= from+n
	})
}

func TestAcceptStoresRejectedOnce(t *testing.T) {
	st := openStore(t)
	cfg := testConfig("", 0)
	for i := range 2 {
		row, added, err := Accept(st, cfg, "crafter", []byte("format: 2\n"), "")
		if err != nil || row.Status != store.ReleaseRejected || row.Number != 1 || added != (i == 0) || row.Reason == "" {
			t.Fatalf("rejected %d: %+v %v %v", i, row, added, err)
		}
	}
	// Another product's release is rejected for this one.
	other := bytes.ReplaceAll(exampleRelease(t, "a"), []byte("crafter"), []byte("flat683"))
	row, added, err := Accept(st, cfg, "crafter", other, "")
	if err != nil || !added || row.Status != store.ReleaseRejected || row.Reason != "the release is of product flat683, not of crafter" {
		t.Fatalf("other product: %+v %v %v", row, added, err)
	}
	doc := exampleRelease(t, "a")
	for i := range 2 {
		row, added, err := Accept(st, cfg, "crafter", doc, "")
		if err != nil || row.Status != store.ReleaseAccepted || row.Number != 3 || added != (i == 0) {
			t.Fatalf("accepted %d: %+v %v %v", i, row, added, err)
		}
	}
	if _, _, err := Accept(st, cfg, "nosuch", doc, ""); err == nil {
		t.Error("an unknown product")
	}
	if rows, _ := st.Releases("crafter", 0); len(rows) != 3 {
		t.Errorf("%d rows", len(rows))
	}
}

func TestWatcherPicksUpNewLatest(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	d1 := h.reg.PushRelease("latest", exampleRelease(t, "a"))
	h.run()
	waitFor(t, "release 1", func() bool { return len(h.releases()) == 1 })
	d2 := h.reg.PushRelease("latest", exampleRelease(t, "b"))
	waitFor(t, "release 2", func() bool { return len(h.releases()) == 2 })
	rows := h.releases()
	if rows[0].Subject != "b" || rows[1].Subject != "a" || rows[0].Status != store.ReleaseAccepted {
		t.Errorf("rows %+v", rows)
	}
	waitFor(t, "the callbacks", func() bool { a, _ := h.calls(); return len(a) == 2 })
	if a, r := h.calls(); strings.Join(a, ",") != "crafter 1,crafter 2" || len(r) != 0 {
		t.Errorf("callbacks %q %q", a, r)
	}
	audit := h.audit()
	want := []string{
		"registry/ release.push ok=true release 2 added, revision a1b2c3d4e5f60718293a4b5c6d7e8f9012345678, from " + h.reg.Ref() + "@" + d2,
		"registry/ release.push ok=true release 1 added, revision a1b2c3d4e5f60718293a4b5c6d7e8f9012345678, from " + h.reg.Ref() + "@" + d1,
	}
	if strings.Join(audit, "\n") != strings.Join(want, "\n") {
		t.Errorf("audit\n%s\nwant\n%s", strings.Join(audit, "\n"), strings.Join(want, "\n"))
	}
	if !strings.Contains(h.log.String(), "release taken from the registry") {
		t.Errorf("log:\n%s", h.log)
	}
}

func TestWatcherIgnoresUnchangedDigest(t *testing.T) {
	h := newHarness(t, 10*time.Millisecond)
	h.reg.PushRelease("latest", exampleRelease(t, "a"))
	h.run()
	waitFor(t, "release 1", func() bool { return len(h.releases()) == 1 })
	h.heads(10)
	if n := h.reg.Count(http.MethodGet, "/manifests/"); n != 1 {
		t.Errorf("the manifest was read %d times, want 1", n)
	}
	if len(h.releases()) != 1 || len(h.audit()) != 1 {
		t.Errorf("releases %d, audit %q", len(h.releases()), h.audit())
	}
	if a, _ := h.calls(); len(a) != 1 {
		t.Errorf("accepted %q", a)
	}
}

func TestWatcherSurvivesErrors(t *testing.T) {
	h := newHarness(t, 10*time.Millisecond)
	h.run()
	// Nothing published yet: said once, at info.
	h.heads(5)
	if n := strings.Count(h.log.String(), "nothing is published"); n != 1 {
		t.Errorf("not found said %d times:\n%s", n, h.log)
	}
	h.reg.Fail(http.StatusInternalServerError)
	h.heads(5)
	h.reg.Fail(http.StatusBadGateway)
	h.heads(5)
	log := h.log.String()
	if n := strings.Count(log, "level=WARN"); n != 2 || strings.Count(log, "500 Internal Server Error") != 1 ||
		strings.Count(log, "502 Bad Gateway") != 1 {
		t.Errorf("warnings %d:\n%s", n, log)
	}
	h.reg.Fail(0)
	h.reg.PushRelease("latest", exampleRelease(t, "a"))
	waitFor(t, "release 1", func() bool { return len(h.releases()) == 1 })
	h.heads(3)
	if n := strings.Count(h.log.String(), "the registry answers again"); n != 1 {
		t.Errorf("recovery said %d times:\n%s", n, h.log)
	}
	if len(h.audit()) != 1 {
		t.Errorf("audit %q", h.audit())
	}
}

func TestRejectedReleaseIsStoredOnce(t *testing.T) {
	h := newHarness(t, 10*time.Millisecond)
	d := h.reg.PushRelease("latest", []byte("format: 2\n"))
	_, stop := h.run()
	waitFor(t, "the rejected release", func() bool { return len(h.releases()) == 1 })
	h.heads(5)
	stop()
	// A restarted master reads the image again, stores nothing new.
	gets := h.reg.Count(http.MethodGet, "/manifests/")
	h.run()
	waitFor(t, "a read after the restart", func() bool { return h.reg.Count(http.MethodGet, "/manifests/") > gets })
	h.heads(5)
	rows := h.releases()
	if len(rows) != 1 || rows[0].Status != store.ReleaseRejected || rows[0].Number != 1 {
		t.Fatalf("rows %+v", rows)
	}
	if a, r := h.calls(); len(a) != 0 || strings.Join(r, ",") != "crafter 1" {
		t.Errorf("callbacks %q %q", a, r)
	}
	audit := h.audit()
	if len(audit) != 1 || !strings.HasPrefix(audit[0], "registry/ release.push ok=false release 1 rejected: ") ||
		!strings.HasSuffix(audit[0], ", from "+h.reg.Ref()+"@"+d) {
		t.Errorf("audit %q", audit)
	}
	if n := h.reg.Count(http.MethodGet, "/manifests/"); n != gets+1 {
		t.Errorf("the manifest was read %d times after the restart, want 1", n-gets)
	}
}

func TestPingChecksNow(t *testing.T) {
	h := newHarness(t, time.Hour)
	w, _ := h.run()
	h.heads(1) // the first check, at the start
	h.reg.PushRelease("latest", exampleRelease(t, "a"))
	// The interval is an hour: only the ping can bring the release within
	// waitFor's bound.
	w.Check("crafter")
	waitFor(t, "release 1", func() bool { return len(h.releases()) == 1 })
	// Pings while a check runs are coalesced; a ping of a product without
	// release.ref or of no product does nothing.
	before := h.settledHeads()
	for range 20 {
		w.Check("crafter")
		w.Check("flat683")
		w.Check("nosuch")
	}
	h.heads(1)
	if n := h.settledHeads() - before; n < 1 || n > 2 {
		t.Errorf("%d checks for 20 pings", n)
	}
}

// settledHeads waits until the registry saw no look at latest for a while
// (a check a ping still makes comes at once: the tests have no floor), and
// returns how many it saw.
func (h *harness) settledHeads() int {
	h.t.Helper()
	const quiet = 300 * time.Millisecond
	n, since := h.reg.Count(http.MethodHead, "/manifests/latest"), time.Now()
	waitFor(h.t, "the looks at latest to settle", func() bool {
		if m := h.reg.Count(http.MethodHead, "/manifests/latest"); m != n {
			n, since = m, time.Now()
		}
		return time.Since(since) >= quiet
	})
	return n
}

// A registry whose GET by tag lags behind its HEAD (a replica, a cache):
// the image is read by the digest of the HEAD, so the new release is taken.
func TestWatcherReadsTheDigestItRemembers(t *testing.T) {
	h := newHarness(t, 10*time.Millisecond)
	h.reg.PushRelease("latest", exampleRelease(t, "a"))
	oldBody := h.reg.Manifest("latest")
	h.run()
	waitFor(t, "release 1", func() bool { return len(h.releases()) == 1 })
	h.reg.PushRelease("latest", exampleRelease(t, "b"))
	h.reg.StaleGet("latest", rt.OCIManifest, oldBody)
	waitFor(t, "release 2", func() bool { return len(h.releases()) == 2 })
	if rows := h.releases(); rows[0].Subject != "b" {
		t.Errorf("rows %+v", rows)
	}
}

// An image that cannot give release.yaml is read once per digest; a new
// latest is read again.
func TestWatcherRemembersABadImage(t *testing.T) {
	h := newHarness(t, 10*time.Millisecond)
	h.reg.PushImage("latest", rt.Gzip(rt.Tar(rt.File{Name: "other", Body: []byte("x")})))
	h.run()
	h.heads(10)
	if n := h.reg.Count(http.MethodGet, "/manifests/"); n != 1 {
		t.Errorf("the bad image was read %d times, want 1", n)
	}
	if n := strings.Count(h.log.String(), "has no file release.yaml"); n != 1 {
		t.Errorf("warned %d times:\n%s", n, h.log)
	}
	h.reg.PushRelease("latest", exampleRelease(t, "a"))
	waitFor(t, "release 1", func() bool { return len(h.releases()) == 1 })
}

// A failure of the store is not remembered: the next check reads the image
// again and stores it.
func TestWatcherRetriesAfterAStoreError(t *testing.T) {
	h := newHarness(t, 10*time.Millisecond)
	h.reg.PushRelease("latest", exampleRelease(t, "a"))
	var mu sync.Mutex
	fails := 2
	h.configure = func(w *Watcher) {
		w.accept = func(st *store.Store, cfg *config.Config, product string, doc []byte, by string) (store.ReleaseRow, bool, error) {
			mu.Lock()
			defer mu.Unlock()
			if fails > 0 {
				fails--
				return store.ReleaseRow{}, false, fmt.Errorf("database is locked")
			}
			return Accept(st, cfg, product, doc, "")
		}
	}
	h.run()
	waitFor(t, "release 1", func() bool { return len(h.releases()) == 1 })
	waitFor(t, "the recovery logged", func() bool { return strings.Contains(h.log.String(), "the registry answers again") })
	if n := h.reg.Count(http.MethodGet, "/manifests/"); n != 3 {
		t.Errorf("the image was read %d times, want 3", n)
	}
	log := h.log.String()
	if strings.Count(log, "database is locked") != 1 {
		t.Errorf("log:\n%s", log)
	}
}

// After the registry refused the credentials, the password file is read
// again: a rotated password is taken without a restart.
func TestWatcherRereadsThePasswordAfterA401(t *testing.T) {
	h := newHarness(t, 10*time.Millisecond)
	h.reg.UseBasic("pull", "new-password")
	h.reg.PushRelease("latest", exampleRelease(t, "a"))
	pw := filepath.Join(t.TempDir(), "registry.password")
	if err := os.WriteFile(pw, []byte("old-password\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := h.cfg.Products["crafter"]
	p.Release.Username, p.Release.PasswordFile = "pull", pw
	h.cfg.Products["crafter"] = p
	h.run()
	h.heads(3)
	if !strings.Contains(h.log.String(), "401 Unauthorized") || len(h.releases()) != 0 {
		t.Fatalf("log:\n%s", h.log)
	}
	if err := os.WriteFile(pw, []byte("new-password\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "release 1", func() bool { return len(h.releases()) == 1 })
	if strings.Contains(h.log.String(), "password\n") || strings.Contains(h.log.String(), "old-password") {
		t.Errorf("a password in the log:\n%s", h.log)
	}
}

// Pings right after a check are served by one check at the floor.
func TestPingFloor(t *testing.T) {
	h := newHarness(t, time.Hour)
	h.configure = func(w *Watcher) { w.pingFloor = 300 * time.Millisecond }
	w, _ := h.run()
	h.heads(1)
	start := time.Now()
	for range 10 {
		w.Check("crafter")
	}
	h.heads(1)
	if d := time.Since(start); d < 250*time.Millisecond {
		t.Errorf("the ping was served after %s, before the floor", d)
	}
	if n := h.settledHeads(); n != 2 {
		t.Errorf("%d checks, want 2", n)
	}
}
