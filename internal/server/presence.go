package server

import (
	"context"
	"slices"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/notify"
)

// maxSweep is the longest wait between two looks at the agents' presence.
const maxSweep = 10 * time.Second

// sweepEvery is how often the presence is looked at: every heartbeat,
// but at least every maxSweep.
func sweepEvery(heartbeat time.Duration) time.Duration {
	if heartbeat <= 0 {
		return time.Second
	}
	return min(heartbeat, maxSweep)
}

// Presence is a change of an agent's presence: it came online (an
// accepted hello, or a call after a silence) or went offline (silent for
// agent_timeout); disabling an agent counts as going offline.
type Presence struct {
	Agent  string
	Online bool
	// Pairs are the pairs the agent serves.
	Pairs []api.Pair
	// LastSeen is when the agent last contacted the master.
	LastSeen time.Time
	// ByOperator is true when the agent is disabled, or was at the last
	// look: an operator disabled or enabled it. Such a change is logged
	// and triggers its pairs, but is not notified.
	ByOperator bool
}

// presence compares who is online now with the last look and returns the
// changes, by agent name. The first look only notes who is online: at the
// start of the master every agent it knows counts as online until
// agent_timeout has passed (see tasks.Queue.Online), so an agent that
// stays silent is reported offline once, agent_timeout after the start.
func (s *Server) presence() []Presence {
	agents, err := s.st.Agents()
	if err != nil {
		s.log.Error("list the agents", "error", err)
		return nil
	}
	s.presMu.Lock()
	defer s.presMu.Unlock()
	now := make(map[string]bool, len(agents))
	disabled := map[string]bool{}
	var out []Presence
	for _, a := range agents {
		online := !a.Disabled && s.queue.Online(a)
		now[a.Name] = online
		if a.Disabled {
			disabled[a.Name] = true
		}
		if s.presKnown != nil && online != s.presKnown[a.Name] {
			out = append(out, Presence{Agent: a.Name, Online: online, Pairs: slices.Clone(a.Serves), LastSeen: a.LastSeen,
				ByOperator: a.Disabled || s.presDisabled[a.Name]})
		}
	}
	s.presKnown, s.presDisabled = now, disabled
	return out
}

// sweepPresence looks at the presence of the agents and acts on the
// changes: it logs them, notifies agent-offline or agent-online (not for
// an agent an operator disabled or enabled) and triggers the pairs of
// each agent.
func (s *Server) sweepPresence() {
	for _, p := range s.presence() {
		a := api.Agent{Name: p.Agent, Serves: p.Pairs, LastSeen: p.LastSeen}
		if p.Online {
			s.log.Info("agent came online", "agent", p.Agent)
			if !p.ByOperator {
				s.post(notify.KindAgentOnline, func() notify.Message { return notify.AgentOnline(a) })
			}
		} else {
			s.log.Info("agent went offline", "agent", p.Agent)
			if !p.ByOperator {
				s.post(notify.KindAgentOffline, func() notify.Message { return notify.AgentOffline(a) })
			}
		}
		for _, pair := range p.Pairs {
			s.trigger(pair)
		}
	}
}

// watchPresence sweeps the presence of the agents every interval until
// ctx ends.
func (s *Server) watchPresence(ctx context.Context, every time.Duration) {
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
