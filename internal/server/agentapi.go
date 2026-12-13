package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/names"
	"github.com/alekzonder/onedeploy/internal/state"
	"github.com/alekzonder/onedeploy/internal/store"
)

func pairText(p api.Pair) string { return p.Product + "/" + p.Environment }

// hello registers an agent: it must speak this master's protocol, the name
// must be the token's, every pair it serves must be allowed by the token
// and exist in the configuration. A hello from another instance (another
// host) than the agent's current one is refused while that one is online,
// and takes over when it is offline. Every accepted hello starts a new
// session, which ends the previous one.
func (s *Server) hello(c *call) (any, error) {
	var h api.Hello
	if err := c.decode(&h); err != nil {
		return nil, err
	}
	if h.Protocol != api.ProtocolVersion {
		older := "agent"
		if h.Protocol > api.ProtocolVersion {
			older = "master"
		}
		return nil, errorf(http.StatusConflict, "agent %s speaks protocol %d, this master speaks %d: upgrade the %s",
			c.tok.Name, h.Protocol, api.ProtocolVersion, older)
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
	now := s.queue.Now()
	changed, err := s.helloInstance(h, c.session, now)
	if err != nil {
		return nil, err
	}
	session, err := newSession()
	if err != nil {
		return nil, err
	}
	if err := s.st.RegisterAgent(h, session, now); err != nil {
		return nil, err
	}
	s.sweepPresence()
	c.detail = fmt.Sprintf("version %s, serves %s", h.Version, strings.Join(serves, ", "))
	if changed {
		c.detail += ", instance changed"
	}
	return api.HelloResult{Heartbeat: s.queue.Heartbeat().String(), Protocol: api.ProtocolVersion, Session: session}, nil
}

// helloInstance compares the instance of a hello with the agent's current
// one: another instance while the current one is online is refused (409);
// another one when it is offline takes over (changed). Both are logged at
// WARN. A hello of the same instance that replaces a session seen within a
// heartbeat is logged at WARN when it does not carry that session (another
// process with the same state directory, or the agent restarted), at DEBUG
// when it does (the same process says hello again: its client keeps
// sending its session).
func (s *Server) helloInstance(h api.Hello, session string, now time.Time) (changed bool, err error) {
	cur, err := s.st.AgentSession(h.Name)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	switch {
	case cur.Instance != "" && cur.Instance != h.Instance && s.queue.Online(api.Agent{LastSeen: cur.LastSeen}):
		s.log.Warn("a hello from another host was refused: the agent is connected", "agent", h.Name,
			"instance", h.Instance, "connected_instance", cur.Instance)
		return false, errorf(http.StatusConflict, "agent %s is already connected from another host; give every host "+
			"its own name and token (a host that replaces it is accepted once the old one has been silent for %s)",
			h.Name, s.cfg.AgentTimeout)
	case cur.Instance != "" && cur.Instance != h.Instance:
		s.log.Warn("the agent says hello from another host; it replaces the one that went offline", "agent", h.Name,
			"instance", h.Instance, "previous_instance", cur.Instance)
		return true, nil
	case cur.Session != "" && now.Sub(cur.LastSeen) <= s.queue.Heartbeat() && session != cur.Session:
		s.log.Warn(fmt.Sprintf("the session of agent %s was replaced while it was live", h.Name), "agent", h.Name,
			"instance", h.Instance)
	case cur.Session != "" && session == cur.Session:
		s.log.Debug("the agent says hello again", "agent", h.Name, "instance", h.Instance)
	}
	return false, nil
}

// newSession is a new random session id.
func newSession() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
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
	s.markSeen(c)
	if err != nil {
		return nil, err
	}
	if t == nil {
		c.status = http.StatusNoContent
		return nil, nil
	}
	// An older agent must reject the command even if it ignores new JSON fields.
	if t.Spec != nil && t.Spec.Artifact.Digest != "" {
		t.Kind = "digest-" + t.Kind
	}
	if t.Instance != "" {
		t.Kind = "guarded-" + t.Kind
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
// the agent seen. The lines of a task that has ended are refused (409,
// reason task_ended): the agent drops them.
func (s *Server) taskLog(c *call) (any, error) {
	id, err := s.ownTask(c)
	if err != nil {
		return nil, err
	}
	var b api.LogBatch
	if err := c.decode(&b); err != nil {
		return nil, err
	}
	err = s.queue.Log(id, b.First, b.Lines)
	if errors.Is(err, store.ErrTaskEnded) {
		return nil, &httpError{status: http.StatusConflict, reason: api.ReasonTaskEnded,
			message: fmt.Sprintf("task %d has ended: its log is closed", id)}
	}
	return nil, err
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

// agentStatus replaces what the master knows of the agent's services. The
// report is checked whole before anything is stored: a service of a pair
// the token does not allow is 403; a bad name, a service named twice, or a
// pair the agent's hello did not declare is 400.
func (s *Server) agentStatus(c *call) (any, error) {
	var rep api.StatusReport
	if err := c.decode(&rep); err != nil {
		return nil, err
	}
	a, err := s.st.Agent(c.tok.Name)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, x := range rep.Services {
		p := api.Pair{Product: x.Product, Environment: x.Environment}
		where := pairText(p) + "/" + state.UnitName(x.Service, x.Slot)
		if err := checkReported(x); err != nil {
			return nil, err
		}
		if !slices.Contains(c.tok.Pairs, p) {
			return nil, errorf(http.StatusForbidden, "service %s: the token of agent %s does not allow serving %s",
				where, c.tok.Name, pairText(p))
		}
		if a == nil || !slices.Contains(a.Serves, p) {
			return nil, errorf(http.StatusBadRequest, "service %s: agent %s did not declare %s in its hello",
				where, c.tok.Name, pairText(p))
		}
		if seen[where] {
			return nil, errorf(http.StatusBadRequest, "service %s is in the report twice", where)
		}
		seen[where] = true
	}
	return nil, s.st.ReplaceAgentServices(c.tok.Name, rep.Services)
}

// checkReported checks the names of a reported service (400). The module
// may be empty: the agent could not read the service's file.
func checkReported(x api.ServiceStatus) error {
	for _, n := range [][2]string{{"product", x.Product}, {"environment", x.Environment}, {"service", x.Service}} {
		if err := names.Check(n[0], n[1]); err != nil {
			return errorf(http.StatusBadRequest, "%s", err)
		}
	}
	if err := names.Check("slot", x.Slot); x.Slot != "" && err != nil {
		return errorf(http.StatusBadRequest, "service %s/%s/%s: %s", x.Product, x.Environment, x.Service, err)
	}
	if err := names.Check("module", x.Module); x.Module != "" && err != nil {
		return errorf(http.StatusBadRequest, "service %s/%s/%s: %s", x.Product, x.Environment, x.Service, err)
	}
	return nil
}
