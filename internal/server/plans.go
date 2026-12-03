package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/planner"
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

// planSource checks a plan request: each number or document goes with its
// source only.
func planSource(req api.PlanRequest) (planner.Source, error) {
	src := planner.Source{Kind: req.Source, Release: req.Release, Revision: req.Revision,
		State: []byte(req.State), LatestSecrets: req.LatestSecrets}
	if src.Kind == "" {
		src.Kind = planner.SourceLatest
	}
	switch {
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
	case src.Kind != planner.SourceRevision && req.Revision != 0:
		return src, errorf(http.StatusBadRequest, "revision is only for source revision")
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
	bound := s.cfg.CheckTimeout + s.planGrace
	ctx, cancel := context.WithTimeout(c.r.Context(), bound)
	defer cancel()
	plan, err := s.planner().Build(ctx, pair.Product, pair.Environment, src, c.tok.Name)
	if err != nil {
		return nil, planError(err, bound)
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
		c.detail = "nothing to change"
		return api.NothingToChange{Message: "nothing to change", Revision: n}, nil
	}
	c.status = http.StatusCreated
	c.detail = fmt.Sprintf("plan %d %s", plan.ID, plan.Status)
	return plan, nil
}

// planError maps an error of the planner to an answer.
func planError(err error, bound time.Duration) error {
	var pe *planner.Error
	switch {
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
	return s.plan(c)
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
