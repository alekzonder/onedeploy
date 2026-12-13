package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/planner"
	"github.com/alekzonder/onedeploy/internal/state"
	"github.com/alekzonder/onedeploy/internal/store"
)

// The limits of a listing.
const (
	defaultLimit = 50
	maxLimit     = 1000
)

// limit reads ?limit=: absent is 50; otherwise a number from 1 to 1000.
func limit(c *call) (int, error) {
	v := c.r.URL.Query().Get("limit")
	if v == "" {
		return defaultLimit, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > maxLimit {
		return 0, errorf(http.StatusBadRequest, "limit %q: must be a number from 1 to %d", v, maxLimit)
	}
	return n, nil
}

// pair returns the pair of the route; one the configuration does not know
// is 404.
func (s *Server) pair(c *call) (api.Pair, error) {
	p := api.Pair{Product: c.r.PathValue("product"), Environment: c.r.PathValue("environment")}
	if !s.cfg.HasEnvironment(p.Product, p.Environment) {
		return p, errorf(http.StatusNotFound, "%s/%s is not configured on this master", p.Product, p.Environment)
	}
	return p, nil
}

// positive reads a query value or path value that is a number from 1.
func positive(what, v string) (int, error) {
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return 0, errorf(http.StatusBadRequest, "%s %q: must be a number from 1", what, v)
	}
	return n, nil
}

// sourceRollback is the source of a plan request whose target is a past
// revision: the one given, or the one rollbackTarget picks. The planner
// builds it as source revision ("rollback to N").
const sourceRollback = "rollback"

// statusApplied is the status of a deployment that ended well.
const statusApplied = "applied"

// planSource checks a plan request: each number or document goes with its
// source only.
func planSource(req api.PlanRequest) (planner.Source, error) {
	src := planner.Source{Kind: req.Source, Deployment: req.Deployment, Release: req.Release, Revision: req.Revision,
		State: []byte(req.State), LatestSecrets: req.LatestSecrets}
	if src.Kind == "" {
		src.Kind = planner.SourceAuto
	}
	switch {
	case req.Deployment < 0 || req.Deployment != 0 && src.Kind != planner.SourceRetry:
		return src, errorf(http.StatusBadRequest, "deployment must be positive and is only for source retry")
	case src.Kind == planner.SourceRetry && req.LatestSecrets:
		return src, errorf(http.StatusBadRequest, "retry keeps the planned secret versions")
	case req.Release < 0 || req.Revision < 0:
		return src, errorf(http.StatusBadRequest, "release and revision must be numbers from 1")
	case src.Kind == planner.SourceRelease && req.Release == 0:
		return src, errorf(http.StatusBadRequest, "source release needs release, a number from 1")
	case src.Kind == planner.SourceRevision && req.Revision == 0:
		return src, errorf(http.StatusBadRequest, "source revision needs revision, a number from 1")
	case src.Kind == planner.SourceFile && req.State == "":
		return src, errorf(http.StatusBadRequest, "source file needs state, the state document")
	case src.Kind != planner.SourceRelease && req.Release != 0:
		return src, errorf(http.StatusBadRequest, "release is only for source release")
	case src.Kind != planner.SourceRevision && src.Kind != sourceRollback && req.Revision != 0:
		return src, errorf(http.StatusBadRequest, "revision is only for source revision or rollback")
	case src.Kind != planner.SourceFile && req.State != "":
		return src, errorf(http.StatusBadRequest, "state is only for source file")
	}
	return src, nil
}

// createPlan builds a plan. A plan that failed its checks is still made
// (201, status failed); a target the environment already has makes none
// (200, nothing to change).
func (s *Server) createPlan(c *call) (any, error) {
	pair, err := s.pair(c)
	if err != nil {
		return nil, err
	}
	var req api.PlanRequest
	if err := c.decode(&req); err != nil {
		return nil, err
	}
	src, err := planSource(req)
	if err != nil {
		return nil, err
	}
	if src.Kind != planner.SourceRetry {
		src.Replaces, err = s.runningID(pair)
		if err != nil {
			return nil, err
		}
	}
	rollback := ""
	if src.Kind == sourceRollback {
		if src.Revision == 0 {
			if src.Revision, err = s.rollbackTarget(pair); err != nil {
				return nil, err
			}
		}
		src.Kind = planner.SourceRevision
		rollback = fmt.Sprintf(" (rollback to %d)", src.Revision)
	}
	bound := s.cfg.CheckTimeout + s.planGrace
	ctx, cancel := context.WithTimeout(c.r.Context(), bound)
	defer cancel()
	plan, err := s.planner().Build(ctx, pair.Product, pair.Environment, src, c.tok.Name)
	if err != nil {
		return nil, s.buildError(err, bound)
	}
	if plan == nil {
		desired, err := s.st.Desired(pair.Product, pair.Environment)
		if err != nil {
			return nil, err
		}
		n := 0
		if desired != nil {
			n = desired.Number
		}
		c.detail = "nothing to change" + rollback
		return api.NothingToChange{Message: "nothing to change", Revision: n}, nil
	}
	c.status = http.StatusCreated
	c.detail = fmt.Sprintf("plan %d %s", plan.ID, plan.Status) + rollback
	return plan, nil
}

// rollbackTarget is the revision a rollback without a number goes to: the
// newest revision below a starting point that a deployment recorded and
// applied, and whose content differs from the desired one, kept left out
// (the planner computes kept of the target anew). The starting
// point is the desired revision, except when the desired revision was
// itself recorded from another one (its source is "rollback to N"): then
// it is N, so repeated rollbacks walk back through the applied states one
// per call instead of going forward again. Only the desired revision's own
// source counts, one level: when N was itself a rollback, the walk goes on
// below N. Any other revision (a release, a manual change) starts the walk
// again from itself. A revision whose deployment failed or still runs, or
// that no deployment recorded, is skipped, so a rollback after a failed
// apply goes to the last state that worked. None is 409.
func (s *Server) rollbackTarget(pair api.Pair) (int, error) {
	nothing := errorf(http.StatusConflict, "nothing to roll back to")
	desired, err := s.st.Desired(pair.Product, pair.Environment)
	if err != nil {
		return 0, err
	}
	if desired == nil {
		return 0, nothing
	}
	revs, err := s.st.Revisions(pair.Product, pair.Environment, 0)
	if err != nil {
		return 0, err
	}
	below := desired.Number
	if n, ok := planner.RollbackOf(desired.Source); ok && n < below {
		below = n
	}
	want := desired.State.ContentHashWithoutKept()
	for _, r := range revs {
		if r.Number >= below || r.DeploymentID == 0 || r.State.ContentHashWithoutKept() == want {
			continue
		}
		d, err := s.st.Deployment(r.DeploymentID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return 0, err
		}
		if d.Status == statusApplied {
			return r.Number, nil
		}
	}
	return 0, nothing
}

// buildError maps an error of building a plan within bound to an answer:
// agents that did not answer in time are named (noAnswer), other errors
// go through planError.
func (s *Server) buildError(err error, bound time.Duration) error {
	var na *planner.NoAnswerError
	if errors.As(err, &na) && errors.Is(err, context.DeadlineExceeded) {
		return s.noAnswer(na.Agents, bound)
	}
	return planError(err, bound)
}

// planError maps an error of the planner to an answer.
func planError(err error, bound time.Duration) error {
	var pe *planner.Error
	switch {
	case errors.Is(err, planner.ErrRegistry):
		return errorf(http.StatusServiceUnavailable, "%s", err)
	case errors.As(err, &pe) && errors.Is(err, planner.ErrNotFound):
		return errorf(http.StatusNotFound, "%s", pe.Error())
	case errors.As(err, &pe) && errors.Is(err, planner.ErrCannotPlan):
		return errorf(http.StatusUnprocessableEntity, "%s", pe.Error())
	case errors.Is(err, context.DeadlineExceeded):
		return errorf(http.StatusServiceUnavailable, "the plan was not built: the agents did not answer within %s", bound)
	case errors.Is(err, context.Canceled):
		return errorf(http.StatusServiceUnavailable, "the plan was not built: the call was cancelled")
	}
	return err
}

// noAnswer is the 503 of a plan whose agents did not answer within the
// bound: it names them and what each runs (an agent runs one task at a
// time, so a check waits behind a long release), with the reason
// agents_busy when one of them runs a task, else agents_silent.
func (s *Server) noAnswer(agents []string, bound time.Duration) error {
	if len(agents) == 0 {
		return errorf(http.StatusServiceUnavailable, "the plan was not built within %s", bound)
	}
	reason := api.ReasonAgentsSilent
	parts := make([]string, 0, len(agents))
	for _, a := range agents {
		t, err := s.st.RunningTask(a)
		if err != nil {
			return err
		}
		doing := "no task running"
		if t != nil {
			reason = api.ReasonAgentsBusy
			doing = busyWith(t)
		}
		parts = append(parts, fmt.Sprintf("agent %s (%s)", a, doing))
	}
	return &httpError{status: http.StatusServiceUnavailable, reason: reason,
		message: fmt.Sprintf("the plan was not built: no answer within %s from: %s", bound, strings.Join(parts, ", "))}
}

// busyWith says what a running task is: "busy with deployment 12: release
// web", or "busy with a plan of crafter/testing: check web@8".
func busyWith(t *store.TaskRow) string {
	unit := state.UnitName(t.Task.Service, t.Task.Slot)
	if t.Task.DeploymentID != 0 {
		return fmt.Sprintf("busy with deployment %d: %s %s", t.Task.DeploymentID, t.Task.Kind, unit)
	}
	return fmt.Sprintf("busy with a plan of %s/%s: %s %s", t.Task.Product, t.Task.Environment, t.Task.Kind, unit)
}

// listPlans lists plans, newest first; ?product= and ?environment= filter.
func (s *Server) listPlans(c *call) (any, error) {
	n, err := limit(c)
	if err != nil {
		return nil, err
	}
	q := c.r.URL.Query()
	plans, err := s.st.Plans(q.Get("product"), q.Get("environment"), n)
	if err != nil {
		return nil, err
	}
	if plans == nil {
		plans = []api.Plan{}
	}
	return plans, nil
}

// plan reads the plan of the route; an unknown one is 404.
func (s *Server) plan(c *call) (*api.Plan, error) {
	id, err := positive("plan", c.r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	p, err := s.st.Plan(int64(id))
	if errors.Is(err, store.ErrNotFound) {
		return nil, errorf(http.StatusNotFound, "there is no plan %d", id)
	}
	return p, err
}

func (s *Server) getPlan(c *call) (any, error) {
	p, err := s.plan(c)
	if err != nil {
		return nil, err
	}
	if p.Status == planner.StatusReady && p.RetryOf == 0 && p.Replaces == 0 {
		p.Replaces, err = s.runningID(api.Pair{Product: p.Product, Environment: p.Environment})
	}
	return p, err
}

func (s *Server) runningID(pair api.Pair) (int64, error) {
	running, err := s.st.RunningDeployments()
	if err != nil {
		return 0, err
	}
	for _, d := range running {
		if d.Product == pair.Product && d.Environment == pair.Environment {
			return d.ID, nil
		}
	}
	return 0, nil
}

// cancelPlan cancels a ready plan; a plan in any other status is 409.
func (s *Server) cancelPlan(c *call) (any, error) {
	p, err := s.plan(c)
	if err != nil {
		return nil, err
	}
	c.pair = &api.Pair{Product: p.Product, Environment: p.Environment}
	err = s.st.MovePlan(p.ID, planner.StatusReady, "cancelled", 0)
	var pse *store.PlanStatusError
	if errors.As(err, &pse) {
		return nil, errorf(http.StatusConflict, "plan %d is %s: only a ready plan can be cancelled", p.ID, pse.Status)
	}
	if err != nil {
		return nil, err
	}
	p.Status = "cancelled"
	c.detail = fmt.Sprintf("plan %d cancelled", p.ID)
	return p, nil
}
