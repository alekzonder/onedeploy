package server

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/planner"
	"github.com/alekzonder/onedeploy/internal/reconciler"
	"github.com/alekzonder/onedeploy/internal/state"
	"github.com/alekzonder/onedeploy/internal/store"
)

// syncInput is what the sync of one environment is computed from.
type syncInput struct {
	pair    api.Pair
	deploy  string             // the deploy mode
	desired *store.RevisionRow // nil before the first revision
	agents  []api.Agent        // every registered agent, by name
	online  func(api.Agent) bool
	reports map[string][]api.ServiceStatus // what the agents report for the pair, by agent
	running *api.Deployment                // the deployment of the pair that runs; nil when none
}

// environmentSync computes the status of an environment. The environment
// is synced when every (agent, service) the desired revision places has
// released the desired service (the same release: where does not count)
// and reports it converged without a status
// error, every service is placed somewhere, and no agent of the
// environment has a service the desired revision does not place on it;
// applying while a deployment runs; empty before the first revision; out
// of sync otherwise. The agents of the environment are those that serve it
// and are not disabled; the services the others still report are left.
func environmentSync(in syncInput) api.EnvironmentStatus {
	out := api.EnvironmentStatus{Product: in.pair.Product, Environment: in.pair.Environment, Deploy: in.deploy}
	var desired *state.State
	if in.desired != nil {
		desired = in.desired.State
		out.Revision, out.Source = in.desired.Number, in.desired.Source
	}
	var members []api.Agent
	for _, a := range in.agents {
		if !a.Disabled && slices.Contains(a.Serves, in.pair) {
			members = append(members, a)
		} else {
			out.Left = append(out.Left, leftServices(a, in.pair, in.reports[a.Name])...)
		}
	}
	placed := map[string][]string{}
	if desired != nil {
		placed = planner.Place(desired, members)
		for _, name := range slices.Sorted(maps.Keys(placed)) {
			if len(placed[name]) == 0 {
				out.Unplaced = append(out.Unplaced, name)
			}
		}
	}
	synced := len(out.Unplaced) == 0
	for _, a := range members {
		as := agentSync(a, in.online(a), desired, placed, in.reports[a.Name])
		for _, svc := range as.Services {
			synced = synced && svc.InSync
		}
		if as.Online {
			out.AgentsOnline++
		}
		out.Agents = append(out.Agents, as)
	}
	out.AgentsTotal = len(members)
	switch {
	case in.running != nil:
		out.Sync, out.DeploymentID = api.SyncApplying, in.running.ID
	case desired == nil:
		out.Sync = api.SyncEmpty
	case synced:
		out.Sync = api.SyncSynced
	default:
		out.Sync = api.SyncOutOfSync
	}
	return out
}

// leftServices are the services an agent outside the environment reports
// for it.
func leftServices(a api.Agent, pair api.Pair, reports []api.ServiceStatus) []api.LeftService {
	reason := "the agent no longer serves " + pairText(pair)
	if a.Disabled {
		reason = "the agent is disabled"
	}
	var out []api.LeftService
	for _, r := range reports {
		out = append(out, api.LeftService{Agent: a.Name, Service: r.Service, Actual: actualOf(r.Released), Reason: reason})
	}
	return out
}

func actualOf(released *state.Service) *state.Artifact {
	if released == nil {
		return nil
	}
	a := released.Artifact
	return &a
}

// agentSync is one agent of the environment: the services the desired
// revision places on it and those it reports beyond them, by name.
func agentSync(a api.Agent, online bool, desired *state.State, placed map[string][]string, reports []api.ServiceStatus) api.AgentSync {
	out := api.AgentSync{Name: a.Name, Online: online, LastSeen: a.LastSeen, Services: []api.ServiceSync{}}
	byName := map[string]*api.ServiceStatus{}
	for i := range reports {
		byName[reports[i].Service] = &reports[i]
	}
	names := map[string]bool{}
	for name, agents := range placed {
		if slices.Contains(agents, a.Name) {
			names[name] = true
		}
	}
	for name := range byName {
		names[name] = true
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		var want *state.Service
		if slices.Contains(placed[name], a.Name) {
			svc := desired.Services[name]
			want = &svc
		}
		out.Services = append(out.Services, serviceSync(a, online, name, want, desired, byName[name]))
	}
	return out
}

// serviceSync compares one service on one agent with the desired service
// (nil when the desired revision does not place it there).
func serviceSync(a api.Agent, online bool, name string, want *state.Service, desired *state.State, r *api.ServiceStatus) api.ServiceSync {
	out := api.ServiceSync{Service: name}
	if want != nil {
		art := want.Artifact
		out.Desired = &art
	}
	if r != nil {
		out.Actual = actualOf(r.Released)
		out.Serving, out.Wanted, out.Converged = r.Status.Serving, r.Status.Wanted, r.Status.Converged
		out.StatusError, out.Reported = r.StatusError, r.At
	}
	out.Reason = syncReason(a, online, name, want, desired, r)
	out.InSync = out.Reason == ""
	return out
}

// syncReason says why a service on an agent is not in sync; "" when it is.
func syncReason(a api.Agent, online bool, name string, want *state.Service, desired *state.State, r *api.ServiceStatus) string {
	switch {
	case !online:
		return "agent offline, " + lastReport(a, r)
	case want == nil:
		if _, ok := desiredService(desired, name); ok {
			return "not placed on this agent"
		}
		return "not in the desired state"
	case r == nil || r.Released == nil:
		return "not released"
	case !r.Released.SameRelease(*want):
		return releasedOther(name, *r.Released, *want)
	case r.StatusError != "":
		return "status unknown: " + r.StatusError
	case !r.Status.Converged:
		return fmt.Sprintf("not converged: %d of %d serving", r.Status.Serving, r.Status.Wanted)
	}
	return ""
}

func desiredService(desired *state.State, name string) (state.Service, bool) {
	if desired == nil {
		return state.Service{}, false
	}
	svc, ok := desired.Services[name]
	return svc, ok
}

// lastReport is when the agent last reported the service, else when it
// was last seen.
func lastReport(a api.Agent, r *api.ServiceStatus) string {
	t := a.LastSeen
	if r != nil && !r.At.IsZero() {
		t = r.At
	}
	if t.IsZero() {
		return "never seen"
	}
	return "last report " + t.UTC().Format(time.RFC3339)
}

// releasedOther says how what the agent released differs from the desired
// service: the versions, and the other fields of the release when the
// versions agree (where is placement, not part of a release).
func releasedOther(name string, got, want state.Service) string {
	text := fmt.Sprintf("released %s, desired %s", got.Artifact.Version, want.Artifact.Version)
	if got.Artifact.Version != want.Artifact.Version {
		return text
	}
	fields := slices.DeleteFunc(state.ReleaseFields(name, got, want), func(f string) bool { return f == "version" })
	if len(fields) == 0 {
		return text + ", other fields"
	}
	return text + ", other " + strings.Join(fields, ", ")
}

// syncSources are what the status of every environment shares, read once.
type syncSources struct {
	agents  []api.Agent
	running []api.Deployment
}

func (s *Server) syncSources() (*syncSources, error) {
	agents, err := s.agents()
	if err != nil {
		return nil, err
	}
	running, err := s.st.RunningDeployments()
	if err != nil {
		return nil, err
	}
	return &syncSources{agents: agents, running: running}, nil
}

// statusOf computes the status of one environment with the sources read.
func (s *Server) statusOf(src *syncSources, pair api.Pair) (api.EnvironmentStatus, error) {
	desired, err := s.st.Desired(pair.Product, pair.Environment)
	if err != nil {
		return api.EnvironmentStatus{}, err
	}
	reports, err := s.st.AgentServices(pair.Product, pair.Environment)
	if err != nil {
		return api.EnvironmentStatus{}, err
	}
	in := syncInput{
		pair: pair, deploy: s.cfg.Products[pair.Product].Environments[pair.Environment].Deploy,
		desired: desired, agents: src.agents, online: s.queue.Online, reports: reports,
	}
	for i := range src.running {
		if src.running[i].Product == pair.Product && src.running[i].Environment == pair.Environment {
			in.running = &src.running[i]
		}
	}
	out := environmentSync(in)
	if err := s.addAutomationState(&out, pair, desired); err != nil {
		return api.EnvironmentStatus{}, err
	}
	return out, nil
}

// addAutomationState adds to a status what the master remembers for
// automation: hold, the pins, the last verified release, the last
// attempt of automation and what keeps it from building a plan now (not
// on hold: hold says it all, also when set after the last pass).
func (s *Server) addAutomationState(out *api.EnvironmentStatus, pair api.Pair, desired *store.RevisionRow) error {
	es, err := s.st.EnvState(pair.Product, pair.Environment)
	if err != nil {
		return err
	}
	if es.Hold {
		out.Hold = &api.Hold{By: es.HoldBy, Reason: es.HoldReason}
	}
	out.VerifiedRelease = es.VerifiedRelease
	if es.AutoOutcome != "" {
		out.Automation = &api.AutomationStatus{Outcome: es.AutoOutcome, TargetRelease: es.AutoTargetRelease,
			AtTarget: es.AutoOutcome == reconciler.OutcomeApplied && desired != nil && desired.ContentHash == es.AutoTargetHash}
	}
	if s.rec != nil && !es.Hold {
		out.AutomationWaiting = s.rec.Waiting(pair.Product, pair.Environment)
	}
	pins, err := s.st.Pins(pair.Product, pair.Environment)
	if err != nil {
		return err
	}
	if len(pins) > 0 {
		out.Pins = pins
	}
	return nil
}

// listStatus is the status of every environment of the configuration, or
// of one product (?product=), without the detail of agents and services.
func (s *Server) listStatus(c *call) (any, error) {
	products := slices.Sorted(maps.Keys(s.cfg.Products))
	if p := c.r.URL.Query().Get("product"); p != "" {
		if _, ok := s.cfg.Products[p]; !ok {
			return nil, errorf(http.StatusNotFound, "unknown product %s", p)
		}
		products = []string{p}
	}
	src, err := s.syncSources()
	if err != nil {
		return nil, err
	}
	out := []api.EnvironmentStatus{}
	for _, p := range products {
		for _, e := range slices.Sorted(maps.Keys(s.cfg.Products[p].Environments)) {
			st, err := s.statusOf(src, api.Pair{Product: p, Environment: e})
			if err != nil {
				return nil, err
			}
			st.Agents, st.Unplaced, st.Left = nil, nil, nil
			out = append(out, st)
		}
	}
	return out, nil
}

// environmentStatus is the status of one environment with the detail.
func (s *Server) environmentStatus(c *call) (any, error) {
	pair, err := s.pair(c)
	if err != nil {
		return nil, err
	}
	src, err := s.syncSources()
	if err != nil {
		return nil, err
	}
	return s.statusOf(src, pair)
}
