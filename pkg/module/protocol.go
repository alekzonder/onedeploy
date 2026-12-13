// Package module is the SDK for onedeploy modules.
//
// A module is a standalone executable named onedeploy-<name>, started by an
// agent for one command. It reads one JSON request from stdin and writes one
// JSON answer to stdout; stderr is a log for people. A module decides
// nothing, keeps no history and sends nothing; every command is idempotent.
package module

import (
	"encoding/json"
	"fmt"
	"time"
)

// ProtocolVersion is the version of the JSON protocol implemented by this SDK.
const ProtocolVersion = 1

// Description is the answer to "onedeploy-<name> describe".
type Description struct {
	// Guarded promises a check of container ownership before release and remove.
	Guarded      bool            `json:"guarded,omitempty"`
	Protocol     int             `json:"protocol"`
	Name         string          `json:"name"`
	Version      string          `json:"version"`
	Description  string          `json:"description"`
	ParamsSchema json.RawMessage `json:"params_schema,omitempty"`
	// Slots is true when the module runs several versions of a service
	// side by side: it takes a request with a slot. A module that does not
	// say so is never sent one.
	Slots bool `json:"slots,omitempty"`
	// Digests promises immutable artifact selection and live identity checks.
	Digests bool `json:"digests,omitempty"`
}

// Artifact names what a service runs.
type Artifact struct {
	Ref      string `json:"ref"`
	Version  string `json:"version"`
	Revision string `json:"revision,omitempty"`
	Digest   string `json:"digest,omitempty"`
}

// Error reports that a module could not do what it was asked.
type Error struct {
	// Message is one line, without secrets.
	Message string `json:"message"`
}

// Errorf builds an Error from a format.
func Errorf(format string, a ...any) *Error {
	return &Error{Message: fmt.Sprintf(format, a...)}
}

// Request is sent on stdin of check, prepare, release, remove and status.
type Request struct {
	Guarded     bool   `json:"guarded,omitempty"`
	Protocol    int    `json:"protocol"`
	Product     string `json:"product"`
	Environment string `json:"environment"`
	Service     string `json:"service"`
	// Slot is the version's slot of a service that runs several versions
	// side by side; empty for an ordinary service. Everything the module
	// names by the service on the host it names by the service and the slot.
	Slot     string          `json:"slot,omitempty"`
	Artifact Artifact        `json:"artifact"`
	Params   json.RawMessage `json:"params"`
	// Dir is the service's own directory, an absolute path; the module
	// keeps its files here and nowhere else.
	Dir string `json:"dir"`
	// SecretsDir is an absolute path, required when Secrets is not empty.
	// The core writes the secret of name and version as the file
	// <SecretsDir>/<name>/<version> before the call and never rewrites it.
	SecretsDir string `json:"secrets_dir"`
	// Secrets maps a secret name to its version.
	Secrets   map[string]int `json:"secrets"`
	TimeoutMS int64          `json:"timeout_ms"`
}

// CheckResponse is written to stdout by "check".
type CheckResponse struct {
	// Artifact is what was found, with revision and digest filled; nil with Error.
	Artifact *Artifact `json:"artifact"`
	// Missing is true when the artifact does not exist; false with Error
	// means the module could not find out.
	Missing bool `json:"missing"`
	// Downtime is true when a release of this request stops the service
	// while it runs.
	Downtime bool `json:"downtime,omitempty"`
	// ReleaseTimeoutMS is the longest a release of this request may need;
	// the core gives the release call at least this as timeout_ms. 0: not said.
	ReleaseTimeoutMS int64    `json:"release_timeout_ms,omitempty"`
	Warnings         []string `json:"warnings,omitempty"`
	Error            *Error   `json:"error"`
}

// What serves after a failed release, in Response.Serves.
const (
	// ServesPrevious: the version that completed last serves in full.
	ServesPrevious = "previous"
	// ServesTarget: the version of the request serves in full; cleanup is pending.
	ServesTarget = "target"
	// ServesMixed: anything partial, or instances of several versions.
	ServesMixed = "mixed"
	// ServesNone: no instance serves.
	ServesNone = "none"
)

// Response is written to stdout by "prepare", "release" and "remove".
type Response struct {
	Changed bool `json:"changed"`
	// Serves says, after a failed release, what serves: ServesPrevious,
	// ServesTarget, ServesMixed or ServesNone; empty otherwise.
	Serves string `json:"serves,omitempty"`
	// ConfigHash is, after a successful release, the config hash that
	// status reports from now on.
	ConfigHash string `json:"config_hash,omitempty"`
	Error      *Error `json:"error"`
}

// Instance is one running copy of a service.
type Instance struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Version    string `json:"version"`
	ConfigHash string `json:"config_hash"`
	// State is running, exited, created, restarting or dead.
	State string `json:"state"`
	// Health is healthy, unhealthy, starting or none.
	Health string `json:"health"`
	// Serving is true when the instance gets traffic by the module's own rule.
	Serving   bool      `json:"serving"`
	StartedAt time.Time `json:"started_at"`
	Restarts  int       `json:"restarts"`
}

// StatusResponse is written to stdout by "status".
type StatusResponse struct {
	// TargetServing counts only instances matching this request, including its digest.
	TargetServing *int `json:"target_serving,omitempty"`
	// Digest is the requested digest verified on every converged replica.
	Digest string `json:"digest,omitempty"`
	// Present is true when the service has an instance or a completed
	// release on the host.
	Present bool `json:"present"`
	// Version, Revision and ConfigHash are those of the release the module
	// completed last; empty when none completed.
	Version    string `json:"version,omitempty"`
	Revision   string `json:"revision,omitempty"`
	ConfigHash string `json:"config_hash,omitempty"`
	// InProgress is true when a release of another version is recorded as
	// unfinished.
	InProgress bool `json:"in_progress"`
	// Wanted is how many instances should serve: the replicas of the
	// request's params when it carries params, else of the completed release.
	Wanted int `json:"wanted"`
	// Serving is how many instances serve by the module's own rule.
	Serving int `json:"serving"`
	// Converged is true when the service is exactly what the request
	// describes; always false for a request without an artifact.
	Converged bool       `json:"converged"`
	Instances []Instance `json:"instances"`
	Error     *Error     `json:"error"`
}

// Absent is positive evidence that no release or partial target remains.
func (s StatusResponse) Absent() bool {
	return s.Error == nil && !s.Present && !s.InProgress && !s.Converged && s.Version == "" && s.ConfigHash == "" && len(s.Instances) == 0 && s.Serving == 0
}
