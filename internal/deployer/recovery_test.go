package deployer

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
)

func TestRecoverRemaining(t *testing.T) {
	f := newFixture(t)
	f.d.now = time.Now
	bad := create("a", "web", "1")
	k := key{"release", "a", "web", ""}
	f.run.answer(k, api.TaskResult{Error: "unhealthy"})
	ready := false
	f.d.WithRecovery(RecoveryHooks{
		Policy: func(string, string) api.RetryPolicy {
			return api.RetryPolicy{Enabled: true, Timeout: time.Minute, Intervals: []time.Duration{time.Millisecond}, NotifyAfter: time.Minute, RemindEvery: time.Hour}
		},
		Verify: func(_ context.Context, _ *api.Plan, retry bool) ([]api.Action, []api.UnitProgress, error) {
			if ready {
				return nil, nil, nil
			}
			if retry {
				f.run.answer(k, api.TaskResult{OK: true})
				ready = true
			}
			return []api.Action{bad}, nil, nil
		},
	})
	dep, err := f.d.Start(f.plan(0, create("a", "api", "1"), bad), "alice")
	if err != nil {
		t.Fatal(err)
	}
	got := f.finish(f.d, dep.ID)
	if got.Status != "applied" || got.Revision != 1 || got.Recovery.Attempt != 2 || len(got.Recovery.History) != 1 || got.Recovery.History[0].Steps[3].TaskID == 0 || len(f.run.added()) != 6 {
		t.Fatalf("%+v %+v %v", got, got.Recovery, f.run.keys())
	}
}

type retryClock struct{ elapsed atomic.Int64 }

func (c *retryClock) now() time.Time { return t0.Add(time.Duration(c.elapsed.Load())) }
func (c *retryClock) advance(d *Deployer, id int64, delta time.Duration) {
	ctrl := d.controller(id)
	ctrl.mu.Lock()
	defer ctrl.mu.Unlock()
	c.elapsed.Add(int64(delta))
	ctrl.publish(ctrl.rec)
}

func (f *fixture) waitRetry(id int64, attempt int) *api.Deployment {
	f.t.Helper()
	end := time.Now().Add(10 * time.Second)
	for time.Now().Before(end) {
		dep, err := f.st.Deployment(id)
		if err != nil {
			f.t.Fatal(err)
		}
		if dep.Recovery.Attempt == attempt && dep.Recovery.NextAttempt != nil {
			return dep
		}
		time.Sleep(time.Millisecond * 5)
	}
	f.t.Fatalf("deployment %d did not finish attempt %d", id, attempt)
	return nil
}

func retryHooks() RecoveryHooks {
	return RecoveryHooks{
		Policy: func(string, string) api.RetryPolicy {
			return api.RetryPolicy{Enabled: true, Timeout: 12 * time.Hour, Intervals: []time.Duration{30 * time.Second, time.Minute}, NotifyAfter: 5 * time.Minute, RemindEvery: time.Hour}
		},
		Verify: func(_ context.Context, p *api.Plan, _ bool) ([]api.Action, []api.UnitProgress, error) {
			return p.Actions, []api.UnitProgress{{Agent: "a", Service: "web", Status: "failed", Reason: "bad"}}, nil
		},
	}
}

func TestRecoveryPauseRestartAndExpiry(t *testing.T) {
	f := newFixture(t)
	clock := new(retryClock)
	pair := api.Pair{Product: "crafter", Environment: "testing"}
	f.d.now = clock.now
	f.d.WithRecovery(retryHooks())
	f.run.answer(key{"prepare", "a", "web", ""}, api.TaskResult{Error: "bad"})
	dep, err := f.d.Start(f.plan(0, create("a", "web", "1")), "bob")
	if err != nil {
		t.Fatal(err)
	}
	first := f.waitRetry(dep.ID, 1)
	if !first.Recovery.Deadline.Equal(t0.Add(12*time.Hour)) || !first.Recovery.NextAttempt.Equal(t0.Add(30*time.Second)) {
		t.Fatal(first.Recovery)
	}
	clock.advance(f.d, dep.ID, 10*time.Second)
	paused, set, err := f.d.Pause(pair, "alice", "wait")
	if err != nil || !set || !paused.Recovery.KeepHold {
		t.Fatal(paused, set, err)
	}
	clock.advance(f.d, dep.ID, 24*time.Hour)
	again, set, err := f.d.Pause(pair, "other", "different")
	if err != nil || set || again.Recovery.PauseBy != "alice" {
		t.Fatal(again, set, err)
	}
	f.cancel()
	f.d.Wait()
	d := f.deployer().WithRecovery(retryHooks())
	d.now = clock.now
	if err := d.Resume(); err != nil {
		t.Fatal(err)
	}
	if err := d.Unpause(again, func() {}); err != nil {
		t.Fatal(err)
	}
	es, err := f.st.EnvState(pair.Product, pair.Environment)
	if err != nil || !es.Hold || es.HoldBy != "bob" {
		t.Fatal(es, err)
	}
	if again.Recovery.NextAttempt.Sub(clock.now()) != 20*time.Second || again.Recovery.NextNotice.Sub(clock.now()) != 290*time.Second || again.Recovery.Deadline.Sub(clock.now()) != 12*time.Hour-10*time.Second {
		t.Fatal(again.Recovery)
	}
	clock.advance(d, dep.ID, 20*time.Second)
	second := f.waitRetry(dep.ID, 2)
	if !second.Recovery.History[0].Finished.Equal(t0) || second.Recovery.NextAttempt.Sub(clock.now()) != time.Minute {
		t.Fatal(second.Recovery)
	}
	f.cancel()
	d.Wait()
	clock.elapsed.Add(int64(13 * time.Hour))
	d = f.deployer().WithRecovery(retryHooks())
	d.now = clock.now
	if err := d.Resume(); err != nil {
		t.Fatal(err)
	}
	got := f.finish(d, dep.ID)
	if got.Status != "failed" || got.Revision != 0 || len(f.run.added()) != 2 || got.Recovery.NextAttempt != nil {
		t.Fatal(got, f.run.keys())
	}
}

func TestRecoveryNotifyDuringHungStep(t *testing.T) {
	f := newFixture(t)
	clock := new(retryClock)
	f.d.now = clock.now
	notices := make(chan int, 5)
	hooks := retryHooks()
	hooks.Notify = func(dep *api.Deployment, p *api.Plan) { notices <- dep.Recovery.Attempt }
	f.d.WithRecovery(hooks)
	k := key{"release", "a", "web", ""}
	f.run.answer(k, api.TaskResult{Error: "bad"})
	dep, err := f.d.Start(f.plan(0, create("a", "web", "1")), "alice")
	if err != nil {
		t.Fatal(err)
	}
	f.waitRetry(dep.ID, 1)
	f.run.awaitWaiting(t, k)
	f.run.block(k)
	clock.advance(f.d, dep.ID, 30*time.Second)
	f.run.awaitWaiting(t, k)
	for _, wait := range []time.Duration{270 * time.Second, time.Hour} {
		clock.advance(f.d, dep.ID, wait)
		select {
		case n := <-notices:
			if n != 2 {
				t.Fatal(n)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no reminder")
		}
	}
	clock.advance(f.d, dep.ID, 11*time.Hour)
	got := f.finish(f.d, dep.ID)
	if got.Status != "failed" || got.Revision != 1 || got.Steps[1].Status != "failed" || len(notices) != 0 {
		t.Fatal(got)
	}
	id := got.Steps[1].TaskID
	if first, err := f.st.FinishTask(id, api.TaskResult{OK: true}); err != nil || first {
		t.Fatal(first, err)
	}
	if f.planStatus(dep.PlanID) != "failed" {
		t.Fatal("late success")
	}
}

func TestRecoveryCrashBeforeTaskID(t *testing.T) {
	f := newFixture(t)
	d := f.startStored(f.plan(0, create("a", "web", "1")))
	request := api.Task{DeploymentID: d.ID, Kind: "prepare", Service: "web"}
	old, err := f.st.AddTask("a", request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.st.FinishTask(old, api.TaskResult{Error: "old"}); err != nil {
		t.Fatal(err)
	}
	d.Steps[0].Status = stepRunning
	d.Recovery = &api.Recovery{Attempt: 2, Checking: true, Policy: retryHooks().Policy("", ""), History: []api.Attempt{{Number: 1, Steps: []api.Step{{TaskID: old}}}}}
	if err = f.st.SaveRecovery(d, true); err != nil {
		t.Fatal(err)
	}
	d.Recovery.Checking = false
	if err = f.st.SaveRecovery(d, false); err != nil {
		t.Fatal(err)
	}
	f.d.WithRecovery(RecoveryHooks{Verify: func(context.Context, *api.Plan, bool) ([]api.Action, []api.UnitProgress, error) { return nil, nil, nil }})
	if err = f.d.Resume(); err != nil {
		t.Fatal(err)
	}
	got := f.finish(f.d, d.ID)
	if got.Status != "applied" || got.Steps[0].TaskID <= old || len(f.run.keys()) != 2 {
		t.Fatal(got)
	}
}

func TestPauseDuringIssuedTask(t *testing.T) {
	f := newFixture(t)
	h := retryHooks()
	h.Verify = func(context.Context, *api.Plan, bool) ([]api.Action, []api.UnitProgress, error) { return nil, nil, nil }
	f.d.WithRecovery(h)
	k := key{"prepare", "a", "web", ""}
	f.run.block(k)
	dep, err := f.d.StartAuto(f.plan(0, create("a", "web", "1")), "automation")
	if err != nil {
		t.Fatal(err)
	}
	f.run.awaitWaiting(t, k)
	paused, ok, err := f.d.Pause(api.Pair{Product: "crafter", Environment: "testing"}, "alice", "pause")
	if err != nil || !ok || paused.Recovery.KeepHold {
		t.Fatal(paused, ok, err)
	}
	f.run.unblock(k)
	for end := time.Now().Add(10 * time.Second); ; {
		d, err := f.st.Deployment(dep.ID)
		if err != nil {
			t.Fatal(err)
		}
		if d.Steps[0].Status == stepDone {
			break
		}
		if time.Now().After(end) {
			t.Fatal(d)
		}
		time.Sleep(time.Millisecond * 5)
	}
	if err := f.d.Unpause(paused, func() {
		if len(f.run.added()) != 1 {
			t.Error("issued another task before checking for replacement")
		}
	}); err != nil {
		t.Fatal(err)
	}
	got := f.finish(f.d, dep.ID)
	if got.Status != "applied" || len(f.run.added()) != 2 {
		t.Fatal(got)
	}
}

func TestRecoveryNoticesSurviveRestart(t *testing.T) {
	f := newFixture(t)
	clock := new(retryClock)
	hooks := retryHooks()
	notice := make(chan time.Time, 10)
	hooks.Notify = func(dep *api.Deployment, _ *api.Plan) { notice <- *dep.Recovery.LastNotified }
	f.d.now = clock.now
	f.d.WithRecovery(hooks)
	f.run.answer(key{"remove", "a", "old", ""}, api.TaskResult{Error: "bad"})
	dep, err := f.d.Start(f.plan(0, remove("a", "old", "1")), "alice")
	if err != nil {
		t.Fatal(err)
	}
	f.waitRetry(dep.ID, 1)
	clock.advance(f.d, dep.ID, 5*time.Minute)
	select {
	case <-notice:
	case <-time.After(5 * time.Second):
		t.Fatal("no warning")
	}
	f.waitRetry(dep.ID, 2)
	f.cancel()
	f.d.Wait()
	d := f.deployer().WithRecovery(hooks)
	d.now = clock.now
	if err := d.Resume(); err != nil {
		t.Fatal(err)
	}
	clock.advance(d, dep.ID, 7*time.Minute)
	f.waitRetry(dep.ID, 3)
	clock.advance(d, dep.ID, 53*time.Minute)
	select {
	case at := <-notice:
		if !at.Equal(clock.now()) {
			t.Fatal("early reminder", at)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("missing reminder")
	}
}

func TestRecoveryRestartPreflight(t *testing.T) {
	for _, blocked := range []bool{false, true} {
		t.Run(fmt.Sprint("blocked=", blocked), func(t *testing.T) {
			f := newFixture(t)
			d := f.startStored(f.plan(0, create("a", "api", "1"), create("b", "web", "1")))
			d.Recovery = &api.Recovery{Attempt: 1, Policy: retryHooks().Policy("", "")}
			if err := f.st.SaveRecovery(d, false); err != nil {
				t.Fatal(err)
			}
			id, err := f.st.AddTask("a", api.Task{DeploymentID: d.ID, Kind: "prepare", Service: "api"})
			if err != nil {
				t.Fatal(err)
			}
			d.Steps[0].Status = stepRunning
			if err := f.st.SetStep(d.ID, d.Steps[0], id); err != nil {
				t.Fatal(err)
			}
			h := retryHooks()
			h.Verify = func(_ context.Context, p *api.Plan, retry bool) ([]api.Action, []api.UnitProgress, error) {
				if !retry {
					return nil, nil, nil
				}
				if result, _, err := f.st.TaskResult(id); err != nil || result == nil || !result.OK {
					t.Error("did not await issued task before checking", err)
				}
				if blocked {
					return nil, nil, fmt.Errorf("registry unavailable")
				}
				return p.Actions[1:], []api.UnitProgress{{Agent: "a", Service: "api", Status: "ready"}}, nil
			}
			if err := f.d.WithRecovery(h).Resume(); err != nil {
				t.Fatal(err)
			}
			if blocked {
				got := f.waitRetry(d.ID, 1)
				if got.Recovery.Deadline == nil || got.Recovery.LastError != "registry unavailable" || len(f.run.keys()) != 0 || got.Steps[0].TaskID != id {
					t.Fatal(got, f.run.keys())
				}
				return
			}
			got := f.finish(f.d, d.ID)
			sameLines(t, "tasks", f.run.keys(), []string{"prepare b/web", "release b/web"})
			if got.Steps[0].TaskID != id || got.Steps[2].Status != stepSkipped || got.Status != "applied" {
				t.Fatal(got)
			}
		})
	}
}

func TestRecoveryRestartFirstFailureBeforeClock(t *testing.T) {
	f := newFixture(t)
	d := f.startStored(f.plan(0, create("a", "api", "1"), create("b", "web", "1")))
	d.Recovery = &api.Recovery{Attempt: 1, Policy: retryHooks().Policy("", "")}
	for i, when := range []time.Time{t0.Add(time.Minute), t0} {
		d.Steps[i].Status, d.Steps[i].Error, d.Steps[i].Finished = stepFailed, "bad", &when
	}
	if err := f.st.SaveRecovery(d, true); err != nil {
		t.Fatal(err)
	}
	h := retryHooks()
	h.Verify = func(context.Context, *api.Plan, bool) ([]api.Action, []api.UnitProgress, error) {
		t.Error("verification after deadline")
		return nil, nil, nil
	}
	f.d.now = func() time.Time { return t0.Add(12 * time.Hour) }
	if err := f.d.WithRecovery(h).Resume(); err != nil {
		t.Fatal(err)
	}
	got := f.finish(f.d, d.ID)
	if got.Status != "failed" || !got.Recovery.FirstFailure.Equal(t0) || len(f.run.keys()) != 0 {
		t.Fatal(got)
	}
}

func TestAutoReplaceOnResumeBeforeFailure(t *testing.T) {
	f := newFixture(t)
	d := f.startStored(f.plan(0, create("a", "web", "1")))
	h := retryHooks()
	h.Verify = func(context.Context, *api.Plan, bool) ([]api.Action, []api.UnitProgress, error) { return nil, nil, nil }
	h.Revalidate = func(context.Context, *api.Plan) error { return nil }
	d.Recovery = &api.Recovery{Attempt: 1, Policy: h.Policy("", ""), PausedAt: &t0}
	if err := f.st.SaveRecovery(d, false); err != nil {
		t.Fatal(err)
	}
	if err := f.d.WithRecovery(h).Resume(); err != nil {
		t.Fatal(err)
	}
	next := f.plan(0, create("a", "web", "2"))
	var replaced *api.Deployment
	if err := f.d.Unpause(d, func() {
		var err error
		replaced, err = f.d.Replace(context.Background(), next, d.ID, "automation", true)
		if err != nil {
			t.Error(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if replaced == nil {
		t.Fatal("no replacement")
	}
	if old := f.finish(f.d, d.ID); old.Status != "superseded" || old.ReplacedBy != replaced.ID {
		t.Fatal(old)
	}
	if got := f.finish(f.d, replaced.ID); got.Status != "applied" {
		t.Fatal(got)
	}
}

func TestRecoveryRestartDefersCleanupWhenCompletedUnitRegressed(t *testing.T) {
	f := newFixture(t)
	d := f.startStored(f.plan(0, create("a", "web", "1"), remove("a", "old", "1")))
	d.Recovery = &api.Recovery{Attempt: 1, Policy: retryHooks().Policy("", "")}
	d.Stage = stageRelease
	d.Steps[0].Status, d.Steps[1].Status = stepDone, stepDone
	if err := f.st.SaveRecovery(d, true); err != nil {
		t.Fatal(err)
	}
	if err := f.d.WithRecovery(retryHooks()).Resume(); err != nil {
		t.Fatal(err)
	}
	got := f.waitRetry(d.ID, 1)
	if len(f.run.added()) != 0 || got.Recovery.Deadline == nil {
		t.Fatal(got, f.run.keys())
	}
}
