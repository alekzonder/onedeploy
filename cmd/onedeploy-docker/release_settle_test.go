package main

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// settleClock runs hit once, when the first sleep of rollout.settle (5s)
// begins.
type settleClock struct {
	fakeClock
	hit  func()
	done bool
}

func (c *settleClock) Sleep(ctx context.Context, d time.Duration) error {
	if d == 5*time.Second && !c.done {
		c.done = true
		c.f.mu.Lock()
		c.hit()
		c.f.mu.Unlock()
	}
	return c.fakeClock.Sleep(ctx, d)
}

// C1: a new version that dies while the release settles fails the release
// and the previous version keeps serving.
func TestReleaseNewDiesDuringSettle(t *testing.T) {
	cases := []struct {
		name, params string
		kill         func(c *fakeContainer)
	}{
		{"exits", rollingParams, func(c *fakeContainer) { c.State = "exited" }},
		{"unhealthy", rollingParams, func(c *fakeContainer) { c.Health = "unhealthy" }},
		{"no healthcheck, exits after settle", `{"replicas": 2}`, func(c *fakeContainer) { c.State = "exited" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeEngine()
			v1 := shopRequest(t, "1", tc.params)
			mustOK(t, first(doRelease(t, f, v1)), true)
			ticks(f, 10) // without a healthcheck v1 serves after settle
			v2 := withVersion(v1, "2")
			clk := &settleClock{fakeClock: fakeClock{f}, hit: func() {
				for _, c := range f.containers {
					if c.version() == "2" {
						tc.kill(c)
					}
				}
			}}
			var log bytes.Buffer
			resp := release(context.Background(), f, v2, mustParams(t, tc.params), &log, clk)
			if !clk.done {
				t.Fatalf("no settle: %s", log.String())
			}
			if resp.Error == nil || !strings.HasSuffix(resp.Error.Message, keepsServing) {
				t.Fatalf("error %+v, log %s", resp.Error, log.String())
			}
			if strings.Join(versions(f), ",") != "1,1" {
				t.Fatalf("versions %q, calls %q", versions(f), f.calls)
			}
			for _, c := range f.containers {
				if c.State != "running" || c.drained {
					t.Fatalf("v1 was touched: %q", f.calls)
				}
			}
			wantCompleted(t, v1)
		})
	}
}

// C1: an old container that did not serve when the call began and serves
// when the call drains is drained and waited for.
func TestReleaseDrainsWhatServesAtDrainTime(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", rollingParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	for _, c := range f.containers {
		c.Health, c.age = "starting", 0 // the host has just rebooted
	}
	f.calls, f.sleeps = nil, nil
	mustOK(t, first(doRelease(t, f, withVersion(v1, "2"))), true)
	callIndex(t, f.calls, "exec "+project1+"-app-1 touch /tmp/drain")
	callIndex(t, f.calls, "exec "+project1+"-app-2 touch /tmp/drain")
	if got := fmt.Sprint(f.sleeps); !strings.HasSuffix(got, " 5s 10s]") {
		t.Fatalf("sleeps %s", got)
	}
}

// N1: a drain time in the future (a clock step back, a bad state.json)
// never makes a call wait longer than drain.wait.
func TestReleaseResumedDrainWaitsAtMostDrainWait(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", rollingParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	v2 := withVersion(v1, "2")
	seed(t, f, v2, 4)
	st, err := readState(v1.Dir)
	if err != nil {
		t.Fatal(err)
	}
	r2 := rendered1(t, v2)
	st.Target = &stateRef{Hash: r2.Hash, Compose: r2.ComposeFile}
	future := f.time().Add(time.Hour)
	st.setDrained(idOf(t, f, project1+"-app-1"), &future)
	st.setDrained(idOf(t, f, project1+"-app-2"), &future)
	if err := writeState(v1.Dir, st, nil); err != nil {
		t.Fatal(err)
	}
	f.sleeps = nil
	mustOK(t, first(doRelease(t, f, v2)), true)
	for _, d := range f.sleeps {
		if d > 10*time.Second {
			t.Fatalf("sleeps %v", f.sleeps)
		}
	}
	wantCompleted(t, v2)
}

// N2: a roll back to the completed version for which compose creates
// fewer containers than its replicas removes nothing that serves.
func TestReleaseRule4RollBackWithTooFewKeepsWhatServes(t *testing.T) {
	f, v1, v2 := rule4Setup(t)
	f.upShort = 1
	resp, _ := doRelease(t, f, v2)
	if resp.Error == nil || !strings.Contains(resp.Error.Message, "; starting the previous version failed: ") {
		t.Fatalf("%+v", resp.Error)
	}
	if servingOf(f, "2") != 1 {
		t.Fatalf("versions %q, calls %q", versions(f), f.calls)
	}
	wantCompleted(t, v1)
}
