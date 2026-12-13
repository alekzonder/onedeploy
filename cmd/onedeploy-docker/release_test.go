package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/pkg/module"
)

const (
	rollingParams  = `{"replicas": 2, "healthcheck": {"test": ["CMD", "true"]}, "drain": {"command": "touch /tmp/drain", "wait": "10s"}}`
	recreateParams = `{"replicas": 2, "healthcheck": {"test": ["CMD", "true"]}, "drain": {"command": "touch /tmp/drain", "wait": "10s"}, "rollout": {"strategy": "recreate"}}`
	project1       = "shop_prod_api"
)

// fakeClock is the time of a fakeEngine: a sleep ticks it once a second.
type fakeClock struct{ f *fakeEngine }

func (c fakeClock) Now() time.Time { return c.f.time() }

func (c fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	c.f.mu.Lock()
	c.f.sleeps = append(c.f.sleeps, d)
	c.f.mu.Unlock()
	for n := int(math.Ceil(d.Seconds())); n > 0; n-- {
		if err := ctx.Err(); err != nil {
			return err
		}
		c.f.tick()
	}
	return ctx.Err()
}

// doRelease releases req and fails the test if the rollout ever asked
// compose for a scale below what exists.
func doRelease(t *testing.T, f *fakeEngine, req module.Request) (module.Response, string) {
	t.Helper()
	return doReleaseCtx(t, context.Background(), f, req)
}

func doReleaseCtx(t *testing.T, ctx context.Context, f *fakeEngine, req module.Request) (module.Response, string) {
	t.Helper()
	p, err := decodeParams(req.Params)
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	resp := release(ctx, f, req, p, &log, fakeClock{f})
	for _, c := range f.calls {
		if strings.HasPrefix(c, "up removes ") {
			t.Fatalf("compose up removed a container: %q", f.calls)
		}
	}
	return resp, log.String()
}

func withVersion(req module.Request, version string) module.Request {
	req.Artifact.Version = version
	return req
}

func withParams(req module.Request, params string) module.Request {
	req.Params = []byte(params)
	return req
}

// serving is the containers of the project that a proxy sends traffic to.
func serving(f *fakeEngine, project string) []*fakeContainer {
	var out []*fakeContainer
	for _, c := range f.containers {
		if c.project == project && c.State == "running" && c.Health == "healthy" {
			out = append(out, c)
		}
	}
	return out
}

// keepServing fails the test whenever fewer than n containers serve.
func keepServing(t *testing.T, f *fakeEngine, n int) {
	t.Helper()
	failed := false
	f.observe = func() {
		if got := len(serving(f, project1)); got < n && !failed {
			failed = true
			t.Errorf("only %d healthy containers after %q", got, f.calls)
		}
	}
}

// versions is the version of every container of the project, in creation order.
func versions(f *fakeEngine) []string {
	var out []string
	for _, c := range f.containers {
		if c.project == project1 {
			out = append(out, c.version())
		}
	}
	return out
}

// wantServes asserts what a failed release says serves.
func wantServes(t *testing.T, resp module.Response, serves string) {
	t.Helper()
	if resp.Error == nil || resp.Serves != serves {
		t.Fatalf("serves %q, want %q; error %+v", resp.Serves, serves, resp.Error)
	}
}

func mustOK(t *testing.T, resp module.Response, changed bool) {
	t.Helper()
	if resp.Error != nil || resp.Changed != changed {
		t.Fatalf("changed %v, error %+v", resp.Changed, resp.Error)
	}
}

func rendered1(t *testing.T, req module.Request) rendered {
	t.Helper()
	p, err := decodeParams(req.Params)
	if err != nil {
		t.Fatal(err)
	}
	r, err := render(req, p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func callIndex(t *testing.T, calls []string, call string) int {
	t.Helper()
	i := slices.Index(calls, call)
	if i < 0 {
		t.Fatalf("no %q in %q", call, calls)
	}
	return i
}

// wantCompleted asserts that state.json has req as the completed version
// and no release in progress, and that its files are there.
func wantCompleted(t *testing.T, req module.Request) {
	t.Helper()
	st, err := readState(req.Dir)
	if err != nil {
		t.Fatal(err)
	}
	r := rendered1(t, req)
	want := stateRef{Hash: r.Hash, Compose: r.ComposeFile, Replicas: mustParams(t, string(req.Params)).Replicas, Version: req.Artifact.Version}
	if st.Completed == nil || *st.Completed != want || st.Target != nil {
		t.Fatalf("state %+v %+v, want completed %+v", st.Completed, st.Target, want)
	}
	if readFile(t, filepath.Join(req.Dir, r.ComposeFile)) != r.Compose || readFile(t, filepath.Join(req.Dir, r.EnvFile)) != r.Env {
		t.Fatal("the files of the completed version")
	}
}

func gone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("%s is still there: %v", path, err)
	}
}

func TestReleaseFirst(t *testing.T) {
	f := newFakeEngine()
	req := shopRequest(t, "1", rollingParams)
	resp, log := doRelease(t, f, req)
	mustOK(t, resp, true)
	if resp.ConfigHash != rendered1(t, req).Hash || resp.Serves != "" {
		t.Fatalf("%+v", resp)
	}
	if got := serving(f, project1); len(got) != 2 || got[0].version() != "1" || got[1].version() != "1" {
		t.Fatalf("containers %q", f.names(project1))
	}
	wantCompleted(t, req)
	if !strings.Contains(log, "compose up "+project1+" with 2 containers") {
		t.Fatalf("log %q", log)
	}
}

func TestReleaseNoChange(t *testing.T) {
	f := newFakeEngine()
	req := shopRequest(t, "1", rollingParams)
	resp, _ := doRelease(t, f, req)
	mustOK(t, resp, true)
	f.calls = nil
	resp, _ = doRelease(t, f, req)
	mustOK(t, resp, false)
	for _, c := range f.calls {
		if strings.HasPrefix(c, "up ") || strings.HasPrefix(c, "stop ") || strings.HasPrefix(c, "rm ") {
			t.Fatalf("calls %q", f.calls)
		}
	}
	wantCompleted(t, req)
}

func TestReleaseRolling(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", rollingParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	f.calls = nil
	keepServing(t, f, 2)

	v2 := withVersion(v1, "2")
	resp, log := doRelease(t, f, v2)
	mustOK(t, resp, true)
	up := callIndex(t, f.calls, "up "+project1+" 4")
	drain1 := callIndex(t, f.calls, "exec "+project1+"-app-1 touch /tmp/drain")
	drain2 := callIndex(t, f.calls, "exec "+project1+"-app-2 touch /tmp/drain")
	stop := callIndex(t, f.calls, "stop "+project1+"-app-1 10")
	rm := callIndex(t, f.calls, "rm "+project1+"-app-1")
	if up >= drain1 || up >= drain2 || drain1 >= stop || drain2 >= stop || stop >= rm {
		t.Fatalf("order %q", f.calls)
	}
	if got := serving(f, project1); len(got) != 2 || strings.Join(versions(f), ",") != "2,2" {
		t.Fatalf("containers %q versions %q", f.names(project1), versions(f))
	}
	wantCompleted(t, v2)
	gone(t, filepath.Join(v1.Dir, rendered1(t, v1).ComposeFile))
	if !strings.Contains(log, "drain "+project1+"-app-1\n") {
		t.Fatalf("log %q", log)
	}
}

// first is the response of a doRelease.
func first(resp module.Response, _ string) module.Response { return resp }

func TestReleaseRollingUnhealthyKeepsOld(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", rollingParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	keepServing(t, f, 2)
	f.neverHealthy[apiRef+":2"] = true

	resp, _ := doRelease(t, f, withVersion(v1, "2"))
	if resp.Error == nil || !strings.Contains(resp.Error.Message, "did not become healthy") ||
		!strings.HasSuffix(resp.Error.Message, "; the previous version keeps serving") {
		t.Fatalf("%+v", resp.Error)
	}
	wantServes(t, resp, module.ServesPrevious) // rule 2
	if got := serving(f, project1); len(got) != 2 || strings.Join(versions(f), ",") != "1,1" {
		t.Fatalf("containers %q versions %q", f.names(project1), versions(f))
	}
	wantCompleted(t, v1)
}

func TestReleaseNewContainerExits(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", rollingParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	f.exits[apiRef+":2"] = true
	start := f.now

	resp, _ := doRelease(t, f, withVersion(v1, "2"))
	if resp.Error == nil || !strings.Contains(resp.Error.Message, "exited") ||
		!strings.HasSuffix(resp.Error.Message, "; the previous version keeps serving") {
		t.Fatalf("%+v", resp.Error)
	}
	if waited := f.now.Sub(start); waited > 30*time.Second {
		t.Fatalf("waited %s", waited)
	}
	if strings.Join(versions(f), ",") != "1,1" {
		t.Fatalf("versions %q", versions(f))
	}
}

func TestReleaseResumesInterruptedRollout(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", rollingParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	v2 := withVersion(v1, "2")
	seed(t, f, v2, 4) // two of v2 next to the two of v1
	keepServing(t, f, 2)

	resp, _ := doRelease(t, f, v2)
	mustOK(t, resp, true)
	for _, c := range f.calls {
		if strings.HasPrefix(c, "up ") {
			t.Fatalf("calls %q", f.calls)
		}
	}
	callIndex(t, f.calls, "exec "+project1+"-app-1 touch /tmp/drain")
	callIndex(t, f.calls, "rm "+project1+"-app-2")
	if got := f.names(project1); strings.Join(got, ",") != project1+"-app-3,"+project1+"-app-4" {
		t.Fatalf("containers %q", got)
	}
	wantCompleted(t, v2)
}

func TestReleaseResumesInterruptedScaleDown(t *testing.T) {
	f := newFakeEngine()
	v1 := withParams(shopRequest(t, "1", rollingParams), strings.Replace(rollingParams, `"replicas": 2`, `"replicas": 1`, 1))
	mustOK(t, first(doRelease(t, f, v1)), true)
	v2 := withVersion(withParams(v1, rollingParams), "2")
	seed(t, f, v2, 4) // three of v2 next to one of v1
	keepServing(t, f, 2)

	resp, _ := doRelease(t, f, v2)
	mustOK(t, resp, true)
	if got := f.names(project1); strings.Join(got, ",") != project1+"-app-2,"+project1+"-app-3" {
		t.Fatalf("the oldest two of v2 stay: %q", got)
	}
}

func TestReleaseRemovesFailedLeftovers(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", rollingParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	v2 := withVersion(v1, "2")
	f.exits[apiRef+":2"] = true
	seed(t, f, v2, 3) // an exited one of v2, left by a failed attempt
	delete(f.exits, apiRef+":2")

	resp, log := doRelease(t, f, v2)
	mustOK(t, resp, true)
	if rm, up := callIndex(t, f.calls, "rm "+project1+"-app-3"), callIndex(t, f.calls, "up "+project1+" 4"); rm > up {
		t.Fatalf("calls %q", f.calls)
	}
	if strings.Join(versions(f), ",") != "2,2" || !strings.Contains(log, "app-3: exited") {
		t.Fatalf("versions %q log %q", versions(f), log)
	}
}

func TestReleaseScaleUpAndDown(t *testing.T) {
	f := newFakeEngine()
	req := shopRequest(t, "1", rollingParams)
	mustOK(t, first(doRelease(t, f, req)), true)
	ids := []string{f.containers[0].ID, f.containers[1].ID}
	f.calls = nil

	three := withParams(req, strings.Replace(rollingParams, `"replicas": 2`, `"replicas": 3`, 1))
	mustOK(t, first(doRelease(t, f, three)), true)
	if len(f.containers) != 3 || f.containers[0].ID != ids[0] || f.containers[1].ID != ids[1] {
		t.Fatalf("one created, none recreated: %q", f.calls)
	}
	callIndex(t, f.calls, "up "+project1+" 3")
	for _, c := range f.calls {
		if strings.HasPrefix(c, "stop ") || strings.HasPrefix(c, "rm ") {
			t.Fatalf("calls %q", f.calls)
		}
	}
	f.calls = nil

	keepServing(t, f, 1)
	one := withParams(req, strings.Replace(rollingParams, `"replicas": 2`, `"replicas": 1`, 1))
	mustOK(t, first(doRelease(t, f, one)), true)
	for _, n := range []string{"2", "3"} {
		callIndex(t, f.calls, "exec "+project1+"-app-"+n+" touch /tmp/drain")
		callIndex(t, f.calls, "rm "+project1+"-app-"+n)
	}
	if len(f.containers) != 1 || f.containers[0].ID != ids[0] {
		t.Fatalf("the oldest stays: %q", f.names(project1))
	}
	for _, c := range f.calls {
		if strings.HasPrefix(c, "up ") {
			t.Fatalf("calls %q", f.calls)
		}
	}
}

func TestReleaseRecreate(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", recreateParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	f.calls = nil

	resp, _ := doRelease(t, f, withVersion(v1, "2"))
	mustOK(t, resp, true)
	want := []string{
		"exec " + project1 + "-app-1 touch /tmp/drain",
		"exec " + project1 + "-app-2 touch /tmp/drain",
		// the old ones stop at once: in any order
		"rm " + project1 + "-app-1",
		"rm " + project1 + "-app-2",
		"stop " + project1 + "-app-1 10",
		"stop " + project1 + "-app-2 10",
		"up " + project1 + " 2",
		"images " + apiRef,
	}
	if len(f.calls) == len(want) {
		slices.Sort(f.calls[2:6])
	}
	if strings.Join(f.calls, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls:\n%s\nwant:\n%s", strings.Join(f.calls, "\n"), strings.Join(want, "\n"))
	}
	if len(serving(f, project1)) != 2 || strings.Join(versions(f), ",") != "2,2" {
		t.Fatalf("versions %q", versions(f))
	}
}

func TestReleaseRecreateFailureRestoresPrevious(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", recreateParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	f.neverHealthy[apiRef+":2"] = true

	resp, _ := doRelease(t, f, withVersion(v1, "2"))
	if resp.Error == nil || !strings.Contains(resp.Error.Message, "did not become healthy") ||
		!strings.Contains(resp.Error.Message, "the previous version was started again") {
		t.Fatalf("%+v", resp.Error)
	}
	wantServes(t, resp, module.ServesPrevious) // rule 5
	if strings.Join(versions(f), ",") != "1,1" {
		t.Fatalf("versions %q", versions(f))
	}
	for _, c := range f.containers {
		if c.State != "running" {
			t.Fatalf("%+v", c)
		}
	}
	wantCompleted(t, v1)
}

// A repair with recreate: the container that is replaced goes before its
// replacement starts, so never more than the replicas run.
func TestReleaseRecreateRepairRemovesTheBrokenFirst(t *testing.T) {
	f := newFakeEngine()
	req := shopRequest(t, "1", recreateParams)
	mustOK(t, first(doRelease(t, f, req)), true)
	f.containers[1].Health = "unhealthy"
	most := 0
	on(f, func() {
		running := 0
		for _, c := range f.containers {
			if c.State == "running" {
				running++
			}
		}
		most = max(most, running)
	})
	f.calls = nil

	mustOK(t, first(doRelease(t, f, req)), true)
	if most > 2 {
		t.Errorf("%d containers ran at once, want at most the 2 replicas: %q", most, f.calls)
	}
	if rm, up := callIndex(t, f.calls, "rm "+project1+"-app-2"), callIndex(t, f.calls, "up "+project1+" 2"); rm > up {
		t.Fatalf("calls %q", f.calls)
	}
	if got := f.names(project1); len(serving(f, project1)) != 2 || strings.Join(got, ",") != project1+"-app-1,"+project1+"-app-2" {
		t.Fatalf("containers %q", got)
	}
	wantCompleted(t, req)
}

func TestReleaseFailsOnMissingSecretFileBeforeTouching(t *testing.T) {
	f := newFakeEngine()
	req := shopRequest(t, "1", rollingParams)
	req.Secrets = map[string]int{"db_password": 1}
	resp, _ := doRelease(t, f, req)
	if resp.Error == nil || resp.Error.Message != "secret db_password version 1: file is missing" || resp.Changed {
		t.Fatalf("%+v %+v", resp, resp.Error)
	}
	if len(f.calls) != 0 || f.reads != 0 {
		t.Fatalf("calls %q reads %d", f.calls, f.reads)
	}
	if entries, _ := os.ReadDir(req.Dir); len(entries) != 0 {
		t.Fatalf("files %v", entries)
	}
}

func TestReleaseWithoutHealthcheckUsesSettle(t *testing.T) {
	f := newFakeEngine()
	req := shopRequest(t, "1", `{"rollout": {"settle": "7s"}}`)
	start := f.now
	mustOK(t, first(doRelease(t, f, req)), true)
	if waited := f.now.Sub(start); waited < 7*time.Second {
		t.Fatalf("waited %s", waited)
	}
	if len(f.containers) != 1 || f.containers[0].Health != "none" || f.containers[0].State != "running" {
		t.Fatalf("%+v", f.containers)
	}

	f.exits[apiRef+":2"] = true
	resp, _ := doRelease(t, f, withVersion(req, "2"))
	if resp.Error == nil || !strings.Contains(resp.Error.Message, "exited") {
		t.Fatalf("%+v", resp.Error)
	}
}

func TestReleaseKeepsImages(t *testing.T) {
	f := newFakeEngine()
	f.local[apiRef] = []string{apiRef + ":16", apiRef + ":15", apiRef + ":14", apiRef + ":13", apiRef + ":12"}
	req := shopRequest(t, "14", rollingParams)
	mustOK(t, first(doRelease(t, f, req)), true)
	var rmi []string
	for _, c := range f.calls {
		if strings.HasPrefix(c, "rmi ") {
			rmi = append(rmi, c)
		}
	}
	if strings.Join(rmi, ",") != "rmi "+apiRef+":13,rmi "+apiRef+":12" {
		t.Fatalf("calls %q", f.calls)
	}

	// A release of an older version never removes its own image.
	f.local[apiRef] = []string{apiRef + ":16", apiRef + ":15", apiRef + ":14", apiRef + ":13", apiRef + ":12"}
	f.calls = nil
	mustOK(t, first(doRelease(t, f, withVersion(req, "12"))), true)
	rmi = nil
	for _, c := range f.calls {
		if strings.HasPrefix(c, "rmi ") {
			rmi = append(rmi, c)
		}
	}
	if strings.Join(rmi, ",") != "rmi "+apiRef+":13" {
		t.Fatalf("calls %q", f.calls)
	}
}

// An image a container still runs is not touched: the kept versions of a
// keep_versions service and other services of the same ref share the local
// images, and docker would refuse to remove theirs.
func TestReleaseKeepsImagesInUse(t *testing.T) {
	f := newFakeEngine()
	f.local[apiRef] = []string{apiRef + ":16", apiRef + ":15", apiRef + ":14", apiRef + ":13", apiRef + ":12", apiRef + ":11"}
	// The container of another compose project: the slot of version 12.
	f.containers = append(f.containers, &fakeContainer{
		container: container{ID: "slot12", Name: "shop_prod_api-static_12-app-1", Image: apiRef + ":12", ImageID: apiRef + ":12", State: "running"},
		project:   "shop_prod_api-static_12",
	})
	req := shopRequest(t, "14", rollingParams)
	resp, log := doRelease(t, f, req)
	mustOK(t, resp, true)
	var rmi []string
	for _, c := range f.calls {
		if strings.HasPrefix(c, "rmi ") {
			rmi = append(rmi, c)
		}
	}
	if strings.Join(rmi, ",") != "rmi "+apiRef+":13,rmi "+apiRef+":11" {
		t.Fatalf("calls %q", f.calls)
	}
	if strings.Contains(log, apiRef+":12") {
		t.Fatalf("the image in use is named in the log:\n%s", log)
	}

	// The list of containers cannot be read: nothing is removed, the release stands.
	f.local[apiRef] = []string{apiRef + ":16", apiRef + ":15", apiRef + ":14", apiRef + ":13", apiRef + ":12", apiRef + ":11"}
	f.calls = nil
	f.usedImagesErr = errors.New("docker ps failed: the daemon is busy")
	resp, log = doRelease(t, f, withVersion(req, "15"))
	mustOK(t, resp, true)
	for _, c := range f.calls {
		if strings.HasPrefix(c, "rmi ") {
			t.Fatalf("calls %q", f.calls)
		}
	}
	if !strings.Contains(log, "old images are kept: docker ps failed: the daemon is busy") {
		t.Fatalf("log:\n%s", log)
	}
}

func TestReleaseConfigOnlyChange(t *testing.T) {
	f := newFakeEngine()
	a := shopRequest(t, "1", rollingParams)
	mustOK(t, first(doRelease(t, f, a)), true)
	keepServing(t, f, 2)
	b := withParams(a, strings.Replace(rollingParams, `"replicas": 2`, `"replicas": 2, "env": {"MODE": "b"}`, 1))
	resp, _ := doRelease(t, f, b)
	mustOK(t, resp, true)
	callIndex(t, f.calls, "up "+project1+" 4")
	hash := rendered1(t, b).Hash
	if f.names(project1)[0] != project1+"-app-3" || len(f.containers) != 2 ||
		f.containers[0].hash() != hash || f.containers[1].hash() != hash || f.containers[0].version() != "1" {
		t.Fatalf("containers %q", f.names(project1))
	}
	if !strings.Contains(readFile(t, filepath.Join(a.Dir, rendered1(t, b).EnvFile)), "MODE=b") {
		t.Fatal("the env file is the new one")
	}
}

func TestReleaseInterruptedConverges(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", rollingParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	keepServing(t, f, 2)
	f.healthyAfter[apiRef+":2"] = 10

	ctx, cancel := context.WithCancel(context.Background())
	ticks := 0
	observe := f.observe
	f.observe = func() {
		observe()
		if ticks++; ticks == 5 {
			cancel()
		}
	}
	v2 := withVersion(v1, "2")
	resp, _ := doReleaseCtx(t, ctx, f, v2)
	if resp.Error == nil || !strings.HasSuffix(resp.Error.Message, "; the previous version keeps serving") {
		t.Fatalf("%+v", resp.Error)
	}
	wantServes(t, resp, module.ServesPrevious) // rule 6
	f.observe = observe
	f.calls = nil

	mustOK(t, first(doRelease(t, f, v2)), true)
	for _, c := range f.calls {
		if strings.HasPrefix(c, "up ") {
			t.Fatalf("the started ones are kept: %q", f.calls)
		}
	}
	if len(serving(f, project1)) != 2 || strings.Join(versions(f), ",") != "2,2" {
		t.Fatalf("versions %q", versions(f))
	}
}

func TestRemoveAfterRelease(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", rollingParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	mustOK(t, first(doRelease(t, f, withVersion(v1, "2"))), true)
	// A release interrupted at once leaves its files.
	if err := (&releaser{req: withVersion(v1, "3"), r: rendered1(t, withVersion(v1, "3"))}).writeFiles(); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(v1.Dir); len(entries) != 4 { // state.json, compose of 2 and 3, one env file
		t.Fatalf("files %v", entries)
	}
	if resp := remove(context.Background(), f, v1, io.Discard); resp.Error != nil || !resp.Changed {
		t.Fatalf("%+v", resp.Error)
	}
	if entries, _ := os.ReadDir(v1.Dir); len(entries) != 0 {
		t.Fatalf("files left: %v", entries)
	}
}

func TestReleaseFailureRestoresTheFilesOfTheRunningVersion(t *testing.T) {
	f := newFakeEngine()
	v0 := withParams(shopRequest(t, "0", rollingParams), strings.Replace(rollingParams, `"replicas": 2`, `"replicas": 2, "env": {"MODE": "a"}`, 1))
	mustOK(t, first(doRelease(t, f, v0)), true)
	v1 := withVersion(withParams(v0, rollingParams), "1") // another env
	mustOK(t, first(doRelease(t, f, v1)), true)
	f.neverHealthy[apiRef+":2"] = true
	if resp, _ := doRelease(t, f, withVersion(v1, "2")); resp.Error == nil { // the same env as v1
		t.Fatal("v2 never becomes healthy")
	}
	wantCompleted(t, v1)
}

// cancelWhen cancels the returned context at the first change of f after
// which cond holds.
func cancelWhen(f *fakeEngine, cond func() bool) context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	observe := f.observe
	f.observe = func() {
		if observe != nil {
			observe()
		}
		if cond() {
			cancel()
		}
	}
	return ctx
}

// count is the number of containers of the project of the version.
func count(f *fakeEngine, version string) int {
	n := 0
	for _, v := range versions(f) {
		if v == version {
			n++
		}
	}
	return n
}

func ticks(f *fakeEngine, n int) {
	for i := 0; i < n; i++ {
		f.tick()
	}
}

func wantV1Back(t *testing.T, f *fakeEngine, v1 module.Request) {
	t.Helper()
	ticks(f, 2)
	if got := serving(f, project1); len(got) != 2 || strings.Join(versions(f), ",") != "1,1" {
		t.Fatalf("containers %q versions %q", f.names(project1), versions(f))
	}
	wantCompleted(t, v1)
}

func TestReleaseRecreateInterruptedAfterTheOldAreGone(t *testing.T) {
	for _, tc := range []struct {
		name string
		when func(f *fakeEngine) bool
	}{
		{"before compose up", func(f *fakeEngine) bool { return len(f.containers) == 0 }},
		{"while waiting", func(f *fakeEngine) bool { return count(f, "2") > 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeEngine()
			v1 := shopRequest(t, "1", recreateParams)
			mustOK(t, first(doRelease(t, f, v1)), true)
			f.neverHealthy[apiRef+":2"] = true
			v2 := withVersion(v1, "2")
			if resp, _ := doReleaseCtx(t, cancelWhen(f, func() bool { return tc.when(f) }), f, v2); resp.Error == nil {
				t.Fatal("the cancelled call succeeded")
			}
			if count(f, "1") != 0 {
				t.Fatalf("versions %q", versions(f))
			}
			f.observe = nil

			resp, _ := doRelease(t, f, v2)
			if resp.Error == nil || !strings.HasSuffix(resp.Error.Message, "; the previous version was started again") {
				t.Fatalf("%+v", resp.Error)
			}
			wantV1Back(t, f, v1)
		})
	}
}

func TestReleaseRollingFailureAfterAnInterruptionRemovesTheTarget(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", rollingParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	keepServing(t, f, 2)
	f.neverHealthy[apiRef+":2"] = true
	v2 := withVersion(v1, "2")
	if resp, _ := doReleaseCtx(t, cancelWhen(f, func() bool { return count(f, "2") > 0 }), f, v2); resp.Error == nil ||
		!strings.HasSuffix(resp.Error.Message, keepsServing) {
		t.Fatalf("%+v", resp.Error)
	}
	if count(f, "2") != 2 {
		t.Fatalf("the interrupted call left its containers: %q", versions(f))
	}
	keepServing(t, f, 2)

	resp, _ := doRelease(t, f, v2)
	if resp.Error == nil || !strings.HasSuffix(resp.Error.Message, keepsServing) {
		t.Fatalf("%+v", resp.Error)
	}
	wantV1Back(t, f, v1)
}

func TestReleaseFailsWhenComposeStartsTooFew(t *testing.T) {
	f := newFakeEngine()
	f.upShort = 2
	v1 := shopRequest(t, "1", rollingParams)
	resp, _ := doRelease(t, f, v1)
	if resp.Error == nil || !strings.Contains(resp.Error.Message, "only 0 of the 2 containers wanted exist") ||
		!strings.HasSuffix(resp.Error.Message, "; the service is degraded: no instance serves") || len(f.containers) != 0 {
		t.Fatalf("%+v %q", resp.Error, versions(f))
	}
	wantServes(t, resp, module.ServesNone) // rule 5, a first release

	f.upShort = 0
	mustOK(t, first(doRelease(t, f, v1)), true)
	keepServing(t, f, 2)
	f.upShort = 1
	resp, _ = doRelease(t, f, withVersion(v1, "2"))
	if resp.Error == nil || !strings.Contains(resp.Error.Message, "only 1 of the 2") || !strings.HasSuffix(resp.Error.Message, keepsServing) {
		t.Fatalf("%+v", resp.Error)
	}
	if strings.Join(versions(f), ",") != "1,1" {
		t.Fatalf("versions %q", versions(f))
	}
}

func TestReleaseResumesAnInterruptedCombinedDrain(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", rollingParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	v2 := withVersion(v1, "2")
	seed(t, f, v2, 5) // app-3, app-4, app-5 of v2
	ctx := context.Background()
	for _, n := range []string{"1", "2", "5"} { // killed in the drain wait
		if err := f.Exec(ctx, idOf(t, f, project1+"-app-"+n), "touch /tmp/drain"); err != nil {
			t.Fatal(err)
		}
	}
	keepServing(t, f, 2)
	mustOK(t, first(doRelease(t, f, v2)), true)
	if got := f.names(project1); strings.Join(got, ",") != project1+"-app-3,"+project1+"-app-4" {
		t.Fatalf("containers %q, calls %q", got, f.calls)
	}
}

func idOf(t *testing.T, f *fakeEngine, name string) string {
	t.Helper()
	for _, c := range f.containers {
		if c.Name == name {
			return c.ID
		}
	}
	t.Fatalf("no container %s", name)
	return ""
}

func TestReleaseScaleDownKeepsByNumberAndHealth(t *testing.T) {
	three := strings.Replace(rollingParams, `"replicas": 2`, `"replicas": 3`, 1)
	one := strings.Replace(rollingParams, `"replicas": 2`, `"replicas": 1`, 1)
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		setup func(f *fakeEngine)
		want  string
	}{
		{"a restart does not make app-1 newer", func(f *fakeEngine) {
			f.containers[0].StartedAt = f.now.Add(time.Hour)
		}, "app-1"},
		{"a healthy one beats an older starting one", func(f *fakeEngine) {
			f.containers[0].Health = "starting"
		}, "app-2"},
		{"drained ones go whatever their number", func(f *fakeEngine) {
			for _, n := range []string{"1", "2"} {
				if err := f.Exec(ctx, idOf(t, f, project1+"-app-"+n), "touch /tmp/drain"); err != nil {
					t.Fatal(err)
				}
			}
		}, "app-3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeEngine()
			req := shopRequest(t, "1", three)
			mustOK(t, first(doRelease(t, f, req)), true)
			tc.setup(f)
			mustOK(t, first(doRelease(t, f, withParams(req, one))), true)
			if got := f.names(project1); strings.Join(got, ",") != project1+"-"+tc.want {
				t.Fatalf("containers %q", got)
			}
		})
	}
}

func TestReleaseOnTopOfAnInterruptedOne(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", rollingParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	stray := filepath.Join(v1.Dir, "app.000000000000.env")
	touch(t, stray, "X=1\n")

	// v2 is interrupted before it serves; v3 on top of it fails.
	f.healthyAfter[apiRef+":2"] = 100
	if resp, _ := doReleaseCtx(t, cancelWhen(f, func() bool { return count(f, "2") > 0 }), f, withVersion(v1, "2")); resp.Error == nil {
		t.Fatal("the cancelled call succeeded")
	}
	f.observe = nil
	if st, _ := readState(v1.Dir); st.Target == nil || st.Target.Hash != rendered1(t, withVersion(v1, "2")).Hash {
		t.Fatalf("the interrupted target is recorded: %+v", st.Target)
	}
	f.neverHealthy[apiRef+":3"] = true
	if resp, _ := doRelease(t, f, withVersion(v1, "3")); resp.Error == nil || !strings.HasSuffix(resp.Error.Message, keepsServing) {
		t.Fatalf("%+v", resp.Error)
	}
	wantCompleted(t, v1)
	if strings.Join(versions(f), ",") != "1,1" {
		t.Fatalf("what never served of v2 goes too: %q", versions(f))
	}

	// A successful release deletes the files no version needs.
	mustOK(t, first(doRelease(t, f, withVersion(v1, "4"))), true)
	gone(t, stray)
	for _, v := range []string{"1", "2", "3"} {
		gone(t, filepath.Join(v1.Dir, rendered1(t, withVersion(v1, v)).ComposeFile))
	}
	if _, err := os.Stat(filepath.Join(v1.Dir, rendered1(t, v1).EnvFile)); err != nil {
		t.Fatal("v4 has the env file of v1")
	}
}

func TestReleaseRecreateStopFailureStartsThePrevious(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", recreateParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	f.stopErr[project1+"-app-2"] = errors.New("docker stop failed: in the fake")
	resp, _ := doRelease(t, f, withVersion(v1, "2"))
	if resp.Error == nil || !strings.Contains(resp.Error.Message, "in the fake") ||
		!strings.HasSuffix(resp.Error.Message, "; the previous version was started again") {
		t.Fatalf("%+v", resp.Error)
	}
	wantV1Back(t, f, v1)
}

func TestReleaseSaysWhatServes(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", rollingParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	v2 := withVersion(v1, "2")
	drained := func() bool {
		for _, c := range f.containers {
			if c.drained {
				return true
			}
		}
		return false
	}
	resp, _ := doReleaseCtx(t, cancelWhen(f, drained), f, v2)
	if resp.Error == nil || strings.Contains(resp.Error.Message, keepsServing) {
		t.Fatalf("the old ones are drained: %+v", resp.Error)
	}
	f.observe = nil
	f.stopErr[project1+"-app-1"] = errors.New("docker stop failed: in the fake")
	resp, _ = doRelease(t, f, v2)
	if resp.Error == nil || resp.Error.Message != "docker stop failed: in the fake; the new version serves with all 2 instances, the next release call removes the rest" {
		t.Fatalf("%+v", resp.Error)
	}
	if count(f, "2") != 2 || len(serving(f, project1)) != 2 {
		t.Fatalf("v2 keeps serving: %q", versions(f))
	}
}

func TestReleaseStopsABatchAtOnce(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", rollingParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	f.stopBarrier = 2
	mustOK(t, first(doRelease(t, f, withVersion(v1, "2"))), true)
	if f.maxStops != 2 {
		t.Fatalf("%d stops at once", f.maxStops)
	}
}

// interrupt runs a release that arm makes cancel itself, and expects it
// to fail.
func interrupt(t *testing.T, f *fakeEngine, req module.Request, arm func(f *fakeEngine, cancel func())) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	observe := f.observe
	arm(f, cancel)
	resp, _ := doReleaseCtx(t, ctx, f, req)
	f.observe, f.beforeUp = observe, nil
	if resp.Error == nil {
		t.Fatal("the interrupted call succeeded")
	}
	t.Logf("interrupted: %s", resp.Error.Message)
}

// on calls fn after every change of f, after the observer the test set.
func on(f *fakeEngine, fn func()) {
	observe := f.observe
	f.observe = func() {
		if observe != nil {
			observe()
		}
		fn()
	}
}

func servingOf(f *fakeEngine, version string) int {
	n := 0
	for _, c := range serving(f, project1) {
		if c.version() == version {
			n++
		}
	}
	return n
}

func anyContainer(f *fakeEngine, cond func(c *fakeContainer) bool) bool {
	for _, c := range f.containers {
		if cond(c) {
			return true
		}
	}
	return false
}

// fakeKillPoints are the points of a release of version 2 at which a call is
// killed.
var fakeKillPoints = map[string]func(f *fakeEngine, cancel func()){
	"after the target is recorded, before up": func(f *fakeEngine, cancel func()) { f.beforeUp = cancel },
	"after up": func(f *fakeEngine, cancel func()) {
		on(f, func() {
			if count(f, "2") > 0 {
				cancel()
			}
		})
	},
	"in settle": func(f *fakeEngine, cancel func()) {
		n := 0
		on(f, func() {
			if servingOf(f, "2") == 2 {
				if n++; n == 3 {
					cancel()
				}
			}
		})
	},
	"in the drain wait": func(f *fakeEngine, cancel func()) {
		on(f, func() {
			if anyContainer(f, func(c *fakeContainer) bool { return c.drained }) {
				cancel()
			}
		})
	},
	"between stop and rm": func(f *fakeEngine, cancel func()) {
		on(f, func() {
			if anyContainer(f, func(c *fakeContainer) bool { return c.State == "exited" }) {
				cancel()
			}
		})
	},
}

func TestReleaseConvergesAfterEveryKillPoint(t *testing.T) {
	for _, params := range []string{rollingParams, recreateParams} {
		recreate := params == recreateParams
		for name, arm := range fakeKillPoints {
			if recreate && name == "in settle" {
				continue // recreate does not settle
			}
			t.Run(map[bool]string{false: "rolling", true: "recreate"}[recreate]+" "+name, func(t *testing.T) {
				f := newFakeEngine()
				v1 := shopRequest(t, "1", params)
				mustOK(t, first(doRelease(t, f, v1)), true)
				if !recreate {
					keepServing(t, f, 2)
				}
				v2 := withVersion(v1, "2")
				interrupt(t, f, v2, arm)
				resp, _ := doRelease(t, f, v2)
				mustOK(t, resp, resp.Changed)
				if servingOf(f, "2") != 2 || strings.Join(versions(f), ",") != "2,2" {
					t.Fatalf("versions %q", versions(f))
				}
				wantCompleted(t, v2)
			})
		}
	}
}

func TestReleaseConvergesAfterAKilledFirstOrRescale(t *testing.T) {
	three := strings.Replace(rollingParams, `"replicas": 2`, `"replicas": 3`, 1)
	for _, tc := range []struct {
		name, from, to string
		arm            func(f *fakeEngine, cancel func())
	}{
		{"first, before up", "", rollingParams, func(f *fakeEngine, cancel func()) { f.beforeUp = cancel }},
		{"first, after up", "", rollingParams, func(f *fakeEngine, cancel func()) {
			on(f, func() {
				if len(f.containers) > 0 {
					cancel()
				}
			})
		}},
		{"scale up, after up", rollingParams, three, func(f *fakeEngine, cancel func()) {
			on(f, func() {
				if len(f.containers) == 3 {
					cancel()
				}
			})
		}},
		{"scale down, in the drain wait", three, rollingParams, fakeKillPoints["in the drain wait"]},
		{"scale down, between stop and rm", three, rollingParams, fakeKillPoints["between stop and rm"]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeEngine()
			req := shopRequest(t, "1", rollingParams)
			if tc.from != "" {
				mustOK(t, first(doRelease(t, f, withParams(req, tc.from))), true)
			}
			to := withParams(req, tc.to)
			interrupt(t, f, to, tc.arm)
			resp, _ := doRelease(t, f, to)
			mustOK(t, resp, resp.Changed)
			want := mustParams(t, tc.to).Replicas
			if servingOf(f, "1") != want || len(f.containers) != want {
				t.Fatalf("containers %q", f.names(project1))
			}
			wantCompleted(t, to)
		})
	}
}

// Killed before the final write of state.json: the next call only
// records what is done.
func TestReleaseConvergesWhenKilledBeforeTheFinalStateWrite(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", rollingParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	before, _ := readState(v1.Dir)
	v2 := withVersion(v1, "2")
	mustOK(t, first(doRelease(t, f, v2)), true)
	r2 := rendered1(t, v2)
	before.Target = &stateRef{Hash: r2.Hash, Compose: r2.ComposeFile}
	before.Drained = []drainedEntry{{ID: "id0001"}, {ID: "id0002"}}
	if err := writeState(v1.Dir, before, nil); err != nil {
		t.Fatal(err)
	}
	f.calls = nil
	resp, _ := doRelease(t, f, v2)
	mustOK(t, resp, false)
	for _, c := range f.calls {
		if strings.HasPrefix(c, "up ") || strings.HasPrefix(c, "stop ") || strings.HasPrefix(c, "rm ") {
			t.Fatalf("calls %q", f.calls)
		}
	}
	wantCompleted(t, v2)
	if st, _ := readState(v1.Dir); len(st.Drained) != 0 {
		t.Fatalf("drained %q", st.Drained)
	}
}

func stateBytes(t *testing.T, dir string) string {
	t.Helper()
	return readFile(t, filepath.Join(dir, stateFile))
}

func ids(f *fakeEngine) string {
	var out []string
	for _, c := range f.containers {
		out = append(out, c.ID)
	}
	return strings.Join(out, ",")
}

// N1a: a release of the completed version never brings another one.
func TestReleaseRepairOfTheCompletedVersionNeverDowngrades(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", rollingParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	v2 := withVersion(v1, "2")
	mustOK(t, first(doRelease(t, f, v2)), true)
	for _, c := range f.containers {
		c.Health = "unhealthy"
	}
	f.neverHealthy[apiRef+":2"] = true
	before, state := ids(f), stateBytes(t, v1.Dir)

	resp, _ := doRelease(t, f, v2)
	if resp.Error == nil || !strings.HasSuffix(resp.Error.Message, "; the service is degraded: no instance serves") {
		t.Fatalf("%+v", resp.Error)
	}
	if ids(f) != before || count(f, "1") != 0 || stateBytes(t, v1.Dir) != state {
		t.Fatalf("the containers of v2 stay, only those of the call go: %q %q", f.names(project1), versions(f))
	}
}

// N1b: a partly healthy target of an interrupted recreate does not stay:
// the completed version comes back with its replicas.
func TestReleaseRecreatePartlyHealthyTargetStartsTheCompleted(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", strings.Replace(recreateParams, `"replicas": 2`, `"replicas": 3`, 1))
	mustOK(t, first(doRelease(t, f, v1)), true)
	v2 := withParams(withVersion(v1, "2"), recreateParams)
	f.neverHealthy[apiRef+":2"] = true
	interrupt(t, f, v2, fakeKillPoints["after up"])
	if count(f, "2") != 2 {
		t.Fatalf("versions %q", versions(f))
	}
	f.containers[0].Health = "healthy" // one of the target came up
	sideBySide := false
	on(f, func() {
		running := map[string]bool{}
		for _, c := range f.containers {
			if c.State == "running" {
				running[c.version()] = true
			}
		}
		sideBySide = sideBySide || len(running) > 1
	})

	resp, _ := doRelease(t, f, v2)
	if sideBySide {
		t.Error("recreate ran two versions side by side")
	}
	if resp.Error == nil || !strings.HasSuffix(resp.Error.Message, "; the previous version was started again") {
		t.Fatalf("%+v", resp.Error)
	}
	if servingOf(f, "1") != 3 || len(f.containers) != 3 {
		t.Fatalf("versions %q", versions(f))
	}
	wantCompleted(t, v1)
}

// N2: a completed version that is not healthy for a moment is not
// replaced by an older one.
func TestReleaseFailureNeverGoesBehindTheCompletedVersion(t *testing.T) {
	setup := func(t *testing.T) (*fakeEngine, module.Request, module.Request) {
		f := newFakeEngine()
		v0 := shopRequest(t, "0", rollingParams)
		mustOK(t, first(doRelease(t, f, v0)), true)
		v1 := withVersion(v0, "1")
		mustOK(t, first(doRelease(t, f, v1)), true)
		f.neverHealthy[apiRef+":2"] = true
		return f, v1, withVersion(v0, "2")
	}
	t.Run("v1 recovers", func(t *testing.T) {
		f, v1, v2 := setup(t)
		for _, c := range f.containers {
			c.Health, c.age = "starting", 0
		}
		f.healthyAfter[apiRef+":1"] = 5
		before := ids(f)
		resp, _ := doRelease(t, f, v2)
		if resp.Error == nil || !strings.HasSuffix(resp.Error.Message, keepsServing) {
			t.Fatalf("%+v", resp.Error)
		}
		if ids(f) != before || servingOf(f, "1") != 2 {
			t.Fatalf("v1 is not touched: %q", versions(f))
		}
		wantCompleted(t, v1)
	})
	t.Run("v1 does not recover", func(t *testing.T) {
		f, v1, v2 := setup(t)
		for _, c := range f.containers {
			c.Health = "unhealthy"
		}
		resp, _ := doRelease(t, f, v2)
		if resp.Error == nil || !strings.HasSuffix(resp.Error.Message, "; the previous version was started again") {
			t.Fatalf("%+v", resp.Error)
		}
		if servingOf(f, "1") != 2 || len(f.containers) != 2 {
			t.Fatalf("v1 again, never v0: %q", versions(f))
		}
		wantCompleted(t, v1)
	})
}

// N3: containers drained by a killed call do not serve, whatever docker
// says of their health; the target that serves is not removed for them.
func TestReleaseDrainedByAKilledCallDoNotServe(t *testing.T) {
	f := newFakeEngine()
	f.drainKeepsHealth = true
	v1 := shopRequest(t, "1", rollingParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	v2 := withVersion(v1, "2")
	interrupt(t, f, v2, fakeKillPoints["in the drain wait"])
	if servingOf(f, "1") != 2 {
		t.Fatal("docker still says v1 is healthy")
	}
	var targetIDs []string
	for _, c := range f.containers {
		if c.version() == "2" {
			targetIDs = append(targetIDs, c.ID)
		}
	}
	f.stopErr[project1+"-app-1"] = errors.New("docker stop failed: in the fake")

	resp, _ := doRelease(t, f, v2)
	if resp.Error == nil || resp.Error.Message != "docker stop failed: in the fake; the new version serves with all 2 instances, the next release call removes the rest" {
		t.Fatalf("%+v", resp.Error)
	}
	if servingOf(f, "2") != 2 || !strings.HasSuffix(ids(f), strings.Join(targetIDs, ",")) {
		t.Fatalf("v2 stays: %q", versions(f))
	}
}

// N4: an old container without a healthcheck serves from its start.
func TestReleaseOldWithoutHealthcheckServesAtOnce(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", `{"replicas": 2, "rollout": {"settle": "5s"}}`)
	mustOK(t, first(doRelease(t, f, v1)), true)
	for _, c := range f.containers {
		c.StartedAt = f.now // the host rebooted
	}
	before := ids(f)
	f.exits[apiRef+":2"] = true
	resp, _ := doRelease(t, f, withVersion(v1, "2"))
	if resp.Error == nil || !strings.HasSuffix(resp.Error.Message, keepsServing) {
		t.Fatalf("%+v", resp.Error)
	}
	if ids(f) != before {
		t.Fatalf("v1 is not touched: %q", versions(f))
	}
}

func TestReleaseFallbackStopsWhenARemovalFails(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", rollingParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	for _, c := range f.containers {
		c.Health = "unhealthy"
	}
	f.neverHealthy[apiRef+":2"] = true
	f.removeErr[project1+"-app-1"] = errors.New("docker rm failed: in the fake")
	f.calls = nil
	resp, _ := doRelease(t, f, withVersion(v1, "2"))
	if resp.Error == nil || !strings.Contains(resp.Error.Message, "cannot remove the containers to start the previous version: docker rm failed: in the fake") {
		t.Fatalf("%+v", resp.Error)
	}
	ups := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, "up ") {
			ups++
		}
	}
	if ups != 1 {
		t.Fatalf("no compose up of the previous version: %q", f.calls)
	}
}

func TestReleaseFailsOnAnUnreadableState(t *testing.T) {
	f := newFakeEngine()
	req := shopRequest(t, "1", rollingParams)
	touch(t, filepath.Join(req.Dir, stateFile), "{")
	resp, _ := doRelease(t, f, req)
	if resp.Error == nil || !strings.Contains(resp.Error.Message, filepath.Join(req.Dir, stateFile)) {
		t.Fatalf("%+v", resp.Error)
	}
	if len(f.calls) != 0 || f.reads != 0 {
		t.Fatalf("calls %q reads %d", f.calls, f.reads)
	}
}

// minServing fails the test whenever fewer than n containers serve.
func minServing(t *testing.T, f *fakeEngine, n int) {
	t.Helper()
	failed := false
	on(f, func() {
		if got := len(serving(f, project1)); got < n && !failed {
			failed = true
			t.Errorf("only %d serving containers, want at least %d, after %q", got, n, f.calls)
		}
	})
}

func names(f *fakeEngine) string { return strings.Join(f.names(project1), ",") }

// Rule 1, I1: the containers of v2 are unhealthy and v2 is released again;
// the new ones serve, the stop of an old one fails.
func TestReleaseRule1KeepsServingCreatedAfterAFailedStop(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", rollingParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	v2 := withVersion(v1, "2")
	mustOK(t, first(doRelease(t, f, v2)), true)
	for _, c := range f.containers {
		c.Health = "unhealthy"
	}
	f.stopErr[project1+"-app-3"] = errors.New("docker stop failed: in the fake")
	resp, _ := doRelease(t, f, v2)
	if resp.Error == nil || resp.Error.Message != "docker stop failed: in the fake" {
		t.Fatalf("%+v", resp.Error)
	}
	wantServes(t, resp, module.ServesTarget) // rule 1
	if servingOf(f, "2") != 2 || names(f) != project1+"-app-3,"+project1+"-app-5,"+project1+"-app-6" {
		t.Fatalf("the new ones serve: %s", names(f))
	}
}

// Rule 1, I1: one new container serves, the other fails its wait.
func TestReleaseRule1KeepsTheCreatedThatServes(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", rollingParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	v2 := withVersion(v1, "2")
	mustOK(t, first(doRelease(t, f, v2)), true)
	for _, c := range f.containers {
		c.Health = "unhealthy"
	}
	f.unhealthyNames[project1+"-app-6"] = true
	resp, _ := doRelease(t, f, v2)
	if resp.Error == nil || !strings.HasSuffix(resp.Error.Message, "; the service is degraded: 1 instance of version 2 serves") {
		t.Fatalf("%+v", resp.Error)
	}
	wantServes(t, resp, module.ServesMixed) // rule 1
	if servingOf(f, "2") != 1 || names(f) != project1+"-app-3,"+project1+"-app-4,"+project1+"-app-5" {
		t.Fatalf("app-5 serves and stays, app-6 goes: %s", names(f))
	}
	wantCompleted(t, v2)
}

// Rule 3, I4: the completed version serves partly; what serves of an
// earlier interrupted target stays, what does not serve goes.
func TestReleaseRule3KeepsWhatServesWhenTheCompletedServesPartly(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", rollingParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	interrupt(t, f, withVersion(v1, "2"), func(f *fakeEngine, cancel func()) {
		on(f, func() {
			if servingOf(f, "2") == 2 {
				cancel()
			}
		})
	})
	f.containers[0].Health = "unhealthy" // v1 app-1
	f.neverHealthy[apiRef+":3"] = true
	resp, _ := doRelease(t, f, withVersion(v1, "3"))
	if resp.Error == nil || !strings.HasSuffix(resp.Error.Message, "; the service is degraded: 1 instance of version 1 and 2 of version 2 serve") {
		t.Fatalf("%+v", resp.Error)
	}
	wantServes(t, resp, module.ServesMixed) // rule 3
	if strings.Join(versions(f), ",") != "1,1,2,2" || servingOf(f, "2") != 2 {
		t.Fatalf("versions %q", versions(f))
	}
	wantCompleted(t, v1)
}

// Rule 4, I3: killed in the drain wait (v1 drained, v2 healthy); a v2
// container then turns unhealthy and the next call fails.
func rule4Setup(t *testing.T) (*fakeEngine, module.Request, module.Request) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", rollingParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	v2 := withVersion(v1, "2")
	interrupt(t, f, v2, func(f *fakeEngine, cancel func()) {
		on(f, func() {
			if count(f, "1") == 2 && !anyContainer(f, func(c *fakeContainer) bool { return c.version() == "1" && !c.drained }) {
				cancel() // in the wait, after both drains
			}
		})
	})
	if servingOf(f, "2") != 2 || servingOf(f, "1") != 0 {
		t.Fatalf("versions %q", versions(f))
	}
	f.containers[2].Health = "unhealthy" // v2 app-3
	f.neverHealthy[apiRef+":2"] = true
	minServing(t, f, 1)
	return f, v1, v2
}

func TestReleaseRule4RollsBackBesideWhatServes(t *testing.T) {
	f, v1, v2 := rule4Setup(t)
	resp, _ := doRelease(t, f, v2)
	if resp.Error == nil || !strings.HasSuffix(resp.Error.Message, "; the previous version was started again") {
		t.Fatalf("%+v", resp.Error)
	}
	wantServes(t, resp, module.ServesPrevious) // rule 4
	if servingOf(f, "1") != 2 || strings.Join(versions(f), ",") != "1,1" {
		t.Fatalf("versions %q", versions(f))
	}
	wantCompleted(t, v1)
}

func TestReleaseRule4KeepsWhatServesWhenTheCompletedDoesNotComeUp(t *testing.T) {
	f, v1, v2 := rule4Setup(t)
	f.neverHealthy[apiRef+":1"] = true
	resp, _ := doRelease(t, f, v2)
	if resp.Error == nil || !strings.Contains(resp.Error.Message, "; starting the previous version failed: ") ||
		!strings.HasSuffix(resp.Error.Message, "; the service is degraded: 1 instance of version 2 serves") {
		t.Fatalf("%+v", resp.Error)
	}
	wantServes(t, resp, module.ServesMixed) // rule 4
	if servingOf(f, "2") != 1 || strings.Join(versions(f), ",") != "2" {
		t.Fatalf("versions %q", versions(f))
	}
	wantCompleted(t, v1)
}

// Rule 4, exception: the target serves in full, the stop of an old one
// fails: nothing goes back and the next call completes the release.
func TestReleaseRule4TargetInFullStays(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", rollingParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	v2 := withVersion(v1, "2")
	f.stopErr[project1+"-app-1"] = errors.New("docker stop failed: in the fake")
	resp, _ := doRelease(t, f, v2)
	if resp.Error == nil || !strings.HasSuffix(resp.Error.Message, "; the new version serves with all 2 instances, the next release call removes the rest") {
		t.Fatalf("%+v", resp.Error)
	}
	wantServes(t, resp, module.ServesTarget) // rule 4
	if servingOf(f, "2") != 2 {
		t.Fatalf("versions %q", versions(f))
	}
	if st, _ := readState(v1.Dir); st.Target == nil || st.Target.Hash != rendered1(t, v2).Hash {
		t.Fatalf("the target stays: %+v", st.Target)
	}
	delete(f.stopErr, project1+"-app-1")
	mustOK(t, first(doRelease(t, f, v2)), true)
	if strings.Join(versions(f), ",") != "2,2" {
		t.Fatalf("versions %q", versions(f))
	}
	wantCompleted(t, v2)
}

// I2: a compose file whose env file is gone makes compose down fail;
// remove still stops and removes the containers and deletes the files,
// compose files before env files.
func TestRemoveGoesOnWhenComposeDownFails(t *testing.T) {
	f := newFakeEngine()
	req := shopRequest(t, "14", withHealthcheck)
	seed(t, f, req, 2)
	for _, name := range []string{"compose.0123456789ab.yaml", "app.fedcba987654.env", "compose.fedcba987654.yaml", "state.json"} {
		touch(t, filepath.Join(req.Dir, name), "x")
	}
	f.composeDownErr = errors.New("env file app.0123456789ab.env not found")
	var log bytes.Buffer
	resp := remove(context.Background(), f, req, &log)
	if resp.Error != nil || !resp.Changed || len(f.names(project1)) != 0 {
		t.Fatalf("%+v %q", resp.Error, f.calls)
	}
	if entries, _ := os.ReadDir(req.Dir); len(entries) != 0 {
		t.Fatalf("files left: %v", entries)
	}
	text := log.String()
	c1, c2 := strings.Index(text, "delete compose.0123456789ab.yaml"), strings.Index(text, "delete compose.fedcba987654.yaml")
	env, state := strings.Index(text, "delete app.fedcba987654.env"), strings.Index(text, "delete state.json")
	if !strings.Contains(text, "env file app.0123456789ab.env not found") || c1 < 0 || c2 < 0 || env < c1 || env < c2 || state < env {
		t.Fatalf("log:\n%s", text)
	}
}

// I2: a release deletes the compose files it no longer needs before their
// env files.
func TestReleasePrunesComposeFilesBeforeEnvFiles(t *testing.T) {
	f := newFakeEngine()
	envParams := func(mode string) string {
		return strings.Replace(rollingParams, `"replicas": 2`, `"replicas": 2, "env": {"MODE": "`+mode+`"}`, 1)
	}
	req := shopRequest(t, "1", envParams("a"))
	mustOK(t, first(doRelease(t, f, req)), true)
	resp, log := doRelease(t, f, withParams(req, envParams("b")))
	mustOK(t, resp, true)
	lastCompose, firstEnv := strings.LastIndex(log, "delete compose."), strings.Index(log, "delete app.")
	if lastCompose < 0 || firstEnv < 0 || lastCompose > firstEnv {
		t.Fatalf("log:\n%s", log)
	}
}

// I5: killed in the drain wait, the next call waits only what is left of
// drain.wait and does not drain again.
func TestReleaseResumedDrainWaitsTheRemainder(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", rollingParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	v2 := withVersion(v1, "2")
	interrupt(t, f, v2, func(f *fakeEngine, cancel func()) {
		ticks := 0
		on(f, func() {
			if anyContainer(f, func(c *fakeContainer) bool { return c.drained }) {
				if ticks++; ticks == 5 { // two drains, then three ticks of the wait
					cancel()
				}
			}
		})
	})
	f.calls, f.sleeps = nil, nil
	mustOK(t, first(doRelease(t, f, v2)), true)
	// settle 5s, then 10s - 3s waited - 5s of settle
	if got := fmt.Sprint(f.sleeps); got != "[5s 2s]" {
		t.Fatalf("sleeps %s, calls %q", got, f.calls)
	}
	for _, c := range f.calls {
		if strings.HasPrefix(c, "exec ") {
			t.Fatalf("drained again: %q", f.calls)
		}
	}
	wantCompleted(t, v2)
}

// I5: killed after state.json recorded the drain, before the command ran:
// the next call runs it and waits all of drain.wait.
func TestReleaseDrainsAgainWhereTheCommandMayNotHaveRun(t *testing.T) {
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
	st.setDrained(idOf(t, f, project1+"-app-1"), nil)
	if err := writeState(v1.Dir, st, nil); err != nil {
		t.Fatal(err)
	}
	touch(t, filepath.Join(v1.Dir, r2.ComposeFile), r2.Compose)
	f.sleeps = nil
	mustOK(t, first(doRelease(t, f, v2)), true)
	callIndex(t, f.calls, "exec "+project1+"-app-1 touch /tmp/drain")
	if got := fmt.Sprint(f.sleeps); got != "[5s 10s]" {
		t.Fatalf("sleeps %s", got)
	}
	wantCompleted(t, v2)
}

// crashLoopParams is a service without a healthcheck and without a drain.
func crashLoopParams(strategy string) string {
	return `{"rollout": {"strategy": "` + strategy + `", "timeout": "60s", "settle": "3s"}, "drain": {"command": "", "wait": "0s"}, "stop_grace": "10s"}`
}

// A first release whose container exits at once and is restarted by docker:
// the container runs for a moment between two restarts, and it does not
// serve. It is removed, and the error and serves say the same.
func TestReleaseFirstCrashLoopIsRemoved(t *testing.T) {
	for _, strategy := range []string{"rolling", "recreate"} {
		t.Run(strategy, func(t *testing.T) {
			f := newFakeEngine()
			f.crashLoops[apiRef+":1"] = true
			req := shopRequest(t, "1", crashLoopParams(strategy))
			resp, _ := doRelease(t, f, req)
			if resp.Error == nil || !strings.HasPrefix(resp.Error.Message, "container "+project1+"-app-1 restarted: its state is ") ||
				!strings.HasSuffix(resp.Error.Message, "; the service is degraded: no instance serves") {
				t.Fatalf("%+v", resp.Error)
			}
			wantServes(t, resp, module.ServesNone) // rule 5, a first release
			if !resp.Changed || len(f.containers) != 0 {
				t.Fatalf("changed %v, containers %q", resp.Changed, f.names(project1))
			}
			if st, _ := readState(req.Dir); st.Target != nil || st.Completed != nil {
				t.Fatalf("state %+v %+v", st.Completed, st.Target)
			}

			// The next call starts from nothing.
			delete(f.crashLoops, apiRef+":1")
			mustOK(t, first(doRelease(t, f, req)), true)
			wantCompleted(t, req)
		})
	}
}

// A new version that crash-loops: with rolling the previous version keeps
// serving, with recreate it is started again; the container that runs
// between two restarts is never taken for a new version that serves.
func TestReleaseCrashLoopOfANewVersion(t *testing.T) {
	for strategy, want := range map[string]string{
		"rolling":  keepsServing,
		"recreate": "; the previous version was started again",
	} {
		t.Run(strategy, func(t *testing.T) {
			f := newFakeEngine()
			v1 := shopRequest(t, "1", crashLoopParams(strategy))
			mustOK(t, first(doRelease(t, f, v1)), true)
			f.crashLoops[apiRef+":2"] = true
			resp, _ := doRelease(t, f, withVersion(v1, "2"))
			if resp.Error == nil || !strings.Contains(resp.Error.Message, " restarted: its state is ") || !strings.HasSuffix(resp.Error.Message, want) {
				t.Fatalf("%+v", resp.Error)
			}
			wantServes(t, resp, module.ServesPrevious)
			if strings.Join(versions(f), ",") != "1" || f.containers[0].State != "running" {
				t.Fatalf("versions %q", versions(f))
			}
			wantCompleted(t, v1)
		})
	}
}

// The fake's crash loop: every look finds the container in the other
// state, and counts the restarts.
func TestFakeEngineCrashLoop(t *testing.T) {
	f := newFakeEngine()
	f.crashLoops[apiRef+":1"] = true
	seed(t, f, shopRequest(t, "1", `{}`), 1)
	ctx := context.Background()
	var seen []string
	for i := 0; i < 4; i++ {
		cs, _ := f.Containers(ctx, project1)
		seen = append(seen, fmt.Sprintf("%s %d", cs[0].State, cs[0].Restarts))
	}
	if got := strings.Join(seen, ", "); got != "restarting 1, running 1, restarting 2, running 2" {
		t.Fatalf("%s", got)
	}
}

// Rule 4 with the target in full touches nothing: the look it decides on
// is the one the error and serves come from, there is no later one that
// could find something else.
func TestReleaseRule4TargetAnswersFromOneLook(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", rollingParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	f.stopErr[project1+"-app-1"] = errors.New("docker stop failed: in the fake")
	readsAtLastChange := 0
	on(f, func() { readsAtLastChange = f.reads }) // under the lock of the fake
	resp, _ := doRelease(t, f, withVersion(v1, "2"))
	if resp.Error == nil || !strings.HasSuffix(resp.Error.Message, "; the new version serves with all 2 instances, the next release call removes the rest") {
		t.Fatalf("%+v", resp.Error)
	}
	wantServes(t, resp, module.ServesTarget)
	if got := f.reads - readsAtLastChange; got != 1 {
		t.Fatalf("%d looks at the containers after the failure, want 1", got)
	}
}

func TestDigestMigrationRecovery(t *testing.T) {
	f := newFakeEngine()
	req := shopRequest(t, "1", recreateParams)
	mustOK(t, first(doRelease(t, f, req)), true)
	req.Artifact.Digest = "sha256:" + strings.Repeat("a", 64)
	previous := imageName(req.Artifact)
	for _, c := range f.containers {
		c.ImageID = previous
	}
	if r := doStatus(t, f, req); !r.Converged || r.Digest != req.Artifact.Digest {
		t.Fatalf("migration status: %+v", r)
	}
	st, err := readState(req.Dir)
	if err != nil || st.Completed.ImageID != "" {
		t.Fatalf("status changed recovery state: %+v, %v", st, err)
	}
	// Approval runs release once to record the existing containers.
	mustOK(t, first(doRelease(t, f, req)), false)
	req.Artifact.Version = "2"
	req.Artifact.Digest = "sha256:" + strings.Repeat("b", 64)
	f.exits[imageName(req.Artifact)] = true
	wantServes(t, first(doRelease(t, f, req)), module.ServesPrevious)
	if len(f.containers) != 2 || f.containers[0].Image != previous || f.containers[1].Image != previous {
		t.Fatalf("recovery did not use %s", previous)
	}
}

func TestReleasePrunesDigestImagesByIdentity(t *testing.T) {
	f := newFakeEngine()
	req := shopRequest(t, "1", `{"keep_images":0}`)
	req.Artifact.Digest = "sha256:" + strings.Repeat("a", 64)
	kept := apiRef + "@sha256:" + strings.Repeat("b", 64)
	old := apiRef + "@sha256:" + strings.Repeat("c", 64)
	f.local[apiRef] = []string{imageName(req.Artifact), kept, old}
	f.containers = append(f.containers, &fakeContainer{project: "other", container: container{Image: apiRef + ":legacy", ImageID: kept, State: "exited"}})
	mustOK(t, first(doRelease(t, f, req)), true)
	callIndex(t, f.calls, "rmi "+old)
	if slices.Contains(f.calls, "rmi "+kept) || slices.Contains(f.calls, "rmi "+imageName(req.Artifact)) {
		t.Fatalf("pruned in-use image: %v", f.calls)
	}
}

func TestGuardedRetryKeepsPartialTarget(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", recreateParams)
	v1.Guarded = true
	mustOK(t, first(doRelease(t, f, v1)), true)
	v2 := withVersion(v1, "2")
	f.neverHealthy[apiRef+":2"] = true
	interrupt(t, f, v2, fakeKillPoints["after up"])
	f.containers[0].Health = "healthy"
	ready := f.containers[0].ID
	if resp, _ := doRelease(t, f, v2); resp.Error == nil {
		t.Fatal("one healthy replica passed")
	}
	if s := doStatus(t, f, v2); s.Error != nil || s.Converged || s.TargetServing == nil || *s.TargetServing != 1 {
		t.Fatalf("status %+v", s)
	}
	delete(f.neverHealthy, apiRef+":2")
	mustOK(t, first(doRelease(t, f, v2)), true)
	if len(f.containers) != 2 || f.containers[0].ID != ready {
		t.Fatalf("restarted healthy replica: %s", ids(f))
	}
}

func TestGuardedSupersessionSurvivesInterrupt(t *testing.T) {
	for _, next := range []string{"3", "1"} {
		t.Run(next, func(t *testing.T) {
			f := newFakeEngine()
			a := shopRequest(t, "1", rollingParams)
			a.Guarded = true
			mustOK(t, first(doRelease(t, f, a)), true)
			b := withVersion(a, "2")
			interrupt(t, f, b, fakeKillPoints["after up"])
			f.containers[2].Health = "healthy"
			f.containers[3].Health = "unhealthy"
			if servingOf(f, "2") != 1 {
				t.Fatal("expected a partial rollout")
			}
			c := withVersion(a, next)
			point := "after the target is recorded, before up"
			if next == "1" {
				point = "in the drain wait"
			}
			interrupt(t, f, c, fakeKillPoints[point])
			if s := doStatus(t, f, c); s.Error != nil || s.Converged {
				t.Fatalf("status after interruption: %+v %+v", s, s.Error)
			}
			if st, err := readState(c.Dir); err != nil || len(st.Superseded) != 2 {
				t.Fatalf("missing ownership: %+v %v", st.Superseded, err)
			}
			if r := first(doRelease(t, f, c)); r.Error != nil {
				t.Fatal(r.Error)
			}
			if st, err := readState(c.Dir); err != nil || len(st.Superseded) != 0 {
				t.Fatalf("stale ownership: %+v %v", st.Superseded, err)
			}
			if s := doStatus(t, f, c); s.Error != nil || !s.Converged || s.InProgress || len(f.containers) != 2 {
				t.Fatalf("retry: %+v", s)
			}
		})
	}
}
