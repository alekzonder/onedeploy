package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alekzonder/onedeploy/pkg/module"
)

const (
	// portsParams is a service that publishes a port: one container,
	// recreated.
	portsParams = `{"ports": ["127.0.0.1:8080:80"], "healthcheck": {"test": ["CMD", "true"]}, ` +
		`"drain": {"command": "touch /tmp/drain", "wait": "10s"}, "rollout": {"strategy": "recreate"}}`
	port8080 = "127.0.0.1:8080"
	port9090 = "127.0.0.1:9090"
)

// onPort9090 is params publishing the other port.
func onPort9090(params string) string { return strings.Replace(params, "8080", "9090", 1) }

// oneAtATime fails the test when two containers of the project run at
// once, or when docker refuses a port because a container still holds it.
func oneAtATime(t *testing.T, f *fakeEngine) {
	t.Helper()
	failed := false
	on(f, func() {
		running := 0
		for _, c := range f.containers {
			if c.project == project1 && c.State == "running" {
				running++
			}
		}
		if running > 1 && !failed {
			failed = true
			t.Errorf("%d containers run at once after %q", running, f.calls)
		}
	})
	t.Cleanup(func() { noBindFailure(t, f) })
}

// noBindFailure fails the test when a container was refused a port.
func noBindFailure(t *testing.T, f *fakeEngine) {
	t.Helper()
	for _, c := range f.calls {
		if strings.HasPrefix(c, "bind failed ") {
			t.Errorf("a container was started while another held its port: %q", f.calls)
		}
	}
}

// wantOnPort asserts that the project has one container, of the version,
// that it serves and that it holds the port of the host.
func wantOnPort(t *testing.T, f *fakeEngine, version, port string) {
	t.Helper()
	got := serving(f, project1)
	if len(f.names(project1)) != 1 || len(got) != 1 || got[0].version() != version {
		t.Fatalf("containers %q versions %q, want one of version %s; calls %q", f.names(project1), versions(f), version, f.calls)
	}
	if len(got[0].ports) != 1 || hostPort(got[0].ports[0]) != port {
		t.Fatalf("the container publishes %q, want %s", got[0].ports, port)
	}
}

// lastCall is the index of the last call with the prefix.
func lastCall(t *testing.T, calls []string, prefix string) int {
	t.Helper()
	for i := len(calls) - 1; i >= 0; i-- {
		if strings.HasPrefix(calls[i], prefix) {
			return i
		}
	}
	t.Fatalf("no %q in %q", prefix, calls)
	return -1
}

func countCalls(calls []string, prefix string) int {
	n := 0
	for _, c := range calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func TestPortsFirstRelease(t *testing.T) {
	f := newFakeEngine()
	oneAtATime(t, f)
	req := shopRequest(t, "1", portsParams)
	resp, _ := doRelease(t, f, req)
	mustOK(t, resp, true)
	wantOnPort(t, f, "1", port8080)
	wantCompleted(t, req)
	r := rendered1(t, req)
	if !strings.Contains(readFile(t, filepath.Join(req.Dir, r.ComposeFile)), "ports:\n            - 127.0.0.1:8080:80\n") {
		t.Fatalf("compose:\n%s", r.Compose)
	}

	f.calls = nil
	mustOK(t, first(doRelease(t, f, req)), false) // the same request changes nothing
	if countCalls(f.calls, "up ")+countCalls(f.calls, "stop ")+countCalls(f.calls, "rm ") != 0 {
		t.Fatalf("calls %q", f.calls)
	}
}

// A new version: the old container is stopped and removed, and only then is
// the new one started on its port.
func TestPortsNewVersion(t *testing.T) {
	f := newFakeEngine()
	oneAtATime(t, f)
	v1 := shopRequest(t, "1", portsParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	f.calls = nil

	v2 := withVersion(v1, "2")
	mustOK(t, first(doRelease(t, f, v2)), true)
	want := []string{
		"exec " + project1 + "-app-1 touch /tmp/drain",
		"stop " + project1 + "-app-1 10",
		"rm " + project1 + "-app-1",
		"up " + project1 + " 1",
		"images " + apiRef,
	}
	if strings.Join(f.calls, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls:\n%s\nwant:\n%s", strings.Join(f.calls, "\n"), strings.Join(want, "\n"))
	}
	wantOnPort(t, f, "2", port8080)
	wantCompleted(t, v2)
}

// A changed port is a new config hash: the container is recreated on the
// new port, with the same image.
func TestPortsChangedPortRecreates(t *testing.T) {
	f := newFakeEngine()
	oneAtATime(t, f)
	v1 := shopRequest(t, "1", portsParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	moved := withParams(v1, onPort9090(portsParams))
	if rendered1(t, moved).Hash == rendered1(t, v1).Hash {
		t.Fatal("the port did not change the config hash")
	}
	mustOK(t, first(doRelease(t, f, moved)), true)
	wantOnPort(t, f, "1", port9090)
	wantCompleted(t, moved)
}

// A failed new version: the previous one publishes the same port, so it is
// started only after the containers of the failed one are gone.
func TestPortsFailedVersionStartsThePreviousAfterTheNewIsGone(t *testing.T) {
	for _, tc := range []struct {
		name  string
		v2    func(v1 module.Request) module.Request
		setup func(f *fakeEngine)
		want  string // in the error
		binds int    // ports docker refused
	}{
		{"never healthy", nil, func(f *fakeEngine) { f.neverHealthy[apiRef+":2"] = true }, "did not become healthy", 0},
		{"exits", nil, func(f *fakeEngine) { f.exits[apiRef+":2"] = true }, "its state is exited", 0},
		{"its port is taken on the host", func(v1 module.Request) module.Request {
			return withParams(v1, onPort9090(portsParams))
		}, func(f *fakeEngine) { f.busyPorts[port9090] = true }, "Bind for " + port9090 + " failed: port is already allocated", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeEngine()
			if tc.binds == 0 {
				oneAtATime(t, f)
			}
			v1 := shopRequest(t, "1", portsParams)
			mustOK(t, first(doRelease(t, f, v1)), true)
			v2 := withVersion(v1, "2")
			if tc.v2 != nil {
				v2 = tc.v2(v2)
			}
			tc.setup(f)
			f.calls = nil

			resp, _ := doRelease(t, f, v2)
			if resp.Error == nil || !strings.Contains(resp.Error.Message, tc.want) ||
				!strings.HasSuffix(resp.Error.Message, "; the previous version was started again") {
				t.Fatalf("%+v", resp.Error)
			}
			wantServes(t, resp, module.ServesPrevious)
			if countCalls(f.calls, "up ") != 2 || countCalls(f.calls, "bind failed ") != tc.binds {
				t.Fatalf("calls %q", f.calls)
			}
			// The container of version 2 took the name of the one it
			// replaced: its removal is the last one, before the second up.
			if rm, up := lastCall(t, f.calls, "rm "+project1+"-app-1"), lastCall(t, f.calls, "up "); rm > up {
				t.Fatalf("the previous version started before the failed one was removed: %q", f.calls)
			}
			ticks(f, 2)
			wantOnPort(t, f, "1", port8080)
			wantCompleted(t, v1)
		})
	}
}

// When the failed container cannot be removed it may still hold the port:
// the previous version is not started.
func TestPortsPreviousIsNotStartedWhenTheFailedOneStays(t *testing.T) {
	f := newFakeEngine()
	oneAtATime(t, f)
	v1 := shopRequest(t, "1", portsParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	f.neverHealthy[apiRef+":2"] = true
	on(f, func() {
		if count(f, "2") > 0 {
			f.removeErr[project1+"-app-1"] = errors.New("docker rm failed: in the fake")
		}
	})
	f.calls = nil

	resp, _ := doRelease(t, f, withVersion(v1, "2"))
	if resp.Error == nil || !strings.Contains(resp.Error.Message, "cannot remove the containers to start the previous version: docker rm failed: in the fake") {
		t.Fatalf("%+v", resp.Error)
	}
	if countCalls(f.calls, "up ") != 1 || strings.Join(versions(f), ",") != "2" {
		t.Fatalf("calls %q versions %q", f.calls, versions(f))
	}
}

// A first release whose port is taken on the host leaves nothing behind,
// and the next one starts from nothing.
func TestPortsFailedFirstRelease(t *testing.T) {
	f := newFakeEngine()
	f.busyPorts[port8080] = true
	req := shopRequest(t, "1", portsParams)
	resp, _ := doRelease(t, f, req)
	if resp.Error == nil || !strings.Contains(resp.Error.Message, "port is already allocated") ||
		!strings.HasSuffix(resp.Error.Message, "; the service is degraded: no instance serves") {
		t.Fatalf("%+v", resp.Error)
	}
	wantServes(t, resp, module.ServesNone)
	if len(f.containers) != 0 {
		t.Fatalf("containers %q", f.names(project1))
	}

	delete(f.busyPorts, port8080)
	f.calls = nil
	mustOK(t, first(doRelease(t, f, req)), true)
	noBindFailure(t, f)
	wantOnPort(t, f, "1", port8080)
}

// A repair: the container that is replaced holds the port, so it goes
// before its replacement starts.
func TestPortsRepairRemovesTheBrokenContainerFirst(t *testing.T) {
	f := newFakeEngine()
	oneAtATime(t, f)
	req := shopRequest(t, "1", portsParams)
	mustOK(t, first(doRelease(t, f, req)), true)
	f.containers[0].Health = "unhealthy"
	broken := f.containers[0].ID
	f.calls = nil

	mustOK(t, first(doRelease(t, f, req)), true)
	if rm, up := callIndex(t, f.calls, "rm "+project1+"-app-1"), callIndex(t, f.calls, "up "+project1+" 1"); rm > up {
		t.Fatalf("calls %q", f.calls)
	}
	wantOnPort(t, f, "1", port8080)
	if f.containers[0].ID == broken {
		t.Fatal("the unhealthy container was not replaced")
	}
	wantCompleted(t, req)
}

// A killed release of a new version: the same request again completes it,
// the request of the previous version brings that one back, and at no
// point does a container start while another holds the port.
func TestPortsConvergeAfterEveryKillPoint(t *testing.T) {
	for name, arm := range fakeKillPoints {
		if name == "in settle" {
			continue // recreate does not settle
		}
		for _, next := range []string{"2", "1"} {
			t.Run(name+", then version "+next, func(t *testing.T) {
				f := newFakeEngine()
				oneAtATime(t, f)
				v1 := shopRequest(t, "1", portsParams)
				mustOK(t, first(doRelease(t, f, v1)), true)
				interrupt(t, f, withVersion(v1, "2"), arm)

				req := withVersion(v1, next)
				resp, _ := doRelease(t, f, req)
				mustOK(t, resp, resp.Changed)
				wantOnPort(t, f, next, port8080)
				wantCompleted(t, req)
			})
		}
	}
}

// A new container that a killed call left and that turned unhealthy holds
// the port: the next call removes it before it starts another.
func TestPortsUnhealthyTargetOfAKilledCallIsReplaced(t *testing.T) {
	f := newFakeEngine()
	oneAtATime(t, f)
	v1 := shopRequest(t, "1", portsParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	v2 := withVersion(v1, "2")
	f.neverHealthy[apiRef+":2"] = true
	interrupt(t, f, v2, fakeKillPoints["after up"])
	ticks(f, unhealthyAfter)
	if len(f.containers) != 1 || f.containers[0].version() != "2" || f.containers[0].Health != "unhealthy" {
		t.Fatalf("containers %+v", f.containers)
	}
	delete(f.neverHealthy, apiRef+":2")
	f.calls = nil

	mustOK(t, first(doRelease(t, f, v2)), true)
	if rm, up := callIndex(t, f.calls, "rm "+project1+"-app-1"), callIndex(t, f.calls, "up "+project1+" 1"); rm > up {
		t.Fatalf("calls %q", f.calls)
	}
	wantOnPort(t, f, "2", port8080)
	wantCompleted(t, v2)
}

// A service that ran with a rolling rollout gets ports: its containers go
// first; when the new version fails they come back, as many as there were.
func TestPortsAddedToARollingService(t *testing.T) {
	t.Run("released", func(t *testing.T) {
		f := newFakeEngine()
		v1 := shopRequest(t, "1", rollingParams)
		mustOK(t, first(doRelease(t, f, v1)), true)
		v2 := withVersion(withParams(v1, portsParams), "2")
		mustOK(t, first(doRelease(t, f, v2)), true)
		noBindFailure(t, f)
		wantOnPort(t, f, "2", port8080)
		wantCompleted(t, v2)
	})
	t.Run("failed", func(t *testing.T) {
		f := newFakeEngine()
		v1 := shopRequest(t, "1", rollingParams)
		mustOK(t, first(doRelease(t, f, v1)), true)
		f.neverHealthy[apiRef+":2"] = true
		resp, _ := doRelease(t, f, withVersion(withParams(v1, portsParams), "2"))
		if resp.Error == nil || !strings.HasSuffix(resp.Error.Message, "; the previous version was started again") {
			t.Fatalf("%+v", resp.Error)
		}
		noBindFailure(t, f)
		wantV1Back(t, f, v1)
	})
}

// A service that drops its ports for a rolling rollout: the new containers
// publish nothing, so they start beside the old one.
func TestPortsDroppedForARollingRollout(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", portsParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	keepServing(t, f, 1)
	v2 := withVersion(withParams(v1, rollingParams), "2")
	mustOK(t, first(doRelease(t, f, v2)), true)
	noBindFailure(t, f)
	if len(serving(f, project1)) != 2 || strings.Join(versions(f), ",") != "2,2" {
		t.Fatalf("versions %q", versions(f))
	}
	wantCompleted(t, v2)
}

// The fake holds a port as docker does: a second container of the port is
// created and not started, and a stopped one gives the port back.
func TestFakeEnginePorts(t *testing.T) {
	f := newFakeEngine()
	ctx := context.Background()
	req := shopRequest(t, "1", portsParams)
	seed(t, f, req, 1)
	dir := t.TempDir()
	touch(t, filepath.Join(dir, "compose.yaml"), rendered1(t, req).Compose)
	err := f.ComposeUp(ctx, dir, project1, "compose.yaml", 2, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "Bind for "+port8080+" failed: port is already allocated") {
		t.Fatalf("%v", err)
	}
	cs, _ := f.Containers(ctx, project1)
	if len(cs) != 2 || cs[0].State != "running" || cs[1].State != "created" {
		t.Fatalf("%+v", cs)
	}
	// Another project of the same port is refused too.
	other := req
	other.Service = "web"
	otherDir := t.TempDir()
	touch(t, filepath.Join(otherDir, "compose.yaml"), rendered1(t, other).Compose)
	if err := f.ComposeUp(ctx, otherDir, project(other), "compose.yaml", 1, io.Discard); err == nil {
		t.Fatal("two projects hold one port")
	}
	if err := f.Stop(ctx, cs[0].ID, 0); err != nil {
		t.Fatal(err)
	}
	if err := f.Remove(ctx, cs[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := f.ComposeUp(ctx, dir, project1, "compose.yaml", 1, io.Discard); err != nil {
		t.Fatalf("the created container starts once the port is free: %v", err)
	}
	if cs, _ = f.Containers(ctx, project1); len(cs) != 1 || cs[0].State != "running" {
		t.Fatalf("%+v", cs)
	}
	if hostPort("8080:80") != "8080" || hostPort("80") != "" || hostPort("[::1]:8080:80") != "[::1]:8080" {
		t.Fatal("hostPort")
	}
}

// Params that would run two containers on one port are refused by every
// command before it asks docker anything.
func TestPortsRefusedBeforeAnythingRuns(t *testing.T) {
	recreate := `"rollout": {"strategy": "recreate"}`
	for _, tc := range []struct {
		name, params, slot, want string
	}{
		{"rolling", `{"ports": ["8080:80"]}`, "", "invalid params: ports needs rollout.strategy recreate"},
		{"rolling by name", `{"ports": ["8080:80"], "rollout": {"strategy": "rolling"}}`, "", "invalid params: ports needs rollout.strategy recreate"},
		{"a scale request", `{"ports": ["8080:80"], "replicas": 2, ` + recreate + `}`, "", "invalid params: ports needs replicas 1"},
		{"a slot", `{"ports": ["8080:80"], ` + recreate + `}`, "14",
			"invalid params: ports needs a request without a slot: the versions of a keep_versions service run side by side"},
		{"an empty string", `{"ports": ["8080:80", ""], ` + recreate + `}`, "", "invalid params: ports must not contain an empty string"},
		{"extra", `{"extra": {"ports": ["8080:80"]}, ` + recreate + `}`, "",
			"invalid params: extra.ports: the module sets this key itself; for ports use the ports param"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeEngine()
			f.inspect[apiRef+":14"] = remoteImage{Digest: "sha256:aaa"}
			req := shopRequest(t, "14", tc.params)
			req.Slot = tc.slot
			ctx := context.Background()

			if resp := check(ctx, f, req, io.Discard); resp.Error == nil || resp.Error.Message != tc.want || resp.Artifact != nil || resp.Missing {
				t.Errorf("check: %+v %+v", resp, resp.Error)
			}
			if resp := prepare(ctx, f, req, io.Discard); resp.Error == nil || resp.Error.Message != tc.want || resp.Changed {
				t.Errorf("prepare: %+v %+v", resp, resp.Error)
			}
			// release (main) reads the params of the request first.
			if _, err := requestParams(req); err == nil || err.Error() != tc.want {
				t.Errorf("release: %v", err)
			}
			// Whoever decoded the params, a release renders before it
			// touches anything.
			if p, err := decodeParams(req.Params); err == nil {
				resp := release(ctx, f, req, p, io.Discard, fakeClock{f})
				if resp.Error == nil || resp.Error.Message != tc.want || resp.Changed || resp.Serves != "" {
					t.Errorf("release: %+v %+v", resp, resp.Error)
				}
			}
			if len(f.calls) != 0 || f.reads != 0 {
				t.Errorf("docker was asked: calls %q reads %d", f.calls, f.reads)
			}
			if entries, _ := os.ReadDir(req.Dir); len(entries) != 0 {
				t.Errorf("files %v", entries)
			}
			// status only reads, and refuses the same params.
			if resp := doStatus(t, f, req); resp.Error == nil || resp.Error.Message != tc.want {
				t.Errorf("status: %+v %+v", resp, resp.Error)
			}
		})
	}
}

// A scale request for a service that publishes ports is refused and leaves
// the container as it is.
func TestPortsScaleRequestIsRefused(t *testing.T) {
	f := newFakeEngine()
	one := shopRequest(t, "1", portsParams)
	mustOK(t, first(doRelease(t, f, one)), true)
	f.inspect[apiRef+":1"] = remoteImage{Digest: "sha256:aaa"}
	f.calls = nil
	two := withParams(one, strings.Replace(portsParams, `{"ports"`, `{"replicas": 2, "ports"`, 1))
	const want = "invalid params: ports needs replicas 1"

	if resp := check(context.Background(), f, two, io.Discard); resp.Error == nil || resp.Error.Message != want {
		t.Fatalf("check: %+v", resp.Error)
	}
	if _, err := requestParams(two); err == nil || err.Error() != want {
		t.Fatalf("release: %v", err)
	}
	if resp := doStatus(t, f, two); resp.Error == nil || resp.Error.Message != want {
		t.Fatalf("status: %+v", resp.Error)
	}
	if len(f.calls) != 0 {
		t.Fatalf("calls %q", f.calls)
	}
	wantOnPort(t, f, "1", port8080)
	if resp := doStatus(t, f, one); resp.Error != nil || !resp.Converged || resp.Wanted != 1 || resp.Serving != 1 {
		t.Fatalf("status: %+v", resp)
	}
}

// check answers for a service with ports as for any recreate service.
func TestCheckWithPorts(t *testing.T) {
	f := newFakeEngine()
	f.inspect[apiRef+":14"] = remoteImage{Digest: "sha256:aaa"}
	resp := check(context.Background(), f, shopRequest(t, "14", portsParams), io.Discard)
	if resp.Error != nil || resp.Artifact == nil || !resp.Downtime {
		t.Fatalf("%+v %+v", resp, resp.Error)
	}
}

// remove gives the port back: the service can be released again, and
// another service can take the port.
func TestPortsRemove(t *testing.T) {
	f := newFakeEngine()
	oneAtATime(t, f)
	req := shopRequest(t, "1", portsParams)
	mustOK(t, first(doRelease(t, f, req)), true)
	resp := remove(context.Background(), f, req, io.Discard)
	if resp.Error != nil || !resp.Changed {
		t.Fatalf("%+v", resp.Error)
	}
	if entries, _ := os.ReadDir(req.Dir); len(entries) != 0 || len(f.containers) != 0 {
		t.Fatalf("files %v containers %q", entries, f.names(project1))
	}
	// Params that are no longer valid do not stop a remove.
	bad := withParams(req, `{"ports": ["127.0.0.1:8080:80"], "replicas": 2}`)
	if resp := remove(context.Background(), f, bad, io.Discard); resp.Error != nil || resp.Changed {
		t.Fatalf("%+v", resp)
	}

	mustOK(t, first(doRelease(t, f, req)), true)
	wantOnPort(t, f, "1", port8080)
}
