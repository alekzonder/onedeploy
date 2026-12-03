package tasks

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/store"
)

const timeout = 3 * time.Second

var t0 = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// setup opens a store with the agent web1 seen at t0 and a queue whose
// clock stands at t0.
func setup(t *testing.T) (*Queue, *store.Store, *fakeClock) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "onedeploy.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.UpsertAgent(api.Hello{Name: "web1", Version: "1"}, t0); err != nil {
		t.Fatal(err)
	}
	clock := &fakeClock{t: t0}
	q := New(st, timeout, clock.Now)
	q.SetTick(5 * time.Millisecond)
	return q, st, clock
}

var task = api.Task{Kind: "check", Product: "crafter", Environment: "testing", Service: "dev", TimeoutMS: 1000}

type outcome struct {
	res api.TaskResult
	err error
}

func runAsync(q *Queue, agent string, t api.Task, onLog func([]api.LogLine)) chan outcome {
	done := make(chan outcome, 1)
	go func() {
		res, err := q.Run(context.Background(), agent, t, onLog)
		done <- outcome{res, err}
	}()
	return done
}

func await(t *testing.T, done chan outcome) outcome {
	t.Helper()
	select {
	case o := <-done:
		return o
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
		return outcome{}
	}
}

// take is the agent's poll; it fails the test when no task comes.
func take(t *testing.T, q *Queue, agent string) *api.Task {
	t.Helper()
	got, err := q.Next(context.Background(), agent, 2*time.Second)
	if err != nil || got == nil {
		t.Fatalf("Next: %+v %v", got, err)
	}
	return got
}

func TestRunFailsForOfflineAgent(t *testing.T) {
	q, st, clock := setup(t)
	if err := st.UpsertAgent(api.Hello{Name: "off", Version: "1"}, t0); err != nil {
		t.Fatal(err)
	}
	if err := st.SetAgentDisabled("off", true); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Run(context.Background(), "ghost", task, nil); err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Errorf("unknown agent: %v", err)
	}
	if _, err := q.Run(context.Background(), "off", task, nil); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Errorf("disabled agent: %v", err)
	}
	clock.Advance(timeout + time.Second)
	if _, err := q.Run(context.Background(), "web1", task, nil); err == nil || !strings.Contains(err.Error(), "web1 is offline") {
		t.Errorf("offline agent: %v", err)
	}
	for _, a := range []string{"ghost", "off", "web1"} {
		if got, err := st.NextTask(a); err != nil || got != nil {
			t.Errorf("agent %s can still get a task: %+v %v", a, got, err)
		}
	}
}

func TestRunFailsWhenAgentGoesOffline(t *testing.T) {
	q, st, clock := setup(t)
	done := runAsync(q, "web1", task, nil)
	got := take(t, q, "web1")
	clock.Advance(timeout + time.Second)
	o := await(t, done)
	if o.err == nil || o.err.Error() != "agent web1 went offline" {
		t.Fatalf("Run: %+v %v", o.res, o.err)
	}
	res, status, err := st.TaskResult(got.ID)
	if err != nil || status != store.TaskFailed || res.Error != "agent web1 went offline" {
		t.Fatalf("stored: %+v %q %v", res, status, err)
	}
	if err := q.Finish(got.ID, api.TaskResult{OK: true}); err != nil {
		t.Fatalf("a late result: %v", err)
	}
	if res, status, _ := st.TaskResult(got.ID); status != store.TaskFailed || res.OK {
		t.Fatalf("a late result changed the task: %+v %q", res, status)
	}
}

// TestRunEndsWithTheContext: a task of no deployment is failed on any end
// of the context; a task of a deployment only on a deadline, not when the
// context is merely cancelled (the master is stopping).
func TestRunEndsWithTheContext(t *testing.T) {
	for _, c := range []struct {
		name       string
		deployment int64
		deadline   bool
		want       error
		status     string
	}{
		{"check, cancelled", 0, false, context.Canceled, store.TaskFailed},
		{"check, deadline", 0, true, context.DeadlineExceeded, store.TaskFailed},
		{"deployment, cancelled", 7, false, context.Canceled, store.TaskSent},
		{"deployment, deadline", 7, true, context.DeadlineExceeded, store.TaskFailed},
	} {
		t.Run(c.name, func(t *testing.T) {
			q, st, _ := setup(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if c.deadline {
				ctx, cancel = context.WithTimeout(context.Background(), 100*time.Millisecond)
				defer cancel()
			}
			tk := task
			tk.DeploymentID = c.deployment
			done := make(chan error, 1)
			go func() {
				_, err := q.Run(ctx, "web1", tk, nil)
				done <- err
			}()
			got := take(t, q, "web1")
			if !c.deadline {
				cancel()
			}
			select {
			case err := <-done:
				if !errors.Is(err, c.want) {
					t.Fatalf("Run: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("Run did not return")
			}
			if _, status, _ := st.TaskResult(got.ID); status != c.status {
				t.Fatalf("status %q, want %q", status, c.status)
			}
		})
	}
}

// TestDeploymentTaskIsFailedWhenTheAgentIsUnusable: the rows of the rule
// that fail a task of a deployment.
func TestDeploymentTaskIsFailedWhenTheAgentIsUnusable(t *testing.T) {
	q, st, clock := setup(t)
	dt := task
	dt.DeploymentID = 7
	done := runAsync(q, "web1", dt, nil)
	got := take(t, q, "web1")
	clock.Advance(timeout + time.Second)
	if o := await(t, done); o.err == nil || o.err.Error() != "agent web1 went offline" {
		t.Fatalf("went offline: %+v %v", o.res, o.err)
	}
	if _, status, _ := st.TaskResult(got.ID); status != store.TaskFailed {
		t.Fatalf("went offline: status %q", status)
	}
	for _, agent := range []string{"ghost", "off"} {
		if agent == "off" {
			if err := st.UpsertAgent(api.Hello{Name: "off", Version: "1"}, clock.Now()); err != nil {
				t.Fatal(err)
			}
			if err := st.SetAgentDisabled("off", true); err != nil {
				t.Fatal(err)
			}
		}
		id, err := st.AddTask(agent, dt)
		if err != nil {
			t.Fatal(err)
		}
		// Wait answers the failure as the task's result: an error of Wait
		// is the end of its context, an unknown task or the store.
		res, err := q.Wait(context.Background(), id, nil)
		if err != nil || res.OK || res.Error != map[string]string{"ghost": "agent ghost is unknown", "off": "agent off is disabled"}[agent] {
			t.Fatalf("Wait for agent %s: %+v %v", agent, res, err)
		}
		if _, status, _ := st.TaskResult(id); status != store.TaskFailed {
			t.Fatalf("agent %s: status %q", agent, status)
		}
	}
}

// TestWaitAfterARestart: a deployment's task left by a master that stopped
// is waited for by a new queue on the same store and gets the result.
func TestWaitAfterARestart(t *testing.T) {
	q, st, clock := setup(t)
	dt := task
	dt.DeploymentID = 7
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := q.Run(ctx, "web1", dt, nil)
		done <- err
	}()
	got := take(t, q, "web1")
	cancel() // the master stops
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("Run: %v", err)
	}
	clock.Advance(10 * timeout) // the master was down longer than agent_timeout
	q2 := New(st, timeout, clock.Now)
	q2.SetTick(5 * time.Millisecond)
	waited := make(chan outcome, 1)
	go func() {
		res, err := q2.Wait(context.Background(), got.ID, nil)
		waited <- outcome{res, err}
	}()
	time.Sleep(30 * time.Millisecond) // several ticks: Wait must not fail at once
	select {
	case o := <-waited:
		t.Fatalf("Wait returned before the result: %+v %v", o.res, o.err)
	default:
	}
	if err := q2.Finish(got.ID, api.TaskResult{OK: true, ConfigHash: "h"}); err != nil {
		t.Fatal(err)
	}
	if o := await(t, waited); o.err != nil || !o.res.OK || o.res.ConfigHash != "h" {
		t.Fatalf("Wait: %+v %v", o.res, o.err)
	}
}

// TestEveryWaiterIsWoken: when one waiter's context ends with a deadline,
// the task fails and the other waiter returns that result at once.
func TestEveryWaiterIsWoken(t *testing.T) {
	q, st, _ := setup(t)
	q.SetTick(time.Hour) // the second waiter learns only by being woken
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	first := make(chan error, 1)
	go func() {
		_, err := q.Run(ctx, "web1", task, nil)
		first <- err
	}()
	got := take(t, q, "web1")
	second := make(chan outcome, 1)
	go func() {
		res, err := q.Wait(context.Background(), got.ID, nil)
		second <- outcome{res, err}
	}()
	if err := <-first; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("first: %v", err)
	}
	o := await(t, second)
	if o.err != nil || o.res.OK || !strings.Contains(o.res.Error, "deadline") {
		t.Fatalf("second: %+v %v", o.res, o.err)
	}
	if _, status, _ := st.TaskResult(got.ID); status != store.TaskFailed {
		t.Fatalf("status %q", status)
	}
}

// TestWaiterSeesAStoreSideExpiry: a task failed in the store by another
// path ends its waiter within a tick.
func TestWaiterSeesAStoreSideExpiry(t *testing.T) {
	q, st, _ := setup(t)
	done := runAsync(q, "web1", task, nil)
	take(t, q, "web1")
	if err := st.ExpireTasks("web1", "expired by hand"); err != nil {
		t.Fatal(err)
	}
	o := await(t, done)
	if o.err != nil || o.res.OK || o.res.Error != "expired by hand" {
		t.Fatalf("%+v %v", o.res, o.err)
	}
}

// TestOnlineCountsFromTheStart: after a restart no agent is offline until
// agent_timeout has passed since the queue started.
func TestOnlineCountsFromTheStart(t *testing.T) {
	_, st, clock := setup(t)
	clock.Advance(time.Hour)
	q := New(st, timeout, clock.Now)
	old := api.Agent{Name: "web1", LastSeen: t0}
	if !q.Online(old) {
		t.Fatal("an agent seen before the start is offline right after it")
	}
	clock.Advance(timeout + time.Second)
	if q.Online(old) {
		t.Fatal("an agent that never came is online agent_timeout after the start")
	}
	clock.Advance(time.Hour)
	q.Start() // Server.Run moves the start
	if !q.Online(old) {
		t.Fatal("Start did not move the start")
	}
}

// TestNextChecksTheContext: a poll whose context ended takes no task.
func TestNextChecksTheContext(t *testing.T) {
	q, st, _ := setup(t)
	id, err := st.AddTask("web1", task)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := q.Next(ctx, "web1", time.Second); err != nil || got != nil {
		t.Fatalf("%+v %v", got, err)
	}
	if row, _ := st.Task(id); row.Status != store.TaskQueued {
		t.Fatalf("status %q", row.Status)
	}
}

// TestOnLogIsSerialized: concurrent batches of one task reach onLog one at
// a time.
func TestOnLogIsSerialized(t *testing.T) {
	q, _, _ := setup(t)
	var inside, overlaps, calls atomic.Int32
	done := runAsync(q, "web1", task, func([]api.LogLine) {
		if inside.Add(1) > 1 {
			overlaps.Add(1)
		}
		time.Sleep(2 * time.Millisecond)
		inside.Add(-1)
		calls.Add(1)
	})
	got := take(t, q, "web1")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := q.Log(got.ID, 0, []api.LogLine{{Time: t0, Text: "x"}}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if err := q.Finish(got.ID, api.TaskResult{OK: true}); err != nil {
		t.Fatal(err)
	}
	await(t, done)
	if calls.Load() != 8 || overlaps.Load() != 0 {
		t.Fatalf("calls %d, overlaps %d", calls.Load(), overlaps.Load())
	}
}

func TestWaitReturnsAStoredResult(t *testing.T) {
	q, st, _ := setup(t)
	id, err := st.AddTask("web1", task)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.FinishTask(id, api.TaskResult{OK: true, ConfigHash: "abc"}); err != nil {
		t.Fatal(err)
	}
	res, err := q.Wait(context.Background(), id, nil)
	if err != nil || !res.OK || res.ConfigHash != "abc" {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := q.Wait(context.Background(), id+100, nil); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown task: %v", err)
	}
}

// TestWaitAnswersAnAgentGoneOfflineAsAResult: the task fails, and Wait
// returns that failure as the result, not as an error.
func TestWaitAnswersAnAgentGoneOfflineAsAResult(t *testing.T) {
	q, st, clock := setup(t)
	id, err := st.AddTask("web1", task)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := q.Wait(context.Background(), id, nil)
		done <- outcome{res, err}
	}()
	take(t, q, "web1")
	clock.Advance(timeout + time.Second)
	// Before or after Wait looked at the agent: either way a result.
	if o := await(t, done); o.err != nil || o.res.OK || (o.res.Error != "agent web1 went offline" && o.res.Error != "agent web1 is offline") {
		t.Fatalf("%+v %v", o.res, o.err)
	}
}

func TestWaitAttachesToAQueuedTask(t *testing.T) {
	q, st, _ := setup(t)
	id, err := st.AddTask("web1", task)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := q.Wait(context.Background(), id, nil)
		done <- outcome{res, err}
	}()
	got := take(t, q, "web1")
	if got.ID != id {
		t.Fatalf("took %d", got.ID)
	}
	if err := q.Finish(id, api.TaskResult{OK: true}); err != nil {
		t.Fatal(err)
	}
	if o := await(t, done); o.err != nil || !o.res.OK {
		t.Fatalf("%+v %v", o.res, o.err)
	}
}

func TestNextWakesOnANewTask(t *testing.T) {
	q, _, _ := setup(t)
	polled := make(chan *api.Task, 1)
	go func() {
		got, _ := q.Next(context.Background(), "web1", 5*time.Second)
		polled <- got
	}()
	time.Sleep(20 * time.Millisecond) // the poll waits
	done := runAsync(q, "web1", task, nil)
	var got *api.Task
	select {
	case got = <-polled:
	case <-time.After(2 * time.Second):
		t.Fatal("the poll was not woken")
	}
	if got == nil || got.Service != "dev" {
		t.Fatalf("%+v", got)
	}
	if err := q.Finish(got.ID, api.TaskResult{OK: true}); err != nil {
		t.Fatal(err)
	}
	await(t, done)
}

func TestLogOfADeploymentIsStoredWithoutAWaiter(t *testing.T) {
	q, st, _ := setup(t)
	depl, err := st.AddDeployment(&api.Deployment{PlanID: 1, Product: "crafter", Environment: "testing", Status: "running", By: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	dt := task
	dt.Kind = "release"
	dt.DeploymentID = depl
	id, err := st.AddTask("web1", dt)
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Log(id, 0, []api.LogLine{{Time: t0, Text: "one"}}); err != nil {
		t.Fatal(err)
	}
	var seen []api.LogLine
	var mu sync.Mutex
	done := make(chan outcome, 1)
	go func() {
		res, err := q.Wait(context.Background(), id, func(l []api.LogLine) {
			mu.Lock()
			seen = append(seen, l...)
			mu.Unlock()
		})
		done <- outcome{res, err}
	}()
	take(t, q, "web1")
	// Wait attaches in its goroutine: post until the waiter sees a line.
	deadline := time.Now().Add(2 * time.Second)
	for {
		if err := q.Log(id, 0, []api.LogLine{{Time: t0, Text: "two"}}); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		n := len(seen)
		mu.Unlock()
		if n > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := q.Finish(id, api.TaskResult{OK: true}); err != nil {
		t.Fatal(err)
	}
	await(t, done)
	rows, err := st.Log(depl, 0, 0)
	if err != nil || len(rows) < 2 || rows[0].Text != "one" || rows[0].Agent != "web1" || rows[0].Service != "dev" {
		t.Fatalf("stored log: %+v %v", rows, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) == 0 || seen[0].Text != "two" {
		t.Fatalf("onLog saw %+v", seen)
	}
}

func TestOnline(t *testing.T) {
	q, _, clock := setup(t)
	a := api.Agent{Name: "web1", LastSeen: t0}
	if !q.Online(a) {
		t.Error("just seen: offline")
	}
	clock.Advance(timeout)
	if !q.Online(a) {
		t.Error("seen agent_timeout ago: offline")
	}
	clock.Advance(time.Second)
	if q.Online(a) {
		t.Error("silent longer than agent_timeout: online")
	}
	if q.Online(api.Agent{Name: "new"}) {
		t.Error("never seen: online")
	}
	if q.Heartbeat() != time.Second {
		t.Errorf("heartbeat %s", q.Heartbeat())
	}
}

// TestAddQueuesWithoutWaiting: Add returns the id of a queued task at once
// and wakes a poller; Wait then gets the result. An unusable agent gets
// nothing.
func TestAddQueuesWithoutWaiting(t *testing.T) {
	q, st, _ := setup(t)
	polled := make(chan *api.Task, 1)
	go func() {
		got, _ := q.Next(context.Background(), "web1", 2*time.Second)
		polled <- got
	}()
	dt := task
	dt.DeploymentID = 7
	id, err := q.Add("web1", dt)
	if err != nil || id == 0 {
		t.Fatalf("Add: %d %v", id, err)
	}
	if got := <-polled; got == nil || got.ID != id {
		t.Fatalf("polled %+v", got)
	}
	if err := q.Finish(id, api.TaskResult{OK: true, ConfigHash: "h"}); err != nil {
		t.Fatal(err)
	}
	if res, err := q.Wait(context.Background(), id, nil); err != nil || res.ConfigHash != "h" {
		t.Fatalf("Wait: %+v %v", res, err)
	}
	if _, err := q.Add("ghost", task); err == nil || err.Error() != "agent ghost is unknown" {
		t.Errorf("unknown agent: %v", err)
	}
	if err := st.SetAgentDisabled("web1", true); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Add("web1", task); err == nil || err.Error() != "agent web1 is disabled" {
		t.Errorf("disabled agent: %v", err)
	}
	if got, _ := st.NextTask("web1"); got != nil {
		t.Errorf("a task was queued for a disabled agent: %+v", got)
	}
}

// TestTaskFailsWhenItsAgentIsDisabled: a task waiting for an agent that an
// operator disables fails like one whose agent went offline.
func TestTaskFailsWhenItsAgentIsDisabled(t *testing.T) {
	q, st, _ := setup(t)
	done := runAsync(q, "web1", task, nil)
	got := take(t, q, "web1")
	if err := st.SetAgentDisabled("web1", true); err != nil {
		t.Fatal(err)
	}
	o := await(t, done)
	if o.err == nil || o.err.Error() != "agent web1 is disabled" {
		t.Fatalf("Run: %+v %v", o.res, o.err)
	}
	res, status, err := st.TaskResult(got.ID)
	if err != nil || status != store.TaskFailed || res.Error != "agent web1 is disabled" {
		t.Fatalf("stored: %+v %q %v", res, status, err)
	}
}
