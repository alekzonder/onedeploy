package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// dockerCLI is the engine of the docker command line.
type dockerCLI struct{ bin string }

var _ engine = dockerCLI{}

// run executes the docker CLI in dir and returns its stdout and stderr.
// With a log, both also go to the log as they are produced.
func (d dockerCLI) run(ctx context.Context, dir string, log io.Writer, args ...string) (string, string, error) {
	cmd := exec.CommandContext(ctx, d.bin, args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if log != nil {
		// Two goroutines copy stdout and stderr; one lock keeps their
		// writes into the log apart.
		lw := &lockedWriter{w: log}
		cmd.Stdout = io.MultiWriter(&stdout, lw)
		cmd.Stderr = io.MultiWriter(&stderr, lw)
	}
	// docker stays in the module's process group: when the module is
	// killed, so is the command it runs. When ctx ends, the command gets
	// SIGTERM and, a second later, SIGKILL.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	if ctx.Err() != nil {
		err = fmt.Errorf("stopped: %w", ctx.Err())
	}
	return stdout.String(), stderr.String(), err
}

// lockedWriter lets several goroutines write into one writer.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// repository is the image name without its tag.
func repository(image string) string {
	image, _, _ = strings.Cut(image, "@")
	if i := strings.LastIndex(image, ":"); i > strings.LastIndex(image, "/") {
		return image[:i]
	}
	return image
}

// failure words an error of a docker command in one line.
func failure(what, stderr string, err error) error {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return fmt.Errorf("%s: %w", what, err)
	}
	if line := lastLine(stderr); line != "" {
		return fmt.Errorf("%s failed: %s", what, line)
	}
	return fmt.Errorf("%s failed with exit code %d", what, exit.ExitCode())
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.Join(strings.Fields(lines[len(lines)-1]), " ")
}

// A registry that refuses to answer often words it like "not found"
// ("repository does not exist or may require authorization"). A refusal is
// never "there is no such image".
var (
	deniedRE   = regexp.MustCompile(`(?i)denied|unauthori[sz]ed|authentication|authorization|forbidden|insufficient_scope|may require`)
	notFoundRE = regexp.MustCompile(`(?i)manifest unknown|no such manifest|not found`)
	noBuildxRE = regexp.MustCompile(`(?i)is not a docker command|unknown command|unknown flag|unknown shorthand flag`)
)

// missing reports whether docker said that the image does not exist.
func missing(stderr string) bool {
	return notFoundRE.MatchString(stderr) && !deniedRE.MatchString(stderr)
}

// inspectJSON is the part of "docker inspect" of a container the module reads.
type inspectJSON struct {
	Image        string    `json:"Image"`
	ID           string    `json:"Id"`
	Name         string    `json:"Name"`
	Created      time.Time `json:"Created"`
	RestartCount int       `json:"RestartCount"`
	State        struct {
		Status    string    `json:"Status"`
		StartedAt time.Time `json:"StartedAt"`
		Health    *struct {
			Status string `json:"Status"`
		} `json:"Health"`
	} `json:"State"`
	Config struct {
		Image  string            `json:"Image"`
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
}

func (d dockerCLI) Containers(ctx context.Context, project string) ([]container, error) {
	out, stderr, err := d.run(ctx, "", nil, "ps", "-a", "-q", "--filter", "label=com.docker.compose.project="+project)
	if err != nil {
		return nil, failure("docker ps", stderr, err)
	}
	ids := strings.Fields(out)
	if len(ids) == 0 {
		return nil, nil
	}
	out, stderr, err = d.run(ctx, "", nil, append([]string{"inspect"}, ids...)...)
	if err != nil {
		return nil, failure("docker inspect", stderr, err)
	}
	var raw []inspectJSON
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return nil, fmt.Errorf("cannot read docker inspect: %w", err)
	}
	cs := make([]container, 0, len(raw))
	for _, r := range raw {
		c := container{
			ID:        r.ID,
			Name:      strings.TrimPrefix(r.Name, "/"),
			Image:     r.Config.Image,
			ImageID:   r.Image,
			Labels:    r.Config.Labels,
			State:     r.State.Status,
			Health:    "none",
			StartedAt: r.State.StartedAt,
			Created:   r.Created,
			Restarts:  r.RestartCount,
		}
		c.Number, _ = strconv.Atoi(r.Config.Labels["com.docker.compose.container-number"])
		if r.State.Health != nil && r.State.Health.Status != "" {
			c.Health = r.State.Health.Status
		}
		if c.Labels == nil {
			c.Labels = map[string]string{}
		}
		cs = append(cs, c)
	}
	return cs, nil
}

func (d dockerCLI) ComposeUp(ctx context.Context, dir, project, file string, scale int, log io.Writer) error {
	_, stderr, err := d.run(ctx, dir, log, "compose", "-p", project, "-f", file,
		"up", "-d", "--no-recreate", "--no-deps", "--scale", "app="+strconv.Itoa(scale))
	if err != nil {
		return failure("docker compose up", stderr, err)
	}
	return nil
}

func (d dockerCLI) ComposeDown(ctx context.Context, dir, project, file string, log io.Writer) error {
	_, stderr, err := d.run(ctx, dir, log, "compose", "-p", project, "-f", file, "down", "--remove-orphans")
	if err != nil {
		return failure("docker compose down", stderr, err)
	}
	return nil
}

func (d dockerCLI) Exec(ctx context.Context, id, command string) error {
	_, stderr, err := d.run(ctx, "", nil, "exec", id, "sh", "-c", command)
	if err != nil {
		return failure("docker exec "+id, stderr, err)
	}
	return nil
}

func (d dockerCLI) Stop(ctx context.Context, id string, grace time.Duration) error {
	seconds := int(math.Ceil(grace.Seconds()))
	_, stderr, err := d.run(ctx, "", nil, "stop", "-t", strconv.Itoa(seconds), id)
	if err != nil {
		return failure("docker stop "+id, stderr, err)
	}
	return nil
}

func (d dockerCLI) Remove(ctx context.Context, id string) error {
	_, stderr, err := d.run(ctx, "", nil, "rm", "-f", id)
	if err != nil {
		return failure("docker rm "+id, stderr, err)
	}
	return nil
}

func (d dockerCLI) ImageID(ctx context.Context, image string) (string, error) {
	out, stderr, err := d.run(ctx, "", nil, "image", "inspect", "--format", "{{.Id}}", "--", image)
	if err != nil {
		return "", failure("docker image inspect "+image, stderr, err)
	}
	id := strings.TrimSpace(out)
	if !digestRe.MatchString(id) {
		return "", fmt.Errorf("cannot read image ID for %s", image)
	}
	return id, nil
}

func (d dockerCLI) Pull(ctx context.Context, image string, log io.Writer) error {
	_, stderr, err := d.run(ctx, "", log, "pull", "--", image)
	if err != nil {
		return failure("docker pull "+image, stderr, err)
	}
	return nil
}

// Inspect reads the digest and labels of an image in the registry, without
// pulling it when buildx is there. Its error other than errNotFound is the
// last line docker printed.
func (d dockerCLI) Inspect(ctx context.Context, image string) (remoteImage, error) {
	out, stderr, err := d.run(ctx, "", nil, "buildx", "imagetools", "inspect", "--format", "{{json .}}", "--", image)
	switch {
	case err == nil:
		return parseImagetools(out)
	case noBuildxRE.MatchString(stderr):
		return d.inspectPulled(ctx, image)
	}
	return remoteImage{}, registryError(stderr, err)
}

func registryError(stderr string, err error) error {
	if missing(stderr) {
		return errNotFound
	}
	if line := lastLine(stderr); line != "" {
		return errors.New(line)
	}
	return err
}

// parseImagetools reads "docker buildx imagetools inspect --format
// {{json .}}": the digest of the manifest and the labels of the image
// config, which for an image of several platforms is a map of them, of which
// the first by name is taken.
func parseImagetools(out string) (remoteImage, error) {
	var doc struct {
		Manifest struct {
			Digest string `json:"digest"`
		} `json:"manifest"`
		Image json.RawMessage `json:"image"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		return remoteImage{}, fmt.Errorf("cannot read docker buildx imagetools inspect: %w", err)
	}
	type imageConfig struct {
		Config *struct {
			Labels map[string]string `json:"Labels"`
		} `json:"config"`
	}
	img := remoteImage{Digest: doc.Manifest.Digest}
	var single imageConfig
	if json.Unmarshal(doc.Image, &single) == nil && single.Config != nil {
		img.Labels = single.Config.Labels
		return img, nil
	}
	var multi map[string]imageConfig
	if json.Unmarshal(doc.Image, &multi) != nil || len(multi) == 0 {
		return img, nil
	}
	platforms := make([]string, 0, len(multi))
	for p := range multi {
		platforms = append(platforms, p)
	}
	sort.Strings(platforms)
	if c := multi[platforms[0]].Config; c != nil {
		img.Labels = c.Labels
	}
	return img, nil
}

// inspectPulled is the way without buildx: ask for the manifest, then pull
// the image and look at it.
func (d dockerCLI) inspectPulled(ctx context.Context, image string) (remoteImage, error) {
	if _, stderr, err := d.run(ctx, "", nil, "manifest", "inspect", "--", image); err != nil {
		return remoteImage{}, registryError(stderr, err)
	}
	if _, stderr, err := d.run(ctx, "", nil, "pull", "--", image); err != nil {
		return remoteImage{}, registryError(stderr, err)
	}
	out, stderr, err := d.run(ctx, "", nil, "image", "inspect", "--format", "{{json .}}", "--", image)
	if err != nil {
		return remoteImage{}, failure("docker image inspect "+image, stderr, err)
	}
	var doc struct {
		RepoDigests []string `json:"RepoDigests"`
		Config      struct {
			Labels map[string]string `json:"Labels"`
		} `json:"Config"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		return remoteImage{}, fmt.Errorf("cannot read docker image inspect: %w", err)
	}
	img := remoteImage{Labels: doc.Config.Labels}
	if _, digest, ok := strings.Cut(image, "@"); ok {
		for _, rd := range doc.RepoDigests {
			if rd == image {
				img.Digest = digest
				break
			}
		}
		return img, nil
	}
	repo := repository(image)
	for _, rd := range doc.RepoDigests {
		name, digest, ok := strings.Cut(rd, "@")
		if ok && (name == repo || img.Digest == "") {
			img.Digest = digest
		}
	}
	return img, nil
}

// LocalImages lists tags and digest-only references, newest first.
func (d dockerCLI) LocalImages(ctx context.Context, ref string) ([]string, error) {
	out, stderr, err := d.run(ctx, "", nil, "image", "ls", "--digests", "--format", "{{.Tag}} {{.Digest}} {{.CreatedAt}}", "--", ref)
	if err != nil {
		return nil, failure("docker image ls "+ref, stderr, err)
	}
	type local struct {
		image   string
		created time.Time
	}
	var images []local
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		tag, rest, _ := strings.Cut(strings.TrimSpace(line), " ")
		digest, created, ok := strings.Cut(rest, " ")
		if !ok {
			continue
		}
		image := ref + ":" + tag
		if tag == "<none>" {
			if !digestRe.MatchString(digest) {
				continue
			}
			image = ref + "@" + digest
		}
		t, err := time.Parse("2006-01-02 15:04:05 -0700 MST", created)
		if err != nil {
			return nil, fmt.Errorf("cannot read docker image ls: %q: %w", line, err)
		}
		images = append(images, local{image: image, created: t})
	}
	sort.SliceStable(images, func(i, j int) bool { return images[i].created.After(images[j].created) })
	names := make([]string, len(images))
	for i, im := range images {
		names[i] = im.image
	}
	return names, nil
}

// docker ps can print a mutable tag even when another reference points to
// the same image. Inspect every container for the ID it actually uses.
func (d dockerCLI) UsedImages(ctx context.Context) (map[string]bool, error) {
	out, stderr, err := d.run(ctx, "", nil, "ps", "-a", "-q", "--no-trunc")
	if err != nil {
		return nil, failure("docker ps", stderr, err)
	}
	ids := strings.Fields(out)
	used := map[string]bool{}
	if len(ids) == 0 {
		return used, nil
	}
	args := []string{"container", "inspect", "--format", "{{.Image}}", "--"}
	out, stderr, err = d.run(ctx, "", nil, append(args, ids...)...)
	if err != nil {
		return nil, failure("docker container inspect", stderr, err)
	}
	images := strings.Fields(out)
	if len(images) != len(ids) {
		return nil, errors.New("incomplete docker container inspect result")
	}
	for _, id := range images {
		if !digestRe.MatchString(id) {
			return nil, errors.New("cannot read container image ID")
		}
		used[id] = true
	}
	return used, nil
}

func (d dockerCLI) RemoveImage(ctx context.Context, image string) error {
	_, stderr, err := d.run(ctx, "", nil, "image", "rm", "--", image)
	if err != nil {
		return failure("docker image rm "+image, stderr, err)
	}
	return nil
}

// NetworkExists reports whether the docker network exists on this host.
func (d dockerCLI) NetworkExists(ctx context.Context, name string) (bool, error) {
	_, stderr, err := d.run(ctx, "", nil, "network", "inspect", "--format", "{{.Name}}", "--", name)
	switch {
	case err == nil:
		return true, nil
	case notFoundRE.MatchString(stderr):
		return false, nil
	}
	return false, failure("docker network inspect "+name, stderr, err)
}

// ComposeVersion is the version of the compose plugin, without a "v".
func (d dockerCLI) ComposeVersion(ctx context.Context) (string, error) {
	out, stderr, err := d.run(ctx, "", nil, "compose", "version", "--short")
	if err != nil {
		return "", failure("docker compose version", stderr, err)
	}
	return strings.TrimPrefix(strings.TrimSpace(out), "v"), nil
}
