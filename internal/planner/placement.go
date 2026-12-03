package planner

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/state"
)

// Place returns, per service of the target, the agents it goes to: the
// names, sorted, of the agents whose labels contain every entry of the
// service's where. An empty where matches every agent. A service no agent
// matches maps to nil.
func Place(target *state.State, agents []api.Agent) map[string][]string {
	out := make(map[string][]string, len(target.Services))
	for name, svc := range target.Services {
		var names []string
		for _, a := range agents {
			if matches(a.Labels, svc.Where) {
				names = append(names, a.Name)
			}
		}
		slices.Sort(names)
		out[name] = names
	}
	return out
}

func matches(labels, where map[string]string) bool {
	for k, v := range where {
		if got, ok := labels[k]; !ok || got != v {
			return false
		}
	}
	return true
}

// pairAgents returns the agents of a pair, sorted by name: registered, not
// disabled, serving the pair.
func (p *Planner) pairAgents(product, environment string) ([]api.Agent, error) {
	all, err := p.st.Agents()
	if err != nil {
		return nil, err
	}
	pair := api.Pair{Product: product, Environment: environment}
	var out []api.Agent
	for _, a := range all {
		if !a.Disabled && slices.Contains(a.Serves, pair) {
			out = append(out, a)
		}
	}
	slices.SortFunc(out, func(a, b api.Agent) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// checkPlacement fills the placement check: every service has an agent,
// every agent of the pair is online.
func (b *build) checkPlacement() {
	for _, name := range slices.Sorted(maps.Keys(b.target.Services)) {
		if len(b.placed[name]) > 0 {
			continue
		}
		where := b.target.Services[name].Where
		if len(where) == 0 {
			b.detail(CheckPlacement, "service %s: no agent serves %s/%s", name, b.product, b.environment)
			continue
		}
		b.detail(CheckPlacement, "service %s: no agent matches where %s", name, formatWhere(where))
	}
	for _, a := range b.agents {
		if b.online[a.Name] {
			continue
		}
		seen := "never seen"
		if !a.LastSeen.IsZero() {
			seen = "last seen " + a.LastSeen.UTC().Format(time.RFC3339)
		}
		b.detail(CheckPlacement, "agent %s is offline (%s)", a.Name, seen)
	}
}

// formatWhere writes a where as {k: v, k2: v2}, keys sorted.
func formatWhere(where map[string]string) string {
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(where)) {
		parts = append(parts, fmt.Sprintf("%s: %s", k, where[k]))
	}
	return "{" + strings.Join(parts, ", ") + "}"
}
