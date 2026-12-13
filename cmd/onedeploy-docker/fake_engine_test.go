package main

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

// unhealthyAfter is how many ticks a container of a neverHealthy image
// stays starting before it turns unhealthy.
const unhealthyAfter = 3

// fakeEngine is a small in-memory docker: containers belong to compose
// projects, ComposeUp reads the compose file it is given, and tick advances
// time and health. Every call that changes or asks the outside world is
// recorded in calls, one line each, also a call on an unknown container.
// Containers only reads and is polled every second while a release waits,
// so it is counted in reads instead of being recorded.
//
// ComposeUp behaves like "docker compose up -d --no-recreate --scale
// app=N": it starts the stopped containers of the project, creates the
// missing ones and removes the newest surplus ones when N is lower than
// what exists.
//
// A running container holds the ports of the host its compose file
// publishes. A container that needs a port another one holds, of any
// project, or one of busyPorts, is not started: it stays "created" and
// ComposeUp fails with docker's "port is already allocated", recorded as
// "bind failed <name> <host port>".
//
// The fake is safe for concurrent use; a call with a done context fails
// before it does anything, as the docker CLI would.
type fakeEngine struct {
	mu sync.Mutex

	// healthyAfter is how many ticks a starting container of the image needs
	// to become healthy; 1 when unset.
	healthyAfter map[string]int
	// neverHealthy images stay starting, then turn unhealthy.
	neverHealthy map[string]bool
	// exits makes new containers of the image exit at once.
	exits map[string]bool
	// crashLoops makes the containers of the image exit at once and docker
	// start them again (restart: unless-stopped): one look at the
	// containers finds such a container "restarting", the next finds it
	// "running" for a moment, with one restart more.
	crashLoops map[string]bool
	// inspect is the registry; an image missing here is errNotFound.
	inspect map[string]remoteImage
	// local is the local images of a ref, newest first, as LocalImages returns them.
	local map[string][]string

	pullErr, inspectErr, composeUpErr, composeDownErr, execErr, usedImagesErr error
	// unhealthyNames are containers that stay starting, then turn
	// unhealthy, whatever their image.
	unhealthyNames map[string]bool
	// sleeps is every sleep of the fake clock.
	sleeps []time.Duration
	// busyPorts are ports of the host that something outside docker holds,
	// as hostPort names them.
	busyPorts map[string]bool
	// networks are the docker networks that exist.
	networks map[string]bool
	// composeVersion is the version of the compose plugin; 5.6.1 when unset.
	composeVersion string
	// stopErr and removeErr fail Stop and Remove of the container of that name.
	stopErr, removeErr map[string]error
	// drainKeepsHealth makes the drain command leave the health as it is,
	// as on a real docker until the next healthcheck fails.
	drainKeepsHealth bool
	// beforeUp, when set, is called as ComposeUp begins, before it looks
	// at its context.
	beforeUp func()
	// upShort is how many containers fewer than asked ComposeUp creates.
	upShort int
	// stopBarrier, when set, holds every Stop until that many are in
	// flight (or 2s pass); maxStops is the most Stops seen at once.
	stopBarrier, stops, maxStops int

	calls []string
	reads int // Containers calls
	// observe, when set, is called after every tick and every change.
	observe func()

	containers []*fakeContainer
	ids        int
	now        time.Time
}

type fakeContainer struct {
	container
	project     string
	age         int // ticks since creation
	drained     bool
	healthcheck bool
	ports       []string // as the compose file publishes them
}

func newFakeEngine() *fakeEngine {
	return &fakeEngine{
		healthyAfter:   map[string]int{},
		neverHealthy:   map[string]bool{},
		exits:          map[string]bool{},
		crashLoops:     map[string]bool{},
		inspect:        map[string]remoteImage{},
		local:          map[string][]string{},
		stopErr:        map[string]error{},
		removeErr:      map[string]error{},
		unhealthyNames: map[string]bool{},
		networks:       map[string]bool{},
		busyPorts:      map[string]bool{},
		now:            time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
	}
}

func (f *fakeEngine) record(format string, a ...any) {
	f.calls = append(f.calls, fmt.Sprintf(format, a...))
}

// time is the time of the fake.
func (f *fakeEngine) time() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

// tick advances time by a second and the health of starting containers.
func (f *fakeEngine) tick() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.Add(time.Second)
	for _, c := range f.containers {
		if c.State != "running" || c.Health != "starting" {
			continue
		}
		c.age++
		switch {
		case f.neverHealthy[c.Image] || f.unhealthyNames[c.Name]:
			if c.age >= unhealthyAfter {
				c.Health = "unhealthy"
			}
		case c.age >= max(f.healthyAfter[c.Image], 1):
			c.Health = "healthy"
		}
	}
	f.changed()
}

func (f *fakeEngine) changed() {
	if f.observe != nil {
		f.observe()
	}
}

func (f *fakeEngine) find(id string) (*fakeContainer, error) {
	for _, c := range f.containers {
		if c.ID == id {
			return c, nil
		}
	}
	return nil, fmt.Errorf("no such container: %s", id)
}

func (f *fakeEngine) Containers(ctx context.Context, project string) ([]container, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.reads++
	var out []container
	for _, c := range f.containers {
		if c.project == project && f.crashLoops[c.Image] {
			switch c.State {
			case "running":
				c.State = "restarting"
				c.Restarts++
			case "restarting":
				c.State, c.StartedAt = "running", f.now
			}
		}
		if c.project == project {
			cc := c.container
			cc.Labels = copyLabels(c.Labels)
			out = append(out, cc)
		}
	}
	return out, nil
}

// composeApp is what the fake reads from a compose file.
type composeApp struct {
	Services struct {
		App struct {
			Image       string            `yaml:"image"`
			Ports       []string          `yaml:"ports"`
			Labels      map[string]string `yaml:"labels"`
			Healthcheck map[string]any    `yaml:"healthcheck"`
		} `yaml:"app"`
	} `yaml:"services"`
}

func (f *fakeEngine) ComposeUp(ctx context.Context, dir, project, file string, scale int, _ io.Writer) error {
	if f.beforeUp != nil {
		f.beforeUp()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	f.record("up %s %d", project, scale)
	defer f.changed()
	if f.composeUpErr != nil {
		return f.composeUpErr
	}
	if !filepath.IsAbs(file) {
		file = filepath.Join(dir, file)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	var doc composeApp
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("read %s: %w", file, err)
	}
	app := doc.Services.App
	unescape := strings.NewReplacer("$$", "$")
	var have []*fakeContainer
	for _, c := range f.containers {
		if c.project == project {
			have = append(have, c)
		}
	}
	for i := len(have) - 1; i >= scale; i-- { // the newest surplus ones
		f.record("up removes %s", have[i].Name)
		f.drop(have[i])
	}
	var bindErr error
	for _, c := range have[:min(scale, len(have))] {
		if c.State != "running" {
			f.record("up starts %s", c.Name)
			if err := f.bind(c); err != nil {
				bindErr = err
				continue
			}
			f.start(c)
		}
	}
	number := 0 // compose numbers a new container one above the highest
	for _, c := range have {
		number = max(number, c.Number)
	}
	for n := len(have); n < scale-f.upShort; n++ {
		number++
		f.ids++
		labels := map[string]string{"com.docker.compose.project": project, "com.docker.compose.service": "app",
			"com.docker.compose.container-number": fmt.Sprint(number)}
		for k, v := range app.Labels {
			labels[k] = unescape.Replace(v)
		}
		c := &fakeContainer{project: project, container: container{
			ID:        fmt.Sprintf("id%04d", f.ids),
			Name:      fmt.Sprintf("%s-app-%d", project, number),
			Image:     unescape.Replace(app.Image),
			ImageID:   app.Image,
			Labels:    labels,
			State:     "running",
			Health:    "none",
			StartedAt: f.now,
			Created:   f.now,
			Number:    number,
		}}
		c.healthcheck = app.Healthcheck != nil
		c.ports = app.Ports
		f.containers = append(f.containers, c)
		if err := f.bind(c); err != nil {
			c.State, bindErr = "created", err
			continue
		}
		f.start(c)
	}
	return bindErr
}

// hostPort is the part of a compose port that names the port of the host:
// "127.0.0.1:8080" of "127.0.0.1:8080:80"; "" when only the port of the
// container is given and docker picks a free one.
func hostPort(port string) string {
	i := strings.LastIndex(port, ":")
	if i < 0 {
		return ""
	}
	return port[:i]
}

// bind fails when a port of the host that c publishes is held by a running
// container or by something outside docker.
func (f *fakeEngine) bind(c *fakeContainer) error {
	held := maps.Clone(f.busyPorts)
	for _, x := range f.containers {
		if x == c || x.State != "running" {
			continue
		}
		for _, p := range x.ports {
			held[hostPort(p)] = true
		}
	}
	for _, p := range c.ports {
		if h := hostPort(p); h != "" && held[h] {
			f.record("bind failed %s %s", c.Name, h)
			return fmt.Errorf("docker compose up failed: Error response from daemon: failed to set up container networking: "+
				"driver failed programming external connectivity on endpoint %s: Bind for %s failed: port is already allocated", c.Name, h)
		}
	}
	return nil
}

// start runs the container anew; a drained one stays drained, as the
// drain file stays in its file system.
func (f *fakeEngine) start(c *fakeContainer) {
	c.State, c.Health, c.age, c.StartedAt = "running", "none", 0, f.now
	if c.healthcheck {
		c.Health = "starting"
		if c.drained {
			c.Health = "unhealthy"
		}
	}
	if f.exits[c.Image] {
		c.State = "exited"
	}
	f.now = f.now.Add(time.Millisecond)
}

func (f *fakeEngine) drop(c *fakeContainer) {
	for i, x := range f.containers {
		if x == c {
			f.containers = append(f.containers[:i], f.containers[i+1:]...)
			return
		}
	}
}

func (f *fakeEngine) ComposeDown(_ context.Context, _, project, _ string, _ io.Writer) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("down %s", project)
	if f.composeDownErr != nil {
		return f.composeDownErr
	}
	defer f.changed()
	kept := f.containers[:0]
	for _, c := range f.containers {
		if c.project != project {
			kept = append(kept, c)
		}
	}
	f.containers = kept
	return nil
}

func (f *fakeEngine) Exec(ctx context.Context, id, command string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	c, err := f.find(id)
	if err != nil {
		f.record("exec %s %s", id, command)
		return err
	}
	f.record("exec %s %s", c.Name, command)
	defer f.changed()
	if f.execErr != nil {
		return f.execErr
	}
	if c.State != "running" {
		return fmt.Errorf("container %s is not running", id)
	}
	if strings.Contains(command, "/tmp/drain") {
		c.drained = true
		if !f.drainKeepsHealth {
			c.Health = "unhealthy"
		}
	}
	return nil
}

func (f *fakeEngine) Stop(ctx context.Context, id string, grace time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	c, err := f.find(id)
	if err != nil {
		f.record("stop %s %g", id, grace.Seconds())
		return err
	}
	f.record("stop %s %g", c.Name, grace.Seconds())
	if err := f.stopErr[c.Name]; err != nil {
		return err
	}
	if f.stopBarrier > 0 {
		f.stops++
		f.maxStops = max(f.maxStops, f.stops)
		for deadline := time.Now().Add(2 * time.Second); f.stops < f.stopBarrier && time.Now().Before(deadline); {
			f.mu.Unlock()
			time.Sleep(time.Millisecond)
			f.mu.Lock()
		}
		f.stopBarrier = 0 // the barrier opens once
		f.stops--
	}
	c.State = "exited"
	f.changed()
	return nil
}

func (f *fakeEngine) Remove(ctx context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	c, err := f.find(id)
	if err != nil {
		f.record("rm %s", id)
		return err
	}
	f.record("rm %s", c.Name)
	if err := f.removeErr[c.Name]; err != nil {
		return err
	}
	f.drop(c)
	f.changed()
	return nil
}

func (f *fakeEngine) ImageID(_ context.Context, image string) (string, error) { return image, nil }

func (f *fakeEngine) Pull(_ context.Context, image string, _ io.Writer) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("pull %s", image)
	return f.pullErr
}

func (f *fakeEngine) Inspect(_ context.Context, image string) (remoteImage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("inspect %s", image)
	if f.inspectErr != nil {
		return remoteImage{}, f.inspectErr
	}
	img, ok := f.inspect[image]
	if !ok {
		return remoteImage{}, errNotFound
	}
	return img, nil
}

func (f *fakeEngine) LocalImages(_ context.Context, ref string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("images %s", ref)
	return append([]string(nil), f.local[ref]...), nil
}

func (f *fakeEngine) UsedImages(_ context.Context) (map[string]bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("used images")
	if f.usedImagesErr != nil {
		return nil, f.usedImagesErr
	}
	used := map[string]bool{}
	for _, c := range f.containers {
		used[c.ImageID] = true
	}
	return used, nil
}

// RemoveImage refuses an image a container uses, as docker does.
func (f *fakeEngine) RemoveImage(_ context.Context, image string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("rmi %s", image)
	for _, c := range f.containers {
		if c.Image == image {
			return fmt.Errorf("docker image rm %s failed: Error response from daemon: conflict: unable to delete %s (must be forced) - container %s is using its referenced image", image, image, c.ID)
		}
	}
	ref := repository(image)
	kept := f.local[ref][:0]
	for _, im := range f.local[ref] {
		if im != image {
			kept = append(kept, im)
		}
	}
	f.local[ref] = kept
	return nil
}

func (f *fakeEngine) NetworkExists(_ context.Context, name string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("network %s", name)
	return f.networks[name], nil
}

func (f *fakeEngine) ComposeVersion(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.composeVersion == "" {
		return "5.6.1", nil
	}
	return f.composeVersion, nil
}

// names is the names of the project's containers, sorted.
func (f *fakeEngine) names(project string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.containers {
		if c.project == project {
			out = append(out, c.Name)
		}
	}
	sort.Strings(out)
	return out
}

func copyLabels(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

var _ engine = (*fakeEngine)(nil)
