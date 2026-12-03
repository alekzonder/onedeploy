package intake

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/registry"
	"github.com/alekzonder/onedeploy/internal/server/config"
	"github.com/alekzonder/onedeploy/internal/store"
)

// Bounds of the watcher.
const (
	// maxStartDelay bounds the random delay of the first check of a
	// product, so that several products do not ask the registry at once.
	maxStartDelay = time.Second
	// CheckTimeout bounds one whole check of a product.
	CheckTimeout = 2 * time.Minute
)

// Watcher takes the releases of the products that have release.ref from
// the registry: it looks at the digest of the tag latest every
// release.interval and when asked (Check), and when the digest changed it
// reads /release.yaml of the image and takes it with Accept.
//
// The digest last taken is kept in memory only: after a restart the first
// check reads the file again, and Accept stores nothing it has already.
type Watcher struct {
	st         *store.Store
	cfg        *config.Config
	onAccepted func(product string, number int)
	onRejected func(product string, row store.ReleaseRow)
	log        *slog.Logger

	maxDelay time.Duration            // of the first check; tests set 0
	wake     map[string]chan struct{} // by product with release.ref; one ping waits at most
}

// NewWatcher makes the watcher of the products of cfg that have
// release.ref. onAccepted is called for a release newly accepted,
// onRejected for a rejected document newly stored; either may be nil.
func NewWatcher(st *store.Store, cfg *config.Config, onAccepted func(product string, number int),
	onRejected func(product string, row store.ReleaseRow), log *slog.Logger) *Watcher {
	w := &Watcher{st: st, cfg: cfg, onAccepted: onAccepted, onRejected: onRejected, log: log,
		maxDelay: maxStartDelay, wake: map[string]chan struct{}{}}
	for name, p := range cfg.Products {
		if p.Release.Ref != "" {
			w.wake[name] = make(chan struct{}, 1)
		}
	}
	return w
}

// Run watches every product with release.ref, each in its own loop, until
// ctx ends; it returns when the loops have returned.
func (w *Watcher) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, product := range slices.Sorted(maps.Keys(w.wake)) {
		wg.Go(func() { w.loop(ctx, product) })
	}
	wg.Wait()
}

// Check asks for a check of the product now (the ping); it does not
// block. Pings that come while a check runs make one more check. A
// product without release.ref is ignored.
func (w *Watcher) Check(product string) {
	ch, ok := w.wake[product]
	if !ok {
		return
	}
	select {
	case ch <- struct{}{}:
	default:
	}
}

// watch is what the loop of one product remembers.
type watch struct {
	product string
	rel     config.Release
	client  *registry.Client // nil: made again (the password read again) at the next check
	done    string           // the digest of latest last taken
	lastErr string           // the text of the last error logged; "" after a success
	saidNil bool             // "nothing is published" was logged
}

func (w *Watcher) loop(ctx context.Context, product string) {
	p := &watch{product: product, rel: w.cfg.Products[product].Release}
	interval := p.rel.Interval
	if interval <= 0 {
		interval = config.DefaultReleaseInterval
	}
	var wait time.Duration
	if w.maxDelay > 0 {
		wait = rand.N(w.maxDelay)
	}
	for {
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		case <-w.wake[product]:
			t.Stop()
		}
		w.check(ctx, p)
		wait = interval
	}
}

// check looks at the registry once, within CheckTimeout. An error is
// logged at warn once per distinct text; the success after errors is
// logged at info.
func (w *Watcher) check(ctx context.Context, p *watch) {
	cctx, cancel := context.WithTimeout(ctx, CheckTimeout)
	defer cancel()
	err := w.look(cctx, p)
	if ctx.Err() != nil {
		return // the master stops
	}
	if err != nil {
		if errors.Is(err, registry.ErrUnauthorized) {
			p.client = nil // the password may have been rotated: read it again
		}
		if text := err.Error(); text != p.lastErr {
			w.log.Warn("release intake from the registry failed", "product", p.product, "ref", p.rel.Ref, "error", text)
			p.lastErr = text
		}
		return
	}
	if p.lastErr != "" {
		w.log.Info("the registry answers again", "product", p.product, "ref", p.rel.Ref)
		p.lastErr = ""
	}
}

// look takes the release of latest when its digest changed.
func (w *Watcher) look(ctx context.Context, p *watch) error {
	if p.client == nil {
		c, err := NewClient(p.rel)
		if err != nil {
			return err
		}
		p.client = c
	}
	digest, err := p.client.Digest(ctx, Tag)
	if errors.Is(err, registry.ErrNotFound) {
		if !p.saidNil {
			w.log.Info("nothing is published at the release ref yet", "product", p.product, "ref", p.rel.Ref+":"+Tag)
			p.saidNil = true
		}
		return nil
	}
	if err != nil {
		return err
	}
	p.saidNil = false
	if digest == p.done {
		return nil
	}
	doc, err := p.client.File(ctx, Tag, File)
	if err != nil {
		return err
	}
	row, added, err := Accept(w.st, w.cfg, p.product, doc)
	if err != nil {
		return fmt.Errorf("store the release from %s@%s: %w", p.rel.Ref, digest, err)
	}
	p.done = digest
	if added {
		w.taken(p, row, digest)
	}
	return nil
}

// taken records a release newly stored from the registry: the log, the
// audit log (under By) and the callbacks.
func (w *Watcher) taken(p *watch, row store.ReleaseRow, digest string) {
	from := p.rel.Ref + "@" + digest
	w.log.Info("release taken from the registry", "product", p.product, "number", row.Number, "status", row.Status, "from", from)
	accepted := row.Status == store.ReleaseAccepted
	e := api.AuditEntry{Token: By, Action: AuditAction, Product: p.product, Detail: Detail(row, true) + ", from " + from, OK: accepted}
	if err := w.st.Audit(e); err != nil {
		w.log.Error("write the audit log", "action", AuditAction, "token", By, "error", err)
	}
	switch {
	case accepted && w.onAccepted != nil:
		w.onAccepted(p.product, row.Number)
	case !accepted && w.onRejected != nil:
		w.onRejected(p.product, row)
	}
}
