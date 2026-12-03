package main

import (
	"bytes"
	"context"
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

func (c fakeClock) Now() time.Time { return c.f.now }

func (c fakeClock) Sleep(ctx context.Context, d time.Duration) error {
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

func noNextFiles(t *testing.T, dir string) {
	t.Helper()
	for _, name := range []string{"compose.next.yaml", "app.env.next"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("%s is left: %v", name, err)
		}
	}
}

func TestReleaseFirst(t *testing.T) {
	f := newFakeEngine()
	req := shopRequest(t, "1", rollingParams)
	resp, log := doRelease(t, f, req)
	mustOK(t, resp, true)
	if got := serving(f, project1); len(got) != 2 || got[0].version() != "1" || got[1].version() != "1" {
		t.Fatalf("containers %q", f.names(project1))
	}
	r := rendered1(t, req)
	if readFile(t, filepath.Join(req.Dir, "compose.yaml")) != r.Compose || readFile(t, filepath.Join(req.Dir, "app.env")) != r.Env {
		t.Fatal("compose.yaml and app.env are those of the release")
	}
	noNextFiles(t, req.Dir)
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
	noNextFiles(t, req.Dir)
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
	if readFile(t, filepath.Join(v1.Dir, "compose.prev.yaml")) != rendered1(t, v1).Compose ||
		readFile(t, filepath.Join(v1.Dir, "compose.yaml")) != rendered1(t, v2).Compose {
		t.Fatal("compose.yaml is v2's, compose.prev.yaml v1's")
	}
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
	if got := serving(f, project1); len(got) != 2 || strings.Join(versions(f), ",") != "1,1" {
		t.Fatalf("containers %q versions %q", f.names(project1), versions(f))
	}
	if readFile(t, filepath.Join(v1.Dir, "compose.yaml")) != rendered1(t, v1).Compose {
		t.Fatal("compose.yaml is v1's again")
	}
	noNextFiles(t, v1.Dir)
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
	if readFile(t, filepath.Join(v1.Dir, "compose.yaml")) != rendered1(t, v2).Compose {
		t.Fatal("compose.yaml is v2's")
	}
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
		"stop " + project1 + "-app-1 10",
		"rm " + project1 + "-app-1",
		"stop " + project1 + "-app-2 10",
		"rm " + project1 + "-app-2",
		"up " + project1 + " 2",
		"images " + apiRef,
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
	if strings.Join(versions(f), ",") != "1,1" {
		t.Fatalf("versions %q", versions(f))
	}
	for _, c := range f.containers {
		if c.State != "running" {
			t.Fatalf("%+v", c)
		}
	}
	if readFile(t, filepath.Join(v1.Dir, "compose.yaml")) != rendered1(t, v1).Compose {
		t.Fatal("compose.yaml is v1's again")
	}
}

func TestReleaseFailsOnMissingSecretFileBeforeTouching(t *testing.T) {
	f := newFakeEngine()
	req := shopRequest(t, "1", rollingParams)
	req.Secrets = map[string]int{"db_password": 1}
	resp, _ := doRelease(t, f, req)
	if resp.Error == nil || resp.Error.Message != "secret db_password: file is missing" || resp.Changed {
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
	if !strings.Contains(readFile(t, filepath.Join(a.Dir, "app.env")), "MODE=b") {
		t.Fatal("app.env is the new one")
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
	// A release interrupted before it promoted its files leaves *.next.
	if err := (&releaser{req: withVersion(v1, "3"), r: rendered1(t, withVersion(v1, "3"))}).writeNext(); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(v1.Dir); len(entries) != 6 {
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
	r := rendered1(t, v1)
	if readFile(t, filepath.Join(v1.Dir, "compose.yaml")) != r.Compose || readFile(t, filepath.Join(v1.Dir, "app.env")) != r.Env {
		t.Fatal("the files are those of v1, which runs")
	}
}
