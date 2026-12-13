// Package agent is the process on a host that registers with the master,
// takes tasks by long poll, runs them with the deploy modules one at a
// time, keeps its local state on disk and reports the state of its
// services.
package agent

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/alekzonder/onedeploy/pkg/module"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/client"
	"github.com/alekzonder/onedeploy/internal/modules"
	"github.com/alekzonder/onedeploy/internal/secrets"
	"github.com/alekzonder/onedeploy/internal/state"
	"github.com/alekzonder/onedeploy/internal/version"
)

// callTimeout bounds every call to the master but the poll, whose bound is
// its wait plus callTimeout: a master that vanished without closing the
// connection is noticed.
const callTimeout = 30 * time.Second

// errNotAsked is the status error of a service the periodic report had no
// time left for.
const errNotAsked = "not asked: the status report ran out of time"

// errOutOfTime: the status report had no time left to ask a module.
var errOutOfTime = errors.New("the status report ran out of time")

// Agent is one agent. Run it once.
type Agent struct {
	cfg   *Config
	c     *client.Client
	log   *slog.Logger
	local local
	// secrets reads the values of secrets; nil when the agent has no
	// provider.
	secrets secrets.Reader

	// backoffMin and backoffMax bound the wait before a hello or a call is
	// tried again; the wait doubles from the one to the other.
	backoffMin, backoffMax time.Duration
	// logFlush is how often the log of a task is sent.
	logFlush time.Duration
	// stopWait is how long the agent, told to stop, tries to send the log
	// and the result of the task it was running.
	stopWait time.Duration

	instance   string        // the agent's instance id, from the state directory
	heartbeat  time.Duration // from the master's answer to the hello
	nextStatus time.Time     // when the next status report is due
	polled     bool          // the session had a successful poll

	// The delivery of results has a backoff of its own: a broken result
	// path never stops the poll.
	resultFailures int
	resultsRetryAt time.Time
	unsent         []unsent // results that could not be stored on disk
}

// unsent is a result kept in memory because it could not be stored: the
// task was refused before it could be recorded.
type unsent struct {
	id    int64
	res   api.TaskResult
	tries int
}

// maxUnsentTries is how often a result kept in memory is sent before it is
// given up.
const maxUnsentTries = 5

// localError is a failure of the agent's own state directory, not of the
// master.
type localError struct{ err error }

func (e *localError) Error() string { return "the state directory of the agent: " + e.err.Error() }
func (e *localError) Unwrap() error { return e.err }

// New returns an agent of the configuration that talks to the master
// through c.
func New(cfg *Config, c *client.Client, log *slog.Logger) *Agent {
	return &Agent{
		cfg: cfg, c: c, log: log, local: local{root: cfg.Paths.State},
		backoffMin: time.Second, backoffMax: 30 * time.Second,
		logFlush: time.Second, stopWait: 2 * time.Second,
	}
}

// WithSecrets gives the agent the provider it reads the values of secrets
// from. Call it before Run.
func (a *Agent) WithSecrets(r secrets.Reader) *Agent {
	a.secrets = r
	return a
}

// Run says hello to the master (again whenever the master asks for it or
// the connection was lost, retried with a growing wait), delivers the
// results of finished tasks, polls for tasks, runs them and reports the
// services. It returns nil when ctx ends, and an error only when the local
// state cannot be used.
func (a *Agent) Run(ctx context.Context) error {
	if err := a.local.init(); err != nil {
		return fmt.Errorf("the state directory: %w", err)
	}
	// Only one process may recover the journal and speak for this instance.
	dir, err := os.Open(a.local.root)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("cannot lock the agent state directory: %w", err)
	}
	if err := a.local.recoverTasks(); err != nil {
		return fmt.Errorf("the tasks of the state directory: %w", err)
	}
	instance, err := a.local.instance()
	if err != nil {
		return fmt.Errorf("the instance of the state directory: %w", err)
	}
	a.instance = instance
	idle := 0
	for a.helloRetrying(ctx) {
		a.polled = false
		a.session(ctx)
		if ctx.Err() != nil {
			break
		}
		if a.polled {
			idle = 0
			continue
		}
		// The session ended before any poll succeeded: no spinning through
		// hellos.
		d := a.backoff(idle)
		idle++
		a.log.Warn("no poll succeeded since the hello; waiting before the next one", "in", d)
		if !sleep(ctx, d) {
			break
		}
	}
	return nil
}

// backoff is the wait before try number n+1 (n from 0).
func (a *Agent) backoff(n int) time.Duration {
	d := a.backoffMin
	for i := 0; i < n && d < a.backoffMax; i++ {
		d *= 2
	}
	return min(d, a.backoffMax)
}

// sleep waits d; false when ctx ended first.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// helloRetrying says hello until the master accepts it; false when ctx
// ended. A failure is logged at WARN when its text differs from the one
// before, else at DEBUG: a master that refuses the agent for good (another
// protocol, another host connected) does not fill the log.
func (a *Agent) helloRetrying(ctx context.Context) bool {
	last := ""
	for n := 0; ctx.Err() == nil; n++ {
		err := a.hello(ctx)
		if err == nil {
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		d := a.backoff(n)
		level := slog.LevelWarn
		if err.Error() == last {
			level = slog.LevelDebug
		}
		last = err.Error()
		a.log.Log(ctx, level, "the hello failed; trying again", "master", a.cfg.Master, "error", err, "in", d)
		if !sleep(ctx, d) {
			return false
		}
	}
	return false
}

func (a *Agent) hello(ctx context.Context) error {
	h := api.Hello{
		Name: a.cfg.Name, Version: version.String(), Protocol: api.ProtocolVersion, Instance: a.instance,
		Serves: a.cfg.Serves, Labels: a.cfg.Labels, Modules: a.modules(ctx),
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	var res api.HelloResult
	if err := a.c.Do(ctx, "POST", "/api/v1/agent/hello", h, &res); err != nil {
		return err
	}
	if res.Protocol != api.ProtocolVersion {
		older := "master"
		if res.Protocol > api.ProtocolVersion {
			older = "agent"
		}
		return fmt.Errorf("the master speaks protocol %d, this agent speaks %d: upgrade the %s",
			res.Protocol, api.ProtocolVersion, older)
	}
	if res.Session == "" {
		return errors.New("the master answered the hello without a session")
	}
	hb, err := time.ParseDuration(res.Heartbeat)
	if err != nil || hb <= 0 {
		return fmt.Errorf("the master answered the hello with heartbeat %q, not a positive duration", res.Heartbeat)
	}
	a.heartbeat = hb
	a.c.SetHeader(api.SessionHeader, res.Session)
	a.log.Info("registered with the master", "master", a.cfg.Master, "heartbeat", hb, "modules", len(h.Modules))
	return nil
}

// modules describes the usable modules of the modules directory now.
func (a *Agent) modules(ctx context.Context) []module.Description {
	infos, errs := modules.List(ctx, a.cfg.Paths.Modules)
	for _, err := range errs {
		a.log.Warn("an unusable file in the modules directory", "error", err)
	}
	out := []module.Description{}
	for _, i := range infos {
		if err := i.CompatError(); err != nil {
			a.log.Warn("an unusable module", "error", err)
			continue
		}
		out = append(out, i.Description)
	}
	return out
}

// helloAgain reports whether the master answered that it wants a hello
// first (401, 409).
func helloAgain(err error) bool {
	var ce *client.Error
	return errors.As(err, &ce) && (ce.Status == 401 || ce.Status == 409)
}

// lostConnection reports whether a call failed without an answer of the
// master: the connection, a timeout.
func lostConnection(err error) bool {
	var ce *client.Error
	return err != nil && !errors.As(err, &ce)
}

// session runs steps until ctx ends, the master asks for a hello, or a poll
// fails without an answer. Other failures of the poll are tried again
// after a growing wait.
func (a *Agent) session(ctx context.Context) {
	a.nextStatus = time.Time{}
	failures := 0
	for ctx.Err() == nil {
		err := a.step(ctx)
		switch {
		case err == nil:
			failures = 0
		case ctx.Err() != nil:
			return
		case helloAgain(err) || lostConnection(err):
			a.log.Warn("lost the master; saying hello again", "error", err)
			return
		default:
			d := a.backoff(failures)
			failures++
			a.log.Warn("a call to the master failed; trying again", "error", err, "in", d)
			if !sleep(ctx, d) {
				return
			}
		}
	}
}

// step delivers the stored results, reports the services when that is due,
// and polls for a task and runs it. Only an answer asking for a hello stops
// it before the poll: a result that cannot be delivered is kept and tried
// again later, a failed status report waits for the next one.
func (a *Agent) step(ctx context.Context) error {
	if err := a.retryResults(ctx); helloAgain(err) {
		return err
	}
	if !time.Now().Before(a.nextStatus) {
		a.nextStatus = time.Now().Add(a.cfg.StatusInterval)
		if err := a.reportStatus(ctx); err != nil {
			if helloAgain(err) || ctx.Err() != nil {
				return err
			}
			a.log.Warn("the status report failed; the next one is due in a status interval", "error", err)
		}
	}
	t, err := a.poll(ctx)
	if err != nil {
		return err
	}
	a.polled = true
	if t == nil {
		return nil
	}
	a.runTask(ctx, *t)
	if t.Kind != "check" && t.Kind != "status" {
		a.nextStatus = time.Time{} // report after the result is delivered
	}
	return nil
}

// poll waits for a task: at most poll_wait, the heartbeat, and the time
// until the next status report. No task is nil.
func (a *Agent) poll(ctx context.Context) (*api.Task, error) {
	wait := max(0, min(a.cfg.PollWait, a.heartbeat, time.Until(a.nextStatus)))
	ctx, cancel := context.WithTimeout(ctx, wait+callTimeout)
	defer cancel()
	var t api.Task
	if err := a.c.Do(ctx, "GET", "/api/v1/agent/tasks?wait="+wait.String(), nil, &t); err != nil {
		return nil, err
	}
	if t.ID == 0 {
		return nil, nil
	}
	// Normalize the wire command before scheduling reports and writing the task marker.
	if t.Instance != "" {
		t.Kind = strings.TrimPrefix(t.Kind, "guarded-")
	}
	if t.Spec != nil && t.Spec.Artifact.Digest != "" {
		t.Kind = strings.TrimPrefix(t.Kind, "digest-")
	}
	return &t, nil
}

// runTask runs one task: the marker is written first, the result is stored
// before the marker goes. When the agent is told to stop meanwhile, the
// result is delivered if the master answers within stopWait, else at the
// next start.
func (a *Agent) runTask(ctx context.Context, t api.Task) {
	log := a.log.With("task", t.ID, "kind", t.Kind, "service", t.Product+"/"+t.Environment+"/"+state.UnitName(t.Service, t.Slot))
	if a.local.hasResult(t.ID) {
		log.Warn("the task was carried out already; its stored result is delivered instead")
		return
	}
	if err := a.local.markRunning(t); err != nil {
		log.Error("cannot record the task; it is refused", "error", err)
		res := api.TaskResult{Error: cutError("cannot record the task on this host: " + err.Error())}
		a.unsent = append(a.unsent, unsent{id: t.ID, res: res})
		a.resultsRetryAt = time.Time{} // send it before the next poll
		return
	}
	log.Info("task started")
	buf := newLogBuffer()
	stop := a.streamLog(ctx, t.ID, buf)
	res := boundResult(a.execute(ctx, t, buf))
	stop()
	if lines, first := buf.takeAll(); len(lines) > 0 {
		// The master could not take them: they are kept with the result
		// and sent before it.
		if err := a.local.storeLog(t.ID, first, lines); err != nil {
			log.Error("cannot keep the log lines the master did not take; they are lost", "lines", len(lines), "error", err)
		}
	}
	if res.OK {
		log.Info("task done", "changed", res.Changed)
	} else {
		log.Warn("task failed", "error", res.Error)
	}
	dctx := ctx
	if ctx.Err() != nil {
		var cancel context.CancelFunc
		dctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), a.stopWait)
		defer cancel()
	}
	if err := a.local.storeResult(t.ID, res); err != nil {
		log.Error("cannot store the result; it is kept in memory and sent before the next poll", "error", err)
		a.unsent = append(a.unsent, unsent{id: t.ID, res: res})
		a.resultsRetryAt = time.Time{}
	}
	if ctx.Err() != nil {
		if err := a.deliverAll(dctx); err != nil {
			log.Warn("the result will be delivered at the next start", "error", err)
		}
	}
}

// retryResults delivers the results that wait, unless their backoff says
// to wait longer. A failure is logged and sets the backoff; it is returned
// so that an answer asking for a hello can end the session.
func (a *Agent) retryResults(ctx context.Context) error {
	if time.Now().Before(a.resultsRetryAt) {
		return nil
	}
	err := a.deliverAll(ctx)
	if err == nil || ctx.Err() != nil {
		a.resultFailures, a.resultsRetryAt = 0, time.Time{}
		return err
	}
	d := a.backoff(a.resultFailures)
	a.resultFailures++
	a.resultsRetryAt = time.Now().Add(d)
	var le *localError
	if errors.As(err, &le) {
		a.log.Error("cannot handle the stored results", "error", err, "again in", d)
	} else {
		a.log.Warn("a result could not be delivered; it is kept and sent again later", "error", err, "again in", d)
	}
	return err
}

// deliverAll delivers the stored results, then those kept in memory.
func (a *Agent) deliverAll(ctx context.Context) error {
	return errors.Join(a.deliverResults(ctx), a.deliverUnsent(ctx))
}

// deliverUnsent sends the results kept in memory; one that failed
// maxUnsentTries times, or was refused for good, is given up.
func (a *Agent) deliverUnsent(ctx context.Context) error {
	var keep []unsent
	var errs []error
	for _, u := range a.unsent {
		err := a.deliverLog(ctx, u.id)
		if err == nil {
			err = a.deliver(ctx, u.id, u.res)
		}
		switch {
		case err == nil:
			continue
		case refusedForGood(err):
			a.log.Error("the master refused the result for good; it is given up", "task", u.id, "error", err)
			continue
		}
		u.tries++
		if u.tries >= maxUnsentTries {
			a.log.Error("the result could not be delivered; it is given up", "task", u.id, "tries", u.tries, "error", err)
			continue
		}
		keep = append(keep, u)
		errs = append(errs, err)
	}
	a.unsent = keep
	return errors.Join(errs...)
}

// deliverResults sends every stored result, oldest task first, after the
// log lines kept with it; a result is deleted once the master took it, or
// said it does not know the task. A
// result the master refuses for good is moved aside to tasks/<id>.refused.
// It stops at the first result that cannot be delivered now.
func (a *Agent) deliverResults(ctx context.Context) error {
	ids, err := a.local.taskFiles(".json")
	if err != nil {
		return &localError{err}
	}
	for _, id := range ids {
		res, err := a.local.readResult(id)
		if err != nil {
			a.log.Error("an unreadable result is dropped", "task", id, "error", err)
			_ = removeIfThere(a.local.resultPath(id))
			continue
		}
		if err := a.deliverLog(ctx, id); err != nil {
			return err
		}
		err = a.deliver(ctx, id, res)
		if refusedForGood(err) {
			a.log.Error("the master refused the result for good; it is kept as tasks/<id>.refused", "task", id, "error", err)
			if err := a.local.refuse(id); err != nil {
				return &localError{err}
			}
			continue
		}
		if err != nil {
			return err
		}
		if err := removeIfThere(a.local.resultPath(id)); err != nil {
			return &localError{err}
		}
	}
	return nil
}

// deliver posts one result. A master that does not know the task (404) or
// says it is another agent's (403) will never take it: that ends the
// delivery too.
func (a *Agent) deliver(ctx context.Context, id int64, res api.TaskResult) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	err := a.c.Do(ctx, "POST", fmt.Sprintf("/api/v1/agent/tasks/%d/result", id), res, nil)
	if client.IsStatus(err, 404) || client.IsStatus(err, 403) {
		a.log.Warn("the master refused the result for good; it is dropped", "task", id, "error", err)
		return nil
	}
	return err
}

// refusedForGood reports whether the master answered a result with a
// refusal that sending it again will not change: a 4xx other than 401 and
// 409 (hello again), 408 and 429 (try later).
func refusedForGood(err error) bool {
	var ce *client.Error
	if !errors.As(err, &ce) || ce.Status < 400 || ce.Status > 499 {
		return false
	}
	return !slices.Contains([]int{401, 408, 409, 429}, ce.Status)
}

// reportStatus asks the modules about every service of the served pairs
// that has a json file (a unit: a service or a slot of one), in name order,
// and sends the report. The whole report takes at most two heartbeats, so
// that the agent is not silent for too long: a unit not asked in time is
// reported with errNotAsked.
func (a *Agent) reportStatus(ctx context.Context) error {
	pairs := slices.Clone(a.cfg.Serves)
	slices.SortFunc(pairs, func(x, y api.Pair) int {
		return cmp.Or(cmp.Compare(x.Product, y.Product), cmp.Compare(x.Environment, y.Environment))
	})
	rep := api.StatusReport{Services: []api.ServiceStatus{}}
	bctx, cancel := context.WithTimeout(ctx, 2*a.heartbeat)
	defer cancel()
	for _, p := range pairs {
		svcs, err := a.local.units(p)
		if err != nil {
			a.log.Error("cannot list the services", "product", p.Product, "environment", p.Environment, "error", err)
			continue
		}
		for _, s := range svcs {
			rep.Services = append(rep.Services, a.serviceStatus(bctx, p, s.service, s.slot))
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}
	}
	pctx, pcancel := context.WithTimeout(ctx, callTimeout)
	defer pcancel()
	return a.c.Do(pctx, "POST", "/api/v1/agent/status", rep, nil)
}

// serviceStatus asks the module of a service about it, with what was
// released last as the request, within the time left of ctx.
func (a *Agent) serviceStatus(ctx context.Context, p api.Pair, service, slot string) api.ServiceStatus {
	x := api.ServiceStatus{
		Product: p.Product, Environment: p.Environment, Service: service, Slot: slot, At: time.Now().UTC(),
		Status: module.StatusResponse{Instances: []module.Instance{}},
	}
	f, err := a.local.readService(p, service, slot)
	if err == nil && f == nil {
		err = errors.New("the file is gone")
	}
	if err != nil {
		x.StatusError = fmt.Sprintf("the service file: %v", err)
		return x
	}
	x.Module, x.Released = f.Module, f.Released
	if ctx.Err() != nil {
		x.StatusError = errNotAsked
		return x
	}
	resp, err := a.askStatus(ctx, p, service, slot, f)
	switch {
	case errors.Is(err, errOutOfTime):
		x.StatusError = errNotAsked
	case err != nil && ctx.Err() != nil:
		x.StatusError = "no answer: the status report ran out of time"
	case err != nil:
		x.StatusError = err.Error()
	default:
		x.Status = *resp
		if resp.Error != nil {
			x.StatusError = resp.Error.Message
		}
	}
	return x
}

// askStatus asks the module of the service, with the time left of ctx.
func (a *Agent) askStatus(ctx context.Context, p api.Pair, service, slot string, f *serviceFile) (*module.StatusResponse, error) {
	info, err := a.loadModule(ctx, f.Module)
	if err != nil {
		return nil, err
	}
	req, err := a.request(p, service, slot, f.Released)
	if err != nil {
		return nil, err
	}
	deadline, _ := ctx.Deadline()
	left := time.Until(deadline)
	if left <= 0 {
		return nil, errOutOfTime
	}
	return modules.Status(ctx, info, req, modules.Call{Timeout: left})
}
