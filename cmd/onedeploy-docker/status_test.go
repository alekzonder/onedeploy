package main

import (
	"context"
	"io"
	"path/filepath"
	"testing"

	"github.com/alekzonder/onedeploy/pkg/module"
)

func doStatus(t *testing.T, f *fakeEngine, req module.Request) module.StatusResponse {
	t.Helper()
	return status(context.Background(), f, req, io.Discard)
}

// asked is a status request of a core that only asks what is there.
func asked(req module.Request) module.Request {
	req.Artifact, req.Params = module.Artifact{}, nil
	return req
}

func TestStatusAbsent(t *testing.T) {
	f := newFakeEngine()
	resp := doStatus(t, f, shopRequest(t, "14", withHealthcheck))
	if resp.Error != nil || resp.Present || resp.Version != "" || resp.Instances == nil || len(resp.Instances) != 0 ||
		resp.Wanted != 2 || resp.Serving != 0 || resp.Converged || resp.InProgress {
		t.Fatalf("%+v", resp)
	}
}

// P3: status reports the completed release and whether the request is
// what runs.
func TestStatusAfterRelease(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", rollingParams)
	v1.Artifact.Revision = "9f8e7d6c"
	mustOK(t, first(doRelease(t, f, v1)), true)
	other := shopRequest(t, "99", withHealthcheck) // another project is not this service
	other.Service = "web"
	seed(t, f, other, 1)
	hash := rendered1(t, v1).Hash

	resp := doStatus(t, f, v1)
	if resp.Error != nil || !resp.Present || resp.Version != "1" || resp.Revision != "9f8e7d6c" || resp.ConfigHash != hash ||
		resp.Wanted != 2 || resp.Serving != 2 || !resp.Converged || resp.InProgress || len(resp.Instances) != 2 {
		t.Fatalf("%+v", resp)
	}
	for _, in := range resp.Instances {
		if !in.Serving || in.Version != "1" || in.ConfigHash != hash || in.Health != "healthy" || in.State != "running" || in.ID == "" {
			t.Fatalf("%+v", in)
		}
	}
	if resp.Instances[0].Name != project1+"-app-1" || resp.Instances[1].Name != project1+"-app-2" {
		t.Fatalf("not sorted by name: %+v", resp.Instances)
	}
}

// P3: what is not exactly the request is not converged.
func TestStatusConvergedOnlyForTheRequest(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", rollingParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	hash := rendered1(t, v1).Hash
	if resp := doStatus(t, f, asked(v1)); resp.Error != nil || resp.Converged || resp.Wanted != 2 || resp.Serving != 2 || resp.Version != "1" {
		t.Fatalf("without an artifact: %+v", resp)
	}
	if resp := doStatus(t, f, withVersion(v1, "2")); resp.Converged || resp.Version != "1" {
		t.Fatalf("another version: %+v", resp)
	}
	three := withParams(v1, `{"replicas": 3, "healthcheck": {"test": ["CMD", "true"]}, "drain": {"command": "touch /tmp/drain", "wait": "10s"}}`)
	if resp := doStatus(t, f, three); resp.Converged || resp.Wanted != 3 || resp.ConfigHash != hash {
		t.Fatalf("another replicas: %+v", resp)
	}
	f.containers[0].Health = "unhealthy"
	if resp := doStatus(t, f, v1); resp.Converged || resp.Serving != 1 || resp.Instances[0].Serving {
		t.Fatalf("one unhealthy: %+v", resp)
	}
}

func TestStatusDuringAnInterruptedRelease(t *testing.T) {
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
	resp := doStatus(t, f, v2)
	if resp.Error != nil || !resp.InProgress || resp.Version != "1" || resp.Converged || resp.Serving != 3 || resp.Instances[0].Serving {
		t.Fatalf("%+v", resp)
	}
	if resp := doStatus(t, f, v1); resp.Converged {
		t.Fatalf("the completed version with a release in progress: %+v", resp)
	}
}

func TestStatusContainersWithoutState(t *testing.T) {
	f := newFakeEngine()
	req := shopRequest(t, "14", withHealthcheck)
	seed(t, f, req, 2)
	for _, c := range f.containers {
		c.State = "exited"
	}
	resp := doStatus(t, f, asked(req))
	if resp.Error != nil || !resp.Present || resp.Version != "" || resp.Wanted != 0 || resp.Serving != 0 || len(resp.Instances) != 2 {
		t.Fatalf("%+v", resp)
	}
}

func TestStatusCompletedWithoutContainers(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", rollingParams)
	mustOK(t, first(doRelease(t, f, v1)), true)
	f.containers = nil
	resp := doStatus(t, f, v1)
	if resp.Error != nil || !resp.Present || resp.Version != "1" || resp.Serving != 0 || resp.Converged {
		t.Fatalf("%+v", resp)
	}
}

func TestStatusReportsABadState(t *testing.T) {
	f := newFakeEngine()
	req := shopRequest(t, "1", rollingParams)
	touch(t, filepath.Join(req.Dir, stateFile), "{")
	resp := doStatus(t, f, req)
	if resp.Error == nil || resp.Present || len(resp.Instances) != 0 {
		t.Fatalf("%+v", resp)
	}
}

// Important 2: a request that names an artifact describes a whole service:
// without params it wants the defaults. Only a request without an artifact
// takes wanted from the completed release.
func TestStatusWantedComesFromTheRequest(t *testing.T) {
	f := newFakeEngine()
	v1 := shopRequest(t, "1", `{"replicas": 2}`)
	mustOK(t, first(doRelease(t, f, v1)), true)
	for _, params := range []string{"", "null", "{}"} {
		req := withParams(v1, params)
		if params == "" {
			req.Params = nil
		}
		if resp := doStatus(t, f, req); resp.Error != nil || resp.Wanted != 1 || resp.Converged || resp.Serving != 2 {
			t.Fatalf("params %q: %+v", params, resp)
		}
	}
	if resp := doStatus(t, f, v1); resp.Error != nil || resp.Wanted != 2 || !resp.Converged {
		t.Fatalf("the released params: %+v", resp)
	}
	if resp := doStatus(t, f, asked(v1)); resp.Error != nil || resp.Wanted != 2 || resp.Converged {
		t.Fatalf("without an artifact: %+v", resp)
	}
}

func TestGuardedPartialRepair(t *testing.T) {
	f := newFakeEngine()
	req := shopRequest(t, "1", rollingParams)
	req.Guarded = true
	mustOK(t, first(doRelease(t, f, req)), true)
	f.containers[1].Health = "unhealthy"
	firstID := f.containers[0].ID
	if s := doStatus(t, f, req); s.Converged || s.TargetServing == nil || *s.TargetServing != 1 {
		t.Fatalf("partial %+v", s)
	}
	mustOK(t, first(doRelease(t, f, req)), true)
	if len(f.containers) != 2 || f.containers[0].ID != firstID {
		t.Fatal("healthy replica replaced")
	}
	seed(t, f, withVersion(req, "3"), 4)
	if resp := remove(t.Context(), f, req, io.Discard); resp.Error == nil || len(f.containers) != 4 {
		t.Fatalf("unapproved removal %+v", resp)
	}
}

func TestGuardedRemoveRejectsUnknownPartial(t *testing.T) {
	f := newFakeEngine()
	req := shopRequest(t, "1", rollingParams)
	req.Guarded = true
	interrupt(t, f, withVersion(req, "2"), fakeKillPoints["after up"])
	before := ids(f)
	if r := remove(t.Context(), f, asked(req), io.Discard); r.Error == nil || before == "" || ids(f) != before {
		t.Fatalf("unapproved removal %+v, before %q after %q", r, before, ids(f))
	}
}
