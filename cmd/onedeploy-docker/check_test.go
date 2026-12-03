package main

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"
	"time"
)

// P6, P8: check says whether a release stops the service and how long it
// may take.
func TestCheckDowntimeAndReleaseTimeout(t *testing.T) {
	f := newFakeEngine()
	f.inspect[apiRef+":14"] = remoteImage{Digest: "sha256:aaa"}
	resp := check(context.Background(), f, shopRequest(t, "14", withHealthcheck), io.Discard)
	// 2x120s + 5s + 2x(10s + 10s) + 60s
	if resp.Error != nil || resp.Downtime || resp.ReleaseTimeoutMS != 345000 {
		t.Fatalf("%+v", resp)
	}
	resp = check(context.Background(), f, shopRequest(t, "14", recreateParams), io.Discard)
	if resp.Error != nil || !resp.Downtime || resp.ReleaseTimeoutMS != 345000 {
		t.Fatalf("%+v", resp)
	}
	p := `{"rollout": {"timeout": "1m", "settle": "1s"}, "drain": {"wait": "0s"}, "stop_grace": "30s"}`
	resp = check(context.Background(), f, shopRequest(t, "14", p), io.Discard)
	if want := (2*time.Minute + time.Second + 2*30*time.Second + time.Minute).Milliseconds(); resp.ReleaseTimeoutMS != want {
		t.Fatalf("%d, want %d", resp.ReleaseTimeoutMS, want)
	}
}

// M14: check warns about what a release will need on the host.
func TestCheckWarnsAboutTheHost(t *testing.T) {
	f := newFakeEngine()
	f.inspect[apiRef+":14"] = remoteImage{Digest: "sha256:aaa"}
	f.networks["edge"] = true
	f.composeVersion = "2.29.7"
	p := `{"networks": ["edge", "internal"], "healthcheck": {"test": ["CMD", "true"], "interval": "5s", "retries": 3},
		"drain": {"command": "touch /tmp/drain", "wait": "15s"}}`
	resp := check(context.Background(), f, shopRequest(t, "14", p), io.Discard)
	want := []string{
		"network internal does not exist on this host",
		"drain.wait 15s is not above healthcheck interval x retries (15s): a proxy may still send traffic to a drained container when it stops",
		"docker compose 2.29.7 is older than 2.30.0, which the module needs (env_file format raw)",
	}
	if resp.Error != nil || resp.Artifact == nil || !slices.Equal(resp.Warnings, want) {
		t.Fatalf("%+v\n%s", resp, strings.Join(resp.Warnings, "\n"))
	}
	f.composeVersion = "2.30.0"
	f.networks["internal"] = true
	p = strings.Replace(p, `"wait": "15s"`, `"wait": "16s"`, 1)
	if resp := check(context.Background(), f, shopRequest(t, "14", p), io.Discard); len(resp.Warnings) != 0 {
		t.Fatalf("%q", resp.Warnings)
	}
}

func TestVersionBefore(t *testing.T) {
	for _, c := range []struct {
		v    string
		want bool
	}{{"2.29.7", true}, {"2.30.0", false}, {"2.30.0-desktop.1", false}, {"5.6.1", false}, {"1.99", true}, {"x", false}} {
		if got := versionBefore(c.v, "2.30.0"); got != c.want {
			t.Errorf("%s: %v", c.v, got)
		}
	}
}
