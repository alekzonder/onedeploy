package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/pkg/module"
)

// settleClock runs hit once, when the first sleep of at begins; at is
// rollout.settle (5s) when unset.
type settleClock struct {
	fakeClock
	hit  func()
	at   time.Duration
	done bool
}

func (c *settleClock) Sleep(ctx context.Context, d time.Duration) error {
	at := c.at
	if at == 0 {
		at = 5 * time.Second
	}
	if d == at && !c.done {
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
			if resp.Error == nil || !strings.HasSuffix(resp.Error.Message, keepsServing) ||
				!strings.Contains(resp.Error.Message, " while settling; ") {
				t.Fatalf("error %+v, log %s", resp.Error, log.String())
			}
			wantServes(t, resp, "previous")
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

// Important 1: a new version that dies while the old containers drain
// fails the release; the old ones are drained and serve no more, so the
// previous version is started again.
func TestReleaseNewDiesDuringDrain(t *testing.T) {
	cases := []struct {
		name string
		kill func(c *fakeContainer)
	}{
		{"exits", func(c *fakeContainer) { c.State = "exited" }},
		{"unhealthy", func(c *fakeContainer) { c.Health = "unhealthy" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeEngine()
			v1 := shopRequest(t, "1", rollingParams)
			mustOK(t, first(doRelease(t, f, v1)), true)
			v2 := withVersion(v1, "2")
			clk := &settleClock{fakeClock: fakeClock{f}, at: 10 * time.Second, hit: func() {
				for _, c := range f.containers {
					if c.version() == "2" {
						tc.kill(c)
					}
				}
			}}
			var log bytes.Buffer
			resp := release(context.Background(), f, v2, mustParams(t, rollingParams), &log, clk)
			if !clk.done {
				t.Fatalf("no drain wait: %s", log.String())
			}
			if resp.Error == nil || !strings.HasSuffix(resp.Error.Message, "; the previous version was started again") ||
				!strings.Contains(resp.Error.Message, " while the old ones drained; ") {
				t.Fatalf("error %+v, log %s", resp.Error, log.String())
			}
			wantServes(t, resp, module.ServesPrevious)
			if strings.Join(versions(f), ",") != "1,1" || servingOf(f, "1") != 2 {
				t.Fatalf("versions %q, calls %q", versions(f), f.calls)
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

// M13: without state.json, a failed release of a service whose old
// containers serve says what serves, not that the service is degraded.
func TestReleaseWithoutStateSaysWhatServes(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", rollingParams)
	seed(t, f, v1, 2)
	ticks(f, 2)
	f.neverHealthy[apiRef+":2"] = true
	resp, _ := doRelease(t, f, withVersion(v1, "2"))
	if resp.Error == nil || !strings.HasSuffix(resp.Error.Message, "did not become healthy within 2m0s; 2 instances of version 1 serve") {
		t.Fatalf("%+v", resp.Error)
	}
	wantServes(t, resp, "mixed")
	if strings.Join(versions(f), ",") != "1,1" {
		t.Fatalf("versions %q", versions(f))
	}
}

// M1: the files of a service are readable by its owner only: env values
// are often passwords.
func TestReleaseFileModes(t *testing.T) {
	f := newFakeEngine()
	req := shopRequest(t, "1", rollingParams)
	req.Dir = filepath.Join(req.Dir, "new")
	mustOK(t, first(doRelease(t, f, req)), true)
	r := rendered1(t, req)
	for name, want := range map[string]os.FileMode{"": 0o700, r.EnvFile: 0o600, r.ComposeFile: 0o600, stateFile: 0o600} {
		fi, err := os.Stat(filepath.Join(req.Dir, name))
		if err != nil || fi.Mode().Perm() != want {
			t.Errorf("%q: %v %v, want %v", name, fi.Mode().Perm(), err, want)
		}
	}
}

// Minor 1: a failed rescale of the completed version, which still serves
// with all its replicas, says that the previous version serves.
func TestFailedRescaleSaysPrevious(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", rollingParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	f.neverHealthy[apiRef+":1"] = true // the new ones only
	four := withParams(v1, strings.Replace(rollingParams, `"replicas": 2`, `"replicas": 4`, 1))
	resp, _ := doRelease(t, f, four)
	if resp.Error == nil || strings.Contains(resp.Error.Message, "degraded") {
		t.Fatalf("%+v", resp.Error)
	}
	wantServes(t, resp, module.ServesPrevious)
	if servingOf(f, "1") != 2 || count(f, "1") != 2 {
		t.Fatalf("versions %q", versions(f))
	}
	wantCompleted(t, v1)
}

// Minor 4: the start of the completed version that creates fewer
// containers than its replicas is a failed fallback.
func TestStartCompletedTooFew(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", recreateParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	f.neverHealthy[apiRef+":2"] = true
	ups := 0
	f.beforeUp = func() {
		if ups++; ups == 2 { // the fallback
			f.upShort = 1
		}
	}
	resp, _ := doRelease(t, f, withVersion(v1, "2"))
	if resp.Error == nil || strings.HasSuffix(resp.Error.Message, "the previous version was started again") ||
		!strings.Contains(resp.Error.Message, "; starting the previous version failed: only 1 of the 2 containers wanted exist after compose up") ||
		!strings.HasSuffix(resp.Error.Message, "; the service is degraded: 1 instance of version 1 serves") {
		t.Fatalf("%+v", resp.Error)
	}
	wantServes(t, resp, module.ServesMixed)
	if servingOf(f, "1") != 1 || strings.Join(versions(f), ",") != "1" {
		t.Fatalf("versions %q", versions(f))
	}
	wantCompleted(t, v1)
}

// Minor 3: the failure path reads the containers once, for serves and for
// the error alike.
func TestFailurePathReadsContainersOnce(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", rollingParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	f.healthyAfter[apiRef+":2"] = 10
	ctx, cancel := context.WithCancel(context.Background())
	readsAtCancel, n := -1, 0
	on(f, func() { // under the lock of the fake
		if n++; n == 5 {
			readsAtCancel = f.reads
			cancel()
		}
	})
	resp, _ := doReleaseCtx(t, ctx, f, withVersion(v1, "2"))
	if resp.Error == nil || !strings.HasSuffix(resp.Error.Message, keepsServing) || readsAtCancel < 0 {
		t.Fatalf("%+v", resp.Error)
	}
	wantServes(t, resp, module.ServesPrevious) // rule 6
	if got := f.reads - readsAtCancel; got != 1 {
		t.Fatalf("%d reads of the containers after the failure, want 1", got)
	}
}
