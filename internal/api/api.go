// Package api holds the types shared by the master, the agent and the client.
// Every type is a JSON document of the HTTP API; the field comments are the
// documentation of the fields.
package api

import (
	"time"

	"github.com/alekzonder/onedeploy/pkg/module"

	"github.com/alekzonder/onedeploy/internal/state"
)

// Pair names one environment of one product.
type Pair struct {
	Product     string `json:"product"`
	Environment string `json:"environment"`
}

// Hello is what an agent says when it registers with the master.
type Hello struct {
	// Name is the name of the agent; it is the name of its token.
	Name string `json:"name"`
	// Version is the version of the onedeploy program of the agent.
	Version string `json:"version"`
	// Serves lists the pairs of product and environment the agent serves.
	Serves []Pair `json:"serves,omitempty"`
	// Labels are free-form labels of the host; services select hosts by them.
	Labels map[string]string `json:"labels,omitempty"`
	// Modules describes the deploy modules installed on the host.
	Modules []module.Description `json:"modules"`
}

// Task is one piece of work the master hands to an agent.
type Task struct {
	// ID is the number of the task, assigned by the master.
	ID int64 `json:"id"`
	// Kind is the module command: check, prepare, release, remove or status.
	Kind string `json:"kind"`
	// Product is the product of the service.
	Product string `json:"product"`
	// Environment is the environment of the service.
	Environment string `json:"environment"`
	// Service is the name of the service.
	Service string `json:"service"`
	// Spec is the service to check, prepare, release or ask the status of;
	// nil for remove.
	Spec *state.Service `json:"spec,omitempty"`
	// TimeoutMS is the time the module is given, in milliseconds; the master
	// waits TimeoutMS plus 60 seconds for the result.
	TimeoutMS int64 `json:"timeout_ms"`
	// DeploymentID is the deployment the task belongs to; 0 for a task of a
	// plan check.
	DeploymentID int64 `json:"deployment_id,omitempty"`
}

// TaskResult is what an agent reports for a task.
type TaskResult struct {
	// OK is true when the module command succeeded.
	OK bool `json:"ok"`
	// Error says why the task failed; empty when it succeeded.
	Error string `json:"error,omitempty"`
	// Changed is true when the command changed something on the host.
	Changed bool `json:"changed"`
	// Serves is, for a release that failed, what the module said serves
	// afterwards: previous, target, mixed or none. Empty otherwise.
	Serves string `json:"serves,omitempty"`
	// ConfigHash is, for a release that succeeded, the hash status will
	// report for it.
	ConfigHash string `json:"config_hash,omitempty"`
	// Check is the module's answer to a check task.
	Check *module.CheckResponse `json:"check,omitempty"`
	// Status is the module's answer to a status task.
	Status *module.StatusResponse `json:"status,omitempty"`
}

// LogLine is one line of the output of a deployment, sent by an agent.
type LogLine struct {
	// Time is when the line was written.
	Time time.Time `json:"time"`
	// Text is the line, without the line break.
	Text string `json:"text"`
}

// ServiceStatus is what an agent knows about one service on its host.
type ServiceStatus struct {
	// Product is the product of the service.
	Product string `json:"product"`
	// Environment is the environment of the service.
	Environment string `json:"environment"`
	// Service is the name of the service.
	Service string `json:"service"`
	// Module is the module the agent used for this service last.
	Module string `json:"module"`
	// Released is what the agent released last with success; nil when no
	// release succeeded yet.
	Released *state.Service `json:"released"`
	// Status is the module's answer to a status request made with Released
	// (without an artifact when Released is nil).
	Status module.StatusResponse `json:"status"`
	// StatusError is set when the module could not answer: the state of the
	// host is then unknown, not absent.
	StatusError string `json:"status_error,omitempty"`
	// At is when the agent asked the module.
	At time.Time `json:"at"`
}

// Agent is a registered agent as the master lists it.
type Agent struct {
	// Name is the name of the agent.
	Name string `json:"name"`
	// Version is the version of the onedeploy program of the agent.
	Version string `json:"version"`
	// Serves lists the pairs the agent serves.
	Serves []Pair `json:"serves"`
	// Labels are the labels of the host.
	Labels map[string]string `json:"labels"`
	// Modules describes the deploy modules installed on the host.
	Modules []module.Description `json:"modules"`
	// Registered is when the agent first registered.
	Registered time.Time `json:"registered"`
	// LastSeen is when the agent last contacted the master.
	LastSeen time.Time `json:"last_seen"`
	// Disabled is true when an operator disabled the agent: it gets no tasks.
	Disabled bool `json:"disabled"`
	// Online is filled by the server: LastSeen is within agent_timeout.
	Online bool `json:"online"`
}

// Action is one planned change of one service.
type Action struct {
	// Agent is the agent that carries the action out.
	Agent string `json:"agent"`
	// Service is the name of the service.
	Service string `json:"service"`
	// Action is create, update, remove or none.
	Action state.Action `json:"action"`
	// Fields names the parts of the service that differ (update only).
	Fields []string `json:"fields,omitempty"`
	// From is the service as it is now; nil for create.
	From *state.Service `json:"from,omitempty"`
	// To is the service as it will be; nil for remove.
	To *state.Service `json:"to,omitempty"`
	// Downtime is true when the release stops the service while it runs
	// (from the module's check).
	Downtime bool `json:"downtime,omitempty"`
	// ReleaseTimeoutMS is the longest the release may need (from the
	// module's check); 0 when the module did not say.
	ReleaseTimeoutMS int64 `json:"release_timeout_ms,omitempty"`
}

// Check is one check a plan went through.
type Check struct {
	// Name is the check: state, placement, artifact or secrets.
	Name string `json:"name"`
	// OK is true when the check passed.
	OK bool `json:"ok"`
	// Details lists what the check found, one line each.
	Details []string `json:"details,omitempty"`
}

// Plan is what an apply would do, computed and stored by the master.
type Plan struct {
	// ID is the number of the plan.
	ID int64 `json:"id"`
	// Product is the product the plan is for.
	Product string `json:"product"`
	// Environment is the environment the plan is for.
	Environment string `json:"environment"`
	// Source says where the target came from: "release 118", "manual" or
	// "rollback to 40".
	Source string `json:"source"`
	// Status is ready, failed, applying, applied, stale or cancelled
	// (superseded is set by stage 3 only).
	Status string `json:"status"`
	// BaseRevision is the desired revision the plan was made against.
	BaseRevision int `json:"base_revision"`
	// Target is the state the plan leads to.
	Target *state.State `json:"target,omitempty"`
	// Actions are the planned changes.
	Actions []Action `json:"actions"`
	// Checks are the checks the plan went through.
	Checks []Check `json:"checks"`
	// Warnings are remarks that do not stop the plan.
	Warnings []string `json:"warnings,omitempty"`
	// Created is when the plan was made.
	Created time.Time `json:"created"`
	// By is the name of the token that asked for the plan.
	By string `json:"by"`
	// DeploymentID is the deployment that applied the plan; 0 until then.
	DeploymentID int64 `json:"deployment_id,omitempty"`
}

// Step is one task of a deployment.
type Step struct {
	// Seq is the position of the step in the deployment, from 1.
	Seq int `json:"seq"`
	// Stage is prepare or release.
	Stage string `json:"stage"`
	// Agent is the agent that carries the step out.
	Agent string `json:"agent"`
	// Service is the name of the service.
	Service string `json:"service"`
	// Kind is the task kind: prepare, release or remove.
	Kind string `json:"kind"`
	// Status is pending, running, done, failed or skipped.
	Status string `json:"status"`
	// Error says why the step failed; empty otherwise.
	Error string `json:"error,omitempty"`
	// Serves is what the module said serves after a failed release.
	Serves string `json:"serves,omitempty"`
	// Started is when the step began; nil before.
	Started *time.Time `json:"started,omitempty"`
	// Finished is when the step ended; nil before.
	Finished *time.Time `json:"finished,omitempty"`
}

// Deployment is the application of a plan.
type Deployment struct {
	// ID is the number of the deployment.
	ID int64 `json:"id"`
	// PlanID is the plan it applies.
	PlanID int64 `json:"plan_id"`
	// Product is the product deployed.
	Product string `json:"product"`
	// Environment is the environment deployed.
	Environment string `json:"environment"`
	// Status is running, applied or failed.
	Status string `json:"status"`
	// Stage is prepare or release: the stage the deployment is in, or
	// failed in.
	Stage string `json:"stage"`
	// Revision is the revision it recorded; 0 when it failed in prepare.
	Revision int `json:"revision"`
	// Started is when the deployment began.
	Started time.Time `json:"started"`
	// Finished is when it ended; nil while it runs.
	Finished *time.Time `json:"finished,omitempty"`
	// By is the name of the token that applied the plan.
	By string `json:"by"`
	// Error says why the deployment failed; empty otherwise.
	Error string `json:"error,omitempty"`
	// Steps are the steps of the deployment, in order.
	Steps []Step `json:"steps,omitempty"`
}

// AuditEntry is one line of the audit log: a mutating call.
type AuditEntry struct {
	// Time is when the call was made.
	Time time.Time `json:"time"`
	// Token is the name of the token that made the call.
	Token string `json:"token"`
	// Action names the call, for example "plan.apply".
	Action string `json:"action"`
	// Product is the product the call concerned; empty when none.
	Product string `json:"product,omitempty"`
	// Environment is the environment the call concerned; empty when none.
	Environment string `json:"environment,omitempty"`
	// Detail is free text about the call; it never holds a secret.
	Detail string `json:"detail,omitempty"`
	// OK is true when the call succeeded.
	OK bool `json:"ok"`
}

// Error is the body of every answer that is not a success.
type Error struct {
	// Error says what went wrong.
	Error string `json:"error"`
	// Number is, for a release push that was rejected, the number the
	// rejected release was stored under; 0 otherwise.
	Number int `json:"number,omitempty"`
}

// PushResult answers a release push that was accepted.
type PushResult struct {
	// Number is the number of the release in its product.
	Number int `json:"number"`
	// Added is false when a release with the same content was already
	// stored: Number is then that release.
	Added bool `json:"added"`
}

// Release is a release document as the master stored it.
type Release struct {
	// Product is the product of the release.
	Product string `json:"product"`
	// Number is the number of the release in its product, from 1.
	Number int `json:"number"`
	// Revision is the commit the release was made from; empty for a
	// rejected release.
	Revision string `json:"revision"`
	// Digest is the sha256 of the content; empty for a rejected release.
	Digest string `json:"digest"`
	// Subject is the subject of the commit.
	Subject string `json:"subject"`
	// Created is the time written in the document; for a rejected release,
	// when it was received.
	Created time.Time `json:"created"`
	// Received is when the master got the document.
	Received time.Time `json:"received"`
	// Status is accepted or rejected.
	Status string `json:"status"`
	// Reason says why the release was rejected; empty otherwise.
	Reason string `json:"reason,omitempty"`
	// Document is the release document as received (YAML); only when one
	// release is asked for. Bytes that are not UTF-8 are replaced by U+FFFD.
	Document string `json:"document,omitempty"`
}

// HelloResult answers an agent's hello.
type HelloResult struct {
	// Heartbeat is how often the agent must contact the master to stay
	// online, a Go duration such as "30s": a third of agent_timeout. It is
	// also the longest wait of a poll for tasks.
	Heartbeat string `json:"heartbeat"`
}

// LogBatch is a batch of log lines of a task, sent by an agent. It may be
// empty: it then only tells the master that the agent is alive.
type LogBatch struct {
	// Lines are the lines, in order.
	Lines []LogLine `json:"lines"`
}

// StatusReport is what an agent knows about all its services; it replaces
// what the master knew.
type StatusReport struct {
	// Services are the services on the agent's host.
	Services []ServiceStatus `json:"services"`
}
