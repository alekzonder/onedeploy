package server

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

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
	s.rec = reconciler.New(s.st, s.cfg, serverPlanner{s}, s.deployer, s.onlineAgents, s.logEvent, s.log)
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

// logEvent logs an event of automation; notifications are sent in stage 3
// task 8.
func (s *Server) logEvent(e reconciler.Event) {
	var plan, deployment int64
	if e.Plan != nil {
		plan = e.Plan.ID
	}
	if e.Deployment != nil {
		deployment = e.Deployment.ID
	}
	s.log.Info("event", "kind", e.Kind, "product", e.Product, "environment", e.Environment, "plan", plan,
		"deployment", deployment, "text", e.Text)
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

// Presence is a change of an agent's presence: it came online (an
// accepted hello, or a call after a silence) or went offline (silent for
// agent_timeout); disabling an agent counts as going offline.
type Presence struct {
	Agent  string
	Online bool
	// Pairs are the pairs the agent serves.
	Pairs []api.Pair
}

// presence compares who is online now with the last look and returns the
// changes, by agent name. The first look only notes who is online.
func (s *Server) presence() []Presence {
	agents, err := s.st.Agents()
	if err != nil {
		s.log.Error("list the agents", "error", err)
		return nil
	}
	s.presMu.Lock()
	defer s.presMu.Unlock()
	now := make(map[string]bool, len(agents))
	var out []Presence
	for _, a := range agents {
		online := !a.Disabled && s.queue.Online(a)
		now[a.Name] = online
		if s.presKnown != nil && online != s.presKnown[a.Name] {
			out = append(out, Presence{Agent: a.Name, Online: online, Pairs: slices.Clone(a.Serves)})
		}
	}
	s.presKnown = now
	return out
}

// sweepPresence looks at the presence of the agents and acts on the
// changes: it logs them and triggers the pairs of each agent.
func (s *Server) sweepPresence() {
	for _, p := range s.presence() {
		msg := "agent went offline"
		if p.Online {
			msg = "agent came online"
		}
		s.log.Info(msg, "agent", p.Agent)
		for _, pair := range p.Pairs {
			s.trigger(pair)
		}
	}
}

// watchPresence sweeps the presence of the agents every heartbeat until
// ctx ends.
func (s *Server) watchPresence(ctx context.Context, every time.Duration) {
	if every <= 0 {
		every = time.Second
	}
	s.sweepPresence()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.sweepPresence()
		}
	}
}

// startBackground starts what runs beside the API under the server's
// lifetime: the watch of the agents' presence, the intake of releases
// from the registry and, when the server runs it, automation.
func (s *Server) startBackground() {
	s.bg.Add(2)
	go func() {
		defer s.bg.Done()
		s.watchPresence(s.lifetime, s.queue.Heartbeat())
	}()
	go func() {
		defer s.bg.Done()
		s.watcher.Run(s.lifetime)
	}()
	if s.rec != nil {
		s.bg.Add(1)
		go func() {
			defer s.bg.Done()
			s.rec.Run(s.lifetime)
		}()
	}
}
