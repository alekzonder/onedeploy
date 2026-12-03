package server

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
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

// secretsTick is one secrets check: for every pair without hold whose
// desired revision names secrets, one pair after another, it asks the
// provider for the latest version of each and triggers automation for
// the pair when one differs from the desired revision's. It notifies
// nothing: the pass it triggers does. A provider that fails stops the
// check until the next tick, triggers nothing and is logged once per
// distinct failure, and once when it answers again. A secret that no
// longer exists is logged once for its pair and the check goes on; it
// triggers nothing. The whole check is bounded by secrets.interval.
func (s *Server) secretsTick(ctx context.Context) {
	if s.secrets == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, s.secretsInterval())
	defer cancel()
	answered := false
	for _, product := range slices.Sorted(maps.Keys(s.cfg.Products)) {
		for _, env := range slices.Sorted(maps.Keys(s.cfg.Products[product].Environments)) {
			pair := api.Pair{Product: product, Environment: env}
			changed, asked, err := s.secretsChanged(ctx, pair)
			if err != nil {
				s.providerFailed(err)
				return
			}
			answered = answered || asked
			if changed {
				s.log.Info("secrets check: a secret has a new version", "product", product, "environment", env)
				s.trigger(pair)
			}
		}
	}
	if answered {
		s.providerAnswered()
	}
}

// secretsChanged reports whether a secret the desired revision of the
// pair names has another latest version; asked says whether the provider
// was asked. Only a failure of the provider is returned: one of the store
// is logged and the pair skipped.
func (s *Server) secretsChanged(ctx context.Context, pair api.Pair) (changed, asked bool, err error) {
	log := s.log.With("product", pair.Product, "environment", pair.Environment)
	es, err := s.st.EnvState(pair.Product, pair.Environment)
	if err != nil {
		log.Error("secrets check: read the state of the environment", "error", err)
		return false, false, nil
	}
	if es.Hold {
		return false, false, nil
	}
	desired, err := s.st.Desired(pair.Product, pair.Environment)
	if err != nil {
		log.Error("secrets check: read the desired revision", "error", err)
		return false, false, nil
	}
	if desired == nil {
		return false, false, nil
	}
	tmpl := secretsPath(s.cfg)
	for _, svc := range slices.Sorted(maps.Keys(desired.State.Services)) {
		sec := desired.State.Services[svc].Secrets
		for _, name := range slices.Sorted(maps.Keys(sec)) {
			if sec[name] == 0 {
				continue // no version to compare with
			}
			latest, err := s.secrets.Latest(ctx, secrets.Path(tmpl, pair.Product, pair.Environment, svc, name))
			if errors.Is(err, secrets.ErrNotFound) {
				// The running revision keeps its files; a plan finds the
				// missing secret when it is built. No trigger.
				asked = true
				s.secretMissing(pair, svc, name, true)
				continue
			}
			if err != nil {
				return false, asked, &providerError{fmt.Errorf("service %s, secret %s: %w", svc, name, err)}
			}
			asked = true
			s.secretMissing(pair, svc, name, false)
			if latest != sec[name] {
				return true, true, nil
			}
		}
	}
	return false, asked, nil
}

// secretMissing notes whether a secret the desired revision of the pair
// names no longer exists in the provider: a warning once when it goes,
// an info line once when it is back.
func (s *Server) secretMissing(pair api.Pair, service, name string, missing bool) {
	key := pair.Product + "/" + pair.Environment + "/" + service + "/" + name
	s.secretsMu.Lock()
	defer s.secretsMu.Unlock()
	if s.secretsGone[key] == missing {
		return
	}
	log := s.log.With("product", pair.Product, "environment", pair.Environment, "service", service, "secret", name)
	if missing {
		if s.secretsGone == nil {
			s.secretsGone = map[string]bool{}
		}
		s.secretsGone[key] = true
		log.Warn(fmt.Sprintf("secrets check: %s/%s: secret %s of service %s no longer exists in the secrets provider",
			pair.Product, pair.Environment, name, service))
		return
	}
	delete(s.secretsGone, key)
	log.Info(fmt.Sprintf("secrets check: %s/%s: secret %s of service %s exists again", pair.Product, pair.Environment, name, service))
}

func (s *Server) providerFailed(err error) {
	s.secretsMu.Lock()
	defer s.secretsMu.Unlock()
	if text := err.Error(); text != s.secretsFail {
		s.secretsFail = text
		s.log.Warn("secrets check: the secrets provider did not answer", "error", text)
	}
}

func (s *Server) providerAnswered() {
	s.secretsMu.Lock()
	defer s.secretsMu.Unlock()
	if s.secretsFail != "" {
		s.secretsFail = ""
		s.log.Info("secrets check: the secrets provider answers again")
	}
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
