# onedeploy, stage 3: automation, secrets, release intake, notifications — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The master acts on its own: it takes releases from the registry, plans every environment by one reconciliation rule, applies or waits for approval, promotes testing → production, respects pins and hold, checks and delivers secrets from OpenBao, and reports through onenotify.

**Architecture:** Stage 3 of 3. A `reconciler` package computes the target of an environment and decides whether to plan and apply, using stage 2's planner and deployer unchanged in their core. Secrets are an interface with one implementation (OpenBao KV v2): the master reads metadata only, the agent reads values. Release intake is a small registry client plus a watcher per product. Notifications are texts built in one package and handed to `onenotify send`.

**Tech Stack:** as stage 2; the registry and OpenBao are spoken to with `net/http` only (no new dependencies).

**Spec:** `docs/superpowers/specs/2026-12-03-onedeploy-design.md` (Russian), sections «Автоматика», «Релиз: договор с onebuilder», «Уведомления», secrets in «Модули» and «Конфиг master».

## Global Constraints

- Everything of the Global Constraints of stages 1 and 2.
- The master's OpenBao token is used for metadata only; no code path of the master requests a secret's value. The agent requests exactly the version named in its task.
- Secret values are written only to immutable files `<secrets_dir>/<name>/<version>` (the module protocol's contract, stage 1 ruling): the service's secrets directory and each `<name>` directory have mode `0700`, a file has mode `0444` — the directories protect it on the host, and the file mode lets a non-root process in the container read its bind-mounted secret (compose cannot remap the owner of a file-based secret). A file is written once (temp file + rename) and never rewritten; a version's file is removed only after a release of the service completed and neither that release nor the one before it names the version (the module may start the previous version again after a failed release). Values never reach logs, journal, task results, the store or error texts.
- Automation acts only on environments without hold. It never retries a target whose deployment failed; it rebuilds a plan that failed its checks only when the target or the set of online agents changed; one notification per failed target.
- A manual apply (plan source `file`, `release`, `revision`, `rollback`, `retry`) sets hold on the environment. A plan of source `auto` does not.
- The last verified release of an environment only grows.
- A failed notification is logged and stops nothing.
- The schema of the store changes only by new migrations from this stage on: migration 1 (`internal/store/schema.sql`) is frozen as stage 2 left it.
- The master–agent protocol number stays 1 (`api.ProtocolVersion`): this stage only adds optional fields, and agent bodies are decoded leniently. Whatever an agent does not understand must fail safely — an agent that cannot deliver a secret refuses the task, it never releases without it.
- "Released" has one meaning (`state.Service.SameRelease`: everything a module is given, not `where`). Every module call for a service — `check`, `prepare`, `release`, `status`, and the agent's periodic status report — is given the same secrets (`secrets_dir`, `secrets`), so the module's `converged` and its config hash agree with what was released.
- Every new route goes into the server's one route table with its token kinds and audit action, into `internal/server/openapi.json` and `docs/api.md`; every new command gets `Long` and `Example` and a section in `docs/cli.md` (tests enforce all of these). Everything the CLI prints that came from the server goes through its escaping helpers (`outf`, `newTable`, `safe`).
- `make demo` uses real docker on a machine that runs unrelated containers: every object it creates is named `onedeploy-demo*`, it removes only those, by exact name, and never prunes.

## Review Focus

1. Two triggers at once (a release arrives while a deployment finishes): one reconciliation runs at a time per environment, and no trigger is lost — the second pass sees the newer state. → Task 5, `TestReconcileCoalescesTriggers`.
2. A registry that answers slowly, with an error, or with a `latest` that is not a release image: the watcher logs, keeps the last good state, and tries again next interval; a broken release is stored as rejected once, not on every poll. → Task 7, `TestWatcherSurvivesErrors`, `TestRejectedReleaseIsStoredOnce`.
3. A secret deleted or its version destroyed in OpenBao after a revision used it: a rollback to that revision fails its `secrets` check naming the secret and version; nothing is applied. → Task 3, `TestSecretsCheckDestroyedVersion`.
4. OpenBao unreachable from the master: the plan fails `secrets` with "cannot read", automation treats it as a failed plan (rebuilt on change, not in a loop), and the periodic secrets check does not notify every minute. → Task 3, `TestSecretsCheckUnreachable`; Task 5, `TestSecretsOutageNotifiesOnce`.
5. `resume` after manual changes on an `auto` environment: nothing is applied until the operator confirms the shown plan. → Task 4, `TestResumeAsksEvenOnAuto`.

---

### Task 1: What the review of stage 2 left open

**Why:** the re-review of stage 2's final fix wave found one Important and four small problems in the fixes themselves. They are fixed before anything is built on them.

**Files:** Modify `internal/deployer/deployer.go`, `steps.go`, `deployer_test.go`; `internal/server/agentapi.go`, `agentapi_test.go`, `openapi.json`, `openapi_test.go`; `docs/server.md`, `docs/agent.md`, `docs/api.md`.

- **The deployer's store retry.** Today the wait counter starts at 0 in every cycle, so when the store can be read but not written (disk full, `SQLITE_BUSY`, a read-only remount) the deployer tries about once a second for as long as the outage lasts and logs `the store failed…` and a false `the store answers again; the deployment continues` every time. Required: the failure count lives across cycles of one deployment's drive loop; the wait doubles from 1 s to 30 s; it is reset only when a cycle got further than the one before (a step changed status, the revision was recorded, the deployment ended); ERROR `the store failed; the deployment is continued when the store answers again` is logged once per outage (count 0 → 1), INFO `the store answers again; the deployment continues` once, after a cycle that made progress. `docs/server.md` says exactly this.
- **`StalePlans` after a retry.** When a cycle finds the revision already recorded (the write succeeded, the next one failed), it still makes the pair's other `ready` plans stale.
- **No WARN for a reconnect of the same process.** `the session of agent <a> was replaced while it was live` is logged only when the hello does NOT carry the session it replaces (the agent's client keeps sending its old session header on a re-hello: same process, ordinary reconnect → no WARN, DEBUG at most).
- **A replacement host.** The refusal of another instance says how long to wait: `agent <a> is already connected from another host; give every host its own name and token (a host that replaces it is accepted once the old one has been silent for <agent_timeout>)`; `docs/agent.md` describes the two ordinary cases (a replaced host, a wiped state directory, also right after a restart of the master) and what the operator sees.
- **OpenAPI.** No schema reachable from an agent route (requests and responses, nested ones included: `Pair`, `ModuleDescription`, `CheckResponse`, `StatusResponse`, `ModuleError`, `Service`, `Task`, `HelloResult`, …) forbids unknown fields; a test walks the references from the agent routes and fails on `additionalProperties: false`.

- [ ] Tests first: `TestStoreRetryBacksOffAcrossCycles` (a store seam whose writes fail N times while reads work: the waits grow 1×, 2×, 4× of a small `retryMin`, ERROR logged once, INFO once, the deployment ends `applied`, every task queued once), `TestStalePlansAfterARetriedRevision`, `TestSameProcessReconnectDoesNotWarn` and `TestAnotherProcessWithTheSameInstanceWarns` (capture the log), `TestInstanceRefusalSaysHowLongToWait`, `TestOpenAPIAgentSchemasAllowUnknownFields`. Implement. `make check && make docs-build`. Commit `fix: back off across retries of the store and close what the review of stage 2 left open`.

### Task 2: Store additions: pins, hold, verified release, automation memory

**Files:** Modify `internal/store/store.go` (migration 2), create `internal/store/envstate.go`, `envstate_test.go`.

**Interfaces:**
- Produces:

```go
// migration 2
// pins(product, environment, service, version, by_name, created, PRIMARY KEY(product, environment, service))
// environments += hold INTEGER DEFAULT 0, hold_by, hold_reason, verified_release INTEGER DEFAULT 0,
//                 auto_target_hash, auto_outcome, auto_agents, auto_notified INTEGER DEFAULT 0
func (s *Store) SetPin(product, environment, service, version, by string) error
func (s *Store) DeletePin(product, environment, service string) (existed bool, err error)
func (s *Store) Pins(product, environment string) (map[string]string, error)
type EnvState struct {
	Hold            bool
	HoldBy, HoldReason string
	VerifiedRelease int
	AutoTargetHash  string // the target automation tried last
	AutoOutcome     string // "" | plan-failed | deploy-failed | applied | waiting
	AutoAgents      string // fingerprint of the online agents at that attempt
	AutoNotified    bool
}
func (s *Store) EnvState(product, environment string) (EnvState, error) // zero value when the row is absent
func (s *Store) SetHold(product, environment string, hold bool, by, reason string) error
func (s *Store) SetVerifiedRelease(product, environment string, number int) error // only when number is greater
func (s *Store) SetAutoAttempt(product, environment, targetHash, outcome, agents string, notified bool) error
// plans += auto INTEGER NOT NULL DEFAULT 0 — the plan was built from source `auto` (api.Plan.Auto, json "auto,omitempty");
// AddPlan and the plan readers carry it.
func (s *Store) SupersedePlans(product, environment string, except int64) error // ready plans with auto = 1 of the pair, except one → superseded
```

Migration 2 is a second entry of the store's migration list (`ALTER TABLE … ADD COLUMN`, `CREATE TABLE pins`); `schema.sql` is not edited. `api.Plan` has no machine-readable source today (only the text `release 12`, `manual`, `rollback to 3`): `Auto` is that mark — hold (Task 4) and the reconciler (Task 5) read it, never the text. `StartDeployment` (the one transaction that starts a deployment) sets hold in the same transaction when asked to (Task 4 passes the reason).

- [ ] Tests: `TestMigrationFrom1` (a database created by migration 1 alone, with rows in every table, opens and gains the columns and the table; data kept; opening twice changes nothing), `TestPins`, `TestHold`, `TestVerifiedReleaseOnlyGrows`, `TestAutoAttempt`, `TestPlanAutoRoundTrip`, `TestSupersedePlans` (only ready auto plans of that pair; a manual ready plan stays). Implement. `make check`. Commit `chg: store pins, hold and the memory of automation`.

### Task 3: Secrets: the provider, the plan check, delivery on the agent

**Files:** Create `internal/secrets/secrets.go`, `openbao.go`, `openbao_test.go`; modify `internal/server/config/config.go` (+ typed `Secrets`), `internal/agent/config.go` (+ typed `Secrets`), `internal/api/api.go` (`Task.Secrets []SecretRef`), `internal/planner/checks.go`, `planner.go`, `internal/deployer/steps.go` (tasks carry the refs), `internal/agent/executor.go`, tests beside each.

**Interfaces:**
- Produces:

```go
// package secrets
var ErrNotFound = errors.New("secret not found")
type Meta interface { // the master's side
	Latest(ctx context.Context, path string) (int, error)            // ErrNotFound; version of the newest usable (not deleted, not destroyed)
	Usable(ctx context.Context, path string, version int) (bool, error)
}
type Reader interface { // the agent's side
	Read(ctx context.Context, path string, version int) ([]byte, error) // field "value" of the KV v2 entry; "b64" (base64) when present instead
}
type OpenBao struct{ Addr, Token, Mount, CAFile string; HTTP *http.Client }
func NewOpenBao(params map[string]any) (*OpenBao, error) // keys: addr, token_file, mount (default "kv"), ca_file
func (o *OpenBao) Latest(…) / Usable(…) / Read(…)
func Path(template, product, environment, service, name string) string // {product} {environment} {service} {name}
// package api
type SecretRef struct { Name, Path string; Version int } // json lower case
```

Master config: `secrets: {provider: openbao, interval: 60s, params: {addr, token_file, mount, ca_file, path}}`, `path` default `onedeploy/{product}/{environment}/{service}/{name}`; provider absent → the stage-2 behaviour stays (a state with secrets fails `secrets`). Agent config: `secrets: {provider: openbao, params: {addr, token_file, mount, ca_file}}`.

Planner: check `secrets` — for every secret of every target service: version `0` (or `LatestSecrets`) → `Latest`; a given version → `Usable`; failures: `service dev: secret db_password does not exist`, `… version 3 is deleted or destroyed`, `… cannot read: <error>`. The resolved versions are written into the target before it is stored. `LatestSecrets` applies to sources `file`, `revision`, `rollback`, `retry` (the others always take the latest).

Deployer: `prepare` and `release` tasks carry `Secrets` (name, path, version) of the service. Agent: before `prepare` and `release` it reads each ref whose file does not exist yet and writes `<service dir>.secrets/<name>/<version>` (directories `0700`, file `0444`, temp file + rename, never rewritten), and passes `<service dir>.secrets` (absolute) as `SecretsDir`; after a `release` task that succeeded it removes the version files named neither by this release nor by the previous completed one (it keeps the last two secret sets per service in the service's record `<service>.json`); a read failure fails the task with `secret db_password: <error without the value>`; an agent without a provider fails with `secret db_password: this agent has no secrets provider`. `remove` deletes the directory.

Reconciled with stage 2 as built:
- The resolved versions (never `0`) are in the stored target, in the task's `Spec`, and so in the agent's record: `SameRelease` compares them, and a rotation of a secret is an `update` with field `secrets`.
- EVERY module call for a service with secrets carries `SecretsDir` and `Secrets` (name → version): `check`, `prepare`, `release`, the planner's `status` task (with the target's resolved versions) and the agent's periodic status report (with the versions of its record). Only `prepare` and `release` need the files to exist, so only they read from the provider; `check` and `status` never do (a `status` for versions whose files are not on the host yet simply answers not converged).
- `Task.Secrets []SecretRef` is an optional field: `api.ProtocolVersion` stays 1 and `openapi.json` gets the field. An agent built before this task would ignore it — the agent of stage 2 already refuses a task whose spec has secrets; keep a test of that refusal's replacement: a task whose spec has secrets but no `Secrets` refs fails with `secret db_password: the master sent no reference for it`.
- The planner's `secrets` check without a provider keeps stage 2's text (`service <name>: secrets need a secrets provider, none is configured`).
- The agent warns about a provider token file readable by others, as it does for its own token (`agent.Config.Warnings`); the master does the same for its provider token at start.

- [ ] Tests (OpenBao faked with `httptest`: `/v1/kv/metadata/…`, `/v1/kv/data/…?version=`): `TestOpenBaoLatestSkipsDestroyed`, `TestOpenBaoUsable`, `TestOpenBaoRead`, `TestOpenBaoReadB64`, `TestOpenBaoNotFound`, `TestOpenBaoSendsToken`, `TestPathTemplate`; `TestSecretsCheckResolvesLatest`, `TestSecretsCheckKeepsGivenVersion`, `TestSecretsCheckLatestFlag`, `TestSecretsCheckDestroyedVersion`, `TestSecretsCheckUnreachable`, `TestMasterNeverReadsValues` (the fake fails the test on any `/data/` request from the master); `TestAgentWritesSecretFiles` (mode, content, stale file removed), `TestAgentSecretFailureNamesNoValue`, `TestAgentWithoutProvider`. Implement. `make check`. Commit `chg: check and deliver secrets`.

### Task 4: Pins, hold and resume over the API and the CLI

**Files:** Create `internal/server/pins.go`, `hold.go`, tests; `internal/cli/cmd_pin.go`, `cmd_hold.go`; modify `internal/deployer/deployer.go` (manual apply sets hold), `internal/server/status.go` (hold, pins and verified release in the status), `internal/planner/target.go` (`Derive` receives the pins; new source kind `auto`, see Task 5).

**Interfaces:**
- Produces: `PUT /products/{p}/environments/{e}/pins/{service}` `{"version": "12"}`, `DELETE …/pins/{service}`, `GET …/pins`; `POST …/hold` `{"reason": ""}`, `POST …/resume` `{"confirm": false}` → `{"plan": <the plan automation would build, or null>, "resumed": bool}`: with `confirm: false` nothing changes; with `confirm: true` hold is cleared and reconciliation is triggered. Commands: `onedeploy pin <product> <environment> <service> <version>`, `unpin <product> <environment> <service>`, `pins <product> <environment>`, `hold <product> <environment> [--reason text]`, `resume <product> <environment> [--yes]` (shows the plan, asks, then confirms). `status` shows `HOLD (by <name>: <reason>)` and pinned services. A deployment started from a plan whose `Auto` mark is not set (Task 2) sets hold with reason `manual apply of plan <id>` in the same store transaction that starts it (`StartDeployment`), so a release arriving at that moment cannot slip an automatic plan in between. Until Task 5 adds the source `auto`, every plan is manual; this task's tests set the mark on a stored plan directly.

- [ ] Tests: `TestPinEndpoints`, `TestPinUnknownEnvironment` (404), `TestHoldAndResumeFlow`, `TestResumeAsksEvenOnAuto` (CLI without `--yes` and without a terminal → exit 2, hold stays), `TestManualApplySetsHold`, `TestAutoApplyDoesNotSetHold`, `TestStatusShowsHoldAndPins`. Implement. `make check`. Commit `chg: add pins, hold and resume`.

### Task 5: The reconciler

**Files:** Create `internal/reconciler/reconciler.go`, `target.go`, `reconciler_test.go`; modify `internal/planner/target.go` (source `auto`), `internal/server/server.go` (wire triggers), `internal/server/plans.go` (`plan` without a source = `auto`), `internal/cli/cmd_plan.go`.

**Interfaces:**
- Consumes: the store (Task 2), `planner.Planner.Build`, `deployer.Deployer.Start`/`Done`, the config.
- Produces:

```go
type Reconciler struct{ … }
func New(st *store.Store, cfg *config.Config, pl Planner, dp Deployer, onlineAgents func(product, environment string) string, notify func(Event), log *slog.Logger) *Reconciler
func (r *Reconciler) Trigger(product, environment string) // non-blocking; coalesces
func (r *Reconciler) TriggerProduct(product string)
func (r *Reconciler) Run(ctx context.Context)             // the worker; one environment is reconciled by one goroutine at a time
// Eligible returns the release automation would use for the environment, 0 when none.
func (r *Reconciler) Eligible(product, environment string) (int, error)
type Event struct { Kind string; Product, Environment string; Plan *api.Plan; Deployment *api.Deployment; Text string }
```

Planner source `auto`: target = `Derive(release Eligible, pins)` with the latest secret versions; `Source` text `release N`; error `no eligible release` when `Eligible` is 0 (for an `after` environment: `no release has been verified on <after> yet`).

`Eligible`: without `after` → the latest accepted release number; with `after: X` → `EnvState(product, X).VerifiedRelease`. Verified release: when a deployment finishes `applied` for a plan of source `auto`, the environment's verified release is set to that release's number.

One reconciliation of a pair: skip when hold, or a deployment is running; build the `auto` plan. Then:

| Result | Action |
|---|---|
| nothing to change | outcome `applied`; if the desired revision's source is a release, set the verified release (covers a restart) |
| target hash == `AutoTargetHash` and outcome `deploy-failed` | nothing (never retried) |
| target hash == `AutoTargetHash`, outcome `plan-failed`, same agents fingerprint | nothing; the freshly built duplicate failed plan is cancelled, not stored twice |
| plan `failed` | outcome `plan-failed`; event `plan-failed` once per target (`AutoNotified`) |
| plan `ready`, `deploy: approve` | older `ready` plans of source `auto` of the pair → `superseded`; outcome `waiting`; event `plan-ready` |
| plan `ready`, `deploy: auto` | event `plan-ready`, `Start`; when done: `applied` → event `apply-succeeded`, verified release set, trigger every environment whose `after` is this one; `failed` → outcome `deploy-failed`, event `apply-failed` |

Triggers wired in the server: a release accepted (`TriggerProduct`), a pin set or removed, a deployment finished (any source: events `apply-succeeded`/`apply-failed` are sent for manual ones too), `resume` confirmed, an agent of the pair came online or went offline, the secrets tick (Task 8), start-up (every pair). The `unverified` mark: for an environment with `after`, a service whose target version differs from the version in the desired revision of the `after` environment gets the plan warning `service dev: version 14 has not run on testing (testing has 12)`.

Reconciled with stage 2 as built:
- A plan of source `auto` carries `Plan.Auto` (Task 2); applying it sets no hold. `plan` without a source becomes `auto` in the API (`PlanRequest.source` absent or `auto`; today absent means `latest`) and in the CLI (`onedeploy plan <product> <environment>` without flags); `latest` stays available as an explicit source (`--release latest`). `openapi.json`, `docs/api.md`, `docs/cli.md`, `docs/plan-and-apply.md` and the `--help` follow.
- `planner.Planner.Build` stores every plan it builds. The reconciler must not store a duplicate failed plan: split it — `Prepare(ctx, product, environment, src, by) (*api.Plan, error)` builds without storing, `Save(*api.Plan) error` stores; `Build` = `Prepare` + `Save`. The row "the freshly built duplicate failed plan is cancelled, not stored twice" of the table then reads "is not saved".
- Agents that did not answer are not a failed plan: `Prepare` returns `*planner.NoAnswerError` (agents busy with a task or silent — an agent runs one task at a time, so a plan for one product waits behind another product's release on a shared host). The reconciler changes no outcome, sends no notification, and tries again by itself: after 30 s, doubling to 5 min while it lasts, and at once on any trigger. Test `TestBusyAgentsAreRetriedNotFailed`.
- An action `update` with the single field `record` (a converged host whose agent has no matching record) is a change like any other: an `auto` environment applies it.
- A deployment may take long to finish when the store fails (the deployer keeps retrying): the reconciler waits on `Done` and holds no lock meanwhile.
- The agents fingerprint is the sorted names of the pair's online agents.

- [ ] Tests (fake Planner and Deployer where the real ones are not needed; the real ones with a fake `TaskRunner` for the flows): `TestEligibleLatest`, `TestEligibleAfterUsesVerified`, `TestAutoAppliesOnRelease`, `TestApproveWaitsAndSupersedes`, `TestPromotionAfterTesting` (production gets a plan only after testing is applied; versions equal testing's), `TestUnverifiedWarning`, `TestHoldSkips`, `TestFailedDeploymentIsNotRetried` (ten triggers → one `Start`), `TestFailedPlanRebuiltOnlyOnChange` (same target and agents → no new plan; an agent coming online → a new plan), `TestNewReleaseAfterFailureIsApplied`, `TestPinTriggersReconcile`, `TestVerifiedNeverDecreases` (testing rolled back by hand → production's eligible release unchanged), `TestReconcileCoalescesTriggers`, `TestSecretsOutageNotifiesOnce`, `TestPlanWithoutSourceIsAuto` (does not set hold when applied). Implement. `make check`. Commit `chg: add automation`.

### Task 6: Automation end to end

**Files:** Modify `internal/e2e/e2e_test.go`.

- [ ] Extend the end-to-end test: environment `testing` `auto`, `production` `approve` + `after: testing`: pushing a release applies to testing with no command, a `ready` plan for production appears, `apply` puts it there; `pin` changes testing by itself; a manual `plan -f` + `apply` sets hold, a new release then changes nothing, `resume --yes` applies it; a release failing on testing is not retried and production gets no plan. `go test ./internal/e2e/`. Commit `chg: cover automation end to end`.

### Task 7: Release intake from the registry and the ping

**Files:** Create `internal/registry/registry.go`, `registry_test.go`, `internal/intake/intake.go`, `watcher.go`, `intake_test.go`; modify `internal/server/config/config.go` (typed `Release`), `internal/server/releases.go` (uses `intake.Accept`; route `POST /products/{p}/releases/check`), `internal/cli/cmd_release.go` (`release check <product>`).

**Interfaces:**
- Produces:

```go
// package registry
type Client struct{ … }
func New(ref, username, password, caFile string) (*Client, error) // ref: host[:port]/path, no tag; http for localhost/127.0.0.1 hosts, https otherwise
func (c *Client) Digest(ctx context.Context, tag string) (string, error) // HEAD manifest; ErrNotFound
func (c *Client) File(ctx context.Context, tag, name string) ([]byte, error) // the file from the image's layers (last layer that has it wins)
var ErrNotFound error
// package intake
func Accept(st *store.Store, cfg *config.Config, product string, doc []byte) (row store.ReleaseRow, added bool, err error) // parse, validate, store accepted or rejected (a rejected document with the same bytes is not stored again)
type Watcher struct{ … }
func NewWatcher(st *store.Store, cfg *config.Config, onAccepted func(product string, number int), onRejected func(product string, row store.ReleaseRow), log *slog.Logger) *Watcher
func (w *Watcher) Run(ctx context.Context)     // one loop per product with release.ref, every release.interval (default 30s)
func (w *Watcher) Check(product string)        // check now (the ping); non-blocking
```

Registry client: manifests with `Accept` for OCI and Docker v2 manifest and index types; an index → the first manifest that is not an attestation; layers gzip or plain tar; the file name is matched without a leading `/`; a layer larger than 10 MiB is refused. Auth: `Basic` directly, and the `WWW-Authenticate: Bearer realm=…,service=…,scope=…` token flow with the same credentials. Master config `release: {ref, interval, username, password_file, ca_file}`.

Watcher: remembers the last digest of `latest` per product (in memory); a changed digest → `File("latest", "release.yaml")` → `Accept`. Errors are logged at warn once per distinct error text, the loop goes on. `POST /products/{p}/releases/check` (user or the product's publisher token) → `202`, calls `Check`.

Reconciled with stage 2 as built: `intake.Accept` takes over what `internal/server/releases.go` does today, unchanged in behaviour — an accepted document is deduplicated by its content digest, a rejected one is stored once per SHA-256 of its bytes (`store.AddRejectedRelease` returns whether it was added) and is parsed again on every push, so a document that became valid is accepted; the 422 text names no Go type. The push route calls `Accept` and keeps its answers and audit details. `onRejected` is called only when the rejected row was added.

- [ ] Tests (a fake registry with `httptest` serving a manifest, a gzip tar layer, optional token flow and index): `TestDigestAndFile`, `TestFileFromIndex`, `TestBasicAuth`, `TestBearerTokenFlow`, `TestNotFound`, `TestLayerTooLarge`; `TestAcceptStoresRejectedOnce`, `TestWatcherPicksUpNewLatest`, `TestWatcherIgnoresUnchangedDigest`, `TestWatcherSurvivesErrors`, `TestRejectedReleaseIsStoredOnce`, `TestPingChecksNow` (interval 1h, the ping makes it appear within a second), `TestPublisherMayPing`. Implement. `make check`. Commit `chg: take releases from the registry`.

### Task 8: Notifications, agent presence, the secrets tick, log retention

**Files:** Create `internal/notify/text.go`, `send.go`, `notify_test.go`, `internal/server/presence.go`, `ticks.go`, tests; modify `internal/server/config/config.go` (typed `Notify`, `log.max_age`), `internal/server/server.go`, `internal/store/logs.go` (`DeleteLogsBefore`).

**Interfaces:**
- Produces: `notify.Sender{Command, Config string; Channels, Tags []string; On map[string]bool; Log *slog.Logger}` with `Send(ctx, Message{Title, Text, Level string, Kind string})` running `<command> [-c config] send --title … --level … --text-file - [--tag …] [--channel …]` (10s timeout; failure logged, never returned to callers as fatal); `notify.Text(e reconciler.Event) Message`.

Messages (English; title `<KIND> <product>/<environment>`):

| Kind | Level | Title | Text |
|---|---|---|---|
| `plan-ready` | info | `PLAN crafter/production` | one line per changed service `dev: 12 (4c1a0b2) -> 14 (9f8e7d6)`, `source: release 118 (a1b2c3d fix login redirect)`, warnings, and `apply: onedeploy apply 57` when the environment is `approve`, else `applying now` |
| `plan-failed` | error | `PLAN FAILED crafter/testing` | the failed checks' details, `retry: onedeploy plan crafter testing` |
| `apply-succeeded` | ok | `APPLIED crafter/testing` | the changes, `revision: 42`, `took: 1m 12s`, `by: <name or automation>` |
| `apply-failed` | error | `APPLY FAILED crafter/testing` | `failed at: release dev on host-b`, the error, the last 20 log lines of that step, what was applied and what was not, `retry: onedeploy retry crafter testing`, `rollback: onedeploy rollback crafter testing` |
| `release-rejected` | error | `RELEASE REJECTED crafter` | the reason, the commit |
| `agent-offline` / `agent-online` | warning / ok | `AGENT OFFLINE host-b` | what it serves, last seen |

Presence: a loop every 10s compares `Online` of every agent with the previous pass; a change → event and `Trigger` of its pairs. Secrets tick: every `secrets.interval`, for every pair without hold whose desired revision names secrets: `Latest` of each; any version different from the desired revision's → `Trigger` (an unreachable store is logged, no trigger). Log retention: once a day (and once at start), `logs` rows of deployments finished more than `log.max_age` (default 90d) ago are deleted, and so are `tasks` rows that ended more than `log.max_age` ago and belong to no deployment or to a deployment finished that long ago (automation multiplies the `check` and `status` tasks of plans; `DeleteTasksBefore`). Plans, deployments with their steps, revisions and the audit log are kept. A deployment whose log was deleted answers its log route with no lines and `finished: true`; `onedeploy logs` then prints `the log of deployment <id> was removed after <max_age>`.

- [ ] Tests (onenotify is a fake executable in `PATH` recording its arguments and stdin): `TestSendArguments`, `TestSendFiltersByOn`, `TestSendFailureIsNotFatal`, `TestTexts` (golden text per kind), `TestPresenceEvents` (fake clock: offline once, online once), `TestSecretsTickTriggersOnlyOnChange`, `TestLogRetention`. Implement. `make check`. Commit `chg: add notifications, agent presence and the secrets check`.

### Task 9: The local demo with everything, documentation

**Files:** Modify `scripts/local-demo.sh`, `internal/e2e/e2e_test.go`, docs pages (`automation.md`, `secrets.md`, `releases.md`, `notifications.md`, `configuration.md`, existing pages), `examples/server.yaml`, `examples/agent.yaml`, `README.md`, `AGENTS.md`.

- [ ] Extend `make demo`: the release is published as an image (`FROM scratch`, `COPY release.yaml /`) to the local registry and picked up by the watcher after `onedeploy release check`; environments `testing` (`auto`) and `production` (`approve`, `after: testing`) on two agents (two state directories, one docker); a fake `onenotify` script prints what it would send; an OpenBao dev server container (`openbao/openbao`, `-dev`) holds one secret that the service receives as a file — the script checks the file inside the container; rotating the secret produces a plan by itself; pin, hold, resume, rollback are exercised. If the OpenBao image cannot be pulled the secrets part is skipped with a visible notice and the script still must pass. Docker rules as in stage 2: every object the demo creates is named `onedeploy-demo*` (the OpenBao container `onedeploy-demo-openbao`, on a free loopback port), it removes only those by exact name, never prunes; `openbao/openbao` is the one image the demo may pull, and it is left on the machine afterwards (the script says so); nothing else is pulled.
- [ ] `TestE2E…` in `internal/e2e` gets the secrets path with a fake OpenBao (`httptest`): a service with a secret is planned (versions resolved), released (the file `<secrets dir>/<name>/<version>` exists with mode `0444`), a new version of the secret makes the secrets tick plan again, and `status` stays `synced` between.
- [ ] Run `make check && make e2e && make demo && make docs-build` — PASS; the demo's output goes into the report.
- [ ] Write the documentation. Commit `chg: extend the demo and document automation, secrets and notifications`.

## Changes made during execution

The plan was executed task by task with a review after each and a whole-branch
review at the end. What was built differs from the text above in these places;
the design carries the decisions in «Уточнения по итогам реализации этапа 3».

- **Task 9 was split.** 9a "fixtures that need no image from outside": the base
  images `busybox:1.37` and `registry:2` disappeared from the development
  machine and nothing may be pulled there, so `make demo` and `make e2e` build
  their base image from the host's static busybox when `busybox:1.37` is not
  present, and the registry is the repository's own small push-capable registry
  (`internal/testmods/registry`). 9b is the demo with everything, the secrets
  path end to end and the documentation. The demo runs a real OpenBao only when
  the image `openbao/openbao` is already present, otherwise the repository's KV
  v2 stand-in.
- **Plans of automation carry a stored mark `auto`** (Task 2); hold and the
  reconciler read the mark, not the source text. `plan` without a source means
  "what automation would do" in the API and the CLI (Task 5); `latest` stays an
  explicit source.
- **The planner** is `Prepare` (build, no store) + `Save` (Task 5).
- **Automation acts on a new target only** (Task 5's review): at its target it
  saves no plan, notifies nobody and starts nothing; drift and new hosts are a
  person's `plan` + `apply`. A release is verified on an environment when a pass
  finds it there without hold with nothing to change, whatever the source of the
  desired revision (final review, C1).
- **Agents that do not answer a plan's checks** are not a failed plan: retry
  after 30 s doubling to 5 min, and on any trigger (Task 5).
- **Ready plans of automation**: one per target on an `approve` environment
  (Task 5); superseded at the target only when their target differs from the
  desired revision (Task 9b's review); superseded by a newer target's plan,
  failed or not (final review, I4).
- **Secrets**: every module call of a service with secrets carries the
  directory and the versions (Task 3). The periodic check triggers on a change
  of what it observes, rechecks failed plans when the provider answers again or
  a missing secret appears, and never retries a failed deployment; while the
  provider cannot be read the planner keeps the desired revision's versions
  (final review, I1–I3).
- **`state get --release N`** applies pins and says so (Task 4's review).
- **Registry intake** (Task 7's review): the manifest is read by the digest the
  watcher remembers; only a regular `release.yaml` counts; an image with a
  deterministic content error is remembered until the tag moves; at most 16
  layers; a 2 s floor between checks caused by pings.
- **Notifications** (Task 8's review): outside text is flattened or indented so
  it cannot start a line; action lines survive every cut; the send timeout is
  15 s; an agent disabled by an operator notifies nothing.
- **`status`** shows why automation builds no plan (`automation: waiting; …`),
  and `resume` says what automation will do next (Task 9b, final review I5).
- **Task 10 was added** — "what the re-review of the final fix wave left
  open": while the secrets provider cannot be read and the target equals the
  desired revision a pass changes nothing (a waiting plan of a rotation is
  kept, the remembered outcome stays); a failed re-plan of a target keeps the
  waiting plan of that same target; a confirmed `resume` says what automation
  will do. It was executed and reviewed as an ordinary task instead of a second
  fix wave.
- **Tests**: two timing faults of the reconciler tests and one of the fake
  module (a file written non-atomically) were found under load and fixed as
  their own commits.

## What stage 3 leaves open

- Verified only against the repository's own fakes: the registry client's
  Bearer token flow and a registry with authentication; the OpenBao client and
  the demo's real-OpenBao branch; the `busybox:1.37` base path of the fixtures.
- Automation does not heal drift and does not act for a host added to an
  environment (by decision; `status` shows it, a person applies).
- A release that changes nothing on an environment and arrives while the
  secrets provider cannot be read is not verified there when the provider
  answers again, until another trigger reaches the environment (a pin, an agent,
  a release, `onedeploy plan`); the environments after it wait meanwhile.
- A pinned environment whose content equals the desired revision verifies a new
  release although it does not run that release's version of the pinned
  service; the plan of the next environment warns, and an `auto` environment
  does not stop on a warning.
- An environment whose plan failed stores one more failed plan per change of
  the online agents and per recovery of the secrets provider (no notification
  repeats).
- On an `approve` environment, a ready plan kept through a failure of its
  target shows the checks of the time it was built; applying it while the
  failure lasts fails in `prepare`, visibly.
- Recorded by the final review as able to wait: the registry client may make a
  credential-less GET to a host a registry names (a loopback token realm, a
  blob redirect); a publisher token can store rejected documents without a
  bound; AGENT OFFLINE is repeated after a master restart for an agent that
  stays dead; a flapping agent on an environment whose plan failed stores one
  failed plan per change; plans and deployments have no retention; there is no
  index on `tasks.finished`.
