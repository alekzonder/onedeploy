// Package tasks is the queue of the tasks the master hands to agents. The
// store keeps the tasks; the queue keeps, in memory, who waits for which
// task and which agent waits for a task, and wakes them.
package tasks

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/store"
)

// DefaultTick is how often a waiting Run or Wait checks that its agent is
// still online and that its task was not ended by another path.
const DefaultTick = time.Second

// Queue hands tasks to agents and their results to the callers that wait
// for them.
type Queue struct {
	st      *store.Store
	timeout time.Duration
	now     func() time.Time
	tick    time.Duration

	mu       sync.Mutex
	started  time.Time                  // no LastSeen counts as older than this
	waiters  map[int64][]*waiter        // by task id
	pollers  map[string][]chan struct{} // by agent name; closed when a task is queued
	logLocks map[int64]*logLock         // by task id: one batch at a time
}

type waiter struct {
	onLog  func([]api.LogLine)
	result chan api.TaskResult // buffered, 1
}

type logLock struct {
	mu   sync.Mutex
	refs int
}

// New returns a queue over the store. An agent is online when it was seen
// within agentTimeout of now(); the queue starts now().
func New(st *store.Store, agentTimeout time.Duration, now func() time.Time) *Queue {
	return &Queue{
		st: st, timeout: agentTimeout, now: now, tick: DefaultTick, started: now(),
		waiters: map[int64][]*waiter{}, pollers: map[string][]chan struct{}{}, logLocks: map[int64]*logLock{},
	}
}

// SetTick sets how often a waiting Run or Wait checks its agent and its
// task; tests make it short. Call it before the queue is used.
func (q *Queue) SetTick(d time.Duration) { q.tick = d }

// Start marks the moment the queue starts serving (Server.Run calls it): no
// agent counts as offline until agent_timeout has passed since then, so
// that a restart of the master does not make every agent offline.
func (q *Queue) Start() {
	q.mu.Lock()
	q.started = q.now()
	q.mu.Unlock()
}

// Now is the queue's clock.
func (q *Queue) Now() time.Time { return q.now() }

// Heartbeat is how often an agent must contact the master to stay online:
// a third of agent_timeout. It also caps the wait of a poll.
func (q *Queue) Heartbeat() time.Duration { return q.timeout / 3 }

// Online reports whether the agent was seen within agent_timeout. A
// LastSeen before the queue started counts as the start. An agent never
// seen is offline.
func (q *Queue) Online(a api.Agent) bool {
	if a.LastSeen.IsZero() {
		return false
	}
	q.mu.Lock()
	seen := a.LastSeen
	if seen.Before(q.started) {
		seen = q.started
	}
	q.mu.Unlock()
	return q.now().Sub(seen) <= q.timeout
}

// Seen records that the agent contacted the master now, in the session.
// An unknown agent is store.ErrNotFound, a session that is not the agent's
// current one store.ErrStaleSession.
func (q *Queue) Seen(agent, session string) error { return q.st.TouchSession(agent, session, q.now()) }

// usable says why the agent cannot take a task now; "" when it can.
func (q *Queue) usable(agent string) (string, error) {
	a, err := q.st.Agent(agent)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Sprintf("agent %s is unknown", agent), nil
	}
	if err != nil {
		return "", err
	}
	if a.Disabled {
		return fmt.Sprintf("agent %s is disabled", agent), nil
	}
	if !q.Online(*a) {
		return fmt.Sprintf("agent %s is offline", agent), nil
	}
	return "", nil
}

// Run queues a task for an agent and waits for its result. onLog, when not
// nil, receives the task's log lines as they arrive, from one goroutine at
// a time, in the order they were taken.
//
// When the agent is unknown, disabled or offline, Run returns an error and
// queues nothing. When the agent goes offline or is disabled while the
// task waits, the task is marked failed and Run returns an error. When ctx
// ends, Run returns an error wrapping ctx.Err(); the task is marked
// failed, except a task of a deployment whose ctx was merely cancelled
// (the master is stopping): it is left as it is, so that a restarted
// master can Wait for it. A deadline fails every task. When the task ends
// by another path (another waiter failed it, the store expired it), Run
// returns that result.
func (q *Queue) Run(ctx context.Context, agent string, t api.Task, onLog func([]api.LogLine)) (api.TaskResult, error) {
	w := &waiter{onLog: onLog, result: make(chan api.TaskResult, 1)}
	id, err := q.add(agent, t, w)
	if err != nil {
		return api.TaskResult{}, err
	}
	defer q.detach(id, w)
	return q.await(ctx, id, agent, t.DeploymentID, w)
}

// Add queues a task for an agent without waiting for it and returns its
// id; Wait gets its result. When the agent is unknown, disabled or
// offline, Add returns an error and queues nothing. The lines the agent
// sends before a Wait attaches reach no onLog; those of a task of a
// deployment are stored all the same (see Log).
func (q *Queue) Add(agent string, t api.Task) (int64, error) {
	return q.add(agent, t, nil)
}

// add checks the agent, queues the task, attaches w (when not nil) and
// wakes the agent's pollers.
func (q *Queue) add(agent string, t api.Task, w *waiter) (int64, error) {
	why, err := q.usable(agent)
	if err != nil {
		return 0, err
	}
	if why != "" {
		return 0, errors.New(why)
	}
	// The waiter is attached before an agent can post a log line of the
	// task: Log takes the same lock.
	q.mu.Lock()
	defer q.mu.Unlock()
	id, err := q.st.AddTask(agent, t)
	if err != nil {
		return 0, err
	}
	if w != nil {
		q.waiters[id] = append(q.waiters[id], w)
	}
	q.wakePollersLocked(agent)
	return id, nil
}

// Wait waits for the result of a task queued earlier, for example before
// the master restarted. A result already stored is returned at once. When
// the agent is unknown, disabled or offline now, or goes offline or is
// disabled while the task waits, the task is marked failed and Wait returns
// that failure as the task's result. An error of Wait is the end of ctx (as
// for Run), an unknown task (store.ErrNotFound) or an error of the store.
func (q *Queue) Wait(ctx context.Context, taskID int64, onLog func([]api.LogLine)) (api.TaskResult, error) {
	res, err := q.wait(ctx, taskID, onLog)
	var tf *taskFailed
	if errors.As(err, &tf) {
		return api.TaskResult{OK: false, Error: tf.reason}, nil
	}
	return res, err
}

func (q *Queue) wait(ctx context.Context, taskID int64, onLog func([]api.LogLine)) (api.TaskResult, error) {
	w := &waiter{onLog: onLog, result: make(chan api.TaskResult, 1)}
	q.attach(taskID, w)
	defer q.detach(taskID, w)
	row, err := q.st.Task(taskID)
	if err != nil {
		return api.TaskResult{}, err
	}
	if res, _, err := q.st.TaskResult(taskID); err != nil || res != nil {
		return deref(res), err
	}
	why, err := q.usable(row.Agent)
	if err != nil {
		return api.TaskResult{}, err
	}
	if why != "" {
		return q.fail(taskID, why, nil)
	}
	return q.await(ctx, taskID, row.Agent, row.Task.DeploymentID, w)
}

func deref(r *api.TaskResult) api.TaskResult {
	if r == nil {
		return api.TaskResult{}
	}
	return *r
}

// await waits for the result of a task the waiter is attached to.
func (q *Queue) await(ctx context.Context, id int64, agent string, deploymentID int64, w *waiter) (api.TaskResult, error) {
	ticker := time.NewTicker(q.tick)
	defer ticker.Stop()
	for {
		select {
		case r := <-w.result:
			return r, nil
		case <-ctx.Done():
			return q.contextEnded(ctx, id, deploymentID)
		case <-ticker.C:
			if res, done, err := q.check(id, agent); done || err != nil {
				return res, err
			}
		}
	}
}

// contextEnded applies the rule for the end of a waiter's context.
func (q *Queue) contextEnded(ctx context.Context, id, deploymentID int64) (api.TaskResult, error) {
	cause := fmt.Errorf("task %d: %w", id, ctx.Err())
	if deploymentID != 0 && errors.Is(ctx.Err(), context.Canceled) {
		return api.TaskResult{}, cause // left for a restarted master
	}
	return q.fail(id, "the master stopped waiting for the task: "+ctx.Err().Error(), cause)
}

// check is the tick of a waiter: a result stored by another path ends the
// wait with it; an agent removed, disabled or gone offline fails the task.
func (q *Queue) check(id int64, agent string) (api.TaskResult, bool, error) {
	res, _, err := q.st.TaskResult(id)
	if err != nil {
		return api.TaskResult{}, true, err
	}
	if res != nil {
		return *res, true, nil
	}
	a, err := q.st.Agent(agent)
	if errors.Is(err, store.ErrNotFound) {
		r, err := q.fail(id, fmt.Sprintf("agent %s was removed", agent), nil)
		return r, true, err
	}
	if err != nil {
		return api.TaskResult{}, true, err
	}
	if a.Disabled {
		r, err := q.fail(id, fmt.Sprintf("agent %s is disabled", agent), nil)
		return r, true, err
	}
	if !q.Online(*a) {
		r, err := q.fail(id, fmt.Sprintf("agent %s went offline", agent), nil)
		return r, true, err
	}
	return api.TaskResult{}, false, nil
}

// taskFailed is the error of a task the queue failed for a reason of the
// agent (unknown, disabled, offline): Run returns it as an error, Wait as
// the task's result.
type taskFailed struct{ reason string }

func (e *taskFailed) Error() string { return e.reason }

// fail ends the task as failed with the reason and returns failure (a
// *taskFailed of the reason when failure is nil). When the task had already
// ended, its stored result is returned instead, without an error.
func (q *Queue) fail(id int64, reason string, failure error) (api.TaskResult, error) {
	first, err := q.complete(id, api.TaskResult{OK: false, Error: reason}, false)
	if err != nil {
		return api.TaskResult{}, err
	}
	if !first {
		res, _, err := q.st.TaskResult(id)
		return deref(res), err
	}
	if failure == nil {
		failure = &taskFailed{reason: reason}
	}
	return api.TaskResult{}, failure
}

// complete is the one way a task ends in the queue: it stores the result
// and, when this write came first, hands it to every waiter of the task.
func (q *Queue) complete(id int64, r api.TaskResult, confirmed bool) (bool, error) {
	finish := q.st.FinishTask
	if !confirmed {
		finish = q.st.FailTask
	}
	first, err := finish(id, r)
	if err != nil || !first {
		return false, err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, w := range q.waiters[id] {
		select {
		case w.result <- r:
		default:
		}
	}
	return true, nil
}

func (q *Queue) attach(id int64, w *waiter) {
	q.mu.Lock()
	q.waiters[id] = append(q.waiters[id], w)
	q.mu.Unlock()
}

func (q *Queue) detach(id int64, w *waiter) {
	q.mu.Lock()
	defer q.mu.Unlock()
	ws := q.waiters[id]
	for i, x := range ws {
		if x == w {
			ws = append(ws[:i:i], ws[i+1:]...)
			break
		}
	}
	if len(ws) == 0 {
		delete(q.waiters, id)
	} else {
		q.waiters[id] = ws
	}
}

func (q *Queue) wakePollersLocked(agent string) {
	for _, ch := range q.pollers[agent] {
		close(ch)
	}
	delete(q.pollers, agent)
}

// Next is the agent's long poll: it returns the agent's oldest queued task,
// marked sent, or waits up to wait for one to be queued. It returns nil,
// nil when none came, also when ctx ends; a poll whose ctx has ended takes
// no task.
//
// A task is sent once: a task marked sent that never reached the agent (the
// answer was lost, the agent restarted) is not sent again, also not after
// the agent's next hello; it ends by the timeout of its waiter (the step's
// timeout) or when the agent goes offline.
func (q *Queue) Next(ctx context.Context, agent string, wait time.Duration) (*api.Task, error) {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		if ctx.Err() != nil {
			return nil, nil
		}
		// The poller is registered before the store is asked, so that a
		// task queued in between wakes it.
		ch := make(chan struct{})
		q.mu.Lock()
		q.pollers[agent] = append(q.pollers[agent], ch)
		q.mu.Unlock()
		t, err := q.st.NextTask(agent)
		if err != nil || t != nil {
			q.dropPoller(agent, ch)
			return t, err
		}
		select {
		case <-ch:
		case <-timer.C:
			q.dropPoller(agent, ch)
			return nil, nil
		case <-ctx.Done():
			q.dropPoller(agent, ch)
			return nil, nil
		}
	}
}

func (q *Queue) dropPoller(agent string, ch chan struct{}) {
	q.mu.Lock()
	defer q.mu.Unlock()
	chs := q.pollers[agent]
	for i, x := range chs {
		if x == ch {
			chs = append(chs[:i:i], chs[i+1:]...)
			break
		}
	}
	if len(chs) == 0 {
		delete(q.pollers, agent)
	} else {
		q.pollers[agent] = chs
	}
}

// lockLog takes the log lock of a task and returns its release.
func (q *Queue) lockLog(id int64) func() {
	q.mu.Lock()
	l := q.logLocks[id]
	if l == nil {
		l = &logLock{}
		q.logLocks[id] = l
	}
	l.refs++
	q.mu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		q.mu.Lock()
		if l.refs--; l.refs == 0 {
			delete(q.logLocks, id)
		}
		q.mu.Unlock()
	}
}

// Log takes a batch of log lines of a task, whose first line has the
// number first within the task (see store.AppendTaskLog: lines the master
// has are ignored). The new lines of a task of a deployment are appended
// to the deployment's log in the store, with the agent and service of the
// task, whether anybody waits or not; then they are handed to the waiters'
// onLog. The batches of one task are handled one at a time, so onLog sees
// them in the order they were stored. An empty batch does nothing. A task
// that has ended is store.ErrTaskEnded, an unknown one store.ErrNotFound.
func (q *Queue) Log(taskID int64, first int, lines []api.LogLine) error {
	if len(lines) == 0 {
		return nil
	}
	unlock := q.lockLog(taskID)
	defer unlock()
	fresh, err := q.st.AppendTaskLog(taskID, first, lines)
	if err != nil || len(fresh) == 0 {
		return err
	}
	q.mu.Lock()
	var calls []func([]api.LogLine)
	for _, w := range q.waiters[taskID] {
		if w.onLog != nil {
			calls = append(calls, w.onLog)
		}
	}
	q.mu.Unlock()
	for _, f := range calls {
		f(fresh)
	}
	return nil
}

// Finish stores the result of a task and wakes all its waiters. A second
// delivery, or a result of a task already ended, changes nothing and is not
// an error. An unknown task is store.ErrNotFound.
func (q *Queue) Finish(taskID int64, r api.TaskResult) error {
	_, err := q.complete(taskID, r, true)
	return err
}
