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
	Protocol     int             `json:"protocol"`
	Name         string          `json:"name"`
	Version      string          `json:"version"`
	Description  string          `json:"description"`
	ParamsSchema json.RawMessage `json:"params_schema,omitempty"`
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
	Protocol    int             `json:"protocol"`
	Product     string          `json:"product"`
	Environment string          `json:"environment"`
	Service     string          `json:"service"`
	Artifact    Artifact        `json:"artifact"`
	Params      json.RawMessage `json:"params"`
	// Dir is the service's own directory; the module keeps its files here.
	Dir string `json:"dir"`
	// SecretsDir holds one file per secret, written by the core before the call.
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
	Missing  bool     `json:"missing"`
	Warnings []string `json:"warnings,omitempty"`
	Error    *Error   `json:"error"`
}

// Response is written to stdout by "prepare", "release" and "remove".
type Response struct {
	Changed bool   `json:"changed"`
	Error   *Error `json:"error"`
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
	Health    string    `json:"health"`
	StartedAt time.Time `json:"started_at"`
	Restarts  int       `json:"restarts"`
}

// StatusResponse is written to stdout by "status".
type StatusResponse struct {
	Present bool `json:"present"`
	// Version and Revision are those of the newest instances.
	Version    string     `json:"version,omitempty"`
	Revision   string     `json:"revision,omitempty"`
	ConfigHash string     `json:"config_hash,omitempty"`
	Instances  []Instance `json:"instances"`
	Error      *Error     `json:"error"`
}
