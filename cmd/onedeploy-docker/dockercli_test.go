package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const apiRef = "registry.example.com/shop/api"

// fakeDocker puts testdata/fakedocker.sh first in PATH as "docker" and
// returns the directory of its world.
func fakeDocker(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	bin := t.TempDir()
	script, err := filepath.Abs(filepath.Join("testdata", "fakedocker.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(script, filepath.Join(bin, "docker")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_DOCKER_DIR", dir)
	return dir
}

func touch(t *testing.T, path string, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func publish(t *testing.T, world, ref string) {
	t.Helper()
	touch(t, filepath.Join(world, "remote", strings.NewReplacer("/", "_", ":", "_").Replace(ref)), "")
}

func dockerCalls(t *testing.T, world string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(world, "calls.log"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	s := strings.TrimSpace(string(data))
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func TestDockerCLIContainers(t *testing.T) {
	world := fakeDocker(t)
	d := dockerCLI{bin: "docker"}
	cs, err := d.Containers(context.Background(), "shop_prod_api")
	if err != nil || len(cs) != 0 {
		t.Fatalf("no containers: %v %+v", err, cs)
	}
	if calls := dockerCalls(t, world); len(calls) != 1 {
		t.Fatalf("docker inspect without ids: %q", calls)
	}

	touch(t, filepath.Join(world, "containers"), "")
	cs, err = d.Containers(context.Background(), "shop_prod_api")
	if err != nil || len(cs) != 2 {
		t.Fatalf("%v %+v", err, cs)
	}
	calls := dockerCalls(t, world)
	if calls[1] != "ps -a -q --filter label=com.docker.compose.project=shop_prod_api" ||
		calls[2] != "inspect 6aa378993c87 2aa43c6948e2" {
		t.Fatalf("calls %q", calls)
	}
	a, b := cs[0], cs[1]
	started, _ := time.Parse(time.RFC3339Nano, "2026-12-03T03:56:42.480193699Z")
	if a.ID != "6aa378993c8747ff88dc114885e0151cf0183dc826d3e244c55a6e2b6aa926e8" || a.Name != "shop_prod_api-app-1" ||
		a.Image != apiRef+":14" || a.State != "running" || a.Health != "healthy" || !a.StartedAt.Equal(started) ||
		a.Restarts != 2 || a.version() != "14" || a.hash() != "0123456789abcdef" || a.Labels["io.onedeploy.revision"] != "9f8e7d6c" {
		t.Fatalf("first: %+v", a)
	}
	created, _ := time.Parse(time.RFC3339Nano, "2026-12-03T03:56:42.329137159Z")
	if a.Number != 1 || !a.Created.Equal(created) || b.Number != 2 {
		t.Fatalf("number and creation: %d %s %d", a.Number, a.Created, b.Number)
	}
	if b.Name != "shop_prod_api-app-2" || b.State != "exited" || b.Health != "none" || b.version() != "13" {
		t.Fatalf("second: %+v", b)
	}
}

func TestDockerCLIInspect(t *testing.T) {
	world := fakeDocker(t)
	publish(t, world, apiRef+":14")
	img, err := dockerCLI{bin: "docker"}.Inspect(context.Background(), apiRef+":14")
	if err != nil {
		t.Fatal(err)
	}
	if img.Digest != "sha256:18875a159d1065129e5fc13fc9057ced44987a49702813fa6ad9cf6eafedef07" ||
		img.Labels["org.opencontainers.image.revision"] != "deadbeef" {
		t.Fatalf("%+v", img)
	}
	if got := dockerCalls(t, world); len(got) != 1 || got[0] != "buildx imagetools inspect --format {{json .}} -- "+apiRef+":14" {
		t.Fatalf("calls %q", got)
	}
}

func TestDockerCLIInspectNotFound(t *testing.T) {
	for _, buildx := range []bool{true, false} {
		world := fakeDocker(t)
		if !buildx {
			touch(t, filepath.Join(world, "no-buildx"), "")
		}
		_, err := dockerCLI{bin: "docker"}.Inspect(context.Background(), apiRef+":15")
		if !errors.Is(err, errNotFound) {
			t.Fatalf("buildx %v: %v", buildx, err)
		}
	}
}

func TestDockerCLIInspectDenied(t *testing.T) {
	for _, knob := range []string{"registry-denied", "registry-down"} {
		for _, buildx := range []bool{true, false} {
			world := fakeDocker(t)
			publish(t, world, apiRef+":14")
			touch(t, filepath.Join(world, knob), "")
			if !buildx {
				touch(t, filepath.Join(world, "no-buildx"), "")
			}
			_, err := dockerCLI{bin: "docker"}.Inspect(context.Background(), apiRef+":14")
			if err == nil || errors.Is(err, errNotFound) || strings.Contains(err.Error(), "\n") {
				t.Fatalf("%s, buildx %v: %v", knob, buildx, err)
			}
		}
	}
}

func TestDockerCLIInspectWithoutBuildx(t *testing.T) {
	world := fakeDocker(t)
	touch(t, filepath.Join(world, "no-buildx"), "")
	publish(t, world, apiRef+":14")
	img, err := dockerCLI{bin: "docker"}.Inspect(context.Background(), apiRef+":14")
	if err != nil {
		t.Fatal(err)
	}
	if img.Digest != "sha256:18875a159d1065129e5fc13fc9057ced44987a49702813fa6ad9cf6eafedef07" ||
		img.Labels["org.opencontainers.image.version"] != "1" {
		t.Fatalf("%+v", img)
	}
	calls := strings.Join(dockerCalls(t, world), "\n")
	for _, want := range []string{"manifest inspect -- " + apiRef + ":14", "pull -- " + apiRef + ":14", "image inspect --format {{json .}} -- " + apiRef + ":14"} {
		if !strings.Contains(calls, want) {
			t.Fatalf("missing %q in\n%s", want, calls)
		}
	}
}

func TestDockerCLICommands(t *testing.T) {
	world := fakeDocker(t)
	d := dockerCLI{bin: "docker"}
	ctx := context.Background()
	var log bytes.Buffer
	dir := t.TempDir()
	steps := []error{
		d.ComposeUp(ctx, dir, "shop_prod_api", "compose.yaml", 3, &log),
		d.ComposeDown(ctx, dir, "shop_prod_api", "compose.yaml", &log),
		d.Exec(ctx, "6aa378993c87", "touch /tmp/drain"),
		d.Stop(ctx, "6aa378993c87", 1500*time.Millisecond),
		d.Remove(ctx, "6aa378993c87"),
		d.RemoveImage(ctx, apiRef+":11"),
	}
	for i, err := range steps {
		if err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
	}
	want := []string{
		"compose -p shop_prod_api -f compose.yaml up -d --no-recreate --no-deps --scale app=3",
		"compose -p shop_prod_api -f compose.yaml down --remove-orphans",
		"exec 6aa378993c87 sh -c touch /tmp/drain",
		"stop -t 2 6aa378993c87",
		"rm -f 6aa378993c87",
		"image rm -- " + apiRef + ":11",
	}
	if got := dockerCalls(t, world); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if !strings.Contains(log.String(), "Container shop_prod_api-app-1 Started") {
		t.Fatalf("compose output goes to the log: %q", log.String())
	}

	touch(t, filepath.Join(world, "fail-stop"), "")
	err := d.Stop(ctx, "6aa378993c87", time.Second)
	if err == nil || err.Error() != "docker stop 6aa378993c87 failed: Error response from daemon: stop failed in the fake" {
		t.Fatalf("%v", err)
	}
}

func TestDockerCLIPull(t *testing.T) {
	world := fakeDocker(t)
	d := dockerCLI{bin: "docker"}
	var log bytes.Buffer
	if err := d.Pull(context.Background(), apiRef+":14", &log); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("%v", err)
	}
	publish(t, world, apiRef+":14")
	if err := d.Pull(context.Background(), apiRef+":14", &log); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), "Downloaded newer image") {
		t.Fatalf("log %q", log.String())
	}
}

func TestDockerCLIUsedImages(t *testing.T) {
	world := fakeDocker(t)
	d := dockerCLI{bin: "docker"}
	got, err := d.UsedImages(context.Background())
	if err != nil || len(got) != 0 {
		t.Fatalf("%v %v", got, err)
	}
	one, two := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	touch(t, filepath.Join(world, "used-images"), one+"\n"+one+"\n"+two+"\n")
	got, err = d.UsedImages(t.Context())
	if err != nil || len(got) != 2 || !got[one] || !got[two] {
		t.Fatalf("used images: %v %v", got, err)
	}
	callIndex(t, dockerCalls(t, world), "container inspect --format {{.Image}} -- 1 2 3")
	touch(t, filepath.Join(world, "used-images"), "bad-id\n")
	if _, err := d.UsedImages(t.Context()); err == nil {
		t.Fatal("accepted invalid image identity")
	}
	touch(t, filepath.Join(world, "fail-ps"), "")
	if _, err := d.UsedImages(context.Background()); err == nil || err.Error() != "docker ps failed: Error response from daemon: ps failed in the fake" {
		t.Fatalf("%v", err)
	}
}

func TestDockerCLILocalImages(t *testing.T) {
	world := fakeDocker(t)
	digest := "sha256:" + strings.Repeat("c", 64)
	touch(t, filepath.Join(world, "images"), "12 <none> 2026-11-02 10:00:00 +0000 UTC\n"+
		"14 "+digest+" 2026-12-01 09:30:00 +0000 UTC\n"+
		"<none> <none> 2026-12-02 09:30:00 +0000 UTC\n"+
		"<none> "+digest+" 2026-12-03 09:30:00 +0000 UTC\n"+
		"13 <none> 2026-11-20 08:00:00 +0300 MSK\n")
	got, err := dockerCLI{bin: "docker"}.LocalImages(context.Background(), apiRef)
	if err != nil {
		t.Fatal(err)
	}
	want := apiRef + "@" + digest + " " + apiRef + ":14 " + apiRef + ":13 " + apiRef + ":12"
	if strings.Join(got, " ") != want {
		t.Fatalf("got %q", got)
	}
	if c := dockerCalls(t, world); c[0] != "image ls --digests --format {{.Tag}} {{.Digest}} {{.CreatedAt}} -- "+apiRef {
		t.Fatalf("calls %q", c)
	}
}

// overlapWriter fails the test when two writes overlap.
type overlapWriter struct {
	t      *testing.T
	inside atomic.Bool
	n      atomic.Int64
}

func (w *overlapWriter) Write(p []byte) (int, error) {
	if !w.inside.CompareAndSwap(false, true) {
		w.t.Error("two writes into the log at once")
		return len(p), nil
	}
	time.Sleep(50 * time.Microsecond)
	w.n.Add(int64(len(p)))
	w.inside.Store(false)
	return len(p), nil
}

func TestDockerCLILogWritesOneAtATime(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "chatty")
	touch(t, bin, "#!/bin/sh\ni=0\nwhile [ $i -lt 300 ]; do echo out $i; echo err $i >&2; i=$((i+1)); done\n")
	if err := os.Chmod(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	w := &overlapWriter{t: t}
	stdout, stderr, err := dockerCLI{bin: bin}.run(context.Background(), "", w)
	if err != nil {
		t.Fatal(err)
	}
	if int(w.n.Load()) != len(stdout)+len(stderr) || !strings.Contains(stderr, "err 299") {
		t.Fatalf("log has %d bytes, output %d", w.n.Load(), len(stdout)+len(stderr))
	}
}

func TestRepository(t *testing.T) {
	for image, want := range map[string]string{
		apiRef + ":14":             apiRef,
		apiRef:                     apiRef,
		"localhost:5000/api":       "localhost:5000/api",
		"localhost:5000/api:1.2.3": "localhost:5000/api",
		"api":                      "api",
	} {
		if got := repository(image); got != want {
			t.Errorf("%s: got %s, want %s", image, got, want)
		}
	}
}

func TestDockerCLIInspectWithoutBuildxNoTag(t *testing.T) {
	world := fakeDocker(t)
	touch(t, filepath.Join(world, "no-buildx"), "")
	publish(t, world, apiRef)
	img, err := dockerCLI{bin: "docker"}.Inspect(context.Background(), apiRef)
	if err != nil {
		t.Fatal(err)
	}
	if img.Digest == "" {
		t.Fatalf("%+v", img)
	}
}

// A docker command stays in the module's process group, so that killing
// the module's group kills it too.
func TestDockerCLIStaysInTheProcessGroup(t *testing.T) {
	fakeDocker(t)
	out, _, err := dockerCLI{bin: "docker"}.run(context.Background(), "", nil, "pgid")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.TrimSpace(out), strconv.Itoa(syscall.Getpgrp()); got != want {
		t.Fatalf("process group %s, want %s", got, want)
	}
}

// M9: a ref that begins with "-" is never read as a flag.
func TestDockerCLIImageAfterDoubleDash(t *testing.T) {
	world := fakeDocker(t)
	d := dockerCLI{bin: "docker"}
	_, _ = d.Inspect(context.Background(), apiRef+":14")
	_ = d.Pull(context.Background(), apiRef+":14", io.Discard)
	calls := dockerCalls(t, world)
	if calls[0] != "buildx imagetools inspect --format {{json .}} -- "+apiRef+":14" || calls[1] != "pull -- "+apiRef+":14" {
		t.Fatalf("calls %q", calls)
	}
}

func TestDockerCLINetworkExists(t *testing.T) {
	world := fakeDocker(t)
	d := dockerCLI{bin: "docker"}
	touch(t, filepath.Join(world, "network-edge"), "")
	for name, want := range map[string]bool{"edge": true, "nope": false} {
		got, err := d.NetworkExists(context.Background(), name)
		if err != nil || got != want {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
	if c := dockerCalls(t, world); c[0] != "network inspect --format {{.Name}} -- edge" && c[0] != "network inspect --format {{.Name}} -- nope" {
		t.Fatalf("calls %q", c)
	}
}

func TestDockerCLIComposeVersion(t *testing.T) {
	world := fakeDocker(t)
	d := dockerCLI{bin: "docker"}
	if v, err := d.ComposeVersion(context.Background()); err != nil || v != "5.6.1" {
		t.Fatalf("%q %v", v, err)
	}
	touch(t, filepath.Join(world, "compose-version"), "v2.29.7\n")
	if v, err := d.ComposeVersion(context.Background()); err != nil || v != "2.29.7" {
		t.Fatalf("%q %v", v, err)
	}
}

func TestDockerCLIImageIdentity(t *testing.T) {
	world := fakeDocker(t)
	touch(t, filepath.Join(world, "containers"), "")
	d := dockerCLI{bin: "docker"}
	cs, err := d.Containers(t.Context(), "shop_prod_api")
	if err != nil || len(cs) == 0 {
		t.Fatalf("inspect: %v %+v", err, cs)
	}
	image := apiRef + "@sha256:" + strings.Repeat("a", 64)
	id, err := d.ImageID(t.Context(), image)
	if err != nil || cs[0].ImageID != id {
		t.Fatalf("container image %q, resolved %q, error %v", cs[0].ImageID, id, err)
	}
	callIndex(t, dockerCalls(t, world), "image inspect --format {{.Id}} -- "+image)
}
