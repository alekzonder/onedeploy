package server

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/planner"
	"github.com/alekzonder/onedeploy/internal/reconciler"
)

// WithAutomation makes the server run the master's automation (the
// reconciler): Run starts it once the deployments of a previous run are
// resumed, and the server triggers it on a release accepted, a deployment
// ended, an agent that came online or went offline, a pin changed and a
// resume.
func WithAutomation() Option {
	return func(s *Server) { s.withAutomation = true }
}

// setUpAutomation makes the reconciler of a server made WithAutomation.
func (s *Server) setUpAutomation() {
	if !s.withAutomation {
		return
	}
	s.rec = reconciler.New(s.st, s.cfg, serverPlanner{s}, s.deployer, s.onlineAgents, s.notifyEvent, s.log)
	s.deployer.OnFinish(s.rec.Finished)
	s.SetAutomation(s.rec)
}

// serverPlanner builds every plan of automation with the planner of the
// moment (see Server.planner), so that tests may replace its parts after
// New.
type serverPlanner struct{ s *Server }

func (p serverPlanner) Prepare(ctx context.Context, product, environment string, src planner.Source, by string) (*api.Plan, error) {
	return p.s.planner().Prepare(ctx, product, environment, src, by)
}

func (p serverPlanner) Save(plan *api.Plan) error { return p.s.planner().Save(plan) }

func (p serverPlanner) Eligible(product, environment string) (int, error) {
	return p.s.planner().Eligible(product, environment)
}

// onlineAgents is the fingerprint of the online agents of a pair: the
// names, sorted, of its agents that are enabled and online, joined by
// commas.
func (s *Server) onlineAgents(product, environment string) string {
	agents, err := s.st.Agents()
	if err != nil {
		s.log.Error("list the agents", "error", err)
		return ""
	}
	pair := api.Pair{Product: product, Environment: environment}
	var names []string
	for _, a := range agents {
		if !a.Disabled && slices.Contains(a.Serves, pair) && s.queue.Online(a) {
			names = append(names, a.Name)
		}
	}
	slices.Sort(names)
	return strings.Join(names, ",")
}

// triggerProduct asks automation to reconcile every environment of the
// product.
func (s *Server) triggerProduct(product string) {
	for _, env := range slices.Sorted(maps.Keys(s.cfg.Products[product].Environments)) {
		s.trigger(api.Pair{Product: product, Environment: env})
	}
}

// startBackground starts what runs beside the API under the server's
// lifetime: the watch of the agents' presence, the intake of releases
// from the registry, the check of the secrets' versions, the retention of
// old logs and, when the server runs it, automation.
func (s *Server) startBackground() {
	s.bg.Add(4)
	go func() {
		defer s.bg.Done()
		s.watchPresence(s.lifetime, sweepEvery(s.queue.Heartbeat()))
	}()
	go func() {
		defer s.bg.Done()
		s.watcher.Run(s.lifetime)
	}()
	go func() {
		defer s.bg.Done()
		s.watchSecrets(s.lifetime)
	}()
	go func() {
		defer s.bg.Done()
		s.watchRetention(s.lifetime)
	}()
	if s.rec != nil {
		s.bg.Add(1)
		go func() {
			defer s.bg.Done()
			s.rec.Run(s.lifetime)
		}()
	}
}
