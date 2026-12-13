package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/deployer"
	"github.com/alekzonder/onedeploy/internal/planner"
	"github.com/alekzonder/onedeploy/internal/server/config"
	"github.com/alekzonder/onedeploy/internal/store"
)

// The bounds of a request for the log of a deployment.
const (
	maxLogWait  = 60 * time.Second
	maxLogLines = 1000
)

// defaultLogPoll is how often a long poll of a log looks for new lines.
const defaultLogPoll = 200 * time.Millisecond

// deployRunner hands the tasks of deployments to the runner a test gave,
// else to the task queue; it reads the server's fields at each call, so
// that tests may replace them after New.
type deployRunner struct{ s *Server }

func (r deployRunner) pick() deployer.Runner {
	if r.s.deployRunner != nil {
		return r.s.deployRunner
	}
	return r.s.queue
}

func (r deployRunner) Add(agent string, t api.Task) (int64, error) { return r.pick().Add(agent, t) }

func (r deployRunner) Wait(ctx context.Context, taskID int64, onLog func([]api.LogLine)) (api.TaskResult, error) {
	return r.pick().Wait(ctx, taskID, onLog)
}

// applyPlan starts a deployment of a ready plan: 202 with the deployment;
// 409 when the plan is not ready, is stale, or a deployment of the pair
// runs.
func (s *Server) applyPlan(c *call) (any, error) {
	p, err := s.plan(c)
	if err != nil {
		return nil, err
	}
	c.pair = &api.Pair{Product: p.Product, Environment: p.Environment}
	var d *api.Deployment
	if q := c.r.URL.Query(); q.Has("replace") {
		old, errID := positive("replace", q.Get("replace"))
		if errID != nil {
			return nil, errID
		}
		if len(q["replace"]) != 1 || p.RetryOf != 0 {
			return nil, errorf(http.StatusBadRequest, "replace needs one deployment and cannot be used with retry")
		}
		ctx, cancel := context.WithTimeout(c.r.Context(), s.cfg.CheckTimeout+s.planGrace)
		defer cancel()
		d, err = s.deployer.Replace(ctx, p.ID, int64(old), c.tok.Name, false)
	} else {
		d, err = s.deployer.Start(p.ID, c.tok.Name)
	}
	var changed *planner.ChangedPlanError
	if errors.As(err, &changed) {
		c.w.Header().Set("Location", fmt.Sprintf("/api/v1/plans/%d", changed.PlanID))
	}
	switch {
	case errors.Is(err, deployer.ErrGate), errors.Is(err, deployer.ErrNotReady), errors.Is(err, deployer.ErrStale), errors.Is(err, store.ErrBusy):
		return nil, errorf(http.StatusConflict, "%s", err.Error())
	case errors.Is(err, store.ErrNotFound):
		return nil, errorf(http.StatusNotFound, "there is no plan %d", p.ID)
	case err != nil && s.lifetime.Err() != nil:
		return nil, errorf(http.StatusServiceUnavailable, "the master is stopping")
	case err != nil:
		return nil, err
	}
	c.status = http.StatusAccepted
	c.detail = fmt.Sprintf("deployment %d of plan %d started", d.ID, p.ID)
	if d.Replaces != 0 {
		c.detail += fmt.Sprintf("; replaced deployment %d", d.Replaces)
	}
	if d.HoldSet != nil {
		c.detail += "; hold set: " + d.HoldSet.Reason
	}
	return d, nil
}

// listDeployments lists deployments without their steps, newest first;
// ?product= and ?environment= filter.
func (s *Server) listDeployments(c *call) (any, error) {
	n, err := limit(c)
	if err != nil {
		return nil, err
	}
	q := c.r.URL.Query()
	list, err := s.st.Deployments(q.Get("product"), q.Get("environment"), n)
	if err != nil {
		return nil, err
	}
	if list == nil {
		list = []api.Deployment{}
	}
	return list, nil
}

// deployment reads the deployment of the route with its steps; an unknown
// one is 404.
func (s *Server) deployment(c *call) (*api.Deployment, error) {
	id, err := positive("deployment", c.r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	d, err := s.st.Deployment(int64(id))
	if errors.Is(err, store.ErrNotFound) {
		return nil, errorf(http.StatusNotFound, "there is no deployment %d", id)
	}
	return d, err
}

func (s *Server) getDeployment(c *call) (any, error) {
	return s.deployment(c)
}

// logQuery is a request for the log of a deployment.
type logQuery struct {
	after int
	wait  time.Duration
	limit int
}

// readLogQuery reads ?after= (from 0, default 0), ?wait= (a duration up
// to 60s, default 0) and ?limit= (1 to 1000, default 1000).
func readLogQuery(c *call) (logQuery, error) {
	q := c.r.URL.Query()
	lq := logQuery{limit: maxLogLines}
	if v := q.Get("after"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return lq, errorf(http.StatusBadRequest, "after %q: must be a number from 0", v)
		}
		lq.after = n
	}
	if v := q.Get("wait"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < 0 || d > maxLogWait {
			return lq, errorf(http.StatusBadRequest, "wait %q: must be a duration from 0s to %s", v, maxLogWait)
		}
		lq.wait = d
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxLogLines {
			return lq, errorf(http.StatusBadRequest, "limit %q: must be a number from 1 to %d", v, maxLogLines)
		}
		lq.limit = n
	}
	return lq, nil
}

// deploymentLog answers the lines of a deployment's log after ?after=. With
// ?wait= it is a long poll: it answers as soon as there is a line, the
// deployment finished, the wait is over, the request ends or the master
// stops.
func (s *Server) deploymentLog(c *call) (any, error) {
	d, err := s.deployment(c)
	if err != nil {
		return nil, err
	}
	lq, err := readLogQuery(c)
	if err != nil {
		return nil, err
	}
	timer := time.NewTimer(lq.wait)
	defer timer.Stop()
	ticker := time.NewTicker(s.logPoll)
	defer ticker.Stop()
	done := s.deployer.Done(d.ID)
	for {
		out, err := s.readLog(d.ID, lq)
		if err != nil || len(out.Lines) > 0 || out.Finished || lq.wait == 0 {
			return out, err
		}
		select {
		case <-ticker.C:
			continue
		case <-done:
			done = nil // once: a closed channel would be ready for ever
			continue
		case <-timer.C:
		case <-c.r.Context().Done():
		case <-s.stopping:
		case <-s.lifetime.Done():
		}
		return s.readLog(d.ID, lq)
	}
}

// readLog reads a part of the log. The status is read before the lines:
// a deployment seen finished wrote its last line before, so finished is
// true only when this answer holds every line there is. A finished log
// without lines whose deployment ended more than log.max_age ago is
// answered as removed.
func (s *Server) readLog(id int64, lq logQuery) (api.DeploymentLog, error) {
	d, err := s.st.Deployment(id)
	if err != nil {
		return api.DeploymentLog{}, err
	}
	rows, err := s.st.Log(id, lq.after, lq.limit+1)
	if err != nil {
		return api.DeploymentLog{}, err
	}
	complete := len(rows) <= lq.limit
	if !complete {
		rows = rows[:lq.limit]
	}
	out := api.DeploymentLog{Lines: make([]api.DeploymentLogLine, 0, len(rows)), Finished: complete && d.Status != "running"}
	for _, r := range rows {
		out.Lines = append(out.Lines, api.DeploymentLogLine{Seq: r.Seq, Time: r.Time, Agent: r.Agent, Service: r.Service, Slot: r.Slot, Text: r.Text})
	}
	if out.Finished && len(rows) == 0 && lq.after == 0 && s.logRemoved(d) {
		out.Removed, out.MaxAge = true, config.FormatAge(s.cfg.Log.MaxAge)
	}
	return out, nil
}

// logRemoved reports whether the log of a deployment that ended is past
// log.max_age, so that retention removes it: a log without lines is then
// said to be removed rather than empty.
func (s *Server) logRemoved(d *api.Deployment) bool {
	maxAge := s.cfg.Log.MaxAge
	return maxAge > 0 && d.Finished != nil && d.Finished.Before(s.queue.Now().Add(-maxAge))
}
