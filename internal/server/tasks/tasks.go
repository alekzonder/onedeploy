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
// still online.
const DefaultTick = time.Second

// Queue hands tasks to agents and their results to the callers that wait
// for them.
type Queue struct {
	st      *store.Store
	timeout time.Duration
	now     func() time.Time
	tick    time.Duration

	mu      sync.Mutex
	waiters map[int64][]*waiter        // by task id
	pollers map[string][]chan struct{} // by agent name; closed when a task is queued
}

type waiter struct {
	onLog  func([]api.LogLine)
	result chan api.TaskResult // buffered, 1
}

// New returns a queue over the store. An agent is online when it was seen
// within agentTimeout of now().
func New(st *store.Store, agentTimeout time.Duration, now func() time.Time) *Queue {
	return &Queue{
		st: st, timeout: agentTimeout, now: now, tick: DefaultTick,
		waiters: map[int64][]*waiter{}, pollers: map[string][]chan struct{}{},
	}
}

// SetTick sets how often a waiting Run or Wait checks that the agent is
// online; tests make it short. Call it before the queue is used.
func (q *Queue) SetTick(d time.Duration) { q.tick = d }

// Now is the queue's clock.
func (q *Queue) Now() time.Time { return q.now() }

// Heartbeat is how often an agent must contact the master to stay online:
// a third of agent_timeout. It also caps the wait of a poll.
func (q *Queue) Heartbeat() time.Duration { return q.timeout / 3 }

// Online reports whether the agent was seen within agent_timeout.
func (q *Queue) Online(a api.Agent) bool {
	return !a.LastSeen.IsZero() && q.now().Sub(a.LastSeen) <= q.timeout
}

// Seen records that the agent contacted the master now. An unknown agent is
// store.ErrNotFound.
func (q *Queue) Seen(agent string) error { return q.st.TouchAgent(agent, q.now()) }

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
// nil, receives the task's log lines as they arrive. It returns an error,
// and no task is queued, when the agent is unknown, disabled or offline; it
// returns an error, and the task is marked failed, when the agent goes
// offline while the task waits or ctx ends.
func (q *Queue) Run(ctx context.Context, agent string, t api.Task, onLog func([]api.LogLine)) (api.TaskResult, error) {
	why, err := q.usable(agent)
	if err != nil {
		return api.TaskResult{}, err
	}
	if why != "" {
		return api.TaskResult{}, errors.New(why)
	}
	w := &waiter{onLog: onLog, result: make(chan api.TaskResult, 1)}
	// The waiter is attached before an agent can post a log line of the
	// task: Log takes the same lock.
	q.mu.Lock()
	id, err := q.st.AddTask(agent, t)
	if err != nil {
		q.mu.Unlock()
		return api.TaskResult{}, err
	}
	q.waiters[id] = append(q.waiters[id], w)
	q.wakePollersLocked(agent)
	q.mu.Unlock()
	defer q.detach(id, w)
	return q.await(ctx, id, agent, w)
}

// Wait waits for the result of a task queued earlier, for example before
// the master restarted. A result already stored is returned at once.
// Otherwise it fails like Run: the agent is unknown, disabled or offline
// now, goes offline, or ctx ends; the task is then marked failed. An
// unknown task is store.ErrNotFound.
func (q *Queue) Wait(ctx context.Context, taskID int64, onLog func([]api.LogLine)) (api.TaskResult, error) {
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
		return q.fail(taskID, why)
	}
	return q.await(ctx, taskID, row.Agent, w)
}

func deref(r *api.TaskResult) api.TaskResult {
	if r == nil {
		return api.TaskResult{}
	}
	return *r
}

// await waits for the result of a task the waiter is attached to.
func (q *Queue) await(ctx context.Context, id int64, agent string, w *waiter) (api.TaskResult, error) {
	ticker := time.NewTicker(q.tick)
	defer ticker.Stop()
	for {
		select {
		case r := <-w.result:
			return r, nil
		case <-ctx.Done():
			return q.failWith(id, "the master stopped waiting for the task: "+ctx.Err().Error(),
				fmt.Errorf("task %d: %w", id, ctx.Err()))
		case <-ticker.C:
			a, err := q.st.Agent(agent)
			if errors.Is(err, store.ErrNotFound) {
				return q.fail(id, fmt.Sprintf("agent %s was removed", agent))
			}
			if err != nil {
				return api.TaskResult{}, err
			}
			if !q.Online(*a) {
				return q.fail(id, fmt.Sprintf("agent %s went offline", agent))
			}
		}
	}
}

// fail marks the task failed with the reason and returns the reason as an
// error. When the result arrived first, that result is returned instead.
func (q *Queue) fail(id int64, reason string) (api.TaskResult, error) {
	return q.failWith(id, reason, errors.New(reason))
}

// failWith is fail returning failure as the error.
func (q *Queue) failWith(id int64, reason string, failure error) (api.TaskResult, error) {
	first, err := q.st.FinishTask(id, api.TaskResult{OK: false, Error: reason})
	if err != nil {
		return api.TaskResult{}, err
	}
	if !first {
		res, _, err := q.st.TaskResult(id)
		if err != nil {
			return api.TaskResult{}, err
		}
		return deref(res), nil
	}
	return api.TaskResult{}, failure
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
// nil when none came, also when ctx ends.
func (q *Queue) Next(ctx context.Context, agent string, wait time.Duration) (*api.Task, error) {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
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

// Log takes a batch of log lines of a task. The lines of a task of a
// deployment are appended to the deployment's log in the store, with the
// agent and service of the task, whether anybody waits or not; then they
// are handed to the waiters' onLog. An empty batch does nothing. An
// unknown task is store.ErrNotFound.
func (q *Queue) Log(taskID int64, lines []api.LogLine) error {
	if len(lines) == 0 {
		return nil
	}
	row, err := q.st.Task(taskID)
	if err != nil {
		return err
	}
	if row.Task.DeploymentID != 0 {
		if err := q.st.AppendLog(row.Task.DeploymentID, row.Agent, row.Task.Service, lines); err != nil {
			return err
		}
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
		f(lines)
	}
	return nil
}

// Finish stores the result of a task and wakes its waiters. A second
// delivery, or a result of a task already failed, changes nothing and is
// not an error. An unknown task is store.ErrNotFound.
func (q *Queue) Finish(taskID int64, r api.TaskResult) error {
	first, err := q.st.FinishTask(taskID, r)
	if err != nil || !first {
		return err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, w := range q.waiters[taskID] {
		select {
		case w.result <- r:
		default:
		}
	}
	return nil
}
