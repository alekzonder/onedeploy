// Package server is the HTTP API of the master: the routes, token
// authentication, the audit log, release intake and the agents' protocol.
package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alekzonder/onedeploy/internal/server/config"
	"github.com/alekzonder/onedeploy/internal/server/tasks"
	"github.com/alekzonder/onedeploy/internal/store"
)

// MaxBody is the largest request body the server reads.
const MaxBody = 4 << 20

// defaultShutdownWait is how long Run waits for calls in flight when it
// stops, before it closes their connections.
const defaultShutdownWait = 30 * time.Second

// Server is the HTTP API of the master.
type Server struct {
	cfg    *config.Config
	st     *store.Store
	log    *slog.Logger
	queue  *tasks.Queue
	routes []route

	stopping chan struct{} // closed when Run stops: long polls end
	stopOnce sync.Once

	// gate is held for reading by every handler; Run takes it for writing
	// before it returns, so that no handler touches the store afterwards.
	gate         sync.RWMutex
	closed       bool         // under gate: Run returned, refuse calls
	active       atomic.Int32 // handlers running
	shutdownWait time.Duration
	onListen     func(net.Addr) // tests learn the address
}

// route is one entry of the route table: the ServeMux pattern, the kinds of
// tokens allowed, the audit action ("" for a call that is not audited) and
// the handler.
type route struct {
	pattern string
	kinds   []store.TokenKind
	audit   string
	handle  func(*call) (any, error)
}

// call is one request being served.
type call struct {
	w   http.ResponseWriter
	r   *http.Request
	tok *store.Token
	// status is the status of a success; 200 unless the handler says. A
	// handler that answers 204 returns a nil body.
	status int
	// detail is the detail of the audit entry.
	detail string
	// agentKnown is true when the token is an agent's and the agent is
	// registered (it was marked seen).
	agentKnown bool
}

// New returns a server over the store; it does not listen until Run.
func New(cfg *config.Config, st *store.Store, log *slog.Logger) *Server {
	s := &Server{
		cfg: cfg, st: st, log: log,
		queue:        tasks.New(st, cfg.AgentTimeout, func() time.Time { return time.Now().UTC() }),
		stopping:     make(chan struct{}),
		shutdownWait: defaultShutdownWait,
	}
	s.routes = s.routeTable()
	return s
}

// routeTable is every route of the API.
func (s *Server) routeTable() []route {
	user := []store.TokenKind{store.KindUser}
	agent := []store.TokenKind{store.KindAgent}
	return []route{
		{"POST /api/v1/products/{product}/releases", []store.TokenKind{store.KindUser, store.KindPublisher}, "release.push", s.pushRelease},
		{"GET /api/v1/products/{product}/releases", user, "", s.listReleases},
		{"GET /api/v1/products/{product}/releases/{number}", user, "", s.getRelease},
		{"POST /api/v1/agent/hello", agent, "agent.hello", s.hello},
		{"GET /api/v1/agent/tasks", agent, "", s.pollTask},
		{"POST /api/v1/agent/tasks/{id}/log", agent, "", s.taskLog},
		{"POST /api/v1/agent/tasks/{id}/result", agent, "", s.taskResult},
		{"POST /api/v1/agent/status", agent, "", s.agentStatus},
	}
}

// Tasks is the queue of the agents' tasks.
func (s *Server) Tasks() *tasks.Queue { return s.queue }

// Handler is the HTTP handler of the API.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, rt := range s.routes {
		mux.Handle(rt.pattern, s.wrap(rt))
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		e := noRoute(mux, r)
		if e.status == http.StatusMethodNotAllowed {
			w.Header().Set("Allow", strings.Join(allowed(mux, r), ", "))
		}
		writeError(w, e)
		s.logRequest(r, e.status, start, "")
	})
	return mux
}

var methods = []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}

// allowed lists the methods that have a route for the path of r.
func allowed(mux *http.ServeMux, r *http.Request) []string {
	var out []string
	for _, m := range methods {
		other := r.Clone(r.Context())
		other.Method = m
		if _, pattern := mux.Handler(other); pattern != "/" {
			out = append(out, m)
		}
	}
	return out
}

func noRoute(mux *http.ServeMux, r *http.Request) *httpError {
	if len(allowed(mux, r)) > 0 {
		return &httpError{status: http.StatusMethodNotAllowed, message: fmt.Sprintf("%s is not allowed on %s", r.Method, r.URL.Path)}
	}
	return &httpError{status: http.StatusNotFound, message: fmt.Sprintf("no such route: %s %s", r.Method, r.URL.Path)}
}

// wrap serves one route: it limits the body, authenticates, marks an agent
// seen, runs the handler, audits and answers, and logs one line.
func (s *Server) wrap(rt route) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		if !s.enter() {
			writeError(w, &httpError{status: http.StatusServiceUnavailable, message: "the master is stopping"})
			s.logRequest(r, http.StatusServiceUnavailable, start, "")
			return
		}
		defer s.leave()
		r.Body = http.MaxBytesReader(w, r.Body, MaxBody)
		c := &call{w: w, r: r, status: http.StatusOK}
		status := s.serve(rt, c)
		name := ""
		if c.tok != nil {
			name = c.tok.Name
		}
		s.logRequest(r, status, start, name)
	})
}

// enter admits a handler unless Run has returned.
func (s *Server) enter() bool {
	s.gate.RLock()
	if s.closed {
		s.gate.RUnlock()
		return false
	}
	s.active.Add(1)
	return true
}

func (s *Server) leave() {
	s.active.Add(-1)
	s.gate.RUnlock()
}

// close waits for the handlers that run and refuses later ones.
func (s *Server) close() {
	s.gate.Lock()
	s.closed = true
	s.gate.Unlock()
}

func (s *Server) logRequest(r *http.Request, status int, start time.Time, token string) {
	s.log.Debug("request", "method", r.Method, "path", r.URL.Path, "status", status,
		"duration", time.Since(start), "token", token)
}

// serve runs a call and returns the status it answered.
func (s *Server) serve(rt route, c *call) int {
	tok, err := s.authenticate(c.r, rt)
	c.tok = tok
	var out any
	if err == nil {
		if tok.Kind == store.KindAgent {
			c.agentKnown = s.markSeen(tok.Name)
		}
		out, err = s.invoke(rt, c)
	}
	if tok != nil && rt.audit != "" {
		s.audit(rt, c, err)
	}
	return s.respond(c, out, err)
}

// markSeen records that an agent called; it reports whether the agent is
// registered.
func (s *Server) markSeen(agent string) bool {
	err := s.queue.Seen(agent)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.log.Error("mark the agent seen", "agent", agent, "error", err)
	}
	return err == nil
}

// invoke runs the handler; a panic becomes an internal error, logged.
func (s *Server) invoke(rt route, c *call) (out any, err error) {
	defer func() {
		if p := recover(); p != nil {
			if e, ok := p.(error); ok && errors.Is(e, http.ErrAbortHandler) {
				panic(p)
			}
			s.log.Error("panic in a handler", "method", c.r.Method, "path", c.r.URL.Path,
				"panic", fmt.Sprint(p), "stack", string(debug.Stack()))
			out, err = nil, errInternal
		}
	}()
	return rt.handle(c)
}

func (s *Server) respond(c *call, out any, err error) int {
	if err != nil {
		var he *httpError
		if !errors.As(err, &he) {
			s.log.Error("internal error", "method", c.r.Method, "path", c.r.URL.Path, "error", err)
			he = errInternal
		}
		writeError(c.w, he)
		return he.status
	}
	if c.status == http.StatusNoContent {
		c.w.WriteHeader(http.StatusNoContent)
		return c.status
	}
	if out == nil {
		out = struct{}{}
	}
	writeJSON(c.w, c.status, out)
	return c.status
}

// body reads the whole request body.
func (c *call) body() ([]byte, error) {
	data, err := io.ReadAll(c.r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return nil, errorf(http.StatusRequestEntityTooLarge, "the request body is larger than %d bytes", MaxBody)
		}
		return nil, errorf(http.StatusBadRequest, "read the request body: %v", err)
	}
	return data, nil
}

// decode reads the request body as one JSON document into v; unknown
// fields are errors.
func (c *call) decode(v any) error {
	data, err := c.body()
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return errorf(http.StatusBadRequest, "request body: %v", err)
	}
	if dec.More() {
		return errorf(http.StatusBadRequest, "request body: more than one JSON document")
	}
	return nil
}

// stop ends the long polls in flight and refuses to start new ones.
func (s *Server) stop() { s.stopOnce.Do(func() { close(s.stopping) }) }

// Run fails the orphan tasks left by a previous run, listens on the
// configured address (with TLS unless tls is off) and serves until ctx ends;
// then it ends the long polls and waits for the calls in flight. Calls still
// running after the shutdown wait have their connections closed; Run
// returns only when no handler runs any more. The queue's start is the
// start of Run: no agent is offline before agent_timeout has passed.
func (s *Server) Run(ctx context.Context) error {
	s.queue.Start()
	if err := s.st.ExpireOrphanTasks("the master restarted"); err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 30 * time.Second,
		ErrorLog:          slog.NewLogLogger(s.log.Handler(), slog.LevelWarn),
	}
	if !s.cfg.TLS.Off {
		cert, err := tls.LoadX509KeyPair(s.cfg.TLS.Cert, s.cfg.TLS.Key)
		if err != nil {
			return fmt.Errorf("load the TLS certificate %s and key %s: %w", s.cfg.TLS.Cert, s.cfg.TLS.Key, err)
		}
		srv.TLSConfig = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	}
	ln, err := net.Listen("tcp", s.cfg.Listen)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", s.cfg.Listen, err)
	}
	served := make(chan error, 1)
	go func() {
		if srv.TLSConfig != nil {
			served <- srv.ServeTLS(ln, "", "")
		} else {
			served <- srv.Serve(ln)
		}
	}()
	s.log.Info("listening", "address", ln.Addr().String(), "tls", !s.cfg.TLS.Off)
	if s.onListen != nil {
		s.onListen(ln.Addr())
	}
	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	s.stop()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), s.shutdownWait)
	defer cancel()
	err = srv.Shutdown(shutdownCtx)
	if err != nil {
		err = fmt.Errorf("stop gracefully within %s: %w; closing the calls still in flight", s.shutdownWait, err)
		_ = srv.Close()
	}
	if serveErr := <-served; !errors.Is(serveErr, http.ErrServerClosed) && err == nil {
		err = serveErr
	}
	s.close()
	return err
}
