package intake

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/alekzonder/onedeploy/internal/server/config"
	"github.com/alekzonder/onedeploy/internal/store"
)

// Bounds of the watcher.
const (
	// maxStartDelay bounds the random delay of the first look at a
	// product, so that several products do not ask the registry at once.
	maxStartDelay = time.Second
	// CheckTimeout bounds one whole look at a product.
	CheckTimeout = 2 * time.Minute
	// pingFloor is the least time between the end of a look and a look a
	// ping asks for: a ping sooner is served at the floor. Look answers a
	// look that ended sooner without another.
	pingFloor = 2 * time.Second
	// AskTimeout bounds how long Look waits for the registry.
	AskTimeout = 15 * time.Second
)

// Look is what the watcher remembers of the looks at the set of a
// product.
type Look struct {
	Set   *Set      // what the last successful look read; nil before the first
	At    time.Time // when that look ended
	Since time.Time // when the first of the consecutive looks that read a set of this Key ended
	Err   string    // why the newest look failed; "" when Set is of the newest look
}

// SourceOf is the source of a product's registry section.
func SourceOf(product string, r config.Registry) Source {
	return Source{Product: product, Description: r.Description, Username: r.Username,
		PasswordFile: r.PasswordFile, CAFile: r.CAFile}
}

// Watcher looks at the set of every product that has a registry section:
// every registry.interval, when asked (Check, Look), and remembers the
// last look in memory. It makes no release.
type Watcher struct {
	st  *store.Store
	cfg *config.Config
	log *slog.Logger

	now        func() time.Time // the clock; tests replace it
	maxDelay   time.Duration    // of the first look; tests set 0
	pingFloor  time.Duration    // see pingFloor; tests set 0
	askTimeout time.Duration    // see AskTimeout

	products map[string]*watch // by product with a registry section
}

// watch is the watcher of one product.
type watch struct {
	product string
	reg     config.Registry
	reader  *Reader
	wake    chan struct{} // one ping waits at most

	run sync.Mutex // held by the look that runs: one at a time

	mu    sync.Mutex // guards what follows
	look  Look
	ended time.Time // when the newest look ended, failed or not
}

// NewWatcher makes the watcher of the products of cfg that have a
// registry section; nothing is read until Run, Check or Look.
func NewWatcher(st *store.Store, cfg *config.Config, log *slog.Logger) *Watcher {
	w := &Watcher{st: st, cfg: cfg, log: log, now: time.Now,
		maxDelay: maxStartDelay, pingFloor: pingFloor, askTimeout: AskTimeout, products: map[string]*watch{}}
	for name, p := range cfg.Products {
		if p.Registry.Description != "" {
			w.products[name] = &watch{product: name, reg: p.Registry,
				reader: NewReader(SourceOf(name, p.Registry)), wake: make(chan struct{}, 1)}
		}
	}
	return w
}

// Now is the watcher's clock: looks, reports and decisions share it.
func (w *Watcher) Now() time.Time { return w.now() }

// Run looks at every product with a registry section, each in its own
// loop, until ctx ends; it returns when the loops have returned.
func (w *Watcher) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, product := range slices.Sorted(maps.Keys(w.products)) {
		wg.Go(func() { w.loop(ctx, w.products[product]) })
	}
	wg.Wait()
}

// Check asks for a look at the product now (the ping); it does not block.
// Pings that come while a look runs make one more look; a ping within 2 s
// of the end of the last look is served by one look 2 s after it. A
// product without a registry section is ignored.
func (w *Watcher) Check(product string) {
	p, ok := w.products[product]
	if !ok {
		return
	}
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// Remembered is what the watcher remembers of the product, without a
// look; ok is false for a product without a registry section.
func (w *Watcher) Remembered(product string) (Look, bool) {
	p, ok := w.products[product]
	if !ok {
		return Look{}, false
	}
	return p.remembered(), true
}

// Look looks now and answers what the watcher then remembers; ok is false
// for a product without a registry section. It waits for a look that runs,
// and answers the last look without another when that ended under 2 s ago.
// It waits at most AskTimeout: then it answers what is remembered, with Err
// "the registry did not answer within 15s" in the answer only. The look
// goes on when the answer was given, within CheckTimeout.
func (w *Watcher) Look(ctx context.Context, product string) (Look, bool) {
	p, ok := w.products[product]
	if !ok {
		return Look{}, false
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.lookAt(context.WithoutCancel(ctx), p, w.pingFloor)
	}()
	t := time.NewTimer(w.askTimeout)
	defer t.Stop()
	select {
	case <-done:
		return p.remembered(), true
	case <-t.C:
		l := p.remembered()
		l.Err = fmt.Sprintf("the registry did not answer within %s", w.askTimeout)
		return l, true
	case <-ctx.Done():
		l := p.remembered()
		l.Err = ctx.Err().Error()
		return l, true
	}
}

func (p *watch) remembered() Look {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.look
}

func (p *watch) lastEnd() time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.ended
}

func (w *Watcher) loop(ctx context.Context, p *watch) {
	interval := p.reg.Interval
	if interval <= 0 {
		interval = config.DefaultRegistryInterval
	}
	var wait time.Duration
	if w.maxDelay > 0 {
		wait = rand.N(w.maxDelay)
	}
	for {
		pinged, ok := waitPing(ctx, p.wake, wait)
		if !ok {
			return
		}
		if last := p.lastEnd(); pinged && !last.IsZero() {
			if floor := w.pingFloor - w.now().Sub(last); floor > 0 && !sleep(ctx, floor) {
				return
			}
		}
		// A ping that came meanwhile is served by this look.
		select {
		case <-p.wake:
		default:
		}
		w.lookAt(ctx, p, 0)
		wait = interval
	}
}

// waitPing waits d or for a ping; ok is false when ctx ended.
func waitPing(ctx context.Context, wake <-chan struct{}, d time.Duration) (pinged, ok bool) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false, false
	case <-t.C:
		return false, true
	case <-wake:
		return true, true
	}
}

// sleep waits d; false when ctx ended first.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// lookAt reads the set once, within CheckTimeout, after the look that
// runs; not when the newest look ended less than fresh ago.
func (w *Watcher) lookAt(ctx context.Context, p *watch, fresh time.Duration) {
	p.run.Lock()
	defer p.run.Unlock()
	if last := p.lastEnd(); fresh > 0 && !last.IsZero() && w.now().Sub(last) < fresh {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, CheckTimeout)
	defer cancel()
	set, err := p.reader.Read(cctx)
	if ctx.Err() != nil {
		return // the master stops
	}
	w.record(p, set, err)
}

// record remembers a look. A failure keeps the set and is logged at warn
// once per distinct text; the success after failures is logged at info,
// and so is a set whose key, state or reason differ from the set before.
func (w *Watcher) record(p *watch, set *Set, err error) {
	at := w.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ended = at
	if err != nil {
		if text := err.Error(); text != p.look.Err {
			w.log.Warn("reading the registry failed", "product", p.product, "description", p.reg.Description, "error", text)
			p.look.Err = text
		}
		return
	}
	if p.look.Err != "" {
		w.log.Info("the registry answers again", "product", p.product, "description", p.reg.Description)
	}
	prev, since := p.look.Set, p.look.Since
	if prev == nil || prev.Key() != set.Key() {
		since = at
	}
	if prev == nil || prev.Key() != set.Key() || prev.State != set.State || prev.Reason != set.Reason {
		w.log.Info("the registry was read", "product", p.product, "state", set.State, "reason", set.Reason)
	}
	p.look = Look{Set: set, At: at, Since: since}
}
