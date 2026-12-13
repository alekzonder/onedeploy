// Package api holds the types shared by the master, the agent and the client.
// Every type is a JSON document of the HTTP API; the field comments are the
// documentation of the fields.
package api

import (
	"time"

	"github.com/alekzonder/onedeploy/pkg/module"

	"github.com/alekzonder/onedeploy/internal/state"
)

// ProtocolVersion is the version of the protocol between the master and
// its agents: the JSON of the agent routes (/api/v1/agent/...) and the
// session header. It is not the module protocol (pkg/module). Adding an
// optional field to a body does not change it: both sides ignore fields
// they do not know on these routes. Anything else does (a new required
// field, a field whose meaning changes, a new rule), and the master is
// upgraded first: a master refuses the hello of an agent that speaks
// another number, and an agent refuses a master that answers another.
const ProtocolVersion = 1

// PinnedHeader is the header of the answer to the state a release gives an
// environment (GET .../state?release=N): the pins that state took, as a
// query string service=pinned version (url.Values encoding), sorted by
// service; absent when it took none.
const PinnedHeader = "X-Onedeploy-Pinned"

// ReleaseVersionsHeader goes with PinnedHeader: the version the release
// itself gives each pinned service, in the same encoding.
const ReleaseVersionsHeader = "X-Onedeploy-Release-Versions"

// SessionHeader is the header that carries an agent's session, from the
// answer to its hello, on every later call of the agent.
const SessionHeader = "X-Onedeploy-Session"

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
	// Protocol is the master-agent protocol the agent speaks,
	// ProtocolVersion; required.
	Protocol int `json:"protocol"`
	// Instance is a random id the agent made once and keeps in its state
	// directory: it tells two hosts that use one name and token apart.
	Instance string `json:"instance"`
	// Serves lists the pairs of product and environment the agent serves.
	Serves []Pair `json:"serves,omitempty"`
	// Labels are free-form labels of the host; services select hosts by them.
	Labels map[string]string `json:"labels,omitempty"`
	// Modules describes the deploy modules installed on the host.
	Modules []module.Description `json:"modules"`
}

// Task is one piece of work the master hands to an agent.
type Task struct {
	Instance string         `json:"instance,omitempty"`
	Module   string         `json:"module,omitempty"`
	From     *state.Service `json:"from,omitempty"`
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
	// Slot is the slot of a version of a keep_versions service; empty for an
	// ordinary service.
	Slot string `json:"slot,omitempty"`
	// Spec is the service to check, prepare, release or ask the status of;
	// nil for remove.
	Spec *state.Service `json:"spec,omitempty"`
	// TimeoutMS is the time the module is given, in milliseconds; the master
	// waits TimeoutMS plus 60 seconds for the result.
	TimeoutMS int64 `json:"timeout_ms"`
	// DeploymentID is the deployment the task belongs to; 0 for a task of a
	// plan check.
	DeploymentID int64 `json:"deployment_id,omitempty"`
	// Secrets are, for prepare and release, where the agent reads each
	// secret of the spec from: one reference per secret, by name. Absent
	// for the other kinds and for a service without secrets.
	Secrets []SecretRef `json:"secrets,omitempty"`
}

// SecretRef names one version of a secret in the secrets provider. It
// never carries the value.
type SecretRef struct {
	// Name is the name of the secret in the service's spec.
	Name string `json:"name"`
	// Path is the path of the secret in the provider.
	Path string `json:"path"`
	// Version is the version to read, 1 or more.
	Version int `json:"version"`
}

// TaskResult is what an agent reports for a task.
type TaskResult struct {
	Released *state.Service `json:"released,omitempty"`
	Recorded bool           `json:"recorded,omitempty"`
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
	// Slot is the slot of a version of a keep_versions service; empty for an
	// ordinary service.
	Slot string `json:"slot,omitempty"`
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
	Instance string `json:"instance,omitempty"`
	Module   string `json:"module,omitempty"`
	// Agent is the agent that carries the action out.
	Agent string `json:"agent"`
	// Service is the name of the service.
	Service string `json:"service"`
	// Slot is the slot of a version of a keep_versions service; empty for an
	// ordinary service.
	Slot string `json:"slot,omitempty"`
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
	RetryOf  int64 `json:"retry_of,omitempty"`
	Replaces int64 `json:"replaces,omitempty"`
	// ID is the number of the plan.
	ID int64 `json:"id"`
	// Product is the product the plan is for.
	Product string `json:"product"`
	// Environment is the environment the plan is for.
	Environment string `json:"environment"`
	// Source says where the target came from: "release 118", "manual" or
	// "rollback to 40".
	Source string `json:"source"`
	// Status is ready, failed, applying, applied, stale, cancelled or
	// superseded (a ready plan of automation that a newer one replaced).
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
	// Auto is true for a plan built by automation or from the source
	// auto; applying it sets no hold.
	Auto bool `json:"auto,omitempty"`
	// SecretsUnread is true on a plan just built when its secrets check
	// failed because the secrets provider could not be read (not because a
	// secret does not exist). It is neither sent nor stored.
	SecretsUnread bool `json:"-"`
}

// Step is one task of a deployment.
type Step struct {
	TaskID int64 `json:"task_id,omitempty"`
	// Seq is the position of the step in the deployment, from 1.
	Seq int `json:"seq"`
	// Stage is prepare or release.
	Stage string `json:"stage"`
	// Agent is the agent that carries the step out.
	Agent string `json:"agent"`
	// Service is the name of the service.
	Service string `json:"service"`
	// Slot is the slot of a version of a keep_versions service; empty for an
	// ordinary service.
	Slot string `json:"slot,omitempty"`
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
	Recovery   *Recovery `json:"recovery,omitempty"`
	RetryOf    int64     `json:"retry_of,omitempty"`
	Replaces   int64     `json:"replaces,omitempty"`
	ReplacedBy int64     `json:"replaced_by,omitempty"`
	// ID is the number of the deployment.
	ID int64 `json:"id"`
	// PlanID is the plan it applies.
	PlanID int64 `json:"plan_id"`
	// Product is the product deployed.
	Product string `json:"product"`
	// Environment is the environment deployed.
	Environment string `json:"environment"`
	// Status is running, applied, failed or superseded.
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
	// HoldSet is, in the answer to an apply only, the hold this apply put
	// on the environment (a plan not made by automation puts it on hold);
	// absent when the environment was on hold already or the plan is
	// automation's.
	HoldSet *Hold `json:"hold_set,omitempty"`
}

// DeploymentLogLine is one stored line of the log of a deployment.
type DeploymentLogLine struct {
	// Seq is the number of the line in the deployment's log, from 1.
	Seq int `json:"seq"`
	// Time is when the line was written.
	Time time.Time `json:"time"`
	// Agent is the agent the line is about; empty for a line of the
	// deployment as a whole.
	Agent string `json:"agent"`
	// Service is the service the line is about; empty for a line of the
	// deployment as a whole.
	Service string `json:"service"`
	// Slot is the slot of a version of a keep_versions service; empty for an
	// ordinary service.
	Slot string `json:"slot,omitempty"`
	// Text is the line, without the line break.
	Text string `json:"text"`
}

// DeploymentLog is a part of the log of a deployment.
type DeploymentLog struct {
	// Lines are the lines after the one asked for, in order.
	Lines []DeploymentLogLine `json:"lines"`
	// Finished is true when the deployment no longer runs and Lines hold
	// every line after the one asked for: the log is complete.
	Finished bool `json:"finished"`
	// Removed is true when the deployment ended longer than the master's
	// log.max_age ago and its log has no line left to give: the master
	// removed it (or it never had one).
	Removed bool `json:"removed,omitempty"`
	// MaxAge is log.max_age of the master, such as "90d"; only with
	// Removed.
	MaxAge string `json:"max_age,omitempty"`
}

// AuditEntry is one line of the audit log: a mutating call.
type AuditEntry struct {
	// Time is when the call was made.
	Time time.Time `json:"time"`
	// Token is the name of the token that made the call.
	Token string `json:"token"`
	// TokenKind is the kind of that token: user, agent or publisher.
	TokenKind string `json:"token_kind"`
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
	// Reason tells a program what kind of failure it is, where Error alone
	// would need reading; empty for most errors. A plan that was not built
	// because agents did not answer in time: agents_busy when at least one
	// of them runs a task, agents_silent otherwise. A log batch of a task
	// that has ended: task_ended. A release of the next set refused (409):
	// nothing_new when the last release has its versions, set_changed when
	// the set is not the one shown, no_registry when the product has no
	// registry section.
	Reason string `json:"reason,omitempty"`
}

// The values of Error.Reason.
const (
	ReasonAgentsBusy   = "agents_busy"
	ReasonAgentsSilent = "agents_silent"
	ReasonTaskEnded    = "task_ended"
	ReasonNothingNew   = "nothing_new"
	ReasonSetChanged   = "set_changed"
	ReasonNoRegistry   = "no_registry"
)

// PushResult answers a release push that was accepted.
type PushResult struct {
	// Number is the number of the release in its product.
	Number int `json:"number"`
	// Added is false when a release with the same content was already
	// stored: Number is then that release.
	Added bool `json:"added"`
}

// CheckResult answers a ping: the master looks at the set of the product
// in the registry now, in the background.
type CheckResult struct {
	// Checking is always true.
	Checking bool `json:"checking"`
	// Ref is the registry.description of the product, without the tag.
	Ref string `json:"ref"`
}

// BuildReportResult answers a report of the builder.
type BuildReportResult struct {
	// Clean is true when the builds could be read and every build the
	// report names is done (built or skipped).
	Clean bool `json:"clean"`
	// NotDone lists what is not done, by build: "web failed"; empty when
	// clean.
	NotDone []string `json:"not_done"`
}

// ReleaseImage is one image of a release: the description or an artifact.
type ReleaseImage struct {
	// Ref is the image without the tag.
	Ref string `json:"ref"`
	// Version is the org.opencontainers.image.version of the image.
	Version string `json:"version"`
	// Revision is the commit the image was built from; empty when unknown.
	Revision string `json:"revision,omitempty"`
	// Modified is true when the image was built from a tree with
	// uncommitted changes.
	Modified bool `json:"modified,omitempty"`
}

// NextImage is one image of the next release: as the registry has it and
// as the last release has it.
type NextImage struct {
	// Ref is the image without the tag.
	Ref string `json:"ref"`
	// Description is true for the description image.
	Description bool `json:"description,omitempty"`
	// Release is the image in the last release; absent when it has none.
	Release *ReleaseImage `json:"release,omitempty"`
	// Registry is the image in the registry.
	Registry *ReleaseImage `json:"registry,omitempty"`
	// New is true when the versions differ or the last release lacks the
	// image.
	New bool `json:"new"`
}

// NextRelease is the set of a product in the registry judged against its
// last release: what a release made now would be.
type NextRelease struct {
	// ManifestWait explains a pending complete deploy-config, including the start time.
	ManifestWait string `json:"manifest_wait,omitempty"`
	// Product is the product.
	Product string `json:"product"`
	// Mode is the release mode of the product: auto or approve.
	Mode string `json:"mode"`
	// State is ready, nothing-new, waiting, unusable or unread.
	State string `json:"state"`
	// Held is why automation does not release a ready set: build (a build
	// is recorded as not done) or report (its report may still come);
	// absent when it may.
	Held string `json:"held,omitempty"`
	// Line says the state in one line.
	Line string `json:"line"`
	// Key names the set by its versions; a create may pass it back.
	Key string `json:"key,omitempty"`
	// Last is the number of the last release; 0 when none.
	Last int `json:"last"`
	// Looked is when the set shown was read; absent before the first look.
	Looked *time.Time `json:"looked,omitempty"`
	// RegistryError is why the newest look failed; the set shown is then
	// the one read before.
	RegistryError string `json:"registry_error,omitempty"`
	// New is true when a version in the registry differs from the last
	// release's.
	New bool `json:"new"`
	// Images are the followed images by ref, then the description.
	Images []NextImage `json:"images"`
}

// CreateRequest asks for a release of the next set.
type CreateRequest struct {
	// Key, when given, must be the key of the set: the set shown.
	Key string `json:"key,omitempty"`
}

// CreatedRelease answers a release made of the next set.
type CreatedRelease struct {
	// Number is the number of the release.
	Number int `json:"number"`
	// Bypassed is what held the set when it was made anyway; absent when
	// nothing held it.
	Bypassed string `json:"bypassed,omitempty"`
}

// Release is a release document as the master stored it.
type Release struct {
	// Product is the product of the release.
	Product string `json:"product"`
	// Number is the number of the release in its product, from 1.
	Number int `json:"number"`
	// Revision is the commit the release was made from; empty when the
	// document names none.
	Revision string `json:"revision"`
	// Digest is the sha256 of the content.
	Digest string `json:"digest"`
	// Subject is the subject of the commit.
	Subject string `json:"subject"`
	// Created is the time written in the document.
	Created time.Time `json:"created"`
	// Received is when the master got the document.
	Received time.Time `json:"received"`
	// MadeBy is how the release came to be: report (the master made it
	// from a run report), registry (from the versions in the registry),
	// create (a person or a pipeline asked the master to make it) or push
	// (a release document was pushed).
	MadeBy string `json:"made_by"`
	// By is the name of the token of create and push; empty for the
	// master's own.
	By string `json:"by,omitempty"`
	// Description is the image the product file was read from; only when
	// one release is asked for, and only if the document names it.
	Description *ReleaseImage `json:"description,omitempty"`
	// Artifacts are the images the services follow, sorted by ref; only
	// when one release is asked for.
	Artifacts []ReleaseImage `json:"artifacts,omitempty"`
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
	// Protocol is the master-agent protocol the master speaks.
	Protocol int `json:"protocol"`
	// Session is a new random id: the agent sends it with every later call
	// in the X-Onedeploy-Session header. A call without it, or with the
	// session of an earlier hello, is answered 409.
	Session string `json:"session"`
}

// LogBatch is a batch of log lines of a task, sent by an agent. It may be
// empty: it then only tells the master that the agent is alive.
type LogBatch struct {
	// First is the number of the first line of the batch within the task,
	// from 1: the lines of a task are numbered in order, so that the master
	// ignores the lines it already has (a batch sent again) and a gap shows
	// lines the agent dropped. 0 is taken as the next line.
	First int `json:"first,omitempty"`
	// Lines are the lines, in order.
	Lines []LogLine `json:"lines"`
}

// StatusReport is what an agent knows about all its services; it replaces
// what the master knew.
type StatusReport struct {
	// Services are the services on the agent's host.
	Services []ServiceStatus `json:"services"`
}

// PlanRequest asks the master for a plan of one product and environment.
type PlanRequest struct {
	Deployment int64 `json:"deployment,omitempty"`
	// Source is where the target comes from: auto (also when empty: the
	// target of automation, the eligible release with the pins), latest
	// (the latest accepted release), release, revision, file, retry or
	// rollback.
	Source string `json:"source"`
	// Release is the number of the release, for source release.
	Release int `json:"release,omitempty"`
	// Revision is the number of the revision, for source revision; for
	// source rollback it may be left out: the master then takes the newest
	// revision before the desired one that a deployment applied and whose
	// content differs from the desired one.
	Revision int `json:"revision,omitempty"`
	// State is the state document (YAML), for source file.
	State string `json:"state,omitempty"`
	// LatestSecrets asks for the latest versions of the secrets instead of
	// those of the file or the revision.
	LatestSecrets bool `json:"latest_secrets,omitempty"`
}

// NothingToChange answers a plan request whose target is what the
// environment already has: no plan is made.
type NothingToChange struct {
	// Plan is always null.
	Plan *Plan `json:"plan"`
	// Message is "nothing to change".
	Message string `json:"message"`
	// Revision is the desired revision of the environment.
	Revision int `json:"revision"`
}

// Revision is one revision of an environment as the history lists it.
type Revision struct {
	// Number is the number of the revision in its environment, from 1.
	Number int `json:"number"`
	// Created is when the revision was recorded.
	Created time.Time `json:"created"`
	// Source says where its state came from: "release 118", "manual" or
	// "rollback to 40".
	Source string `json:"source"`
	// By is the name of the token that applied it.
	By string `json:"by"`
	// DeploymentID is the deployment that recorded it; 0 when none.
	DeploymentID int64 `json:"deployment_id,omitempty"`
	// DeploymentStatus is the status of that deployment; empty when none.
	DeploymentStatus string `json:"deployment_status,omitempty"`
	// Changes are the changes from the previous revision, one line per
	// service (the first revision is compared with nothing).
	Changes []string `json:"changes"`
}

// The values of EnvironmentStatus.Sync.
const (
	SyncSynced    = "synced"
	SyncOutOfSync = "out of sync"
	SyncEmpty     = "empty"
	SyncApplying  = "applying"
)

// EnvironmentStatus is the state of one environment of one product.
type EnvironmentStatus struct {
	Recovery *Recovery `json:"recovery,omitempty"`
	// Product is the product.
	Product string `json:"product"`
	// Environment is the environment.
	Environment string `json:"environment"`
	// Deploy is the deploy mode of the environment: auto or approve.
	Deploy string `json:"deploy"`
	// Revision is the desired revision; 0 before the first.
	Revision int `json:"revision"`
	// Source is the source of the desired revision.
	Source string `json:"source,omitempty"`
	// Sync is synced, out of sync, empty (no revision yet) or applying (a
	// deployment runs).
	Sync string `json:"sync"`
	// DeploymentID is the deployment that runs; 0 when none.
	DeploymentID int64 `json:"deployment_id,omitempty"`
	// AgentsOnline is how many agents of the environment are online.
	AgentsOnline int `json:"agents_online"`
	// AgentsTotal is how many agents serve the environment (disabled ones
	// do not count).
	AgentsTotal int `json:"agents_total"`
	// Agents are the agents of the environment with their services; only
	// in the status of one environment.
	Agents []AgentSync `json:"agents,omitempty"`
	// Unplaced are the services of the desired revision no agent of the
	// environment matches; only in the status of one environment.
	Unplaced []string `json:"unplaced,omitempty"`
	// Left are services that agents outside the environment (disabled, or
	// no longer serving it) still report; only in the status of one
	// environment.
	Left []LeftService `json:"left,omitempty"`
	// Hold says who put the environment on hold and why; absent when
	// automation may act on it.
	Hold *Hold `json:"hold,omitempty"`
	// Pins are the pinned versions of services, by service; absent when
	// none.
	Pins map[string]string `json:"pins,omitempty"`
	// VerifiedRelease is the last release verified on the environment; 0
	// when none.
	VerifiedRelease int `json:"verified_release"`
	// Automation is what automation did last on the environment; absent
	// when it has not acted on it.
	Automation *AutomationStatus `json:"automation,omitempty"`
	// AutomationWaiting says why automation builds no plan for the
	// environment: no release is eligible there yet (nothing verified on
	// the environment its after names), or the planner cannot build the
	// target (its message); absent when automation has a target.
	AutomationWaiting string `json:"automation_waiting,omitempty"`
}

// AutomationStatus is the last attempt of automation on an environment.
type AutomationStatus struct {
	// Outcome is applied (the environment is at the target), waiting (a
	// plan waits for "onedeploy apply"), plan-failed (the plan failed its
	// checks; it is built again when the target, the online agents or the
	// secrets it names change) or deploy-failed (the deployment failed; automation waits
	// for a new target, a rollback or a retry).
	Outcome string `json:"outcome"`
	// TargetRelease is the release of that target; absent when unknown.
	TargetRelease int `json:"target_release,omitempty"`
	// AtTarget is true when the outcome is applied and the desired
	// revision is that target: automation does nothing more until the
	// target changes, also when the hosts are out of sync.
	AtTarget bool `json:"at_target,omitempty"`
}

// AgentSync is one agent of an environment with its services.
type AgentSync struct {
	// Name is the name of the agent.
	Name string `json:"name"`
	// Online is true when the agent contacted the master within agent_timeout.
	Online bool `json:"online"`
	// LastSeen is when the agent last contacted the master.
	LastSeen time.Time `json:"last_seen"`
	// Services are the services the desired revision places on the agent
	// and those it reports beyond them, by name.
	Services []ServiceSync `json:"services"`
}

// ServiceSync is one service on one agent: desired against actual.
type ServiceSync struct {
	// Service is the name of the service.
	Service string `json:"service"`
	// Slot is the slot of a version of a keep_versions service; empty for an
	// ordinary service.
	Slot string `json:"slot,omitempty"`
	// Desired is the artifact of the desired revision; nil when the
	// desired revision does not place the service on this agent.
	Desired *state.Artifact `json:"desired,omitempty"`
	// Actual is the artifact the agent released last; nil when none.
	Actual *state.Artifact `json:"actual,omitempty"`
	// Serving is how many instances serve, as the module reports.
	Serving int `json:"serving"`
	// Wanted is how many instances should serve.
	Wanted int `json:"wanted"`
	// Converged is the module's word that the service is what was released.
	Converged bool `json:"converged"`
	// StatusError says why the agent could not learn the status.
	StatusError string `json:"status_error,omitempty"`
	// Reported is when the agent last reported the service; zero when it
	// never did.
	Reported time.Time `json:"reported,omitzero"`
	// InSync is true when the service is as the desired revision says.
	InSync bool `json:"in_sync"`
	// Reason says why the service is not in sync; empty when it is.
	Reason string `json:"reason,omitempty"`
}

// LeftService is a service reported by an agent that is no longer part of
// the environment.
type LeftService struct {
	// Agent is the name of the agent.
	Agent string `json:"agent"`
	// Service is the name of the service.
	Service string `json:"service"`
	// Slot is the slot of a version of a keep_versions service; empty for an
	// ordinary service.
	Slot string `json:"slot,omitempty"`
	// Actual is the artifact the agent released last; nil when none.
	Actual *state.Artifact `json:"actual,omitempty"`
	// Reason is "the agent is disabled" or "the agent no longer serves
	// <product>/<environment>".
	Reason string `json:"reason"`
}

// Hold says who put an environment on hold and why.
type Hold struct {
	// By is the name of the token that put it on hold.
	By string `json:"by"`
	// Reason is the reason given; may be empty.
	Reason string `json:"reason"`
}

// Pin is an environment's rule that a service stays at a version: a
// target derived from a release gets this version of the service.
type Pin struct {
	// Service is the name of the service.
	Service string `json:"service"`
	// Version is the artifact version the service is pinned to.
	Version string `json:"version"`
	// By is the name of the token that set the pin.
	By string `json:"by"`
	// Created is when the pin was set.
	Created time.Time `json:"created"`
}

// PinRequest sets a pin.
type PinRequest struct {
	// Version is the artifact version: not empty, at most 128 characters,
	// without whitespace or control characters, not beginning with "-".
	Version string `json:"version"`
}

// UnpinResult answers the removal of a pin.
type UnpinResult struct {
	// Removed is false when the service was not pinned.
	Removed bool `json:"removed"`
}

// HoldRequest puts an environment on hold.
type HoldRequest struct {
	// Reason says why; may be empty; at most 256 characters, without
	// control characters.
	Reason string `json:"reason"`
}

// HoldResult answers a hold: who holds the environment and why.
type HoldResult struct {
	DeploymentID int64 `json:"deployment_id,omitempty"`
	// By is the name of the token that put the environment on hold.
	By string `json:"by"`
	// Reason is the reason it gave.
	Reason string `json:"reason"`
	// Already is true when the environment was on hold before the call:
	// By and Reason are then those of the first hold, unchanged.
	Already bool `json:"already"`
}

// ResumeRequest gives an environment on hold back to automation.
type ResumeRequest struct {
	// Confirm false only asks what automation would do; true clears hold.
	Confirm bool `json:"confirm"`
}

// ResumeResult answers a resume.
type ResumeResult struct {
	DeploymentID int64 `json:"deployment_id,omitempty"`
	// Plan is, when Confirm was false, the plan automation would act on
	// after the resume (see Automation); null when there is none to show,
	// when Confirm was true, or when the master runs no automation.
	Plan *Plan `json:"plan"`
	// Automation says what automation will do once the environment is
	// resumed: when Confirm was false and the environment is on hold, and
	// when Confirm was true and this call cleared hold (worked out after
	// clearing it; absent when it could not be). Absent otherwise.
	Automation *AutomationPreview `json:"automation,omitempty"`
	// Resumed is true when this call cleared hold.
	Resumed bool `json:"resumed"`
	// Hold is true when the environment is on hold after the call.
	Hold bool `json:"hold"`
}

// AutomationPreview is what automation will do with an environment once
// it is resumed, by the rules of its passes.
type AutomationPreview struct {
	// Action is apply (deploy: auto; Plan is applied), approve (Plan is
	// left ready for a person), waits (a ready plan of the same target
	// waits already), nothing (nothing to change), at-target (the target
	// is the desired revision: nothing is done, also when the hosts
	// differ), failed-before (the target failed to deploy here: it is not
	// applied again), plan-failed (Plan fails its checks: nothing is
	// applied) or waiting (no plan can be built now: Text says why).
	Action string `json:"action"`
	// Text says it in one English line.
	Text string `json:"text"`
}
