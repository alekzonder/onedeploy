package intake

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/release"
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

// newPingFloor is the floor of the watchers NewWatcher makes, in
// nanoseconds: pingFloor unless SetPingFloor lowered it.
var newPingFloor atomic.Int64

func init() { newPingFloor.Store(int64(pingFloor)) }

// SetPingFloor sets the floor between looks (pingFloor) of the watchers
// made from now on and returns the function that sets the one before
// again. Only tests that run a whole master in their process call it, to
// spend less real time on the floor; the master itself never does.
func SetPingFloor(d time.Duration) (restore func()) {
	before := newPingFloor.Swap(int64(d))
	return func() { newPingFloor.Store(before) }
}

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
// last look in memory. It judges the remembered set (Judge) and makes a
// release of it when a person asks (Create). After every successful look
// at a product with release: auto it makes the release when the decision
// has a rule, and tells of a set that cannot make a release (OnUnusable).
type Watcher struct {
	onManifestWait func(product, reason string)
	st             *store.Store
	cfg            *config.Config
	log            *slog.Logger

	onRelease  func(product string, row store.ReleaseRow) // see OnRelease; nil: none
	onUnusable func(product string, set *Set)             // see OnUnusable; nil: none

	// life ends when the context of Run ends: the looks Look starts run
	// under it, and Run waits for them (looks) before it returns.
	life    context.Context
	endLife context.CancelFunc
	lifeMu  sync.Mutex     // guards ended and the start of a look
	ended   bool           // under lifeMu: Run is returning, no look starts
	looks   sync.WaitGroup // the looks Look started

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
	auto    bool          // release: auto
	wake    chan struct{} // one ping waits at most

	run sync.Mutex // held by the look that runs, and by Create: one at a time
	// told is the Key and Reason of the unusable set told of last, under
	// run; in memory only.
	told string

	mu     sync.Mutex // guards what follows
	look   Look
	ended  time.Time     // when the newest look ended, failed or not
	asked  chan struct{} // closed when the look Look started ends; nil when none runs
	asking int           // how many Looks wait for a look now
}

// NewWatcher makes the watcher of the products of cfg that have a
// registry section; nothing is read until Run, Check or Look.
func NewWatcher(st *store.Store, cfg *config.Config, log *slog.Logger) *Watcher {
	w := &Watcher{st: st, cfg: cfg, log: log, now: time.Now,
		maxDelay: maxStartDelay, pingFloor: time.Duration(newPingFloor.Load()), askTimeout: AskTimeout, products: map[string]*watch{}}
	w.life, w.endLife = context.WithCancel(context.Background())
	for name, p := range cfg.Products {
		if p.Registry.Description != "" {
			src := SourceOf(name, p.Registry)
			src.Manifest, _ = manifestPolicy(p)
			w.products[name] = &watch{product: name, reg: p.Registry, auto: p.Release == config.ReleaseAuto,
				reader: NewReader(src), wake: make(chan struct{}, 1)}
		}
	}
	return w
}

// Now is the watcher's clock: looks, reports and decisions share it.
func (w *Watcher) Now() time.Time { return w.now() }

// OnRelease sets the function told of every release the watcher makes;
// call it before Run and before Create.
func (w *Watcher) OnRelease(f func(product string, row store.ReleaseRow)) { w.onRelease = f }

// OnUnusable sets the function told of a set of a product with release:
// auto that cannot make a release (see unusable: the last Key and Reason
// told of is not told again); call it before Run. It is called under the product's lock and must not block.
func (w *Watcher) OnUnusable(f func(product string, set *Set)) { w.onUnusable = f }

// Run looks at every product with a registry section, each in its own
// loop, until ctx ends; then the looks Look started end too. It returns
// when the loops and those looks have returned; no look starts afterwards.
func (w *Watcher) Run(ctx context.Context) {
	stop := context.AfterFunc(ctx, w.endLife)
	defer stop()
	var wg sync.WaitGroup
	for _, product := range slices.Sorted(maps.Keys(w.products)) {
		wg.Go(func() { w.loop(ctx, w.products[product]) })
	}
	wg.Wait()
	w.lifeMu.Lock()
	w.ended = true
	w.lifeMu.Unlock()
	w.endLife()
	w.looks.Wait()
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
// and answers the last look without another when that ended under 2 s ago;
// Looks that come while a look started by Look runs share it. It waits at
// most AskTimeout, and not after ctx ended: then it answers what is
// remembered, with Err "the registry did not answer within 15s" or the
// error of ctx in the answer only. The look goes on when the answer was
// given, within CheckTimeout, until Run returns.
func (w *Watcher) Look(ctx context.Context, product string) (Look, bool) {
	p, ok := w.products[product]
	if !ok {
		return Look{}, false
	}
	if err := ctx.Err(); err != nil {
		l := p.remembered()
		l.Err = err.Error()
		return l, true
	}
	done := w.startLook(p)
	if done == nil {
		l := p.remembered()
		l.Err = "the master is stopping"
		return l, true
	}
	p.mu.Lock()
	p.asking++
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.asking--
		p.mu.Unlock()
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

// startLook starts a look at p under the watcher's life, or returns the
// one that runs; it returns the channel closed when that look ends, nil
// when Run has returned.
func (w *Watcher) startLook(p *watch) <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.asked != nil {
		return p.asked
	}
	w.lifeMu.Lock()
	defer w.lifeMu.Unlock()
	if w.ended {
		return nil
	}
	done := make(chan struct{})
	p.asked = done
	w.looks.Add(1)
	go func() {
		defer w.looks.Done()
		w.lookAt(w.life, p, w.pingFloor)
		p.mu.Lock()
		p.asked = nil
		p.mu.Unlock()
		close(done)
	}()
	return done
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
// runs; not when the newest look ended less than fresh ago. After a
// successful read of a product with release: auto it acts on the set.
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
	if p.reader.src.Manifest {
		if err == nil {
			err = w.requireManifest(p, set)
		}
		if e := w.recordWait(cctx, p, set, err); e != nil {
			w.log.Error("save deploy-config wait", "product", p.product, "error", e)
		}
	}
	w.record(p, set, err)
	if err == nil && p.auto {
		w.act(p)
	}
}

// autoAction is the audit action of a release the watcher makes on its
// own, the action of the route that makes one for a person.
const autoAction = "release.create"

// act does what release: auto does after a successful look, under the
// product's lock: it makes the release of a set ready with a rule, and
// tells once of a set that cannot make one; anything else waits. A
// failure is logged: the next look tries again.
func (w *Watcher) act(p *watch) {
	l, d, _, err := w.judge(p)
	if err != nil {
		w.log.Error("judge the set of the registry", "product", p.product, "error", err)
		return
	}
	switch {
	case d.State == StateReady && d.Rule != "":
		w.autoRelease(p, l.Set, d)
	case d.State == StateUnusable && !p.reader.src.Manifest:
		w.unusable(p, l.Set)
	}
}

// autoRelease makes the release of a set ready with a rule, under the
// token name By, and audits it.
func (w *Watcher) autoRelease(p *watch, set *Set, d Decision) {
	madeBy, from := store.MadeByRegistry, "the versions in the registry"
	if d.Rule == RuleReport {
		madeBy, from = store.MadeByReport, "the report"
		if d.Report != nil && d.Report.Revision != "" {
			from += " of " + short(d.Report.Revision)
		}
	}
	// release logs a failure to mark the report used and goes on: the
	// report then stays in force until wait runs out, and the next look
	// releases by it again only if the set changed (an unchanged set is
	// nothing new against this release).
	row, err := w.release(p.product, set, d, madeBy, "")
	if err != nil {
		w.log.Error("make a release from the registry", "product", p.product, "error", err)
		return
	}
	w.log.Info("release made", "product", p.product, "release", row.Number, "made_by", madeBy)
	e := api.AuditEntry{Token: By, Action: autoAction, Product: p.product,
		Detail: fmt.Sprintf("release %d made from %s", row.Number, from), OK: true}
	if err := w.st.Audit(e); err != nil {
		w.log.Error("write the audit log", "action", autoAction, "token", By, "error", err)
	}
}

// unusable tells of a set that cannot make a release, once per its Key
// and Reason (the last one told is remembered: the same set is told of
// again only after another); no number is spent.
func (w *Watcher) unusable(p *watch, set *Set) {
	told := set.Key() + "\n" + set.Reason
	if told == p.told {
		return
	}
	p.told = told
	w.log.Warn("a release cannot be made", "product", p.product, "reason", set.Reason)
	if w.onUnusable != nil {
		w.onUnusable(p.product, set)
	}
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

// Judge decides on the remembered look with what the store holds now, at
// Now(), with the product's registry.wait (the default when it is 0).
func (w *Watcher) Judge(product string) (Look, Decision, error) {
	p, ok := w.products[product]
	if !ok {
		return Look{}, Decision{}, noRegistry(product)
	}
	l, d, _, err := w.judge(p)
	return l, d, err
}

// judge is Judge with the last release, nil when none.
func (w *Watcher) judge(p *watch) (Look, Decision, *store.ReleaseRow, error) {
	l := p.remembered()
	in := Input{Set: l.Set, Since: l.Since, Now: w.now(), Wait: p.reg.Wait}
	if in.Wait <= 0 {
		in.Wait = config.DefaultRegistryWait
	}
	last, err := w.st.LatestRelease(p.product)
	if err != nil {
		return l, Decision{}, nil, err
	}
	if last != nil {
		if in.Last, err = release.Parse(last.Doc); err != nil {
			return l, Decision{}, nil, fmt.Errorf("release %d of %s: %w", last.Number, p.product, err)
		}
	}
	if p.reader.src.Manifest && l.Set != nil && l.Err != "" {
		return l, Decision{State: StateWaiting, Reason: "registry unavailable: " + l.Err}, last, nil
	}
	if l.Set != nil && l.Set.Proof != nil && l.Set.State == SetReady {
		prior, err := w.st.ProvenRelease(p.product, l.Set.Description.Version)
		if err != nil {
			return l, Decision{}, nil, err
		}
		if prior != nil {
			last = prior
			return l, Decision{State: StateNothingNew}, last, nil
		}
		return l, Decision{State: StateReady, Rule: RuleRegistry, Text: "complete deploy-config " + l.Set.Description.Version}, last, nil
	}
	if in.Outcomes, err = w.st.BuildOutcomes(p.product); err != nil {
		return l, Decision{}, nil, err
	}
	if in.Report, err = w.st.LastBuildReport(p.product); err != nil {
		return l, Decision{}, nil, err
	}
	return l, Decide(in), last, nil
}

// Create makes a release of the remembered set for a person, in any mode.
// key, when not empty, must be the Key of that set. A ready set is
// released also while it is held (Decision.Held); every refusal wraps
// ErrNoRegistry, ErrNotRead, ErrSetChanged, ErrNothingNew or
// ErrCannotBeMade and spends no number.
func (w *Watcher) Create(product, key, by string) (store.ReleaseRow, Decision, error) {
	p, ok := w.products[product]
	if !ok {
		return store.ReleaseRow{}, Decision{}, noRegistry(product)
	}
	p.run.Lock()
	defer p.run.Unlock()
	l, d, last, err := w.judge(p)
	switch {
	case err != nil:
		return store.ReleaseRow{}, d, err
	case d.State == StateUnread:
		text := "the registry of " + product + " has not been read yet"
		if l.Err != "" {
			text += ": " + l.Err
		}
		return store.ReleaseRow{}, d, refuse(ErrNotRead, "%s", text)
	case key != "" && key != l.Set.Key():
		return store.ReleaseRow{}, d, refuse(ErrSetChanged, `the registry changed since it was shown: run "onedeploy release next %s" again`, product)
	case d.State == StateNothingNew:
		return store.ReleaseRow{}, d, refuse(ErrNothingNew, "nothing new: the registry holds what release %d of %s has", last.Number, product)
	case d.State != StateReady:
		return store.ReleaseRow{}, d, refuse(ErrCannotBeMade, "%s", d.Line())
	}
	if l.Set.Proof != nil {
		ctx, cancel := context.WithTimeout(context.Background(), CheckTimeout)
		defer cancel()
		current, err := p.reader.Read(ctx)
		if err != nil || current.State != SetReady || current.Proof == nil || current.Proof.DescriptionDigest != l.Set.Proof.DescriptionDigest {
			return store.ReleaseRow{}, d, refuse(ErrSetChanged, "deploy-config changed or unavailable")
		}
	}
	row, err := w.release(product, l.Set, d, store.MadeByCreate, by)
	return row, d, err
}

// release makes the release of a ready set, under the lock of its
// product: the document of the set, with the commit and subject of the
// report when the rule is RuleReport; stored as made by madeBy, by by;
// the report used; the OnRelease function told.
func (w *Watcher) release(product string, set *Set, d Decision, madeBy, by string) (store.ReleaseRow, error) {
	var revision, subject string
	if set.Proof != nil {
		revision = set.Description.Revision
	}
	if d.Rule == RuleReport && d.Report != nil {
		revision, subject = d.Report.Revision, d.Report.Subject
	}
	rel, err := set.Release(w.now(), revision, subject)
	if err != nil {
		return store.ReleaseRow{}, err
	}
	doc, err := rel.YAML()
	if err != nil {
		return store.ReleaseRow{}, fmt.Errorf("write the release of %s: %w", product, err)
	}
	// What is stored parses: a document that does not takes no number.
	if _, err := release.Parse(doc); err != nil {
		return store.ReleaseRow{}, fmt.Errorf("the release of %s made from the registry: %w", product, err)
	}
	var row store.ReleaseRow
	var added bool
	if strict, _ := manifestPolicy(w.cfg.Products[product]); strict {
		row, added, err = w.st.AddProvenRelease(rel, doc, madeBy, by, set.Proof)
	} else {
		row, added, err = w.st.AddRelease(rel, doc, madeBy, by)
	}
	if err != nil {
		return store.ReleaseRow{}, err
	}
	if d.Rule == RuleReport && d.Report != nil {
		// The release is made: a failure here is logged, not answered.
		if err := w.st.UseBuildReport(product, d.Report.Digest); err != nil {
			w.log.Error("mark the build report used", "product", product, "release", row.Number, "error", err)
		}
	}
	if added && w.onRelease != nil {
		w.onRelease(product, row)
	}
	return row, nil
}
