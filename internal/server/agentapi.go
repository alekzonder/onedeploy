package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/store"
)

func pairText(p api.Pair) string { return p.Product + "/" + p.Environment }

// hello registers an agent: the name must be the token's, every pair it
// serves must be allowed by the token and exist in the configuration.
func (s *Server) hello(c *call) (any, error) {
	var h api.Hello
	if err := c.decode(&h); err != nil {
		return nil, err
	}
	if h.Name != c.tok.Name {
		return nil, errorf(http.StatusForbidden, "the token is of agent %s, the hello names %s", c.tok.Name, h.Name)
	}
	serves := make([]string, 0, len(h.Serves))
	for _, p := range h.Serves {
		if !slices.Contains(c.tok.Pairs, p) {
			return nil, errorf(http.StatusForbidden, "the token of agent %s does not allow serving %s", h.Name, pairText(p))
		}
		if !s.cfg.HasEnvironment(p.Product, p.Environment) {
			return nil, errorf(http.StatusForbidden, "the master has no environment %s", pairText(p))
		}
		serves = append(serves, pairText(p))
	}
	if err := s.st.UpsertAgent(h, s.queue.Now()); err != nil {
		return nil, err
	}
	c.detail = fmt.Sprintf("version %s, serves %s", h.Version, strings.Join(serves, ", "))
	return api.HelloResult{Heartbeat: s.queue.Heartbeat().String()}, nil
}

// requireKnown refuses a call of an agent that has not said hello.
func requireKnown(c *call) error {
	if !c.agentKnown {
		return errorf(http.StatusConflict, "agent %s is not registered: send hello first", c.tok.Name)
	}
	return nil
}

// pollTask is the long poll: the next task (200) or none within the wait
// (204). ?wait= is a duration, capped at the heartbeat, which is also the
// default.
func (s *Server) pollTask(c *call) (any, error) {
	wait := s.queue.Heartbeat()
	if v := c.r.URL.Query().Get("wait"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < 0 {
			return nil, errorf(http.StatusBadRequest, "wait %q: must be a duration such as 30s", v)
		}
		wait = min(wait, d)
	}
	if err := requireKnown(c); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(c.r.Context())
	defer cancel()
	go func() {
		select {
		case <-s.stopping:
			cancel()
		case <-ctx.Done():
		}
	}()
	t, err := s.queue.Next(ctx, c.tok.Name, wait)
	s.markSeen(c.tok.Name)
	if err != nil {
		return nil, err
	}
	if t == nil {
		c.status = http.StatusNoContent
		return nil, nil
	}
	return t, nil
}

// ownTask reads the task of the route; it must be the agent's.
func (s *Server) ownTask(c *call) (int64, error) {
	v := c.r.PathValue("id")
	id, err := strconv.ParseInt(v, 10, 64)
	if err != nil || id < 1 {
		return 0, errorf(http.StatusBadRequest, "task %q: must be a number from 1", v)
	}
	row, err := s.st.Task(id)
	if errors.Is(err, store.ErrNotFound) {
		return 0, errorf(http.StatusNotFound, "there is no task %d", id)
	}
	if err != nil {
		return 0, err
	}
	if row.Agent != c.tok.Name {
		return 0, errorf(http.StatusForbidden, "task %d is not a task of agent %s", id, c.tok.Name)
	}
	return id, nil
}

// taskLog takes a batch of log lines of a task; an empty batch only marks
// the agent seen.
func (s *Server) taskLog(c *call) (any, error) {
	id, err := s.ownTask(c)
	if err != nil {
		return nil, err
	}
	var b api.LogBatch
	if err := c.decode(&b); err != nil {
		return nil, err
	}
	return nil, s.queue.Log(id, b.Lines)
}

// taskResult takes the result of a task; a repeated delivery is answered
// 200 and changes nothing.
func (s *Server) taskResult(c *call) (any, error) {
	id, err := s.ownTask(c)
	if err != nil {
		return nil, err
	}
	var r api.TaskResult
	if err := c.decode(&r); err != nil {
		return nil, err
	}
	return nil, s.queue.Finish(id, r)
}

// agentStatus replaces what the master knows of the agent's services; a
// service of a pair the token does not allow refuses the whole report.
func (s *Server) agentStatus(c *call) (any, error) {
	if err := requireKnown(c); err != nil {
		return nil, err
	}
	var rep api.StatusReport
	if err := c.decode(&rep); err != nil {
		return nil, err
	}
	for _, x := range rep.Services {
		p := api.Pair{Product: x.Product, Environment: x.Environment}
		if !slices.Contains(c.tok.Pairs, p) {
			return nil, errorf(http.StatusForbidden, "service %s/%s: the token of agent %s does not allow serving %s",
				pairText(p), x.Service, c.tok.Name, pairText(p))
		}
	}
	return nil, s.st.ReplaceAgentServices(c.tok.Name, rep.Services)
}
