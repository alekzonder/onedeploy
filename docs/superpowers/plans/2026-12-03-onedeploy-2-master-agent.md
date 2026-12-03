# onedeploy, stage 2: master, agent, plan and apply — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A master (`onedeploy server`) and agents (`onedeploy agent`) with which an operator pushes a release, builds a plan for a product and environment, applies it across several hosts, sees history and logs, retries and rolls back — everything by hand; automation comes in stage 3.

**Architecture:** Stage 2 of 3, on top of stage 1's packages (`spec`, `release`, `state`, `pkg/module`, `modules`). The master is one process with one SQLite file (pure Go driver) and an HTTP/JSON API; agents connect to it, long-poll for tasks and run modules; the CLI is a client of the same API. The planner and the deployer are plain packages that talk to agents through one interface (`TaskRunner`), so they are tested without HTTP.

**Tech Stack:** Go 1.26, `net/http` (Go 1.22 routing patterns), `modernc.org/sqlite` (no cgo), cobra, yaml.v3, jsonschema v6.

**Spec:** `docs/superpowers/specs/2026-12-03-onedeploy-design.md` (Russian). Read it first. Stage 1 plan: `docs/superpowers/plans/2026-12-03-onedeploy-1-foundation-docker.md`.

## Global Constraints

- Everything of stage 1's Global Constraints (static build, `make check`, tests without network except loopback and only below `t.TempDir()`, English output, strict documents, name rules, atomic files, commit style without trailers, docs updated with user-visible behaviour).
- Names of products, environments and services: `^[a-z0-9][a-z0-9-]*$`, at most 40 characters (stage 1 ruling R5: no underscore; the compose project is `<product>_<environment>_<service>`).
- Params are `params.Map` (`internal/params`, stage 1): a scalar keeps the text a person wrote (`json.Number` for numbers). Every type that carries params through JSON (a state, a service, a task, a plan) uses `params.Map`, never `map[string]any`; equality and hashes go through `params.Equal` / `params.Canonical` (`3` and `3.0` differ).
- cobra: do not use `MarkFlagRequired`; a command checks its own required flags and arguments and returns a usage error (exit 2 with the command's help).
- The docker module keeps its own files in the service directory (`compose.<hash>.yaml`, `app.<hash>.env`, `state.json`); the agent never reads or writes them. A module process may be killed (the whole process group) and called again with the same request: it converges. The agent relies on that after a restart.
- Default modules directory: `/usr/lib/onedeploy/modules` on Linux, `ONEDEPLOY_MODULES` overrides, a config key or `--modules` overrides both (`internal/cli.modulesDirFor`).
- Module protocol facts fixed at the end of stage 1 (`docs/module-protocol.md` is the reference): `dir` is required and absolute for every command — the agent passes `<data_dir>/services/<product>/<environment>/<service>` (created `0700`); `secrets_dir` is absolute and holds immutable files `<secrets_dir>/<name>/<version>`; `check` answers `downtime` (the release stops the service — the plan marks the service with it) and `release_timeout_ms` (the timeout of that service's release task, never below it); a failed `release` answers `serves` (`previous` | `target` | `mixed` | `none`), stored with the step and shown by `deployments show`; `status` answers `version`/`revision`/`config_hash` of the last COMPLETED release, `in_progress`, `wanted`, `serving`, `converged`. The master decides from these fields, never from English in an error and never from the agent's memory alone.
- The root command's `started` flag (usage errors exit 2, command errors exit 1) is set in `PersistentPreRun`: a subcommand must not define its own `PersistentPreRun` without calling the root's; a test walks the cobra tree and fails if one does.
- The master never reads a git repository and never reads secret values. In this stage there is no secrets provider: a target state that names secrets fails the plan check `secrets` with `service <name>: secrets need a secrets provider, none is configured`.
- A plan is applied exactly as saved. `apply` refuses a plan that is not `ready`, and a plan whose base revision is no longer the desired revision of the environment (the plan becomes `stale`).
- One deployment at a time per (product, environment).
- Nothing happens without the operator: no automatic retry, rollback or drift repair in this stage. The first failed step stops a deployment.
- Tokens are stored as SHA-256 hashes; a token's plain text is shown once at creation. Tokens, like secrets, never appear in logs or output.
- Every mutating API call is written to the audit log with the token's name.
- Timestamps are UTC, RFC 3339. Every listing command has `--output json`.
- Exit codes of the CLI: `0` ok, `1` the operation failed (plan failed its checks, apply failed, not found), `2` usage or configuration error.
- Every command has a detailed `--help`: a description, every flag described, at least one example.

## Review Focus

1. The master restarts while a deployment is running: after the restart the deployment continues from the step it was at, or fails with a stated reason; it never stays `running` for ever and never runs a finished step twice. → Task 10, `TestDeployerResumesAfterRestart`, `TestDeployerFailsStepWhoseTaskWasLost`.
2. An agent loses its connection after finishing a task but before the result reached the master: the result is delivered after reconnecting, exactly once. → Task 7, `TestAgentRedeliversResult`; Task 6, `TestResultIsIdempotent`.
3. Two operators apply plans for the same environment at once: the second is refused (`409`, "a deployment is running" or "stale"), neither is half-applied. → Task 10, `TestApplyConcurrentIsRefused`.
4. A state file exported, edited and submitted after the environment moved on: the plan is built, carries a warning naming the revisions, and lists exactly what changed since the export. → Task 8, `TestPlanFromFileWarnsWhenOutdated`.
5. An agent offline, disabled or without the needed module: the plan fails its `placement` check naming the agent and the reason; disabling the agent lets the plan pass on the others. → Task 8, `TestPlacementChecks`.

---

## File Structure

```
internal/api/            JSON types shared by the master, the agent and the client
internal/store/          SQLite: schema, one file per group of tables
internal/server/config/  server.yaml
internal/server/         HTTP server: auth, audit, handlers per resource
internal/server/tasks/   the task queue and agent registry (implements planner.TaskRunner)
internal/planner/        target states, placement, checks, actions
internal/deployer/       running a plan: prepare everywhere, release host by host
internal/agent/          agent: config, connection loop, task execution, local state, journal
internal/client/         HTTP client used by the CLI and the agent
internal/cli/            new commands: server, agent, and every client command
internal/e2e/            master + agents + fake module over loopback
examples/server.yaml  examples/agent.yaml  examples/systemd/
docs/                    pages: server, agent, cli, api, plan-and-apply, history
```

---

### Task 1: Close what the final review of stage 1 left open

The whole-branch review of stage 1 ended with two findings that stage 2 must not build on, and a few cheap ones. Reports for the details (not in the repository; ask the controller if you cannot read them): `.superpowers/sdd/2026-12-03-onedeploy-1-foundation-docker/final-fix-rereview.md`.

**Files:** Modify `cmd/onedeploy-docker/release.go`, `status.go`, their tests, `internal/modules/modules.go`, `modules_test.go`, `pkg/module/run.go` (+ `lock_unix.go`, `run_test.go`), `docs/modules/docker.md`, `docs/module-protocol.md`, `AGENTS.md`.

**Interfaces:** Produces no new names. Behaviour changes below are part of protocol 1 (nothing was released).

- [ ] **Step 1: Write the failing tests** (docker module, fake engine):
  - `TestReleaseNewDiesDuringDrain`: v1 ×2 healthy, release v2; both v2 containers exit (case 2: turn unhealthy) while the module sleeps `drain.wait` → the release FAILS, `completed` stays version 1, and the failure rules apply (v1 is drained and not serving, so the previous version is brought back: the answer's `serves` is `previous` when it came up healthy). Today the answer is success with nothing serving.
  - `TestStatusWantedComesFromTheRequest`: released with `{"replicas": 2}`; `status` with the same artifact and `params` absent, `null` and `{}` all answer `wanted: 1, converged: false`; with `{"replicas": 2}` → `wanted: 2, converged: true`; a request without an artifact → `wanted: 2` (from the completed release).
  - `TestFailedRescaleSaysPrevious`: completed v1 ×2 serving in full, a rescale to 4 fails → `serves` is `previous` and the error does not say "degraded".
  - `TestStartCompletedTooFew`: the fallback's `compose up` creates 1 of 2 → the error does not end "the previous version was started again"; it says how many serve; `serves` is `mixed`.
  - `TestFailurePathReadsContainersOnce`: on a failed release the engine's `Containers` is called once after the failure (the fake counts reads), not once for `serves` and again for the message.
  - `internal/modules`: `TestListSkipsWhatIsNotAModule`: a non-executable file `onedeploy-docker.bak`, a directory `onedeploy-x` and a file `README` in the modules directory are neither listed nor reported in `errs`; an executable file with a bad name is still reported (the existing `TestListReportsFilesWithBadNames` stays).
  - `pkg/module`: `TestRunLocksTheServiceDirectory`: while one `release` runs on a directory (a test module that blocks until told), a second `release`, a `prepare` and a `remove` on the same directory each answer at once with the error `another process is working on <dir>` (exit 1, an ordinary `error` answer); `status` and `check` are answered as usual; after the first process ended (also when it was killed) a `release` works. Why: an agent that died without its module (outside systemd) is started again and must not run a second module beside the orphan.
- [ ] **Step 2: Run** — FAIL.
- [ ] **Step 3: Implement.** In `converge`: after the drain wait and before the stop of the old containers, read the containers again and require every kept container to be ready (the same check as after settle); otherwise return the error so the failure rules apply. `status`: `wanted` is the request's replicas whenever the request names an artifact (absent params = defaults), else the completed release's. `serves`: `previous` when the completed release serves in full, `target` when the target does, `none` when nothing serves, `mixed` for anything else. `startCompleted`: fewer containers than `completed.replicas` created or healthy is a failure of the fallback. One container read on the failure path, shared by `serves` and the message. `modules.List`: look at the file (regular, executable) before judging its name; skip what is not a module. `module.Run`: for `prepare`, `release` and `remove` take an exclusive non-blocking `flock` on `<dir>/.lock` (file `0600`, close-on-exec so docker never inherits it; `dir` is created `0700` when missing, except for `remove`, which answers without a lock when there is no directory) and hold it until the answer is written; the docker module's `remove` leaves `.lock` alone and the lock file is not part of the module's own files.
- [ ] **Step 4: Run** — PASS; `make e2e` — PASS (real docker; only objects named `onedeploy-e2e*`, never prune).
- [ ] **Step 5: Docs:** `docs/modules/docker.md`: the rollout steps say the new containers are checked again after settle and again after the drain wait; "Known limits": a new version that dies after the old containers were stopped is not detected by the release (the next `status` shows it); the image reference rule (what `ref` and `version` may be) stated on this page; the meaning of `serves` values. `docs/module-protocol.md`: one process at a time changes a service (the lock, and that the core must delete the directory only after `remove` answered); `serves` is omitted when the release failed before it changed anything (`changed: false` then); an `error` in a `status` answer means "unknown", never "absent"; the `check` example does not show `"downtime": false` (it is omitted); `wanted` as implemented. `AGENTS.md`, design rules: module names follow the name rule too.
- [ ] **Step 6: Run** `make check && make docs-build` — PASS. **Commit** `fix: close what the review of stage 1 left open`.

### Task 2: The master's config and `onedeploy server validate`

**Files:** Create `internal/server/config/config.go`, `config_test.go`, `examples/server.yaml`, `internal/cli/server.go`; modify `internal/cli/root.go`, `cli_test.go`.

**Interfaces:**
- Produces:

```go
type Config struct {
	Listen       string             // listen; default "127.0.0.1:8443"
	TLS          TLS                // tls: {cert, key} or the scalar `off`
	Paths        struct{ Data string } // paths.data; default /var/lib/onedeploy (root) or $HOME/.local/state/onedeploy
	Log          Log                // log: level (info), dir, format (text)
	AgentTimeout time.Duration      // agent_timeout; default 90s
	StepTimeout  time.Duration      // step_timeout; default 15m: one task of a deployment
	CheckTimeout time.Duration      // check_timeout; default 2m: the checks of one plan
	Notify       map[string]any     // notify: kept raw; read in stage 3
	Secrets      map[string]any     // secrets: kept raw; read in stage 3
	Products     map[string]Product // products
}
type TLS struct{ Off bool; Cert, Key string }
type Product struct {
	Release      map[string]any         // release: kept raw; read in stage 3
	Environments map[string]Environment // environments; at least one
}
type Environment struct {
	Deploy string // deploy: auto | approve; default approve
	After  string // after: another environment of the same product, not itself, no cycles
}
func Load(path string) (*Config, error) // strict; relative paths are resolved against the config's directory
func DefaultPath() string               // /etc/onedeploy/server.yaml (root) or $HOME/.config/onedeploy/server.yaml
func (c *Config) HasEnvironment(product, environment string) bool
```

`tls` must be given: either `off` or both `cert` and `key` (an error says so). `onedeploy server validate [-c file]` prints `OK <file>` and the products and environments, or the error; exit `2` on an invalid config.

- [ ] **Step 1: Write the failing tests:** `TestLoadExample`; `TestDefaults`; `TestLoadRejects` (table: unknown key; no `tls`; `tls` with cert only; product name `A`; environment with `deploy: maybe`; `after` naming a missing environment; `after` cycle a→b→a; no products is allowed); `TestServerValidateCommand` (ok and failing, exit codes 0 and 2).
- [ ] **Step 2: Run** — FAIL. **Step 3: Implement.** **Step 4: Run** — PASS. **Step 5: Commit** `chg: read the config of the master`.

### Task 3: The store: schema, tokens, `onedeploy server token`

**Files:** Create `internal/store/store.go` (open, migrations), `schema.sql`, `tokens.go`, `store_test.go`, `tokens_test.go`, `internal/api/api.go` (only `Pair` in this task), `internal/cli/server_token.go`; modify `go.mod`, `internal/cli/server.go`.

**Interfaces:**
- Produces:

```go
func Open(path string) (*Store, error) // creates the file and schema; WAL; foreign keys on; busy_timeout 5s
func (s *Store) Close() error
type TokenKind string // "user" | "agent" | "publisher"
type Token struct {
	ID      int64
	Kind    TokenKind
	Name    string     // user name, agent name, or product for a publisher
	Pairs   []api.Pair // agent: the pairs it may serve
	Created time.Time
	Revoked *time.Time
}
func (s *Store) CreateToken(kind TokenKind, name string, pairs []api.Pair) (plain string, t Token, err error) // plain: "od_" + 40 hex
func (s *Store) LookupToken(plain string) (*Token, error) // nil, nil when unknown or revoked
func (s *Store) ListTokens() ([]Token, error)
func (s *Store) RevokeToken(id int64) error // an agent token: also deletes the agent row (Task 5)
// package api
type Pair struct{ Product, Environment string } // json: product, environment
```

Schema versioning: a table `schema_version`; `Open` applies the migrations it lacks, in a transaction each; a database newer than the program is an error. All tables of this plan are created by migration 1, written in this task as one SQL text (`schema.sql`, embedded), so later tasks add queries, not migrations:

```
tokens(id, kind, name, hash UNIQUE, pairs JSON, created, revoked)
releases(product, number, revision, digest, subject, created, received, status, reason, doc, PRIMARY KEY(product, number))
environments(product, environment, desired_revision, PRIMARY KEY(product, environment))
revisions(product, environment, number, source, content_hash, doc, created, by_name, deployment_id, PRIMARY KEY(product, environment, number))
plans(id, product, environment, source, status, base_revision, target, actions JSON, checks JSON, warnings JSON, created, by_name, deployment_id, error)
deployments(id, plan_id, product, environment, status, stage, revision, started, finished, by_name, error)  -- a unique partial index on (product, environment) WHERE status = 'running'
steps(id, deployment_id, seq, stage, agent, service, kind, status, task_id, started, finished, error, serves)
tasks(id, agent, kind, request JSON, status, result JSON, deployment_id, created, sent, finished)
logs(deployment_id, seq, time, agent, service, text, PRIMARY KEY(deployment_id, seq))
agents(name PRIMARY KEY, version, serves JSON, labels JSON, modules JSON, registered, last_seen, disabled)
agent_services(agent, product, environment, service, module, released JSON, status JSON, status_error, updated, PRIMARY KEY(agent, product, environment, service))
audit(id, time, token_name, action, product, environment, detail, ok)
```

`onedeploy server token create --kind user|agent|publisher --name <name> [--serve <product>/<environment>]... [-c file]` prints the token once; `--serve` is required for and only allowed with `agent`. `token list` shows id, kind, name, pairs, created, revoked. `token revoke <id>`. They open the database of the config (`<paths.data>/onedeploy.db`) directly.

- [ ] **Step 1: Write the failing tests:** `TestOpenCreatesSchema` (twice on the same file: no error, version unchanged); `TestOpenRejectsNewerSchema`; `TestTokenRoundTrip` (create → lookup by plain returns it; a wrong token → nil; the stored row does not contain the plain text); `TestRevokedTokenIsUnknown`; `TestTokenCommands` (create prints a token starting `od_`; list shows it without the plain text; `--kind agent` without `--serve` → exit 2).
- [ ] **Step 2: Run** — FAIL. **Step 3: Implement.** Check `CGO_ENABLED=0 go build ./...` works with the driver. **Step 4: Run** — PASS. **Step 5: Commit** `chg: add the store and tokens`.

### Task 4: The store: releases, environments and revisions

**Files:** Create `internal/store/releases.go`, `revisions.go`, `releases_test.go`, `revisions_test.go`.

**Interfaces:**
- Consumes: `release.Release`, `state.State`.
- Produces:

```go
type ReleaseRow struct {
	Product  string; Number int
	Revision, Digest, Subject string
	Created, Received time.Time
	Status   string // accepted | rejected
	Reason   string
	Doc      []byte // the YAML as received
}
// AddRelease stores an accepted release; the same digest again returns the existing row and added=false.
func (s *Store) AddRelease(rel *release.Release, doc []byte) (row ReleaseRow, added bool, err error)
func (s *Store) AddRejectedRelease(product, reason string, doc []byte) (ReleaseRow, error)
func (s *Store) Release(product string, number int) (*ReleaseRow, error) // nil, nil when absent
func (s *Store) LatestRelease(product string) (*ReleaseRow, error)       // the last accepted
func (s *Store) Releases(product string, limit int) ([]ReleaseRow, error) // newest first
type RevisionRow struct {
	Product, Environment string; Number int
	Source, ContentHash string
	State        *state.State
	Created      time.Time
	By           string
	DeploymentID int64
}
// AddRevision appends the next revision and makes it the desired one, in one transaction.
func (s *Store) AddRevision(st *state.State, source, by string, deploymentID int64) (RevisionRow, error)
func (s *Store) Revision(product, environment string, number int) (*RevisionRow, error)
func (s *Store) Desired(product, environment string) (*RevisionRow, error) // nil, nil before the first apply
func (s *Store) Revisions(product, environment string, limit int) ([]RevisionRow, error) // newest first
```

- [ ] **Step 1: Write the failing tests:** `TestAddReleaseNumbersPerProduct` (1, 2 for one product, 1 for another); `TestAddReleaseIsIdempotentByDigest`; `TestSameRevisionOtherContentIsNewRelease`; `TestRejectedReleaseIsNotLatest`; `TestRevisionsAppendAndDesired` (numbers 1, 2; `Desired` is 2; the stored state has `Revision` and `Source` set); `TestDesiredBeforeFirstApplyIsNil`.
- [ ] **Step 2: Run** — FAIL. **Step 3: Implement.** **Step 4: Run** — PASS. **Step 5: Commit** `chg: store releases and revisions`.

### Task 5: The store: agents, tasks, plans, deployments, logs, audit

**Files:** Create `internal/store/agents.go`, `tasks.go`, `plans.go`, `deployments.go`, `logs.go`, `audit.go` and their `_test.go`; modify `internal/api/api.go` (the types below).

**Interfaces:**
- Produces (package `api`, all with lower-case json tags):

```go
type Hello struct { Name, Version string; Serves []Pair; Labels map[string]string; Modules []module.Description }
type Task struct {
	ID           int64
	Kind         string         // check | prepare | release | remove | status
	Product, Environment, Service string
	Spec         *state.Service // the service to check, prepare, release or ask the status of; nil for remove
	TimeoutMS    int64          // the module's time; the master waits TimeoutMS + 60s for the result
	DeploymentID int64
}
type TaskResult struct {
	OK         bool
	Error      string
	Changed    bool
	Serves     string // release that failed: previous | target | mixed | none (the module's answer), else empty
	ConfigHash string // release that succeeded: the hash status will report
	Check      *module.CheckResponse
	Status     *module.StatusResponse
}
type LogLine struct { Time time.Time; Text string }
type ServiceStatus struct {
	Product, Environment, Service string
	Module      string                // the module the agent used for this service last
	Released    *state.Service        // what the agent released last with success; nil when no release succeeded yet
	Status      module.StatusResponse // asked with Released as the request (without an artifact when Released is nil)
	StatusError string                // the module could not answer: the state of the host is UNKNOWN, not absent
	At          time.Time
}
type Agent struct {
	Name, Version string; Serves []Pair; Labels map[string]string; Modules []module.Description
	Registered, LastSeen time.Time; Disabled bool
	Online bool // filled by the server: LastSeen within agent_timeout
}
type Action struct { Agent, Service string; Action state.Action; Fields []string; From, To *state.Service; Downtime bool; ReleaseTimeoutMS int64 } // the last two from the module's check
type Check struct { Name string; OK bool; Details []string } // names: state, placement, artifact, secrets
type Plan struct {
	ID int64; Product, Environment, Source string
	Status       string // ready | failed | applying | applied | stale | cancelled (superseded is set by stage 3 only)
	BaseRevision int
	Target       *state.State
	Actions      []Action
	Checks       []Check
	Warnings     []string
	Created      time.Time; By string
	DeploymentID int64
}
type Step struct { Seq int; Stage, Agent, Service, Kind, Status, Error, Serves string; Started, Finished *time.Time } // status: pending | running | done | failed | skipped; Serves: what the module said serves after a failed release
type Deployment struct {
	ID, PlanID int64; Product, Environment string
	Status   string // running | applied | failed
	Stage    string // prepare | release
	Revision int    // the revision it recorded; 0 when it failed in prepare
	Started  time.Time; Finished *time.Time; By, Error string
	Steps    []Step
}
type AuditEntry struct { Time time.Time; Token, Action, Product, Environment, Detail string; OK bool }
```

Store methods (each a thin query; names are the contract):

```go
// agents
func (s *Store) UpsertAgent(h api.Hello, now time.Time) error
func (s *Store) TouchAgent(name string, now time.Time) error
func (s *Store) Agents() ([]api.Agent, error)                       // Online is left false
func (s *Store) SetAgentDisabled(name string, disabled bool) error  // unknown agent: ErrNotFound
func (s *Store) DeleteAgent(name string) error                      // with its agent_services
func (s *Store) ReplaceAgentServices(agent string, st []api.ServiceStatus) error
func (s *Store) AgentServices(product, environment string) (map[string][]api.ServiceStatus, error) // by agent
// tasks
func (s *Store) AddTask(agent string, t api.Task) (int64, error)    // status queued
func (s *Store) NextTask(agent string) (*api.Task, error)           // the oldest queued; marks it sent
func (s *Store) FinishTask(id int64, r api.TaskResult) (first bool, err error) // first=false when already finished: the stored result stays
func (s *Store) TaskResult(id int64) (*api.TaskResult, string, error) // result (nil until finished), status
func (s *Store) ExpireTasks(agent string, reason string) error      // queued and sent tasks of an agent become failed
func (s *Store) ExpireOrphanTasks(reason string) error              // queued and sent tasks of no deployment (plan checks) become failed: the master restarted
// plans
func (s *Store) AddPlan(p *api.Plan) (int64, error)
func (s *Store) Plan(id int64) (*api.Plan, error)
func (s *Store) Plans(product, environment string, limit int) ([]api.Plan, error)
func (s *Store) SetPlanStatus(id int64, status string, deploymentID int64) error
func (s *Store) StalePlans(product, environment string, except int64) error // every other ready plan of the pair becomes stale
// deployments
func (s *Store) AddDeployment(d *api.Deployment) (int64, error)     // fails with ErrBusy when the pair has a running one
func (s *Store) Deployment(id int64) (*api.Deployment, error)       // with steps
func (s *Store) Deployments(product, environment string, limit int) ([]api.Deployment, error)
func (s *Store) RunningDeployments() ([]api.Deployment, error)
func (s *Store) UpdateDeployment(d *api.Deployment) error           // status, stage, revision, finished, error
func (s *Store) SetStep(deploymentID int64, st api.Step, taskID int64) error // insert or update by seq
func (s *Store) StepTask(deploymentID int64, seq int) (int64, error)
// logs
func (s *Store) AppendLog(deploymentID int64, agent, service string, lines []api.LogLine) error
func (s *Store) Log(deploymentID int64, after int, limit int) ([]LogRow, error) // LogRow: Seq, Time, Agent, Service, Text
// audit
func (s *Store) Audit(e api.AuditEntry) error
func (s *Store) AuditEntries(product, environment string, limit int) ([]api.AuditEntry, error)
var ErrNotFound, ErrBusy error
```

- [ ] **Step 1: Write the failing tests**, one per behaviour named in the comments above: `TestUpsertAgentKeepsDisabled`, `TestReplaceAgentServices`, `TestNextTaskIsOldestAndMarksSent`, `TestFinishTaskIsIdempotent` (second call `first == false`, first result kept), `TestExpireTasks`, `TestExpireOrphanTasksKeepsDeploymentTasks`, `TestPlanRoundTrip` (target state with params as written — `0.50` stays `0.50` —, actions, checks survive), `TestStalePlans`, `TestAddDeploymentBusy` (`errors.Is(err, ErrBusy)`; allowed again after the first is finished), `TestStepsUpsert`, `TestLogPaging` (`after`), `TestAuditFilter`.
- [ ] **Step 2: Run** — FAIL. **Step 3: Implement.** **Step 4: Run** — PASS. **Step 5: Commit** `chg: store agents, tasks, plans, deployments and logs`.

### Task 6: The HTTP server: auth, releases, the agent's endpoints, the task queue

**Files:** Create `internal/server/server.go` (routes, `New`, `Handler`), `auth.go`, `audit.go`, `errors.go`, `releases.go`, `agentapi.go`, `internal/server/tasks/tasks.go`, tests `server_test.go`, `releases_test.go`, `agentapi_test.go`, `tasks/tasks_test.go`; `internal/client/client.go`, `client_test.go`.

**Interfaces:**
- Consumes: the store, `config.Config`, `api`.
- Produces:

```go
// package server
type Server struct{ … }
func New(cfg *config.Config, st *store.Store, log *slog.Logger) *Server
func (s *Server) Handler() http.Handler
func (s *Server) Tasks() *tasks.Queue            // tests of the agent and the deployer drive the queue directly
func (s *Server) Run(ctx context.Context) error // expires orphan tasks, listens (TLS unless off), resumes running deployments (Task 10), stops on ctx
// package tasks
type Queue struct{ … }
func New(st *store.Store, agentTimeout time.Duration, now func() time.Time) *Queue
// Run queues a task for an agent and waits for its result. onLog receives the task's log lines as they arrive.
func (q *Queue) Run(ctx context.Context, agent string, t api.Task, onLog func([]api.LogLine)) (api.TaskResult, error)
func (q *Queue) Wait(ctx context.Context, taskID int64, onLog func([]api.LogLine)) (api.TaskResult, error) // for a task queued before a restart
func (q *Queue) Next(ctx context.Context, agent string, wait time.Duration) (*api.Task, error) // long-poll side
func (q *Queue) Log(taskID int64, lines []api.LogLine)
func (q *Queue) Finish(taskID int64, r api.TaskResult) error
func (q *Queue) Online(a api.Agent) bool
// package client
type Client struct{ … }
func New(server, token, caFile string) (*Client, error)
func (c *Client) Do(ctx context.Context, method, path string, in, out any) error // *client.Error{Status int, Message string} for non-2xx
```

Routes of this task (all under `/api/v1`, JSON; the token travels as `Authorization: Bearer <token>`; errors are `{"error": "<message>"}` with 400, 401, 403, 404, 409, 422, 500; a request body is limited to 4 MiB):

| Route | Token | Behaviour |
|---|---|---|
| `POST /products/{product}/releases` | user, or publisher of the product | body is the release document (YAML); unknown product → 404; accepted → `201 {"number": N, "added": true}`; the same digest → `200 {"number": N, "added": false}`; unusable → stored as rejected, `422 {"error": …, "number": N}` |
| `GET /products/{product}/releases?limit=` | user | newest first |
| `GET /products/{product}/releases/{number}` | user | the row with its document; `number` may be `latest` |
| `POST /agent/hello` | agent | name must equal the token's name; `serves` ⊆ the token's pairs and ⊆ the config's environments, else 403 naming the pair; upserts the agent; answers `{"heartbeat": "30s"}` — a third of `agent_timeout` |
| `GET /agent/tasks?wait=30s` | agent | next task `200` or `204`; `wait` is capped at the heartbeat |
| `POST /agent/tasks/{id}/log` | agent | `{"lines":[…]}`; the task must belong to the agent |
| `POST /agent/tasks/{id}/result` | agent | `200` also for a repeated delivery |
| `POST /agent/status` | agent | `{"services":[…]}` replaces the agent's services |

Every request of an agent marks it seen (`TouchAgent`), at its start and, for the long poll, at its end. An agent does not poll while it runs a task, so it posts a log batch — empty when the module said nothing — at least once per heartbeat; that keeps it online for hours of one task.

`Queue.Run` returns an error (not a result) when the agent is unknown, disabled or offline at the time of the call, or goes offline while the task waits (`agent <name> went offline`), or the context ends; the task is then marked failed so the agent does not run it later. Every mutating route writes an audit entry (`action` e.g. `release.push`).

- [ ] **Step 1: Write the failing tests:** `TestAuthRequired` (no token 401; agent token on a user route 403); `TestPushRelease` (201, then 200 `added false`; listing shows it); `TestPushReleaseRejected` (wrong product in the document → 422, stored rejected, not `latest`); `TestPushUnknownProduct` (404); `TestPublisherTokenScope` (other product → 403); `TestHelloScope` (pair outside the token → 403); `TestTaskRoundTrip` (goroutine `Queue.Run`; the agent side gets it by `GET /agent/tasks`, posts a log line and a result; `Run` returns the result and `onLog` saw the line); `TestLongPollReturns204` (wait=100ms); `TestResultIsIdempotent` (two posts → 200 both, first result kept); `TestRunFailsForOfflineAgent`; `TestRunFailsWhenAgentGoesOffline` (fake clock); `TestLogBatchKeepsTheAgentOnline` (fake clock: empty log batches every heartbeat for three timeouts — `Run` still waits); `TestHelloAnswersHeartbeat`; `TestServerStartExpiresOrphanTasks`; `TestAuditWritten`; `TestClientError` (a 404 becomes `*client.Error` with the server's message).
- [ ] **Step 2: Run** — FAIL. **Step 3: Implement** (`httptest.NewServer(s.Handler())` in tests). **Step 4: Run** — PASS. **Step 5: Commit** `chg: add the http server, release intake and the agent protocol`.

### Task 7: The agent

**Files:** Create `internal/agent/config.go`, `agent.go` (the loop), `executor.go` (one task), `local.go` (local state), `journal.go`, tests `config_test.go`, `agent_test.go`, `executor_test.go`, `journal_test.go`; `internal/cli/agent.go`; `examples/agent.yaml`; modify `internal/testmods/fakemod/main.go` (see below).

**Interfaces:**
- Consumes: `client.Client`, `modules.*`, `api`, `testmods.BuildFake`.
- Produces:

```go
type Config struct {
	Name      string            // name
	Master    string            // master: URL
	TokenFile string            // token_file
	CAFile    string            // ca_file
	Serves    []api.Pair        // serves
	Labels    map[string]string // labels
	Paths     struct{ Modules, State string } // defaults: /usr/lib/onedeploy/modules, /var/lib/onedeploy-agent (root); $HOME/.local/… otherwise
	Secrets   map[string]any    // secrets: kept raw; read in stage 3
	Log       Log
	StatusInterval time.Duration // status_interval; default 30s
	PollWait       time.Duration // poll_wait; default 30s
}
func LoadConfig(path string) (*Config, error)
type Agent struct{ … }
func New(cfg *Config, c *client.Client, log *slog.Logger) *Agent
func (a *Agent) Run(ctx context.Context) error // hello (retried with backoff 1s…30s), then poll, execute, report; returns on ctx
```

Local state under `<state>/` (an absolute path; a relative one in the config is resolved against the config's directory; directories are created `0700`): `services/<product>/<environment>/<service>/` is the module's `Dir`; beside it `<service>.json`: `{"module": "docker", "released": <state.Service or null>}` — `module` is written before the first `prepare` or `release` of the service (so the agent can always ask the right module about a directory it finds), `released` after each successful `release`; the file is removed by a successful `remove`; `tasks/<id>.json` (the result of a finished task, kept until the master accepted it, then removed; a `tasks/<id>.running` marker while it runs); `journal.log`.

Executing a task: `check` → `modules.Check`; `prepare` → `modules.Prepare`; `release` → `modules.Release`, then `released` in `<service>.json` (on success; on failure the answer's `serves` goes into the result); `remove` → `modules.Remove` with the module of `<service>.json` (no file: there is nothing to ask, only the directory to delete), then, only after the module answered without an error, remove the file and the directory; the module's request always carries the absolute `Dir`, `Product`, `Environment`, `Service`, the artifact, the params as they are in the task and `TimeoutMS`; the call's timeout is the task's; `status` → `modules.Status` with the task's `Spec` as the request (so the module can say whether the host has converged on exactly that service), returned in the result. The module's stderr is sent to the master in batches (every 1s or 50 lines), and an empty batch once per heartbeat (from the hello answer) when there was nothing to send; the long poll waits `min(poll_wait, heartbeat)`. A module that is not installed, or whose answer carries an error, gives `TaskResult{OK: false, Error: …}`. Tasks run one at a time. On start, every `tasks/<id>.running` without a result becomes a result `OK: false, Error: "the agent restarted during the task"`; every stored result is delivered (again) before polling. A result is deleted only after the master answered `200`.

Status report (every `status_interval` and after each task): for each served pair, each service directory → `modules.Status` with `released` of `<service>.json` as the request, or a request without an artifact when nothing was released with success yet; the report carries the module's name, `Released` and the module's answer, or `StatusError` when the module could not answer. A directory without `<service>.json` is not reported.

The fake module learns the protocol of the end of stage 1 so that the tests of this and the later tasks can rely on it: `release` stores the request's artifact and params (canonical JSON) in `<dir>/released`; `status` answers `present` (a release is stored), `version`/`revision` of the stored release, `wanted: 1`, `serving: 1` and `converged: true` exactly when the request's artifact and params equal the stored ones; a file `<dir>/broken` (a test creates it) makes it answer `serving: 0, converged: false`; `check` answers `release_timeout_ms` from a param `release_timeout_ms` and `downtime` from a param `downtime`; a failed scripted `release` answers `serves: "previous"`.

Journal: one JSON line per finished `release` and `remove` task: `time, product, environment, service, action, from {version, revision}, to {version, revision}, ok, error, deployment`. `onedeploy agent history [-c file] [--limit N] [--output json]` prints it newest first as a table. Rotation: when `journal.log` exceeds 10 MB it is renamed to `journal.log.1` (one generation kept).

`onedeploy agent [-c file]` runs the agent; `onedeploy agent validate [-c file]` checks the config and lists the modules found.

- [ ] **Step 1: Write the failing tests** (a test master built from `server.New` + `httptest`, the fake module): `TestConfigRejects` (unknown key, no name, no master, no serves, missing token file); `TestAgentRegisters` (the master lists it with its modules and labels); `TestAgentRunsReleaseTask` (`Queue.Run` release → fakemod's `released` file has the version; `<service>.json` written; a journal line); `TestAgentStreamsLog`; `TestAgentReportsStatus` (after the release the master's `AgentServices` has the service with its module, `Released`, the version and `converged`); `TestAgentStatusTaskUsesTheTaskSpec` (a `status` task for another version answers `converged: false`); `TestAgentStaysOnlineDuringLongTask` (a release that sleeps three agent timeouts succeeds); `TestAgentRemoveWithoutServiceFile`; `TestFailedReleaseCarriesServes`; `TestAgentRemove`; `TestAgentModuleMissing` (module `nope` → result error `module "nope" is not installed`); `TestAgentRedeliversResult` (the master refuses the first result post with 500 → the agent posts again; the result file is gone afterwards); `TestAgentRestartMarksRunningTaskFailed`; `TestAgentReconnects` (the master is restarted on the same address → the agent says hello again); `TestHistoryCommand`.
- [ ] **Step 2: Run** — FAIL. **Step 3: Implement.** **Step 4: Run** — PASS. **Step 5: Commit** `chg: add the agent`.

### Task 8: The planner

**Files:** Create `internal/planner/target.go`, `placement.go`, `checks.go`, `planner.go`, tests beside them.

**Interfaces:**
- Consumes: the store, `api`, `state.Diff`, `state.Derive`, `schema.Validate`.
- Produces:

```go
type TaskRunner interface { // implemented by tasks.Queue
	Run(ctx context.Context, agent string, t api.Task, onLog func([]api.LogLine)) (api.TaskResult, error)
}
type Source struct {
	Kind          string // latest | release | revision | file | retry
	Release       int
	Revision      int
	State         []byte // the file, for Kind file
	LatestSecrets bool
}
type Planner struct{ … }
func New(st *store.Store, cfg *config.Config, run TaskRunner, online func(api.Agent) bool, now func() time.Time) *Planner
// Build builds and stores a plan. plan == nil with no error means "nothing to change".
func (p *Planner) Build(ctx context.Context, product, environment string, src Source, by string) (*api.Plan, error)
// Place returns, per service of the target, the agents it goes to.
func Place(target *state.State, agents []api.Agent) map[string][]string
```

Target by source: `latest` → `Derive(latest accepted release)`; `release` → that release; `revision` → the stored state of that revision, `Source` `rollback to N`; `file` → `state.Parse`, product and environment must be the plan's, `Source` `manual`; `retry` → the target of the newest plan of the pair when its status is `failed` (its checks failed or its deployment failed); error `nothing to retry: the last plan of <p>/<e> did not fail` otherwise. `Derive` is called with the release's number and no pins (pins arrive in stage 3). No release yet → error `product <p> has no release`.

Agents of a pair: registered, not disabled, `serves` has the pair. `Place`: those whose labels contain every `where` entry.

The `check` and `status` tasks get `check_timeout` as their `TimeoutMS`; a task that fails because the agent is busy or gone is a detail of its check, naming the agent.

Checks, in this order, every one always evaluated:
1. `state`: for every service, its module is installed on each of its agents and `params` pass that module's `params_schema`.
2. `placement`: every service has at least one agent (`service dev: no agent matches where {role: web}`); every agent of the pair is online (`agent b is offline (last seen …)`).
3. `artifact`: a `check` task for every (agent, service) not failed above whose module is installed, in parallel across agents; `missing` → `service dev on a: image … does not exist`; another error → `service dev on a: <error>`; the reported revision fills `Target.Services[…].Artifact.Revision` (agents disagreeing on the revision or digest is an error naming both); module warnings go to the plan's warnings.
4. `secrets`: this stage — any service with secrets fails, see Global Constraints.

Actions, per agent of the pair and per service. For a service the target places on the agent, the planner runs a `status` task with the target service as the request (in parallel with the `check` tasks; a failure of it is a detail of the `state` check): the answer's `converged` → `none` — the host already runs exactly this, whatever the agent remembers; not `present` → `create`; otherwise `update`, with `Fields` from `state.Diff` of the agent's `Released` (from `AgentServices`; unknown → field `unknown`) and the target, or the single field `health` when they are equal (the module repairs, rescales or finishes its own unfinished release). `Downtime` and `ReleaseTimeoutMS` are copied from the `check` answer; the plan text marks a `Downtime` action with `(stops the service)`. A service the agent has (for this pair) that the target lacks or no longer places there → `remove`.

Outcome: all checks ok and every action `none` and the target's content hash equals the desired revision's → `nil` plan. Otherwise the plan is stored: `ready` when every check is ok, else `failed`. `BaseRevision` = desired revision number (0 before the first). Warnings: a file whose `revision` is lower than the desired one → `the file was exported from revision 41, the environment is at 43; changed since: <Change.Summary() lines of Diff(rev41, rev43)>`; environments named in the release's spec but absent from the config → `environment "staging" of the product file is not configured on this master`.

- [ ] **Step 1: Write the failing tests** (a fake `TaskRunner` returning canned check results; agents and their services put into the store directly): `TestTargetSources` (each kind; `retry` with nothing → error); `TestPlace` (where subsets); `TestPlacementChecks` (offline agent → failed naming it; disabled agent is not expected and the plan is `ready`; no matching agent → failed; agent without the module → `state` check fails); `TestParamsCheckedAgainstSchema`; `TestArtifactCheckFillsRevision`; `TestArtifactMissingFailsPlan`; `TestAgentsDisagreeOnDigest`; `TestSecretsFailWithoutProvider`; `TestActionsCreateUpdateRemoveNone` (two agents, one already at the target); `TestConvergedHostIsNoneWhateverTheAgentRemembers`; `TestUnhealthyServiceIsUpdate` (not converged, same service → `update` with `health`); `TestDowntimeAndTimeoutComeFromCheck`; `TestNothingToChangeIsNilPlan`; `TestPlanFromFileWarnsWhenOutdated`; `TestPlanFromFileWrongEnvironment` (error); `TestStatusErrorFailsTheStateCheck` (a module that cannot answer `status` → the `state` check fails with `service dev on a: status: <error>`; the host is never treated as empty).
- [ ] **Step 2: Run** — FAIL. **Step 3: Implement.** **Step 4: Run** — PASS. **Step 5: Commit** `chg: build plans`.

### Task 9: Plan and state over the API and the CLI

**Files:** Create `internal/server/plans.go`, `states.go`, `status.go`, `agents.go`, tests; `internal/cli/client_cmds.go` (shared: client config, table and JSON output), `cmd_release.go`, `cmd_state.go`, `cmd_plan.go`, `cmd_status.go`, `cmd_agents.go`, `cli_client_test.go`.

**Interfaces:**
- Consumes: `planner.Planner`, the store, `client.Client`.
- Produces — routes (user token):

| Route | Behaviour |
|---|---|
| `POST /products/{p}/environments/{e}/plans` | body `{"source": "latest|release|revision|file|retry", "release": N, "revision": N, "state": "<yaml>", "latest_secrets": bool}` → `201` the plan, or `200 {"plan": null, "message": "nothing to change"}`; unknown pair → 404 |
| `GET /plans?product=&environment=&limit=`, `GET /plans/{id}` | |
| `POST /plans/{id}/cancel` | only a `ready` plan, else 409 |
| `GET /products/{p}/environments/{e}/state?revision=N` \| `?release=N` | the state document as YAML text (`Content-Type: application/yaml`); without a query: the desired revision; none yet → 404 `nothing has been applied yet` |
| `GET /products/{p}/environments/{e}/revisions?limit=&service=` | per revision: number, created, source, by, deployment and its status, and `changes` (the `Summary()` lines of the diff with the previous revision; with `service`, only revisions that changed that service) |
| `GET /status`, `GET /products/{p}/environments/{e}` | per pair: deploy mode, desired revision and source, `sync` (`synced` \| `out of sync` \| `empty` \| `applying`), agents; the detail adds per agent and service: desired and actual version and revision, health, and `left` services of agents that no longer serve the pair |
| `GET /agents`, `POST /agents/{name}/disable`, `POST /agents/{name}/enable` | |

`sync` is `synced` when every (agent, service) the desired revision places has `Released` equal to the desired service and its reported status is `converged` without a `StatusError` (the agent asks `status` with the released service as the request), and no agent of the pair has a service the desired state lacks; `applying` while a deployment of the pair runs; `empty` before the first revision; `out of sync` otherwise — the detail says per agent and service why (`not released`, `released 14, desired 12`, `not converged: 1 of 2 serving`, `status unknown: <error>`, `agent offline, last report <time>`).

Client configuration: `--server`, `--token` flags, else `ONEDEPLOY_SERVER`, `ONEDEPLOY_TOKEN`, else `~/.config/onedeploy/client.yaml` (`server`, `token`, `ca_file`); none → exit 2 with a message naming the three ways.

Commands: `onedeploy release push -f <file> <product>`, `release show <product> <number|latest>`, `releases <product>`; `state get <product> <environment> [--revision N | --release N]` (prints the YAML); `history <product> <environment> [--service s]`; `plan <product> <environment> [-f file | --release N | --revision N] [--latest-secrets]`; `plans [product [environment]]`, `plans show <id>`, `plans cancel <id>`; `status [product [environment]]`; `agents`, `agents disable|enable <name>`.

The plan as text:

```
plan 57  crafter/testing  (manual, from revision 41)  READY
  host-a
    ~ dev    14 (9f8e7d6) -> 12 (4c1a0b2)
    + probe  3 (77d0e1a)
  host-b
    = dev    12 (4c1a0b2)
  checks: state ok, placement ok, artifact ok, secrets ok
  warning: …
apply with: onedeploy apply 57
```

A failed check prints `FAILED` and each detail line under `checks:`; `plan` exits `1` then.

- [ ] **Step 1: Write the failing tests** (server with a fake `TaskRunner` injected; CLI tests run `cli.Execute` against `httptest`): `TestPlanEndpoint` (201 and `nothing to change`); `TestCancelOnlyReady`; `TestStateGet` (desired, by revision, by release as a draft; 404 before the first apply); `TestRevisionsChangesAndServiceFilter`; `TestStatusSync` (synced / out of sync / empty); `TestStatusLeftServices`; `TestAgentsDisableEnable`; `TestCLIPlanOutput` (the text above, exit 0; failed plan exit 1 with the detail); `TestCLIStateGetIsParseable` (`state.Parse` of the output succeeds); `TestCLINoServerConfigured` (exit 2); `TestCLIJSONOutput` (`plans --output json` decodes to `[]api.Plan`); `TestEveryCommandHasExample` (walk the cobra tree: every runnable command has `Long` and `Example`).
- [ ] **Step 2: Run** — FAIL. **Step 3: Implement.** **Step 4: Run** — PASS. **Step 5: Commit** `chg: add plans, state and status to the api and the cli`.

### Task 10: The deployer and `apply`

**Files:** Create `internal/deployer/deployer.go`, `steps.go`, `deployer_test.go`; `internal/server/deployments.go`, test; `internal/cli/cmd_apply.go`, `cmd_logs.go`, `cmd_deployments.go`; modify `internal/server/server.go` (resume on start).

**Interfaces:**
- Consumes: the store, `planner.TaskRunner`, `tasks.Queue.Wait`, `api`.
- Produces:

```go
type Runner interface {
	planner.TaskRunner
	Wait(ctx context.Context, taskID int64, onLog func([]api.LogLine)) (api.TaskResult, error)
}
type Deployer struct{ … }
func New(st *store.Store, run Runner, stepTimeout time.Duration, now func() time.Time, log *slog.Logger) *Deployer
// Start validates and starts a deployment of the plan in the background; it returns once the deployment row exists.
func (d *Deployer) Start(planID int64, by string) (*api.Deployment, error) // ErrNotReady, ErrStale, store.ErrBusy
func (d *Deployer) Resume(ctx context.Context) error // continues every running deployment after a restart
func (d *Deployer) Done(id int64) <-chan struct{}     // closed when the deployment finished (tests, apply --wait)
var ErrNotReady, ErrStale error
```

Start: the plan must be `ready` (else `ErrNotReady`); the pair's desired revision number must equal `BaseRevision` (else the plan becomes `stale`, `ErrStale`); the steps are computed and stored at once, then the plan is `applying`.

Steps, in order (`seq` from 1): stage `prepare` — one `prepare` step per (agent, service) whose action is `create` or `update`; stage `release` — agents by name; on an agent, `release` steps for `create`/`update` by service name, then `remove` steps by service name.

Running: all prepare steps are run concurrently across agents (an agent runs its own one at a time, the queue does that). Any prepare failure → every unfinished step `skipped`, deployment `failed`, stage `prepare`, `Revision` 0, the plan `failed`. After prepare: unless the target's content hash equals the desired revision's, `AddRevision(target, plan.Source, by, deployment)` and `StalePlans` for the pair's other `ready` plans; the deployment's `Revision` is the desired number either way. Release steps run strictly one after another; the first failure → the rest `skipped`, deployment `failed`, stage `release`, plan `failed`. All done → deployment `applied`, plan `applied`. A release step's task gets `TimeoutMS` = the action's `ReleaseTimeoutMS` (what the module said a release of this service may need; `step_timeout` when the module said nothing); every other step gets `step_timeout`; the deployer waits `TimeoutMS + 60s` for a task's result and then fails the step with `no result from agent <a> within <duration>`; a failed release step stores the result's `Serves`; a `TaskRunner` error or `OK: false` fails the step with that text. Log: every step writes `step <seq> <kind> <service> on <agent>: started|done|failed: <error>` with agent and service set, and the task's lines are appended as they arrive.

Resume: for each running deployment: steps `done`/`failed`/`skipped` are kept; a step `running` with a task id → `Wait` for that task (a task the store no longer knows as queued or sent and without result → the step fails with `the task was lost in a restart`); then continue with the pending steps by the same rules.

Routes: `POST /plans/{id}/apply` → `202` the deployment; `409` for not ready, stale (`the environment changed since this plan was built; build a new plan`), busy (`deployment <id> is running for crafter/testing`). `GET /deployments?product=&environment=&limit=`, `GET /deployments/{id}`, `GET /deployments/{id}/log?after=N&wait=30s` → `{"lines":[{seq,time,agent,service,text}], "finished": bool}` (long-poll: returns at once when there are lines or the deployment is finished).

Commands: `onedeploy apply <plan> [--yes] [--detach]`: shows the plan and asks `Apply plan 57 to crafter/testing? [y/N]` unless `--yes` (not a terminal and no `--yes` → exit 2); then follows the log until the end and exits `0` when `applied`, `1` when `failed`; `--detach` prints the deployment id and exits. `onedeploy logs <deployment> [-f]`; `onedeploy deployments [product [environment]]`, `onedeploy deployments show <id>` (the steps).

- [ ] **Step 1: Write the failing tests** (a scripted fake `Runner` recording the order of calls): `TestApplyHappyPath` (two agents, two services: all prepares before any release; releases agent a then b, services by name; a revision is recorded; deployment and plan `applied`); `TestPrepareFailureChangesNothing` (deployment failed in `prepare`, `Revision` 0, desired unchanged, no release call, other steps `skipped`); `TestReleaseFailureStops` (fails on agent a's second service → nothing on agent b; the revision is recorded; deployment failed in `release`); `TestRemoveStepsComeLast`; `TestApplyNotReady`; `TestApplyStale`; `TestApplyConcurrentIsRefused` (two `Start` calls on two plans of one pair → one `ErrBusy` or `ErrStale`, never two running); `TestRetryTargetEqualToDesiredAddsNoRevision`; `TestStepTimeout` (a release step uses the action's `ReleaseTimeoutMS`, a prepare step the step timeout); `TestFailedReleaseKeepsServes`; `TestDeployerResumesAfterRestart` (a new `Deployer` on the same store after step 2 finished: steps 1–2 are not run again, 3… are); `TestDeployerFailsStepWhoseTaskWasLost`; `TestLogEndpointLongPoll`; `TestCLIApplyFollowsLog` (exit 0 / 1); `TestCLIApplyNeedsYesWithoutTerminal`.
- [ ] **Step 2: Run** — FAIL. **Step 3: Implement.** **Step 4: Run** — PASS. **Step 5: Commit** `chg: apply plans`.

### Task 11: `rollback`, `retry`, `audit`, `server` command, OpenAPI

**Files:** Create `internal/cli/cmd_rollback.go`, `cmd_retry.go`, `cmd_audit.go`, `internal/server/auditapi.go`, `openapi.go`, `openapi.json` (embedded), tests; modify `internal/cli/server.go` (`onedeploy server [-c file]` runs the master: `log/slog` to stderr and, when `log.dir` is set, to `<dir>/onedeploy-server.log`, text or json by `log.format`; SIGINT/SIGTERM stop it gracefully — running deployments stay `running` in the store and are resumed on the next start), `internal/server/plans.go` (source `rollback`).

**Interfaces:**
- Produces: plan source `rollback` with `revision` optional, `Source` text `rollback to N`. The default N is the newest revision before the desired one whose deployment was `applied` and whose content differs from the desired revision's (so a rollback after a failed apply goes to the last state that worked, and a second rollback goes one working state further back, never to the failed one); none → 409 `nothing to roll back to`. `--to N` takes any revision. `onedeploy rollback <product> <environment> [--to N] [--yes] [--detach]` = build that plan, show it, confirm, apply, follow. `onedeploy retry <product> <environment> [--yes] [--detach]` = the same with source `retry`. `GET /audit?product=&environment=&limit=`; `onedeploy audit [product [environment]]`. `GET /api/v1/openapi.json` (no token): an OpenAPI 3.1 document listing every route of the server with its request and response schemas.

- [ ] **Step 1: Write the failing tests:** `TestRollbackPlanTargetsPreviousRevision`; `TestRollbackSkipsFailedAndEqualRevisions` (1 applied, 2 applied, 3 failed, rollback → 2 recorded as 4; rollback again → 1); `TestRollbackTo`; `TestRollbackNothing` (409); `TestCLIRollback` (applies; history then shows `rollback to 1` as revision 3); `TestCLIRetry`; `TestAuditEndpoint`; `TestOpenAPIListsEveryRoute` (every pattern registered on the mux appears in the document, and nothing else); `TestServerCommandStartsAndStops` (runs on `127.0.0.1:0` with `tls: off`, answers `/api/v1/openapi.json`, exits 0 on context cancel).
- [ ] **Step 2: Run** — FAIL. **Step 3: Implement.** **Step 4: Run** — PASS. **Step 5: Commit** `chg: add rollback, retry, audit and the server command`.

### Task 12: End-to-end test, a local demo on real docker, documentation

**Files:** Create `internal/e2e/e2e_test.go`, `scripts/local-demo.sh`, `examples/systemd/onedeploy-server.service`, `onedeploy-agent.service` (the agent's unit keeps systemd's default `KillMode=control-group`, with a comment: the modules and their docker commands must die with the agent), docs pages `server.md`, `agent.md`, `plan-and-apply.md`, `history.md`, `cli.md`, `api.md`; modify `docs/meta.ts`, `docs/index.md`, `docs/getting-started.md`, `README.md`, `Makefile` (target `demo`).

**Interfaces:** Consumes everything; drives the system only through `cli.Execute` and real HTTP on loopback.

- [ ] **Step 1: Write `TestE2E`** (fake module, one master, agents `a` and `b` serving `shop/testing`, agent `c` serving `shop/production`, started as goroutines): push release 1 → `plan shop testing` → `apply --yes` → both agents' fakemod `released` files hold the versions, `status` says `synced`, `history` has revision 1; push release 2 with a new version of one service → plan shows `~` only for it → apply; export `state get`, edit a version in the text and add a service absent from the release → `plan -f` (warning-free) → apply → revision 3 `manual`; a release whose service has fakemod param `fail: release` → apply exits 1, `status` says `out of sync`, the other agent untouched; `rollback --yes` → synced again, revision source `rollback to 3`; stop agent `b` (the test's master has `agent_timeout: 2s`) → plan fails `placement`; `agents disable b` → plan is ready; `agent history` on `a` lists its releases; `audit` lists the actions with the token's name.
- [ ] **Step 2: Run** `go test ./internal/e2e/` — PASS (fix what it finds).
- [ ] **Step 3: Write `scripts/local-demo.sh`** (`make demo`): in a temp directory, with real docker: starts a `registry:2` container named `onedeploy-demo-registry` on a free loopback port (asked from the OS, not a fixed one), builds and pushes two versions of the e2e image of stage 1, writes `server.yaml` (`tls: off`, listen on a free loopback port, product `onedeploy-demo`, environment `testing`), creates tokens, starts `onedeploy server` and one `onedeploy agent` with the real docker module, pushes a release, plans, applies, prints `onedeploy status demo testing` and `docker ps`, applies the second version, rolls back, and removes everything it made on exit. Every docker object it creates is named `onedeploy-demo*` (product `onedeploy-demo`), and it removes only those — the machine may run unrelated containers; no prune of any kind. It fails (non-zero) when any step does not give the expected status.
- [ ] **Step 4: Run** `make demo` on this machine — PASS; put its output into the report.
- [ ] **Step 5: Write the documentation pages**; `make check && make docs-build` — PASS.
- [ ] **Step 6: Commit** `chg: add the end-to-end test, the local demo and the documentation of the master and the agent`.

---

## Changes made during execution

Decisions taken while the stage was built and reviewed; where they differ from
the task texts above, they are what the code does.

- **Task 1** was added before execution: what the review of stage 1 left open
  (new containers re-checked after `drain.wait`; `status` takes `wanted` from the
  request; a per-service lock in the module SDK — a locked-out call exits 0 with
  an `error` answer).
- **Agent liveness** (Tasks 6, 7): any request counts; `hello` answers a
  `heartbeat` (a third of `agent_timeout`) and the agent posts empty log batches
  during a task; a `LastSeen` before the queue's start counts as the start.
- **Tasks and shutdown** (Tasks 6, 10): a deployment's task is not failed when
  the master's context is cancelled, only on a deadline or when its agent goes
  offline, is disabled or is unknown. The deployer runs under one lifetime
  context of the server; its runner is `Add` + `Wait` (not `Run`), so the task id
  is stored with the step before waiting; a step found `running` without a task
  id adopts the newest unheld task of its deployment or queues anew.
- **The agent's record** is `<service>.json` (`module`, `released`); `status`
  and `remove` take the module from it. `ServiceStatus.ReleasedHash` and
  `Service.Hash()` were dropped.
- **Planner** (Task 8, final review): actions come from a fresh `status` answer;
  `where` is not part of "the same release"; a converged host with a missing or
  different record is `update` with field `record`; a target without services
  warns that everything is removed. Other `ready` plans become `stale` when a
  revision is recorded (`superseded` is stage 3's).
- **Store** (Task 10): `SetPlanStatus` became the conditional `MovePlan`;
  `StartDeployment` is one transaction; `ErrBusy` is read from the driver's error
  code. Migration 1 was edited in place until the end of this stage; from stage 3
  on the schema changes by new migrations.
- **Rollback default** (Task 11, Task 12 review): the newest revision below the
  desired one — or below N when the desired revision is itself `rollback to N` —
  whose deployment was applied and whose content differs.
- **`onedeploy server`** (Task 11): one master per database (`<database>.lock`);
  a configuration error exits 2, other start failures 1.
- **The master–agent protocol** (final review): `api.ProtocolVersion` 1 checked
  in `hello` both ways; `instance` and `session`; agent bodies decoded leniently,
  user bodies strictly; log batches carry `first`; a status report is validated
  whole; the 503 of a plan that was not built names the agents and carries
  `reason`.
- **CLI**: every string from the server is printed through the escaping helpers;
  client configuration is read from flags, environment and `client.yaml`, the
  file whenever one of the three values is still missing.
- **Docs**: the pages of the master, the agent, the API and the CLI were written
  in Task 12, not task by task.
- **Left for stage 3's first task** (the re-review of the final fix wave): the
  deployer's store retry needs a backoff that grows across cycles and one ERROR
  and one INFO per outage; no WARN for a reconnect of the same process; the
  refusal of a replacement host says how long to wait and is documented; the
  OpenAPI schemas reachable from agent routes do not forbid unknown fields;
  `StalePlans` also runs when a retry finds the revision already recorded.

## What stage 2 leaves for stage 3

Release intake from the registry and the ping; the reconciliation rule (`auto`, `approve`, `after`, last verified release, failure policy); pins; hold and resume, hold set by a manual apply; secrets (OpenBao metadata on the master, values on the agent, `--latest-secrets`, the periodic check); notifications through onenotify; agent offline/online events; log retention.
