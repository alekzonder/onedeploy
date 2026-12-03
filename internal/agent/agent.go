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
	"slices"
	"time"

	"github.com/alekzonder/onedeploy/pkg/module"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/client"
	"github.com/alekzonder/onedeploy/internal/modules"
	"github.com/alekzonder/onedeploy/internal/version"
)

// callTimeout bounds every call to the master but the poll, whose bound is
// its wait plus callTimeout: a master that vanished without closing the
// connection is noticed.
const callTimeout = 30 * time.Second

// errNotAsked is the status error of a service the periodic report had no
// time left for.
const errNotAsked = "not asked: the status report ran out of time"

// Agent is one agent. Run it once.
type Agent struct {
	cfg   *Config
	c     *client.Client
	log   *slog.Logger
	local local

	// backoffMin and backoffMax bound the wait before a hello or a call is
	// tried again; the wait doubles from the one to the other.
	backoffMin, backoffMax time.Duration
	// logFlush is how often the log of a task is sent.
	logFlush time.Duration
	// stopWait is how long the agent, told to stop, tries to send the log
	// and the result of the task it was running.
	stopWait time.Duration

	heartbeat  time.Duration // from the master's answer to the hello
	nextStatus time.Time     // when the next status report is due
}

// New returns an agent of the configuration that talks to the master
// through c.
func New(cfg *Config, c *client.Client, log *slog.Logger) *Agent {
	return &Agent{
		cfg: cfg, c: c, log: log, local: local{root: cfg.Paths.State},
		backoffMin: time.Second, backoffMax: 30 * time.Second,
		logFlush: time.Second, stopWait: 2 * time.Second,
	}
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
	if err := a.local.recoverTasks(); err != nil {
		return fmt.Errorf("the tasks of the state directory: %w", err)
	}
	for a.helloRetrying(ctx) {
		a.session(ctx)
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

// helloRetrying says hello until the master accepts it; false when ctx ended.
func (a *Agent) helloRetrying(ctx context.Context) bool {
	for n := 0; ctx.Err() == nil; n++ {
		err := a.hello(ctx)
		if err == nil {
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		d := a.backoff(n)
		a.log.Warn("the hello failed; trying again", "master", a.cfg.Master, "error", err, "in", d)
		if !sleep(ctx, d) {
			return false
		}
	}
	return false
}

func (a *Agent) hello(ctx context.Context) error {
	h := api.Hello{
		Name: a.cfg.Name, Version: version.String(), Serves: a.cfg.Serves, Labels: a.cfg.Labels,
		Modules: a.modules(ctx),
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	var res api.HelloResult
	if err := a.c.Do(ctx, "POST", "/api/v1/agent/hello", h, &res); err != nil {
		return err
	}
	hb, err := time.ParseDuration(res.Heartbeat)
	if err != nil || hb <= 0 {
		return fmt.Errorf("the master answered the hello with heartbeat %q, not a positive duration", res.Heartbeat)
	}
	a.heartbeat = hb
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

// needsHello reports whether a failed call means the master must hear a
// hello first: it asked for one, or the connection was lost.
func needsHello(err error) bool {
	var ce *client.Error
	return !errors.As(err, &ce) || ce.Status == 401 || ce.Status == 409
}

// session runs steps until ctx ends or a hello is needed. Other failures
// are tried again after a growing wait.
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
		case needsHello(err):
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
// and polls for a task and runs it. A result that cannot be delivered now
// is kept and tried again before the next poll; it does not stop the poll.
func (a *Agent) step(ctx context.Context) error {
	if err := a.deliverResults(ctx); err != nil {
		if ctx.Err() != nil || needsHello(err) {
			return err
		}
		a.log.Warn("a result could not be delivered; it is kept and sent again before the next poll", "error", err)
	}
	if !time.Now().Before(a.nextStatus) {
		a.nextStatus = time.Now().Add(a.cfg.StatusInterval)
		if err := a.reportStatus(ctx); err != nil {
			return err
		}
	}
	t, err := a.poll(ctx)
	if err != nil || t == nil {
		return err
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
	return &t, nil
}

// runTask runs one task: the marker is written first, the result is stored
// before the marker goes. When the agent is told to stop meanwhile, the
// result is delivered if the master answers within stopWait, else at the
// next start.
func (a *Agent) runTask(ctx context.Context, t api.Task) {
	log := a.log.With("task", t.ID, "kind", t.Kind, "service", t.Product+"/"+t.Environment+"/"+t.Service)
	if a.local.hasResult(t.ID) {
		log.Warn("the task was carried out already; its stored result is delivered instead")
		return
	}
	if err := a.local.markRunning(t.ID); err != nil {
		log.Error("cannot record the task; it is refused", "error", err)
		res := api.TaskResult{Error: cutError("cannot record the task on this host: " + err.Error())}
		if err := a.deliver(ctx, t.ID, res); err != nil {
			log.Error("the result of the refused task could not be delivered", "error", err)
		}
		return
	}
	log.Info("task started")
	buf := newLogBuffer()
	stop := a.streamLog(ctx, t.ID, buf)
	res := a.execute(ctx, t, buf)
	stop()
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
		log.Error("cannot store the result; sending it at once", "error", err)
		if err := a.deliver(dctx, t.ID, res); err != nil {
			log.Error("the result of the task is lost", "error", err)
		}
		return
	}
	if ctx.Err() != nil {
		if err := a.deliverResults(dctx); err != nil {
			log.Warn("the result will be delivered at the next start", "error", err)
		}
	}
}

// deliverResults sends every stored result, oldest task first; a result
// is deleted once the master took it, or said it does not know the task. A
// result the master refuses for good is moved aside to tasks/<id>.refused.
// It stops at the first result that cannot be delivered now.
func (a *Agent) deliverResults(ctx context.Context) error {
	ids, err := a.local.taskFiles(".json")
	if err != nil {
		return err
	}
	for _, id := range ids {
		res, err := a.local.readResult(id)
		if err != nil {
			a.log.Error("an unreadable result is dropped", "task", id, "error", err)
			_ = removeIfThere(a.local.resultPath(id))
			continue
		}
		err = a.deliver(ctx, id, res)
		if refusedForGood(err) {
			a.log.Error("the master refused the result for good; it is kept as tasks/<id>.refused", "task", id, "error", err)
			if err := a.local.refuse(id); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if err := removeIfThere(a.local.resultPath(id)); err != nil {
			return err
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
// that has a <service>.json, in name order, and sends the report. The whole
// report takes at most two heartbeats, so that the agent is not silent for
// too long: a service not asked in time is reported with errNotAsked.
func (a *Agent) reportStatus(ctx context.Context) error {
	pairs := slices.Clone(a.cfg.Serves)
	slices.SortFunc(pairs, func(x, y api.Pair) int {
		return cmp.Or(cmp.Compare(x.Product, y.Product), cmp.Compare(x.Environment, y.Environment))
	})
	rep := api.StatusReport{Services: []api.ServiceStatus{}}
	bctx, cancel := context.WithTimeout(ctx, 2*a.heartbeat)
	defer cancel()
	for _, p := range pairs {
		svcs, err := a.local.services(p)
		if err != nil {
			a.log.Error("cannot list the services", "product", p.Product, "environment", p.Environment, "error", err)
			continue
		}
		for _, s := range svcs {
			rep.Services = append(rep.Services, a.serviceStatus(bctx, p, s))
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
func (a *Agent) serviceStatus(ctx context.Context, p api.Pair, service string) api.ServiceStatus {
	x := api.ServiceStatus{
		Product: p.Product, Environment: p.Environment, Service: service, At: time.Now().UTC(),
		Status: module.StatusResponse{Instances: []module.Instance{}},
	}
	f, err := a.local.readService(p, service)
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
	resp, err := a.askStatus(ctx, p, service, f)
	switch {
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
func (a *Agent) askStatus(ctx context.Context, p api.Pair, service string, f *serviceFile) (*module.StatusResponse, error) {
	info, err := a.loadModule(ctx, f.Module)
	if err != nil {
		return nil, err
	}
	req, err := a.request(p, service, f.Released)
	if err != nil {
		return nil, err
	}
	deadline, _ := ctx.Deadline()
	return modules.Status(ctx, info, req, modules.Call{Timeout: time.Until(deadline)})
}
