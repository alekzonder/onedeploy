package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/pkg/module"
)

const withHealthcheck = `{"replicas": 2, "healthcheck": {"test": ["CMD", "true"]}}`

func shopRequest(t *testing.T, version, params string) module.Request {
	t.Helper()
	dir := t.TempDir()
	return module.Request{
		Protocol:    module.ProtocolVersion,
		Product:     "shop",
		Environment: "prod",
		Service:     "api",
		Artifact:    module.Artifact{Ref: apiRef, Version: version},
		Params:      json.RawMessage(params),
		Dir:         dir,
		SecretsDir:  filepath.Join(dir, "secrets"),
	}
}

// seed starts n containers of the request as a release would, in a
// directory of its own, and makes them healthy.
func seed(t *testing.T, f *fakeEngine, req module.Request, n int) {
	t.Helper()
	p, err := decodeParams(req.Params)
	if err != nil {
		t.Fatal(err)
	}
	r, err := render(req, p)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	touch(t, filepath.Join(dir, "compose.yaml"), r.Compose)
	if err := f.ComposeUp(context.Background(), dir, project(req), "compose.yaml", n, io.Discard); err != nil {
		t.Fatal(err)
	}
	f.tick()
	f.calls = nil
}

func TestCheckFound(t *testing.T) {
	f := newFakeEngine()
	f.inspect[apiRef+":14"] = remoteImage{Digest: "sha256:aaa", Labels: map[string]string{"org.opencontainers.image.revision": "9f8e7d6c"}}
	resp := check(context.Background(), f, shopRequest(t, "14", withHealthcheck), io.Discard)
	want := module.Artifact{Ref: apiRef, Version: "14", Revision: "9f8e7d6c", Digest: "sha256:aaa"}
	if resp.Error != nil || resp.Missing || resp.Artifact == nil || *resp.Artifact != want || len(resp.Warnings) != 0 {
		t.Fatalf("%+v %+v %+v", resp, resp.Artifact, resp.Error)
	}
}

func TestCheckDistinguishesUnreachableFromMissing(t *testing.T) {
	f := newFakeEngine()
	resp := check(context.Background(), f, shopRequest(t, "15", withHealthcheck), io.Discard)
	if !resp.Missing || resp.Artifact != nil || resp.Error == nil || resp.Error.Message != "image "+apiRef+":15 does not exist" {
		t.Fatalf("missing: %+v %+v", resp, resp.Error)
	}

	f.inspectErr = errors.New("ERROR: " + apiRef + ":15: failed to resolve source metadata: pull access denied, repository does not exist or may require authorization: server message: insufficient_scope: authorization failed")
	resp = check(context.Background(), f, shopRequest(t, "15", withHealthcheck), io.Discard)
	if resp.Missing || resp.Artifact != nil || resp.Error == nil ||
		resp.Error.Message != "cannot read "+apiRef+":15: "+f.inspectErr.Error() {
		t.Fatalf("denied: %+v %+v", resp, resp.Error)
	}
}

func TestCheckWarnsWithoutHealthcheck(t *testing.T) {
	f := newFakeEngine()
	f.inspect[apiRef+":14"] = remoteImage{Digest: "sha256:aaa"}
	resp := check(context.Background(), f, shopRequest(t, "14", `{}`), io.Discard)
	want := "no healthcheck in params: the image's own HEALTHCHECK is used; without one a container counts as healthy after rollout.settle"
	if resp.Error != nil || len(resp.Warnings) != 1 || resp.Warnings[0] != want {
		t.Fatalf("%+v", resp)
	}
}

func TestCheckRejectsBadParams(t *testing.T) {
	f := newFakeEngine()
	f.inspect[apiRef+":14"] = remoteImage{Digest: "sha256:aaa"}
	resp := check(context.Background(), f, shopRequest(t, "14", `{"extra": {"ports": ["80:80"]}}`), io.Discard)
	if resp.Error == nil || resp.Missing || !strings.Contains(resp.Error.Message, "extra.ports") || resp.Artifact != nil {
		t.Fatalf("%+v %+v", resp, resp.Error)
	}
	if len(f.calls) != 0 {
		t.Fatalf("the registry is not asked about bad params: %q", f.calls)
	}
}

func TestPrepareFailsOnMissingSecretFile(t *testing.T) {
	f := newFakeEngine()
	req := shopRequest(t, "14", withHealthcheck)
	req.Secrets = map[string]int{"db_password": 2, "api_key": 1}
	touch(t, filepath.Join(req.SecretsDir, "api_key"), "k")
	if err := os.MkdirAll(filepath.Join(req.SecretsDir, "db_password"), 0o755); err != nil {
		t.Fatal(err)
	}
	resp := prepare(context.Background(), f, req, io.Discard)
	if resp.Error == nil || resp.Error.Message != "secret db_password: file is missing" || resp.Changed {
		t.Fatalf("%+v %+v", resp, resp.Error)
	}
	if len(f.calls) != 0 {
		t.Fatalf("nothing is pulled: %q", f.calls)
	}
}

func TestPrepareRejectsBadParams(t *testing.T) {
	f := newFakeEngine()
	resp := prepare(context.Background(), f, shopRequest(t, "14", `{"env": {"bad-name": "x"}}`), io.Discard)
	if resp.Error == nil || !strings.Contains(resp.Error.Message, "env.bad-name") {
		t.Fatalf("%+v %+v", resp, resp.Error)
	}
	if len(f.calls) != 0 {
		t.Fatalf("nothing is pulled: %q", f.calls)
	}
}

func TestPreparePulls(t *testing.T) {
	f := newFakeEngine()
	req := shopRequest(t, "14", withHealthcheck)
	req.Secrets = map[string]int{"api_key": 1}
	touch(t, filepath.Join(req.SecretsDir, "api_key"), "k")
	var log bytes.Buffer
	resp := prepare(context.Background(), f, req, &log)
	if resp.Error != nil || resp.Changed {
		t.Fatalf("%+v %+v", resp, resp.Error)
	}
	if strings.Join(f.calls, ";") != "pull "+apiRef+":14" || log.String() != "pull "+apiRef+":14\n" {
		t.Fatalf("calls %q log %q", f.calls, log.String())
	}

	f.pullErr = errors.New("docker pull " + apiRef + ":14 failed: toomanyrequests")
	resp = prepare(context.Background(), f, req, io.Discard)
	if resp.Error == nil || resp.Error.Message != f.pullErr.Error() {
		t.Fatalf("%+v", resp.Error)
	}
}

func TestStatusAbsent(t *testing.T) {
	f := newFakeEngine()
	resp := status(context.Background(), f, shopRequest(t, "14", withHealthcheck), io.Discard)
	if resp.Error != nil || resp.Present || resp.Version != "" || resp.Instances == nil || len(resp.Instances) != 0 {
		t.Fatalf("%+v", resp)
	}
}

func TestStatusReportsNewest(t *testing.T) {
	f := newFakeEngine()
	old := shopRequest(t, "13", withHealthcheck)
	old.Artifact.Revision = "1a2b3c4d"
	seed(t, f, old, 9)
	// Another project is not this service.
	other := shopRequest(t, "99", withHealthcheck)
	other.Service = "web"
	seed(t, f, other, 1)
	cur := shopRequest(t, "14", `{"replicas": 2}`)
	cur.Artifact.Revision = "9f8e7d6c"
	seed(t, f, cur, 10)

	resp := status(context.Background(), f, cur, io.Discard)
	if resp.Error != nil || !resp.Present || resp.Version != "14" || resp.Revision != "9f8e7d6c" {
		t.Fatalf("%+v", resp)
	}
	if len(resp.Instances) != 10 {
		t.Fatalf("instances %+v", resp.Instances)
	}
	newest := resp.Instances[1] // sorted by name: app-1, app-10, app-2, ...
	if newest.Name != "shop_prod_api-app-10" || newest.Version != "14" || newest.Health != "none" ||
		newest.State != "running" || newest.ConfigHash != resp.ConfigHash || newest.ID == "" || newest.StartedAt.IsZero() {
		t.Fatalf("%+v", newest)
	}
	first := resp.Instances[0]
	if first.Name != "shop_prod_api-app-1" || first.Version != "13" || first.Health != "healthy" || first.ConfigHash == resp.ConfigHash {
		t.Fatalf("%+v", first)
	}
	for i := 1; i < len(resp.Instances); i++ {
		if resp.Instances[i-1].Name >= resp.Instances[i].Name {
			t.Fatalf("not sorted by name: %+v", resp.Instances)
		}
	}
}

func TestRemoveIsIdempotent(t *testing.T) {
	f := newFakeEngine()
	req := shopRequest(t, "14", withHealthcheck)
	seed(t, f, req, 2)
	other := shopRequest(t, "14", withHealthcheck)
	other.Service = "web"
	seed(t, f, other, 1)
	files := []string{"state.json", "compose.0123456789ab.yaml", "app.0123456789ab.env",
		"compose.yaml", "compose.next.yaml", "compose.prev.yaml", "app.env", "app.env.next", "app.env.prev"}
	for _, name := range files {
		touch(t, filepath.Join(req.Dir, name), "x")
	}
	touch(t, filepath.Join(req.Dir, "keep.txt"), "not ours")
	touch(t, filepath.Join(req.Dir, "app.local.env"), "not ours")

	var log bytes.Buffer
	resp := remove(context.Background(), f, req, &log)
	if resp.Error != nil || !resp.Changed {
		t.Fatalf("%+v %+v", resp, resp.Error)
	}
	if f.calls[0] != "down shop_prod_api" || len(f.names("shop_prod_api")) != 0 || len(f.names("shop_prod_web")) != 1 {
		t.Fatalf("calls %q", f.calls)
	}
	for _, name := range files {
		if _, err := os.Stat(filepath.Join(req.Dir, name)); !os.IsNotExist(err) {
			t.Fatalf("%s is still there: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(req.Dir, "app.local.env")); err != nil {
		t.Fatal("an env file that is not the module's is kept")
	}
	if _, err := os.Stat(filepath.Join(req.Dir, "keep.txt")); err != nil {
		t.Fatal("a file that is not the module's is kept")
	}
	if log.Len() == 0 {
		t.Fatal("remove logs what it does")
	}

	f.calls = nil
	resp = remove(context.Background(), f, req, io.Discard)
	if resp.Error != nil || resp.Changed {
		t.Fatalf("second remove: %+v %+v", resp, resp.Error)
	}
	if strings.Join(f.calls, ";") != "" {
		t.Fatalf("nothing to do: %q", f.calls)
	}
}

func TestRemoveStopsContainersWithoutComposeFile(t *testing.T) {
	f := newFakeEngine()
	req := shopRequest(t, "14", withHealthcheck)
	seed(t, f, req, 2)
	resp := remove(context.Background(), f, req, io.Discard)
	if resp.Error != nil || !resp.Changed {
		t.Fatalf("%+v %+v", resp, resp.Error)
	}
	want := "stop shop_prod_api-app-1 10;rm shop_prod_api-app-1;stop shop_prod_api-app-2 10;rm shop_prod_api-app-2"
	if strings.Join(f.calls, ";") != want {
		t.Fatalf("calls %q", f.calls)
	}
}

func TestFakeEngineModel(t *testing.T) {
	f := newFakeEngine()
	ctx := context.Background()
	v1 := shopRequest(t, "1", withHealthcheck)
	seed(t, f, v1, 2)
	v2 := shopRequest(t, "2", withHealthcheck)
	p, _ := decodeParams(v2.Params)
	r, _ := render(v2, p)
	dir := t.TempDir()
	touch(t, filepath.Join(dir, "compose.yaml"), r.Compose)
	f.neverHealthy[apiRef+":2"] = true
	if err := f.ComposeUp(ctx, dir, "shop_prod_api", "compose.yaml", 3, io.Discard); err != nil {
		t.Fatal(err)
	}
	cs, _ := f.Containers(ctx, "shop_prod_api")
	if len(cs) != 3 || cs[0].version() != "1" || cs[1].version() != "1" || cs[0].Health != "healthy" ||
		cs[2].Name != "shop_prod_api-app-3" || cs[2].version() != "2" || cs[2].hash() != r.Hash ||
		cs[2].Image != apiRef+":2" || cs[2].Health != "starting" || !cs[2].StartedAt.After(cs[1].StartedAt) {
		t.Fatalf("no recreate, one new of v2: %+v", cs)
	}
	for i := 0; i < unhealthyAfter; i++ {
		f.tick()
	}
	cs, _ = f.Containers(ctx, "shop_prod_api")
	if cs[2].Health != "unhealthy" {
		t.Fatalf("never healthy: %+v", cs[2])
	}
	if err := f.Exec(ctx, cs[0].ID, "touch /tmp/drain"); err != nil {
		t.Fatal(err)
	}
	f.exits[apiRef+":2"] = true
	_ = f.ComposeUp(ctx, dir, "shop_prod_api", "compose.yaml", 4, io.Discard)
	cs, _ = f.Containers(ctx, "shop_prod_api")
	if cs[0].Health != "unhealthy" || cs[3].State != "exited" {
		t.Fatalf("drained and exited: %+v", cs)
	}
	want := "up shop_prod_api 3;exec shop_prod_api-app-1 touch /tmp/drain;up shop_prod_api 4"
	if strings.Join(f.calls, ";") != want {
		t.Fatalf("calls %q", f.calls)
	}
}

func TestFakeEngineComposeUpLikeCompose(t *testing.T) {
	f := newFakeEngine()
	ctx := context.Background()
	v1 := shopRequest(t, "1", withHealthcheck)
	seed(t, f, v1, 3)
	p, _ := decodeParams(v1.Params)
	r, _ := render(v1, p)
	dir := t.TempDir()
	touch(t, filepath.Join(dir, "compose.yaml"), r.Compose)
	cs, _ := f.Containers(ctx, "shop_prod_api")
	if err := f.Stop(ctx, cs[0].ID, 1500*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if err := f.ComposeUp(ctx, dir, "shop_prod_api", "compose.yaml", 2, io.Discard); err != nil {
		t.Fatal(err)
	}
	cs, _ = f.Containers(ctx, "shop_prod_api")
	if len(cs) != 2 || cs[0].Name != "shop_prod_api-app-1" || cs[0].State != "running" || cs[0].Health != "starting" ||
		cs[1].Name != "shop_prod_api-app-2" {
		t.Fatalf("a lower scale removes the newest, a stopped one is started: %+v", cs)
	}
	if f.Remove(ctx, "nope") == nil || f.Exec(ctx, "nope", "true") == nil || f.Stop(ctx, "nope", time.Second) == nil {
		t.Fatal("unknown ids fail")
	}
	want := "stop shop_prod_api-app-1 1.5;up shop_prod_api 2;up removes shop_prod_api-app-3;up starts shop_prod_api-app-1;" +
		"rm nope;exec nope true;stop nope 1"
	if strings.Join(f.calls, ";") != want || f.reads != 2 {
		t.Fatalf("calls %q reads %d", f.calls, f.reads)
	}
}

// Compose numbers a new container one above the highest number of the
// project's containers: numbers of removed containers come back once no
// higher one is left (seen in make e2e).
func TestFakeEngineNumbersLikeCompose(t *testing.T) {
	f := newFakeEngine()
	ctx := context.Background()
	v1 := shopRequest(t, "1", withHealthcheck)
	seed(t, f, v1, 3)
	cs, _ := f.Containers(ctx, "shop_prod_api")
	for _, c := range cs[:2] {
		if err := f.Remove(ctx, c.ID); err != nil {
			t.Fatal(err)
		}
	}
	seed(t, f, v1, 2)
	if got := strings.Join(f.names("shop_prod_api"), " "); got != "shop_prod_api-app-3 shop_prod_api-app-4" {
		t.Fatalf("after app-3: %s", got)
	}
	for _, c := range cs[2:] {
		_ = f.Remove(ctx, c.ID)
	}
	cs, _ = f.Containers(ctx, "shop_prod_api")
	_ = f.Remove(ctx, cs[0].ID)
	seed(t, f, v1, 1)
	if got := strings.Join(f.names("shop_prod_api"), " "); got != "shop_prod_api-app-1" {
		t.Fatalf("with none left: %s", got)
	}
}
