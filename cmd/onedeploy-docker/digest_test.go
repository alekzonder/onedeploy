package main

import (
	"context"
	"io"
	"strings"
	"testing"
)

func TestDigestRelease(t *testing.T) {
	f := newFakeEngine()
	req := shopRequest(t, "1", rollingParams)
	req.Artifact.Digest = "sha256:" + strings.Repeat("a", 64)
	image := req.Artifact.Ref + "@" + req.Artifact.Digest
	ctx := context.Background()
	f.inspect[image] = remoteImage{Digest: req.Artifact.Digest}
	if r := check(ctx, f, req, io.Discard); r.Error != nil || r.Artifact.Digest != req.Artifact.Digest {
		t.Fatalf("check: %+v", r.Error)
	}
	mustOK(t, prepare(ctx, f, req, io.Discard), false)
	callIndex(t, f.calls, "pull "+image)
	resp, _ := doRelease(t, f, req)
	mustOK(t, resp, true)
	if f.containers[0].Image != image {
		t.Fatal(f.containers[0].Image)
	}
	if r := status(ctx, f, req, io.Discard); !r.Converged || r.Digest != req.Artifact.Digest {
		t.Fatalf("status: %+v", r)
	}
}

func TestDigestMigration(t *testing.T) {
	f := newFakeEngine()
	req := shopRequest(t, "1", rollingParams)
	resp, _ := doRelease(t, f, req)
	mustOK(t, resp, true)
	req.Artifact.Digest = "sha256:" + strings.Repeat("a", 64)
	if r := status(context.Background(), f, req, io.Discard); r.Converged || r.Error == nil {
		t.Fatal("accepted version and labels without matching image")
	}
	if r, _ := doRelease(t, f, req); r.Error == nil || r.Changed {
		t.Fatal("mutated before verification")
	}
	for _, c := range f.containers {
		c.ImageID = imageName(req.Artifact)
	}
	if r := status(context.Background(), f, req, io.Discard); !r.Converged || r.Digest != req.Artifact.Digest {
		t.Fatalf("matching legacy containers: %+v", r)
	}
	resp, _ = doRelease(t, f, req)
	mustOK(t, resp, false)
	f.containers[1].ImageID = "wrong"
	if r := status(context.Background(), f, req, io.Discard); r.Converged || r.Digest != "" {
		t.Fatal("accepted mixed images")
	}
}

func TestDigestReadiness(t *testing.T) {
	f := newFakeEngine()
	req := shopRequest(t, "1", rollingParams)
	req.Artifact.Digest = "sha256:" + strings.Repeat("a", 64)
	f.observe = func() {
		if len(f.containers) > 0 {
			f.containers[0].ImageID = "different"
		}
	}
	if r, _ := doRelease(t, f, req); r.Error == nil || !strings.Contains(r.Error.Message, "image digest") {
		t.Fatalf("accepted a different image: %+v", r)
	}
}

func TestDigestRecovery(t *testing.T) {
	for _, verified := range []bool{false, true} {
		f := newFakeEngine()
		req := shopRequest(t, "1", recreateParams)
		if verified {
			req.Artifact.Digest = "sha256:" + strings.Repeat("a", 64)
		}
		r, _ := doRelease(t, f, req)
		mustOK(t, r, true)
		req.Artifact.Version = "2"
		req.Artifact.Digest = "sha256:" + strings.Repeat("b", 64)
		f.exits[imageName(req.Artifact)] = true
		r, _ = doRelease(t, f, req)
		if r.Error == nil {
			t.Fatal("failed release succeeded")
		}
		if verified {
			wantServes(t, r, "previous")
		} else if len(f.containers) != 0 || !strings.Contains(r.Error.Message, "without a verified digest") {
			t.Fatalf("legacy fallback: %v %+v", versions(f), r.Error)
		}
	}
}
