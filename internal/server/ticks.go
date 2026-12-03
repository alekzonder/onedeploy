package server

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/planner"
	"github.com/alekzonder/onedeploy/internal/reconciler"
	"github.com/alekzonder/onedeploy/internal/secrets"
	"github.com/alekzonder/onedeploy/internal/server/config"
)

// The retention of old logs runs retentionDelay after the start, then
// every retentionEvery.
const (
	retentionDelay = time.Minute
	retentionEvery = 24 * time.Hour
)

// watchSecrets runs the secrets check every secrets.interval until ctx
// ends; without a provider it returns at once.
func (s *Server) watchSecrets(ctx context.Context) {
	if s.secrets == nil {
		return
	}
	t := time.NewTicker(s.secretsInterval())
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.secretsTick(ctx)
		}
	}
}

func (s *Server) secretsInterval() time.Duration {
	if s.cfg.Secrets.Interval > 0 {
		return s.cfg.Secrets.Interval
	}
	return config.DefaultSecretsInterval
}

// providerError is a failure of the secrets provider in the secrets
// check.
type providerError struct{ err error }

func (e *providerError) Error() string { return e.err.Error() }

// secretsTick is one secrets check: for every pair without hold, one pair
// after another, it asks the provider for the latest version of every
// secret the pair's desired revision names and of every secret the target
// of the pair's newest plan of automation names when that plan is ready
// or failed (the target automation works on), and asks automation to
// look at the pair again (a recheck, see lookAgain) when what it sees
// changed. It notifies nothing: the pass it triggers does. A provider that
// fails stops the check until the next tick, triggers nothing, keeps what
// the last complete check saw and is logged once per distinct failure, and
// once when it answers again. A secret of the desired revision that no
// longer exists is logged once for its pair and the check goes on; it
// triggers nothing by itself (see noteMissing). The whole check is bounded
// by secrets.interval.
func (s *Server) secretsTick(ctx context.Context) {
	if s.secrets == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, s.secretsInterval())
	defer cancel()
	answered := false
	seen := secretsSeen{missing: map[secretKey]bool{}, found: map[secretKey]bool{}}
	looks := map[api.Pair]look{}
	for _, product := range slices.Sorted(maps.Keys(s.cfg.Products)) {
		for _, env := range slices.Sorted(maps.Keys(s.cfg.Products[product].Environments)) {
			pair := api.Pair{Product: product, Environment: env}
			l, asked, err := s.observe(ctx, pair, seen)
			if err != nil {
				s.providerFailed(err)
				return
			}
			answered = answered || asked
			if l.obs != nil {
				looks[pair] = l
			}
		}
	}
	s.noteMissing(seen)
	back := answered && s.providerAnswered()
	for _, pair := range s.lookAgain(looks, back) {
		s.recheck(pair)
	}
}

// secretRef names one secret of one service of a pair.
type secretRef struct{ service, name string }

// missingVersion is what an observation holds for a secret that does not
// exist.
const missingVersion = -1

// observation is what one secrets check saw for one pair: for every secret
// it looked at, its latest usable version, or missingVersion.
type observation map[secretRef]int

// look is what one secrets check found for one pair.
type look struct {
	// obs is the observation; nil when the pair is on hold.
	obs observation
	// named are the versions the pair's documents name for the same
	// secrets (see namedSecrets): what a secret not looked at before is
	// compared with.
	named observation
	// planFailed: the last attempt of automation on the pair is a plan
	// that failed its checks.
	planFailed bool
	// unread is the target hash of the pair's newest plan of automation
	// when that plan failed its secrets check and every secret it names
	// exists now: the provider did not answer while it was built.
	unread string
	// rechecked is the last such target the check asked a recheck for:
	// one recheck per target.
	rechecked string
}

// differs reports whether now differs from before in a way automation can
// plan with: a secret that exists has another version than before. For a
// secret before did not look at, before is the version the documents name
// (named). A secret that is missing now, or no longer looked at, is no
// difference: the running revision keeps its files, and a plan would only
// fail.
func (now observation) differs(before, named observation) bool {
	for ref, v := range now {
		if v == missingVersion {
			continue
		}
		old, known := before[ref]
		if !known {
			old = named[ref]
		}
		if old != v {
			return true
		}
	}
	return false
}

// lookAgain remembers the looks of this check, which replace those of the
// last one (a pair without a look is forgotten), and returns the pairs
// automation should look at again:
//   - a secret changed since the last complete check: a version changed,
//     or a secret that was missing exists (a secret the last check did not
//     look at, all of them at the first check of a pair after the master
//     started or after hold, is compared with the version the pair's
//     documents name);
//   - the provider answers again after it failed (back), and the pair's
//     last plan of automation failed its checks;
//   - the pair's newest plan of automation failed its secrets check and
//     every secret it names exists now (an outage the check did not see),
//     once per target.
func (s *Server) lookAgain(looks map[api.Pair]look, back bool) []api.Pair {
	s.secretsMu.Lock()
	defer s.secretsMu.Unlock()
	before := s.secretsSeen
	s.secretsSeen = make(map[api.Pair]look, len(looks))
	var out []api.Pair
	for _, pair := range slices.SortedFunc(maps.Keys(looks), comparePairs) {
		l, prev := looks[pair], before[pair]
		l.rechecked = prev.rechecked
		reason := ""
		switch {
		case l.obs.differs(prev.obs, l.named):
			reason = "a secret changed in the secrets provider"
		case back && l.planFailed:
			reason = "the secrets provider answers again and the last plan failed its checks"
		case l.unread != "" && l.unread != l.rechecked:
			reason = "the last plan failed its secrets check and every secret it names exists now"
		}
		if reason != "" {
			if l.unread != "" {
				l.rechecked = l.unread
			}
			s.log.Info("secrets check: automation looks at the environment again", "product", pair.Product,
				"environment", pair.Environment, "reason", reason)
			out = append(out, pair)
		}
		s.secretsSeen[pair] = l
	}
	return out
}

func comparePairs(a, b api.Pair) int {
	return strings.Compare(a.Product+"/"+a.Environment, b.Product+"/"+b.Environment)
}

// secretKey names one secret of one service of a pair.
type secretKey struct {
	pair          api.Pair
	service, name string
}

// secretsSeen is what one secrets check found of the secrets of the
// desired revisions: those that no longer exist and those that do.
type secretsSeen struct{ missing, found map[secretKey]bool }

// observe looks at the secrets of the pair (see secretsTick); asked says
// whether the provider was asked. Only a failure of the provider is
// returned: one of the store is logged, and the pair keeps what the last
// check saw.
func (s *Server) observe(ctx context.Context, pair api.Pair, seen secretsSeen) (l look, asked bool, err error) {
	log := s.log.With("product", pair.Product, "environment", pair.Environment)
	es, err := s.st.EnvState(pair.Product, pair.Environment)
	if err != nil {
		log.Error("secrets check: read the state of the environment", "error", err)
		return s.lastLook(pair), false, nil
	}
	if es.Hold {
		return look{}, false, nil
	}
	n, err := s.namedSecrets(pair)
	if err != nil {
		log.Error("secrets check: read the secrets the environment names", "error", err)
		return s.lastLook(pair), false, nil
	}
	l = look{obs: observation{}, named: n.versions, planFailed: es.AutoOutcome == reconciler.OutcomePlanFailed}
	tmpl := secretsPath(s.cfg)
	for _, ref := range slices.SortedFunc(maps.Keys(n.versions), compareRefs) {
		key := secretKey{pair: pair, service: ref.service, name: ref.name}
		latest, err := s.secrets.Latest(ctx, secrets.Path(tmpl, pair.Product, pair.Environment, ref.service, ref.name))
		switch {
		case errors.Is(err, secrets.ErrNotFound):
			latest = missingVersion
		case err != nil:
			return look{}, asked, &providerError{fmt.Errorf("service %s, secret %s: %w", ref.service, ref.name, err)}
		}
		asked = true
		l.obs[ref] = latest
		// The running revision keeps its files; a plan finds a missing
		// secret when it is built.
		if n.desired[ref] != 0 {
			if latest == missingVersion {
				seen.missing[key] = true
			} else {
				seen.found[key] = true
			}
		}
	}
	if n.unreadHash != "" && !slices.ContainsFunc(n.planRefs, func(r secretRef) bool { return l.obs[r] == missingVersion }) {
		l.unread = n.unreadHash
	}
	return l, asked, nil
}

func compareRefs(a, b secretRef) int {
	return strings.Compare(a.service+"/"+a.name, b.service+"/"+b.name)
}

// lastLook is what the last complete check saw of the pair.
func (s *Server) lastLook(pair api.Pair) look {
	s.secretsMu.Lock()
	defer s.secretsMu.Unlock()
	return s.secretsSeen[pair]
}

// known is a version a document names as an observation holds it: version
// 0 (none was found: the secret was missing, or the provider did not
// answer) is missingVersion.
func known(version int) int {
	if version == 0 {
		return missingVersion
	}
	return version
}

// named is what the documents of a pair name of secrets (see
// namedSecrets).
type named struct {
	// versions are the versions named, by secret: those of the target of
	// the newest plan of automation of the pair when that plan is ready or
	// failed, else those of the desired revision (as known gives them).
	versions observation
	// desired are the versions the desired revision names.
	desired map[secretRef]int
	// planRefs are the secrets that plan's target names.
	planRefs []secretRef
	// unreadHash is that plan's target hash when the plan failed its
	// secrets check.
	unreadHash string
}

// namedSecrets is what the secrets check looks at for the pair: the
// secrets of its desired revision and of the target of its newest plan of
// automation when that plan is ready or failed.
func (s *Server) namedSecrets(pair api.Pair) (named, error) {
	n := named{versions: observation{}, desired: map[secretRef]int{}}
	rev, err := s.st.Desired(pair.Product, pair.Environment)
	if err != nil {
		return named{}, err
	}
	if rev != nil {
		for svc, spec := range rev.State.Services {
			for name, v := range spec.Secrets {
				n.versions[secretRef{svc, name}], n.desired[secretRef{svc, name}] = known(v), v
			}
		}
	}
	plan, err := s.st.NewestAutoPlan(pair.Product, pair.Environment)
	if err != nil {
		return named{}, err
	}
	if plan == nil || plan.Target == nil || plan.Status != planner.StatusReady && plan.Status != planner.StatusFailed {
		return n, nil
	}
	for svc, spec := range plan.Target.Services {
		for name, v := range spec.Secrets {
			n.versions[secretRef{svc, name}] = known(v)
			n.planRefs = append(n.planRefs, secretRef{svc, name})
		}
	}
	if plan.Status == planner.StatusFailed && slices.ContainsFunc(plan.Checks, func(c api.Check) bool {
		return c.Name == planner.CheckSecrets && !c.OK
	}) {
		n.unreadHash = plan.Target.ContentHash()
	}
	return n, nil
}

// noteMissing replaces what the last complete check found missing by
// what this one found: a secret newly missing is a warning; one that was
// missing and was found now is an info line; one that is no longer looked
// at (no longer named, its pair on hold or gone) is forgotten silently,
// so that it is a warning again when it is named again and still missing.
func (s *Server) noteMissing(seen secretsSeen) {
	s.secretsMu.Lock()
	defer s.secretsMu.Unlock()
	text := func(k secretKey, what string) string {
		return fmt.Sprintf("secrets check: %s/%s: secret %s of service %s %s", k.pair.Product, k.pair.Environment, k.name, k.service, what)
	}
	for _, k := range sortedKeys(seen.missing) {
		if !s.secretsGone[k] {
			s.log.Warn(text(k, "no longer exists in the secrets provider"))
		}
	}
	for _, k := range sortedKeys(s.secretsGone) {
		if !seen.missing[k] && seen.found[k] {
			s.log.Info(text(k, "exists again"))
		}
	}
	s.secretsGone = seen.missing
}

func sortedKeys(m map[secretKey]bool) []secretKey {
	keys := slices.Collect(maps.Keys(m))
	slices.SortFunc(keys, func(a, b secretKey) int {
		return strings.Compare(a.pair.Product+"/"+a.pair.Environment+"/"+a.service+"/"+a.name,
			b.pair.Product+"/"+b.pair.Environment+"/"+b.service+"/"+b.name)
	})
	return keys
}

func (s *Server) providerFailed(err error) {
	s.secretsMu.Lock()
	defer s.secretsMu.Unlock()
	if text := err.Error(); text != s.secretsFail {
		s.secretsFail = text
		s.log.Warn("secrets check: the secrets provider did not answer", "error", text)
	}
}

// providerAnswered notes that the provider answered; true when it had
// failed before.
func (s *Server) providerAnswered() bool {
	s.secretsMu.Lock()
	defer s.secretsMu.Unlock()
	if s.secretsFail == "" {
		return false
	}
	s.secretsFail = ""
	s.log.Info("secrets check: the secrets provider answers again")
	return true
}

// watchRetention removes old logs and tasks retentionDelay after the
// start and then every retentionEvery, until ctx ends; with log.max_age 0
// it returns at once.
func (s *Server) watchRetention(ctx context.Context) {
	if s.cfg.Log.MaxAge <= 0 {
		return
	}
	wait := retentionDelay
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
			s.retain()
			wait = retentionEvery
		}
	}
}

// retain deletes the log lines of the deployments that ended more than
// log.max_age ago, and the tasks that ended that long ago and belong to no
// deployment or to such a deployment. Plans, deployments with their
// steps, revisions and the audit log are kept.
func (s *Server) retain() {
	maxAge := s.cfg.Log.MaxAge
	if maxAge <= 0 {
		return
	}
	cutoff := s.queue.Now().Add(-maxAge)
	lines, err := s.st.DeleteLogsBefore(cutoff)
	if err != nil {
		s.log.Error("remove old logs", "error", err)
	}
	tasks, err := s.st.DeleteTasksBefore(cutoff)
	if err != nil {
		s.log.Error("remove old tasks", "error", err)
	}
	if lines > 0 || tasks > 0 {
		s.log.Info("old logs and tasks removed", "max_age", config.FormatAge(maxAge), "log_lines", lines, "tasks", tasks)
	}
}
