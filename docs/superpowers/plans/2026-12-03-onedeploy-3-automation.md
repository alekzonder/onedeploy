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

## Review Focus

1. Two triggers at once (a release arrives while a deployment finishes): one reconciliation runs at a time per environment, and no trigger is lost — the second pass sees the newer state. → Task 4, `TestReconcileCoalescesTriggers`.
2. A registry that answers slowly, with an error, or with a `latest` that is not a release image: the watcher logs, keeps the last good state, and tries again next interval; a broken release is stored as rejected once, not on every poll. → Task 6, `TestWatcherSurvivesErrors`, `TestRejectedReleaseIsStoredOnce`.
3. A secret deleted or its version destroyed in OpenBao after a revision used it: a rollback to that revision fails its `secrets` check naming the secret and version; nothing is applied. → Task 2, `TestSecretsCheckDestroyedVersion`.
4. OpenBao unreachable from the master: the plan fails `secrets` with "cannot read", automation treats it as a failed plan (rebuilt on change, not in a loop), and the periodic secrets check does not notify every minute. → Task 2, `TestSecretsCheckUnreachable`; Task 4, `TestSecretsOutageNotifiesOnce`.
5. `resume` after manual changes on an `auto` environment: nothing is applied until the operator confirms the shown plan. → Task 5, `TestResumeAsksEvenOnAuto`.

---

### Task 1: Store additions: pins, hold, verified release, automation memory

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
```

- [ ] Tests: `TestMigrationFrom1` (a stage-2 database opens and gains the columns, data kept), `TestPins`, `TestHold`, `TestVerifiedReleaseOnlyGrows`, `TestAutoAttempt`. Implement. `make check`. Commit `chg: store pins, hold and the memory of automation`.

### Task 2: Secrets: the provider, the plan check, delivery on the agent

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

Deployer: `prepare` and `release` tasks carry `Secrets` (name, path, version) of the service. Agent: before `prepare` and `release` it reads each ref whose file does not exist yet and writes `<service dir>.secrets/<name>/<version>` (directories `0700`, file `0444`, temp file + rename, never rewritten), and passes `<service dir>.secrets` (absolute) as `SecretsDir`; after a `release` task that succeeded it removes the version files named neither by this release nor by the previous completed one (it keeps the last two secret sets per service in `service.json`); a read failure fails the task with `secret db_password: <error without the value>`; an agent without a provider fails with `secret db_password: this agent has no secrets provider`. `remove` deletes the directory.

- [ ] Tests (OpenBao faked with `httptest`: `/v1/kv/metadata/…`, `/v1/kv/data/…?version=`): `TestOpenBaoLatestSkipsDestroyed`, `TestOpenBaoUsable`, `TestOpenBaoRead`, `TestOpenBaoReadB64`, `TestOpenBaoNotFound`, `TestOpenBaoSendsToken`, `TestPathTemplate`; `TestSecretsCheckResolvesLatest`, `TestSecretsCheckKeepsGivenVersion`, `TestSecretsCheckLatestFlag`, `TestSecretsCheckDestroyedVersion`, `TestSecretsCheckUnreachable`, `TestMasterNeverReadsValues` (the fake fails the test on any `/data/` request from the master); `TestAgentWritesSecretFiles` (mode, content, stale file removed), `TestAgentSecretFailureNamesNoValue`, `TestAgentWithoutProvider`. Implement. `make check`. Commit `chg: check and deliver secrets`.

### Task 3: Pins, hold and resume over the API and the CLI

**Files:** Create `internal/server/pins.go`, `hold.go`, tests; `internal/cli/cmd_pin.go`, `cmd_hold.go`; modify `internal/deployer/deployer.go` (manual apply sets hold), `internal/server/status.go` (hold, pins and verified release in the status), `internal/planner/target.go` (`Derive` receives the pins; new source kind `auto`, see Task 4).

**Interfaces:**
- Produces: `PUT /products/{p}/environments/{e}/pins/{service}` `{"version": "12"}`, `DELETE …/pins/{service}`, `GET …/pins`; `POST …/hold` `{"reason": ""}`, `POST …/resume` `{"confirm": false}` → `{"plan": <the plan automation would build, or null>, "resumed": bool}`: with `confirm: false` nothing changes; with `confirm: true` hold is cleared and reconciliation is triggered. Commands: `onedeploy pin <product> <environment> <service> <version>`, `unpin <product> <environment> <service>`, `pins <product> <environment>`, `hold <product> <environment> [--reason text]`, `resume <product> <environment> [--yes]` (shows the plan, asks, then confirms). `status` shows `HOLD (by <name>: <reason>)` and pinned services. A deployment started from a plan whose source is not `auto` sets hold with reason `manual apply of plan <id>` when it starts.

- [ ] Tests: `TestPinEndpoints`, `TestPinUnknownEnvironment` (404), `TestHoldAndResumeFlow`, `TestResumeAsksEvenOnAuto` (CLI without `--yes` and without a terminal → exit 2, hold stays), `TestManualApplySetsHold`, `TestAutoApplyDoesNotSetHold`, `TestStatusShowsHoldAndPins`. Implement. `make check`. Commit `chg: add pins, hold and resume`.

### Task 4: The reconciler

**Files:** Create `internal/reconciler/reconciler.go`, `target.go`, `reconciler_test.go`; modify `internal/planner/target.go` (source `auto`), `internal/server/server.go` (wire triggers), `internal/server/plans.go` (`plan` without a source = `auto`), `internal/cli/cmd_plan.go`.

**Interfaces:**
- Consumes: the store (Task 1), `planner.Planner.Build`, `deployer.Deployer.Start`/`Done`, the config.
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

Triggers wired in the server: a release accepted (`TriggerProduct`), a pin set or removed, a deployment finished (any source: events `apply-succeeded`/`apply-failed` are sent for manual ones too), `resume` confirmed, an agent of the pair came online or went offline, the secrets tick (Task 7), start-up (every pair). The `unverified` mark: for an environment with `after`, a service whose target version differs from the version in the desired revision of the `after` environment gets the plan warning `service dev: version 14 has not run on testing (testing has 12)`.

- [ ] Tests (fake Planner and Deployer where the real ones are not needed; the real ones with a fake `TaskRunner` for the flows): `TestEligibleLatest`, `TestEligibleAfterUsesVerified`, `TestAutoAppliesOnRelease`, `TestApproveWaitsAndSupersedes`, `TestPromotionAfterTesting` (production gets a plan only after testing is applied; versions equal testing's), `TestUnverifiedWarning`, `TestHoldSkips`, `TestFailedDeploymentIsNotRetried` (ten triggers → one `Start`), `TestFailedPlanRebuiltOnlyOnChange` (same target and agents → no new plan; an agent coming online → a new plan), `TestNewReleaseAfterFailureIsApplied`, `TestPinTriggersReconcile`, `TestVerifiedNeverDecreases` (testing rolled back by hand → production's eligible release unchanged), `TestReconcileCoalescesTriggers`, `TestSecretsOutageNotifiesOnce`, `TestPlanWithoutSourceIsAuto` (does not set hold when applied). Implement. `make check`. Commit `chg: add automation`.

### Task 5: (merged into Task 3 and 4 — kept as a number for `resume` end-to-end)

**Files:** Modify `internal/e2e/e2e_test.go`.

- [ ] Extend the end-to-end test: environment `testing` `auto`, `production` `approve` + `after: testing`: pushing a release applies to testing with no command, a `ready` plan for production appears, `apply` puts it there; `pin` changes testing by itself; a manual `plan -f` + `apply` sets hold, a new release then changes nothing, `resume --yes` applies it; a release failing on testing is not retried and production gets no plan. `go test ./internal/e2e/`. Commit `chg: cover automation end to end`.

### Task 6: Release intake from the registry and the ping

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

- [ ] Tests (a fake registry with `httptest` serving a manifest, a gzip tar layer, optional token flow and index): `TestDigestAndFile`, `TestFileFromIndex`, `TestBasicAuth`, `TestBearerTokenFlow`, `TestNotFound`, `TestLayerTooLarge`; `TestAcceptStoresRejectedOnce`, `TestWatcherPicksUpNewLatest`, `TestWatcherIgnoresUnchangedDigest`, `TestWatcherSurvivesErrors`, `TestRejectedReleaseIsStoredOnce`, `TestPingChecksNow` (interval 1h, the ping makes it appear within a second), `TestPublisherMayPing`. Implement. `make check`. Commit `chg: take releases from the registry`.

### Task 7: Notifications, agent presence, the secrets tick, log retention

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

Presence: a loop every 10s compares `Online` of every agent with the previous pass; a change → event and `Trigger` of its pairs. Secrets tick: every `secrets.interval`, for every pair without hold whose desired revision names secrets: `Latest` of each; any version different from the desired revision's → `Trigger` (an unreachable store is logged, no trigger). Log retention: once a day, `logs` rows of deployments finished more than `log.max_age` (default 90d) ago are deleted.

- [ ] Tests (onenotify is a fake executable in `PATH` recording its arguments and stdin): `TestSendArguments`, `TestSendFiltersByOn`, `TestSendFailureIsNotFatal`, `TestTexts` (golden text per kind), `TestPresenceEvents` (fake clock: offline once, online once), `TestSecretsTickTriggersOnlyOnChange`, `TestLogRetention`. Implement. `make check`. Commit `chg: add notifications, agent presence and the secrets check`.

### Task 8: The local demo with everything, documentation

**Files:** Modify `scripts/local-demo.sh`, `internal/e2e/e2e_test.go`, docs pages (`automation.md`, `secrets.md`, `releases.md`, `notifications.md`, `configuration.md`, existing pages), `examples/server.yaml`, `examples/agent.yaml`, `README.md`, `AGENTS.md`.

- [ ] Extend `make demo`: the release is published as an image (`FROM scratch`, `COPY release.yaml /`) to the local registry and picked up by the watcher after `onedeploy release check`; environments `testing` (`auto`) and `production` (`approve`, `after: testing`) on two agents (two state directories, one docker); a fake `onenotify` script prints what it would send; an OpenBao dev server container (`openbao/openbao`, `-dev`) holds one secret that the service receives as a file — the script checks the file inside the container; rotating the secret produces a plan by itself; pin, hold, resume, rollback are exercised. If the OpenBao image cannot be pulled the secrets part is skipped with a visible notice and the script still must pass.
- [ ] Run `make check && make e2e && make demo && make docs-build` — PASS; the demo's output goes into the report.
- [ ] Write the documentation. Commit `chg: extend the demo and document automation, secrets and notifications`.
