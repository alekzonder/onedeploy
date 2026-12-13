package main

import (
	"context"
	"errors"
	"io"
	"time"
)

// container is one container of a compose project.
type container struct {
	ID, Name, Image, ImageID string
	Labels                   map[string]string
	State                    string // docker state
	Health                   string // healthy | unhealthy | starting | none
	StartedAt                time.Time
	Created                  time.Time
	// Number is compose's container number: a new container gets one
	// above the highest of the project, so a higher number is newer.
	Number   int
	Restarts int
}

// hash is the config hash the container was created with.
func (c container) hash() string { return c.Labels[labelPrefix+"config-hash"] }

// version is the version of the artifact the container runs.
func (c container) version() string { return c.Labels[labelPrefix+"version"] }

// remoteImage is an image in the registry.
type remoteImage struct {
	Digest string
	Labels map[string]string
}

// errNotFound means the registry has no such tag.
var errNotFound = errors.New("not found")

// engine is what the module needs of docker.
type engine interface {
	// Containers is every container of the compose project, also stopped ones.
	Containers(ctx context.Context, project string) ([]container, error)
	// ComposeUp runs "up -d --no-recreate --no-deps --scale app=<scale>" in dir.
	ComposeUp(ctx context.Context, dir, project, file string, scale int, log io.Writer) error
	ComposeDown(ctx context.Context, dir, project, file string, log io.Writer) error
	// Exec runs the command with sh -c in the container.
	Exec(ctx context.Context, id, command string) error
	Stop(ctx context.Context, id string, grace time.Duration) error
	Remove(ctx context.Context, id string) error
	// ImageID resolves a local image reference to the immutable ID Docker records on containers.
	ImageID(ctx context.Context, image string) (string, error)
	Pull(ctx context.Context, image string, log io.Writer) error
	// Inspect asks the registry; errNotFound when the tag does not exist.
	Inspect(ctx context.Context, image string) (remoteImage, error)
	// LocalImages is the tags and digest-only references of ref, newest first.
	LocalImages(ctx context.Context, ref string) ([]string, error)
	RemoveImage(ctx context.Context, image string) error
	// UsedImages lists immutable image IDs for all containers, including stopped ones.
	UsedImages(ctx context.Context) (map[string]bool, error)
	// NetworkExists reports whether the docker network exists.
	NetworkExists(ctx context.Context, name string) (bool, error)
	// ComposeVersion is the version of the compose plugin ("2.30.0").
	ComposeVersion(ctx context.Context) (string, error)
}
