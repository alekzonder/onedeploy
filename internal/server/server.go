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

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/deployer"
	"github.com/alekzonder/onedeploy/internal/intake"
	"github.com/alekzonder/onedeploy/internal/notify"
	"github.com/alekzonder/onedeploy/internal/planner"
	"github.com/alekzonder/onedeploy/internal/reconciler"
	"github.com/alekzonder/onedeploy/internal/secrets"
	"github.com/alekzonder/onedeploy/internal/server/config"
	"github.com/alekzonder/onedeploy/internal/server/tasks"
	"github.com/alekzonder/onedeploy/internal/store"
)

// MaxBody is the largest request body the server reads.
const MaxBody = 4 << 20

// defaultShutdownWait is how long Run waits for calls in flight when it
// stops, before it closes their connections.
const defaultShutdownWait = 30 * time.Second

// defaultPlanGrace is how much longer than check_timeout a plan may take
// as a whole.
const defaultPlanGrace = 30 * time.Second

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

	runner    planner.TaskRunner // runs the tasks of plans; nil: the queue
	secrets   secrets.Meta       // the secrets provider; nil: none
	planGrace time.Duration      // a plan may take check_timeout plus this

	// lifetime is the server's own context: the deployer works under it.
	// Close ends it.
	lifetime     context.Context
	endLifetime  context.CancelFunc
	deployer     *deployer.Deployer
	deployRunner deployer.Runner // runs the tasks of deployments; nil: the queue
	logPoll      time.Duration   // how often a long poll of a log looks
	closeOnce    sync.Once

	autoMu     sync.Mutex
	automation Automation // under autoMu; nil: the master runs no automation

	withAutomation bool                   // WithAutomation was given
	rec            *reconciler.Reconciler // the automation Run starts; nil without WithAutomation
	bg             sync.WaitGroup         // the goroutines startBackground started

	watcher *intake.Watcher // looks at the sets of the products in the registry; Run starts it

	presMu       sync.Mutex
	presKnown    map[string]bool // under presMu: by agent, online at the last look; nil before the first
	presDisabled map[string]bool // under presMu: the agents disabled at the last look

	notes     notifier      // takes the notifications; nil: notify is off
	noteQueue *notify.Queue // the queue behind notes; Close drains it

	secretsMu   sync.Mutex
	secretsFail string             // under secretsMu: the last failure of the provider in the secrets check; "" when it answered
	secretsGone map[secretKey]bool // under secretsMu: the secrets the last complete secrets check found missing
	// secretsSeen is, under secretsMu, what the last complete secrets
	// check found, by pair (see look); a pair on hold has none.
	secretsSeen map[api.Pair]look
}

// Option changes a server made by New.
type Option func(*Server)

// WithTaskRunner makes the plans run their tasks with r instead of the
// task queue of the agents; for tests.
func WithTaskRunner(r planner.TaskRunner) Option {
	return func(s *Server) { s.runner = r }
}

// WithSecrets gives the planner the secrets provider, as the master holds
// it: metadata only (see secrets.MetaOnly).
func WithSecrets(m secrets.Meta) Option {
	return func(s *Server) { s.secrets = m }
}

// WithDeployRunner makes the deployments run their tasks with r instead of
// the task queue of the agents; for tests.
func WithDeployRunner(r deployer.Runner) Option {
	return func(s *Server) { s.deployRunner = r }
}

// route is one entry of the route table: the ServeMux pattern, the kinds of
// tokens allowed (none: the route needs no token, and is never audited),
// the audit action ("" for a call that is not audited) and the handler.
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
	// session is the agent's session (the X-Onedeploy-Session header).
	session string
	// lenient is true on the agent routes: unknown fields of the body are
	// ignored (see api.ProtocolVersion).
	lenient bool
	// pair is the pair of the audit entry when the path does not name it.
	pair *api.Pair
	// unaudited is set by the handler of an audited route for a call that
	// only asked and changed nothing: it is not written to the audit log.
	unaudited bool
}

// rawAnswer is a success answered as it is, not as JSON.
type rawAnswer struct {
	contentType string
	body        []byte
	header      http.Header // more headers of the answer; may be nil
}

// New returns a server over the store; it does not listen until Run. Its
// deployer can apply plans as soon as New returns (also when the server is
// used only through Handler): Close stops it, and must be called before the
// store is closed (Run calls it when it returns).
func New(cfg *config.Config, st *store.Store, log *slog.Logger, opts ...Option) *Server {
	s := &Server{
		cfg: cfg, st: st, log: log,
		queue:        tasks.New(st, cfg.AgentTimeout, func() time.Time { return time.Now().UTC() }),
		stopping:     make(chan struct{}),
		shutdownWait: defaultShutdownWait,
		planGrace:    defaultPlanGrace,
		logPoll:      defaultLogPoll,
	}
	for _, o := range opts {
		o(s)
	}
	stepTimeout := cfg.StepTimeout
	if stepTimeout <= 0 {
		stepTimeout = config.DefaultStepTimeout
	}
	s.setUpNotify()
	s.lifetime, s.endLifetime = context.WithCancel(context.Background())
	s.deployer = deployer.New(s.lifetime, st, deployRunner{s}, stepTimeout, func() time.Time { return s.queue.Now() }, log).
		WithSecretsPath(secretsPath(cfg)).WithGate(s.planner().CheckStart).WithRecovery(deployer.RecoveryHooks{
		Policy: func(product, environment string) api.RetryPolicy {
			return cfg.Products[product].Environments[environment].Retry
		},
		Verify: func(ctx context.Context, p *api.Plan, retry bool) ([]api.Action, []api.UnitProgress, error) {
			return s.planner().Recovery(ctx, p, retry)
		},
		Revalidate: func(ctx context.Context, p *api.Plan) error { return s.planner().Revalidate(ctx, p) }, Notify: s.notifyRecovery, Trigger: s.trigger,
	})
	s.setUpAutomation()
	s.watcher = intake.NewWatcher(st, cfg, log)
	s.watcher.OnRelease(func(product string, row store.ReleaseRow) { s.releaseAccepted(product, row.Number) })
	s.watcher.OnUnusable(s.releaseFailed)
	s.watcher.OnManifestWait(s.manifestWait)
	s.routes = s.routeTable()
	return s
}

// Close ends the long polls and the deployer's lifetime and waits until
// automation, the watch of the agents and the deployer's goroutines
// returned; then it lets the queued notifications go out for a few
// seconds. A deployment that runs stays running: a restarted master
// continues it. Close may be called more than once.
func (s *Server) Close() {
	s.closeOnce.Do(func() {
		s.stop()
		s.endLifetime()
		s.bg.Wait()
		s.deployer.Wait()
		if s.noteQueue != nil {
			s.noteQueue.Close(noteDrain)
		}
	})
}

// planner builds the planner of a call from the server's parts: the task
// runner (the queue unless a test gave another), the queue's notion of
// online and its clock.
func (s *Server) planner() *planner.Planner {
	var run planner.TaskRunner = s.queue
	if s.runner != nil {
		run = s.runner
	}
	p := planner.New(s.st, s.cfg, run, s.queue.Online, s.queue.Now)
	if s.secrets != nil {
		p.WithSecrets(s.secrets, secretsPath(s.cfg))
	}
	return p
}

// secretsPath is the template of a secret's path of the configuration.
func secretsPath(cfg *config.Config) string {
	if cfg.Secrets.Path == "" {
		return secrets.DefaultPath
	}
	return cfg.Secrets.Path
}

// routeTable is every route of the API.
func (s *Server) routeTable() []route {
	user := []store.TokenKind{store.KindUser}
	agent := []store.TokenKind{store.KindAgent}
	return []route{
		{"POST /api/v1/products/{product}/builds/report", []store.TokenKind{store.KindUser, store.KindPublisher}, "build.report", s.buildReport},
		{"POST /api/v1/products/{product}/releases", user, "release.push", s.pushRelease},
		{"POST /api/v1/products/{product}/releases/check", user, "release.check", s.checkReleases},
		{"GET /api/v1/products/{product}/releases/next", user, "", s.nextRelease},
		{"POST /api/v1/products/{product}/releases/next", user, "release.create", s.createRelease},
		{"GET /api/v1/products/{product}/releases", user, "", s.listReleases},
		{"GET /api/v1/products/{product}/releases/{number}", user, "", s.getRelease},
		{helloRoute, agent, auditHello, s.hello},
		{"GET /api/v1/agent/tasks", agent, "", s.pollTask},
		{"POST /api/v1/agent/tasks/{id}/log", agent, "", s.taskLog},
		{"POST /api/v1/agent/tasks/{id}/result", agent, "", s.taskResult},
		{"POST /api/v1/agent/status", agent, "", s.agentStatus},
		{"POST /api/v1/products/{product}/environments/{environment}/plans", user, "plan.create", s.createPlan},
		{"GET /api/v1/plans", user, "", s.listPlans},
		{"GET /api/v1/plans/{id}", user, "", s.getPlan},
		{"POST /api/v1/plans/{id}/cancel", user, "plan.cancel", s.cancelPlan},
		{"POST /api/v1/plans/{id}/apply", user, "plan.apply", s.applyPlan},
		{"GET /api/v1/deployments", user, "", s.listDeployments},
		{"GET /api/v1/deployments/{id}", user, "", s.getDeployment},
		{"GET /api/v1/deployments/{id}/log", user, "", s.deploymentLog},
		{"GET /api/v1/products/{product}/environments/{environment}/state", user, "", s.getState},
		{"GET /api/v1/products/{product}/environments/{environment}/revisions", user, "", s.listRevisions},
		{"GET /api/v1/status", user, "", s.listStatus},
		{"GET /api/v1/products/{product}/environments/{environment}", user, "", s.environmentStatus},
		{"GET /api/v1/products/{product}/environments/{environment}/pins", user, "", s.listPins},
		{"PUT /api/v1/products/{product}/environments/{environment}/pins/{service}", user, "pin.set", s.setPin},
		{"DELETE /api/v1/products/{product}/environments/{environment}/pins/{service}", user, "pin.remove", s.removePin},
		{"POST /api/v1/products/{product}/environments/{environment}/hold", user, "hold.set", s.hold},
		{"POST /api/v1/products/{product}/environments/{environment}/resume", user, "hold.resume", s.resume},
		{"GET /api/v1/agents", user, "", s.listAgents},
		{"POST /api/v1/agents/{name}/disable", user, "agent.disable", s.disableAgent},
		{"POST /api/v1/agents/{name}/enable", user, "agent.enable", s.enableAgent},
		{"GET /api/v1/audit", user, "", s.listAudit},
		{"GET /api/v1/openapi.json", nil, "", s.openAPI},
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
	if len(rt.kinds) == 0 {
		out, err := s.invoke(rt, c)
		return s.respond(c, out, err)
	}
	tok, err := s.authenticate(c.r, rt)
	c.tok = tok
	var out any
	if err == nil && tok.Kind == store.KindAgent {
		c.lenient = true
		c.session = c.r.Header.Get(api.SessionHeader)
		if rt.pattern != helloRoute {
			err = s.checkSession(c)
		}
	}
	if err == nil {
		out, err = s.invoke(rt, c)
	}
	if tok != nil && rt.audit != "" && !c.unaudited {
		s.audit(rt, c, err)
	}
	return s.respond(c, out, err)
}

// helloRoute is the route of an agent's hello: the one agent route that
// needs no session.
const helloRoute = "POST /api/v1/agent/hello"

// checkSession admits a call of an agent with the session of its last
// accepted hello and marks the agent seen; any other call is 409, which
// tells the agent to say hello again.
func (s *Server) checkSession(c *call) error {
	err := s.queue.Seen(c.tok.Name, c.session)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return errorf(http.StatusConflict, "agent %s is not registered: send hello first", c.tok.Name)
	case errors.Is(err, store.ErrStaleSession):
		return errorf(http.StatusConflict, "the session of agent %s is missing or was replaced by another hello: send hello first", c.tok.Name)
	case err != nil:
		return err
	}
	return nil
}

// markSeen records again that an agent called, after a long poll; a
// session replaced meanwhile is not an error here.
func (s *Server) markSeen(c *call) {
	err := s.queue.Seen(c.tok.Name, c.session)
	if err != nil && !errors.Is(err, store.ErrNotFound) && !errors.Is(err, store.ErrStaleSession) {
		s.log.Error("mark the agent seen", "agent", c.tok.Name, "error", err)
	}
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
	if raw, ok := out.(rawAnswer); ok {
		for k, v := range raw.header {
			c.w.Header()[k] = v
		}
		c.w.Header().Set("Content-Type", raw.contentType)
		c.w.WriteHeader(c.status)
		_, _ = c.w.Write(raw.body)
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
// fields are errors, except on the agent routes, where they are ignored
// (an optional field added by a newer agent; see api.ProtocolVersion).
func (c *call) decode(v any) error {
	data, err := c.body()
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if !c.lenient {
		dec.DisallowUnknownFields()
	}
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

// httpServer is the master's HTTP server, without its listener and TLS.
// An idle keep-alive connection is closed after two minutes, so that
// clients that went away do not hold connections for ever; the long polls
// of the agents are not idle.
func (s *Server) httpServer() *http.Server {
	return &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       2 * time.Minute,
		ErrorLog:          slog.NewLogLogger(s.log.Handler(), slog.LevelWarn),
	}
}

// Run fails the orphan tasks left by a previous run, listens on the
// configured address (with TLS unless tls is off), resumes the deployments
// a previous run left running, starts the watch of the agents' presence
// and automation (WithAutomation; it reconciles every pair first) and
// serves until ctx ends; then it ends the
// long polls, waits for the calls in flight and stops the deployer (Close).
// Calls still running after the shutdown wait have their connections
// closed; Run returns only when no handler and no deployment goroutine
// runs any more. The queue's start is the start of Run: no agent is
// offline before agent_timeout has passed.
func (s *Server) Run(ctx context.Context) error {
	defer s.Close()
	s.queue.Start()
	if err := s.st.ExpireOrphanTasks("the master restarted"); err != nil {
		return err
	}
	srv := s.httpServer()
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
	if err := s.deployer.Resume(); err != nil {
		_ = ln.Close()
		return err
	}
	s.startBackground()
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
	s.Close()
	s.close()
	return err
}
