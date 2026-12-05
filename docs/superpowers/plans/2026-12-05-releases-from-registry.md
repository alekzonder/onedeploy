# Releases made from the registry — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The master makes releases itself: it reads the description image and the followed service images of a product in the registry, takes the builder's run reports, and makes a numbered release by itself (`release: auto`) or on `onedeploy release create` (`release: approve`).

**Architecture:** `internal/intake` becomes the place where a release is made. A `Reader` reads "the set" (the description image and the images its services follow) through `internal/registry`; a pure `Decide` says what may happen to a set given the last release, the stored build outcomes and the last report; the `Watcher` (one loop per product) remembers the last look, makes releases in `auto` mode and serves `release next` / `release create`. The release document keeps its shape but is keyed by image and written by the master; everything that happens after a release exists (reconciler, planner, deployer, agents, modules) is unchanged.

**Tech Stack:** as stage 3: Go, `net/http` only towards the registry, `modernc.org/sqlite`, cobra, `gopkg.in/yaml.v3`. No new dependency.

**Spec:** `docs/superpowers/specs/2026-12-05-releases-from-registry-design.md` (Russian, binding; items marked «решение автора дизайна» are decided too). It replaces the section «Релиз: договор с onebuilder» of `docs/superpowers/specs/2026-12-03-onedeploy-design.md`; the rest of that design holds. The builder's side of the contract is in the onebuilder repository, `docs/superpowers/specs/2026-12-05-run-report-and-build-from-directory-design.md`.

## Global Constraints

The executor of a task is given this section together with the task.

- `AGENTS.md` rules. Commit messages are `chg: …` / `fix: …` / `docs: …`, lower case, imperative, **without any trailer** (no `Co-Authored-By`, no `Signed-off-by`). History is linear: no merge commits.
- `make check` passes at the end of every task (gofmt, `go vet`, `golangci-lint`, tests with the race detector). `gocyclo` is limited to 25: split a function, never raise the limit, never `//nolint:gocyclo`.
- New behaviour comes with a test. Tests use no network but loopback and write only under `t.TempDir()`.
- Everything the program prints, logs or sends is English.
- A user-visible change is documented in `docs/` in the task that makes it. `docs/` is a Blume site: pages link by site route (`[Configuration](/configuration#server-yaml)`), never by `.md` path; a page has its title in the front matter and no `# ` heading. `make docs-build` passes whenever `docs/` changes.
- Every route is in the server's one route table with its token kinds and audit action, in `internal/server/openapi.json` and in `docs/api.md`; every command has `Long` and `Example` and a section in `docs/cli.md`; every key of `server.yaml` is in `docs/configuration.md` (tests enforce all three). Everything the CLI prints that came from the server goes through `outf`, `newTable` or `safe`.
- Files a program keeps are written atomically (`internal/fsutil.WriteFileAtomic`). State documents never hold secret values. Builds are static (`CGO_ENABLED=0`).
- The schema of the store changes only by a new migration (`internal/store/schema4.sql`); migrations 1–3 are frozen. A database made by 0.1.0 is not supported and nothing is migrated: the master refuses to start on it.
- The contract with onebuilder is used verbatim. Image labels: `org.opencontainers.image.version` (required), `org.opencontainers.image.revision` (optional), `io.onebuilder.modified` = `true` (optional). The tag read is `latest`; the description file is `/.onedeploy.yaml`. Report keys: `format`, `revision`, `subject`, `complete`, `builds_error`, `builds[].build`, `builds[].status`; statuses `built`, `skipped`, `failed`, `gave_up`, `blocked`. Unknown keys of a report are ignored; a status the master does not know counts as not done.
- Anti-goals are hard rules: the master never reads git; a set that cannot make a release never gets a release number; `auto` never makes a release while a build is recorded as not done and no clean report is in force.
- Master–agent protocol number and module protocol number stay 1: `artifact.modified` is an optional field between master and agent and never reaches a module.
- docker on the development machine: `make demo` and `make e2e` create and remove only objects named `onedeploy-*` (the demo: `onedeploy-demo*`, images under the repository path `onedeploy-demo/`), by exact name, never with a prune; nothing is pulled from outside (`docker build --pull=false`, `docker run --pull=never`, no base image from a public registry: the base is built from the host's static busybox, the registry is the repository's own process). The demo needs no onebuilder.
- From Task 6 until Task 13 `make demo` does not pass (the release image it publishes is gone); no task in between runs it. `make check` passes throughout.

## Review Focus

1. A version tag that shows up a moment after `latest` (push order, a lagging registry): the set waits, nobody is notified, and the release is made when the tag is there. → Task 5 `TestReadWaitsForTheVersionTag`; Task 11 `TestNoFailureNoticeWhileTheVersionTagIsMissing`.
2. The registry does not answer while a person runs `release next` or `release create`: the last look is shown with the registry's error and its time, nothing hangs, no release is made from a set that was never read. → Task 6 `TestLookGivesUpAfterTheAskTimeout`; Task 8 `TestNextShowsTheLastLookWhenTheRegistryFails`; Task 9 `TestCLIReleaseNextWhenTheRegistryFails`.
3. The builder delivers the same report twice (it resends what it could not confirm): the second delivery changes nothing, in particular it does not put a used clean report in force again. → Task 4 and Task 10 `TestSameReportTwiceChangesNothing`.
4. The master restarts between a clean report and the look that would release: the release is still made, with the report's commit. → Task 11 `TestReportInForceSurvivesARestart`.
5. `release create` runs twice at once, or while automation releases the same set: exactly one release, the other answers "nothing new". → Task 8 `TestCreateTwiceMakesOneRelease`; Task 11 `TestAutoAndCreateMakeOneRelease`.

## File structure

| File | Responsibility |
|---|---|
| `internal/state/state.go`, `diff.go` | `artifact.modified`, the one function that writes "version (commit, modified tree)" |
| `internal/spec/spec.go` | product file without `build`, `artifact` without `version` = followed |
| `internal/release/release.go` | release document keyed by image, `description`, written by `YAML()` |
| `internal/registry/registry.go` | + image labels, tag check, host of a ref |
| `internal/store/schema4.sql`, `builds.go` | who made a release; build outcomes; the last report; refusal of a 0.1.0 database |
| `internal/intake/set.go`, `reader.go` | the set and reading it from the registry |
| `internal/intake/decide.go` | the pure decision on a set |
| `internal/intake/report.go` | the builder's report as the master reads it |
| `internal/intake/watcher.go` | the loop per product: looks, memory, making releases |
| `internal/intake/intake.go` | `Accept` of a pushed document |
| `internal/server/next.go`, `builds.go`, `releases.go` | routes of the next release, the report, push/check/show |
| `internal/cli/cmd_release.go`, `cmd_release_next.go` | `release next`, `release create`, show, push, check; the hint |
| `internal/notify/text.go` | `release-failed`; `release-rejected` removed |

---

### Task 1: The mark `modified tree`

**Files:**
- Modify: `internal/state/state.go`, `internal/state/diff.go`, `internal/cli/cmd_plan.go` (`artifactText`), `internal/cli/agent.go` (`versionText`), `internal/agent/journal.go` (`Version`), `internal/agent/executor.go`, `internal/agent/local.go` (where a `Version` is built from an artifact), `internal/notify/text.go` (`artifact`), `internal/server/openapi.json` (schema `Artifact`)
- Test: `internal/state/state_test.go`, `diff_test.go`, `internal/cli/cli_client_test.go`, `internal/cli/agent_test.go`, `internal/agent/executor_test.go`, `internal/notify/notify_test.go` + `internal/notify/testdata/plan-ready-modified.txt`
- Docs: `docs/state.md`, `docs/plan-and-apply.md` (reading a plan), `docs/history.md` (revisions, status, the agent's journal), `docs/notifications.md`

**Interfaces:**
- Produces:

```go
// package state
type Artifact struct {
	Ref      string `yaml:"ref" json:"ref"`
	Version  string `yaml:"version" json:"version"`
	Revision string `yaml:"revision,omitempty" json:"revision,omitempty"`
	Modified bool   `yaml:"modified,omitempty" json:"modified,omitempty"` // built from a tree with uncommitted changes
}
// CommitText is what stands in brackets after a version: the first 7
// characters of the commit, "modified tree", both joined by ", ", or "".
func CommitText(revision string, modified bool) string
// Text is "14", "14 (9f8e7d6)", "16 (a1b2c3d, modified tree)" or "16 (modified tree)".
func (a Artifact) Text() string
// package agent
type Version struct{ Version, Revision string; Modified bool `json:"modified,omitempty"` }
```

`modified` is information for people, exactly like `revision`: `Equal`, `SameRelease`, `ContentHash`, `Diff` and `ReleaseFields` do not look at it. The three places that write a version with its commit (`state.describe` for change summaries and so `history`, `cli.artifactText` for plans and `status`, `notify.artifact` for `plan-ready` and `apply-succeeded`) all go through `Artifact.Text` / `CommitText`; `notify` keeps passing outside values through `value`. `apply-failed` names services without versions, so it has nothing to mark. `onedeploy agent history` keeps 12 characters of the commit: `16 (a1b2c3d4e5f6, modified tree)`. The module request (`module.Artifact`) is built field by field and gets no new key.

- [ ] **Step 1: Write the failing tests**
  - `TestArtifactText`: the four forms above, exact strings.
  - `TestParseReadsModified`: a state with `artifact: { ref: r, version: "16", revision: a1b2c3d4, modified: true }` parses, `YAML()` writes `modified: true`, an artifact without it writes no `modified` key.
  - `TestParseRejectsModifiedThatIsNotABoolean`: `modified: yes-please` → error containing `artifact modified must be true or false, got "yes-please"`.
  - `TestModifiedDoesNotCount`: two services that differ only in `Modified` are `Equal`, `SameRelease`, give the same `ContentHash`, and `Diff` says `None`.
  - `TestSummaryShowsTheMark`: `Change.Summary()` == `~ api  14 (9f8e7d6) -> 16 (a1b2c3d, modified tree)`.
  - CLI: `TestRenderPlanShowsTheMark` (a plan action line ends `14 (9f8e7d6) -> 16 (a1b2c3d, modified tree)`), `TestStatusShowsTheMark` (desired and actual columns of `status <product> <environment>`), `TestHistoryShowsTheMark`, `TestAgentHistoryShowsTheMark` (`16 (a1b2c3d4e5f6, modified tree)`).
  - notify: golden `plan-ready-modified.txt` with the line `api: 14 (9f8e7d6) -> 16 (a1b2c3d, modified tree)`; `apply-succeeded` asserted in the same test.
  - agent: `TestModuleRequestCarriesNoModifiedKey` (the JSON given to the fake module has no `modified`), `TestJournalRecordsModified`.
- [ ] **Step 2: Run** `go test ./internal/state/ ./internal/cli/ ./internal/notify/ ./internal/agent/` — FAIL (`CommitText` undefined, assertions).
- [ ] **Step 3: Implement.** `Artifact.UnmarshalYAML` reads `modified` only from a `!!bool` node. Delete `state.describe`.
- [ ] **Step 4: Docs.** `docs/state.md`: key `artifact.modified` (boolean, optional, informational, not compared), the rule row for unknown artifact keys, "Comparing two states". The other pages: one sentence and one example line each where a commit is shown.
- [ ] **Step 5: Run** `make check && make docs-build` — PASS.
- [ ] **Step 6: Commit** `git commit -m "chg: mark artifacts built from a modified tree wherever a commit is shown"` (no trailer).

### Task 2: The product file without `build`, the release document keyed by image

**Files:**
- Modify: `internal/spec/spec.go`, `internal/release/release.go`, `internal/state/derive.go`, `internal/cli/validate.go` (help text only), `examples/onedeploy.yaml`, `examples/release.yaml`, `scripts/local-demo.sh` (`release_doc` only: new document shape)
- Test: `internal/spec/spec_test.go`, `internal/release/release_test.go`, `internal/state/derive_test.go`, `internal/cli/validate_test.go`, and every test fixture that writes a product file or a release document (`grep -rln 'build:\|artifacts:' --include='*_test.go' internal`: planner, reconciler, server, e2e, cli)
- Docs: `docs/product-file.md`, `docs/release-document.md` (example, keys, rules and errors, the digest, from a release to a state — the sections on how a release reaches the master stay for Task 6), `docs/state.md` (deriving), every product file or release document shown in `docs/getting-started.md`

**Interfaces:**
- Consumes: `state.Artifact.Modified` (Task 1).
- Produces:

```go
// package spec
type Artifact struct {
	Ref     string `yaml:"ref" json:"ref"`
	Version string `yaml:"version,omitempty" json:"version,omitempty"` // "" = follow the newest version in the registry
}
type Service struct { Module string; Artifact *Artifact; Params params.Map; Secrets []string; Where map[string]string; Environments map[string]Environment } // no Build
func (s Service) InAnEnvironment() bool // enabled in at least one environment
// Followed are the refs of the images the product follows: artifact.ref of
// every service that is in an environment and has no version; sorted, each once.
func (f *File) Followed() []string
type Resolved struct { Module string; Artifact Artifact; Params params.Map; Secrets []string; Where map[string]string } // no Build, Artifact by value

// package release
type Artifact struct {
	Version  string `yaml:"version" json:"version"`
	Revision string `yaml:"revision,omitempty" json:"revision,omitempty"`
	Modified bool   `yaml:"modified,omitempty" json:"modified,omitempty"`
}
type Description struct {
	Ref      string `yaml:"ref" json:"ref"`
	Version  string `yaml:"version" json:"version"`
	Revision string `yaml:"revision,omitempty" json:"revision,omitempty"`
	Modified bool   `yaml:"modified,omitempty" json:"modified,omitempty"`
}
type Release struct {
	Format      int                 // 1
	Product     string
	Revision    string              // optional now: the commit of the report the release was made by
	Subject     string
	Created     time.Time
	Description *Description        // optional: absent in a document written by hand
	Spec        *spec.File
	Artifacts   map[string]Artifact // by image ref
}
func Parse(data []byte) (*Release, error)
func (r *Release) Digest() string
// YAML writes the document as Parse reads it (2-space indent, versions quoted).
func (r *Release) YAML() ([]byte, error)
```

Rules and exact errors:

| Rule | Error |
|---|---|
| `build` in a product file | `.onedeploy.yaml: line 9: unknown key "build"` (the strict decoder's) |
| a service enabled in an environment has no `artifact` | `service "web": artifact is required: the service is in an environment` |
| `artifact` without `ref` | `service "web": artifact needs ref` |
| `artifact.version`, when given, is quoted and checked as today; absent is valid | — |
| a release artifact has `module` | `release: line 46: artifact: unknown key "module"` |
| a release artifact lacks `version` | `release: artifact "registry.example.internal/crafter/dev" needs version` |
| `modified` is not a boolean | `release: line 46: artifact modified must be true or false, got "yes"` |
| the key of an artifact, and `description.ref`/`version`, are checked with `spec.CheckArtifact` | `release: artifact <key>: artifact.ref …` |
| `description` lacks `ref` or `version` | `release: description needs ref and version` |
| `revision` absent | valid (the error `release: revision is required` is gone) |
| a followed service has no artifact of its image | `release: service probe: the release has no artifact of registry.example.internal/crafter/probe` |

`state.Derive`: a service whose artifact has a version gets `{ref, version}`; a followed one gets version, revision and `modified` of `rel.Artifacts[ref]`, else the error `service probe: the release has no artifact of registry.example.internal/crafter/probe`; a pin replaces the version and clears revision and `modified`. The module of a service comes from the product file only.

`examples/onedeploy.yaml`: `dev` gets `artifact: { ref: registry.example.internal/crafter/dev }` instead of `build: dev`, `probe` gets `artifact: { ref: registry.example.internal/crafter/probe }`, `redis` stays. `examples/release.yaml` keeps `product`, `revision`, the line `subject: "fix login redirect"` and `created` as they are, embeds the new product file as `spec`, and ends:

```yaml
description: { ref: registry.example.internal/crafter/deploy-config, version: "4", revision: 77aa0015c0ffee0077aa0015c0ffee0077aa0015 }
artifacts:                                           # by image, one per image the services follow
  registry.example.internal/crafter/dev:   { version: "14", revision: 9f8e7d6c5b4a39281706f5e4d3c2b1a098765432 }
  registry.example.internal/crafter/probe: { version: "5",  revision: a1b2c3d4e5f60718293a4b5c6d7e8f9012345678, modified: true }
```

- [ ] **Step 1: Write the failing tests**
  - spec: `TestExampleFile` (dev follows `registry.example.internal/crafter/dev`; `Followed()` == the two refs sorted; redis is not followed), `TestParseErrors` rows for the three spec errors above, `TestArtifactNotRequiredOutsideEnvironments` (a service with no environment, or only `enabled: false`, needs no artifact and is not in `Followed()`), `TestFollowedListsASharedImageOnce`.
  - release: `TestExampleRelease`, `TestParseErrors` rows for every release error above, `TestRevisionIsOptional`, `TestDescriptionIsOptional`, `TestYAMLRoundTrip` (`Parse(r.YAML())` has the same `Digest()` as `r`, for the example and for a release without revision and description; the output holds `version: "14"` quoted).
  - derive: `TestDeriveTakesTheArtifactOfTheImage` (version, revision, `Modified` of probe), `TestDerivePinClearsCommitAndMark`, `TestDeriveMissingArtifact` (exact error).
  - `validate`: the examples validate; a product file with `build:` fails with the unknown-key error.
- [ ] **Step 2: Run** `go test ./internal/spec/ ./internal/release/ ./internal/state/` — FAIL.
- [ ] **Step 3: Implement**, then bring every fixture of the repository to the new shape (a followed service is `artifact: { ref: shop/web }`, its artifact `shop/web: { version: "1", revision: … }`) until `go test ./...` passes. `store.AddRelease` stores an empty `Revision` as it is.
- [ ] **Step 4: Docs** as listed; the error tables of both pages carry the rows above.
- [ ] **Step 5: Run** `make check && make docs-build` — PASS; then `make demo` — PASS (the last task before Task 13 in which it can run).
- [ ] **Step 6: Commit** `git commit -m "chg: key the release document by image and drop build from the product file"`.

### Task 3: The registry client reads image labels

**Files:**
- Modify: `internal/registry/registry.go`, `internal/registry/registrytest/registrytest.go`
- Test: `internal/registry/registry_test.go`, `internal/testmods/registry/registry_test.go`
- Docs: `docs/development.md` (what the fake registry and the test registry serve)

**Interfaces:**
- Produces:

```go
// package registry
const MaxConfig = 1 << 20 // bounds an image config
func ValidTag(tag string) bool    // the grammar Digest and File accept
func HostOf(ref string) string    // host[:port] of a valid ref, "" otherwise
// Labels reads config.Labels of the image config of a tag or of the sha256
// digest of a manifest. An index gives its first manifest that is not an
// attestation, as File does. An image without labels gives an empty map.
// ErrNotFound: no such tag. ErrBadImage: not an image manifest, a config
// larger than MaxConfig, a config that is not JSON.
func (c *Client) Labels(ctx context.Context, reference string) (map[string]string, error)

// package registrytest — the fake now serves every repository pushed to;
// New(t, name) and the existing methods keep working on name.
func (r *Registry) RefOf(repo string) string // host:port/repo
// PushLabelled stores in repo an image whose config has the labels and whose
// one gzip layer holds the files, under tag; it returns the manifest digest.
func (r *Registry) PushLabelled(repo, tag string, labels map[string]string, files ...File) string
func (r *Registry) TagAs(repo, tag, digest string) // one more tag for a stored manifest
func (r *Registry) Untag(repo, tag string)
func (r *Registry) Hold() (release func()) // every request waits until release is called
```

The config blob is read like a layer: by its digest, with the client's credentials, along redirects without them, checked against the digest. `File` and `Labels` share the step that resolves a reference to an image manifest. The example path in the error of an invalid ref becomes `registry.example.org/crafter/api`.

- [ ] **Step 1: Write the failing tests**: `TestLabels` (by tag and by digest; the three label names of the contract come back verbatim; Basic auth is sent), `TestLabelsFromIndex`, `TestLabelsOfAnImageWithoutLabels` (empty, not nil), `TestLabelsRefusesABadConfig` (config of `MaxConfig+1` bytes and a config that is not JSON are `ErrBadImage`; a config that does not match its digest is an error that is not `ErrBadImage`), `TestLabelsNotFound`, `TestValidTag` (`15`, `v1.2-rc_1` valid; ``, `1 5`, `-x`, 129 characters invalid), `TestHostOf`, `TestFakeServesSeveralRepositories`; in `internal/testmods/registry`: `TestProductClientReadsLabels` (an image pushed with a labelled config through the HTTP API is read by `registry.Client.Labels`).
- [ ] **Step 2: Run** `go test ./internal/registry/... ./internal/testmods/registry/` — FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `make check && make docs-build` — PASS.
- [ ] **Step 5: Commit** `git commit -m "chg: read image labels in the registry client"`.

### Task 4: The store: who made a release, build outcomes, no database of 0.1.0

**Files:**
- Create: `internal/store/schema4.sql`, `internal/store/builds.go`, `internal/store/builds_test.go`
- Modify: `internal/store/store.go`, `internal/store/releases.go`, `internal/intake/intake.go` (`Accept` gets `by`), `internal/intake/watcher.go` and `internal/server/releases.go` (their calls: the watcher passes `intake.By`, the route the name of the token)
- Test: `internal/store/store_test.go`, `envstate_test.go`, `releases_test.go`, `internal/cli/server_run_test.go`
- Docs: `docs/server.md` (new subsection "A database of 0.1.0" under "Running the master"), `docs/development.md` (the rule on migrations)

**Interfaces:**
- Produces:

```go
// package store — migration 4 (schema4.sql)
//   ALTER TABLE releases ADD COLUMN made_by TEXT NOT NULL DEFAULT '';
//   ALTER TABLE releases ADD COLUMN by_name TEXT NOT NULL DEFAULT '';
//   build_outcomes(product, build, status, done INTEGER, revision, reported, PRIMARY KEY(product, build))
//   build_reports(product PRIMARY KEY, digest, received, revision, subject, clean INTEGER, complete INTEGER, builds_error, used INTEGER DEFAULT 0)
var ErrOldDatabase = errors.New("the database was made by onedeploy 0.1.0")
const ( MadeByReport = "report"; MadeByRegistry = "registry"; MadeByCreate = "create"; MadeByPush = "push" )
type ReleaseRow struct { /* as today */ MadeBy, By string } // By: the token of create and push, "" for the master's own
func (s *Store) AddRelease(rel *release.Release, doc []byte, madeBy, by string) (row ReleaseRow, added bool, err error)

type BuildOutcome struct { Build, Status string; Done bool; Revision string; Reported time.Time }
type BuildReport struct {
	Digest            string    // sha256 (hex) of the report's bytes
	Received          time.Time
	Revision, Subject string
	Clean, Complete   bool
	BuildsError       string    // not empty: the builder could not read the list of builds
	Used              bool      // a release was made by it
}
// RecordBuildReport stores a report in one transaction. A report whose Digest
// is the stored one changes nothing (changed false). Otherwise: a complete
// report without BuildsError first deletes every outcome of the product; the
// outcomes given are upserted with the report's Revision and Received; the
// report replaces the product's row with used = 0.
func (s *Store) RecordBuildReport(product string, rep BuildReport, outcomes []BuildOutcome) (changed bool, err error)
func (s *Store) BuildOutcomes(product string) ([]BuildOutcome, error) // sorted by build
func (s *Store) LastBuildReport(product string) (*BuildReport, error) // nil, nil when none
func (s *Store) UseBuildReport(product, digest string) error          // used = 1, only while the stored row has this digest
// package intake
func Accept(st *store.Store, cfg *config.Config, product string, doc []byte, by string) (store.ReleaseRow, bool, error) // stores with MadeByPush, by
```

`Open` refuses a database whose `schema_version` is 1, 2 or 3 (every schema 0.1.0 and its development wrote): `database <path>: the database was made by onedeploy 0.1.0 (schema version 3): this version cannot use it and migrates nothing. Stop the master, move the file away and start again: the new database starts empty (tokens, releases, history)`; `errors.Is(err, ErrOldDatabase)`; the file is not touched. A new file gets migrations 1 to 4. `onedeploy server` exits 1 with that message (the existing "cannot start" path); `onedeploy server token …` fails the same way.

- [ ] **Step 1: Write the failing tests**
  - `TestOpenRefusesADatabaseOf010`: for versions 1, 2 and 3 (a file built by executing `schema1`, then `schema2`, `schema3` and setting `schema_version`): `ErrOldDatabase`, the message names the path and `0.1.0`, the file still has that version and no table `build_outcomes`. Delete `TestMigrationFrom1` and `TestMigrationFrom2WithData`; `TestOpenCreatesSchema` expects version 4; the tests of a newer schema use version 5.
  - `TestAddReleaseRecordsWhoMadeIt` (`MadeByCreate`, `alice` come back from `Release` and `Releases`).
  - `TestRecordBuildReport`: a partial report updates only the builds it names; `Complete: true` drops the builds it does not name; a report with `BuildsError` leaves the outcomes and is stored as not clean.
  - `TestSameReportTwiceChangesNothing`: record, `UseBuildReport`, record the same digest again → `changed == false`, `Used` still true, `Received` unchanged.
  - `TestUseBuildReportOnlyTheStoredOne` (another digest changes nothing), `TestBuildOutcomesSorted`, `TestBuildsArePerProduct`.
  - CLI: `TestServerCommandRefusesADatabaseOf010` (exit 1, stderr holds `made by onedeploy 0.1.0`).
- [ ] **Step 2: Run** `go test ./internal/store/ ./internal/cli/ -run 'Refuses|BuildReport|BuildOutcomes|WhoMadeIt|SameReport'` — FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Docs.**
- [ ] **Step 5: Run** `make check && make docs-build` — PASS.
- [ ] **Step 6: Commit** `git commit -m "chg: store who made a release and the outcomes of builds, refuse a database of 0.1.0"`.

### Task 5: Reading the set from the registry

**Files:**
- Create: `internal/intake/set.go`, `internal/intake/reader.go`, `internal/intake/reader_test.go`, `internal/intake/set_test.go`
- No docs: nothing user-visible yet (Task 6 documents what is read).

**Interfaces:**
- Consumes: `registry.New(ref, username, password, caFile) (*registry.Client, error)`, `(*Client).Digest(ctx, tag) (string, error)`, `(*Client).File(ctx, reference, name) ([]byte, error)`, `(*Client).Labels(ctx, reference) (map[string]string, error)`, `registry.ValidTag`, `registry.HostOf`, `registry.CheckRef`, `registry.ErrNotFound`, `registry.ErrBadImage`, `registry.ErrUnauthorized`; `spec.Parse`, `(*spec.File).Followed() []string`; `release.Release`, `release.Description`, `release.Artifact` (Task 2); `intake.ReadPassword(path) (string, error)` (exists); `registrytest.PushLabelled`, `TagAs`, `Untag`, `RefOf` (Task 3).
- Produces:

```go
// package intake
const (
	Tag             = "latest" // exists already
	DescriptionFile = ".onedeploy.yaml"
	LabelVersion    = "org.opencontainers.image.version"
	LabelRevision   = "org.opencontainers.image.revision"
	LabelModified   = "io.onebuilder.modified"
)
const ( SetReady = "ready"; SetWaiting = "waiting"; SetUnusable = "unusable" )
type Image struct { Ref, Version, Revision string; Modified bool } // Version "" when it was not read
type Set struct {
	Product     string
	Description Image
	Images      []Image    // the followed images, sorted by Ref
	Spec        *spec.File // nil unless the description was read and is valid
	State       string     // SetReady: a release can be made of it
	Reason      string     // of SetWaiting and SetUnusable
}
// Key names the set by versions only: "description=<v>" and one line
// "<ref>=<v>" per image; commits and marks do not count.
func (s *Set) Key() string
// KeyOf is the key of the set a release was made of ("description=" for a
// release without description, which equals no set read from a registry).
func KeyOf(rel *release.Release) string
// Release is the document of a ready set: format 1, created in UTC to the
// second, the description, the product file, one artifact per followed image.
func (s *Set) Release(created time.Time, revision, subject string) (*release.Release, error)
type Source struct { Product, Description, Username, PasswordFile, CAFile string }
type Reader struct{ /* clients by ref; what was read, by ref and digest of latest */ }
func NewReader(src Source) *Reader
func (r *Reader) Check() error // makes the description's client (password file, CA file) without calling the registry
// Read looks at the registry once. err is a registry that did not answer
// (transport, 5xx, 401, the password file): then there is no set.
func (r *Reader) Read(ctx context.Context) (*Set, error)
```

What `Read` does:

1. Description `<Description>:latest`: digest, labels, `/.onedeploy.yaml` (read by the digest), then every ref of `Spec.Followed()`: digest of `latest`, labels. One image followed by several services is read once. Services with a `version` and services enabled nowhere are not asked for.
2. Every image, the description included: the tag `<ref>:<version>` must name the manifest `latest` names (`Digest` of both).
3. Everything that can be read is read, so that the versions can be shown; the problems are collected:

| Problem | Kind | Text |
|---|---|---|
| no tag `latest` | waiting | `<ref>:latest does not exist` |
| no tag `<version>` | waiting | `<ref>:<version> does not exist (latest is version <version>)` |
| no version label | unusable | `<ref>:latest has no label org.opencontainers.image.version` |
| the version is not a valid tag | unusable | `<ref>:latest: version "<v>" is not a valid tag` |
| the version tag names another image | unusable | `<ref>:<version> is not the image of <ref>:latest` |
| the labels cannot be read (`ErrBadImage`) | unusable | `<ref>:latest: <the error>` |
| the file is missing or too large (`ErrBadImage`), or the product file is invalid | unusable | `description: <the error, without the prefix ".onedeploy.yaml: ">` |
| the file is of another product | unusable | `description: the file is of product shop, not of crafter` |
| a followed ref is not `host[:port]/path` | unusable | `description: artifact.ref "api": <the error of registry.CheckRef>` |

`State` is unusable when any problem is, else waiting when any is, else ready. `Reason` is the problems of that kind, the description's first, then by ref, joined by `; `, the first three, then ` (and N more)`.

4. `Modified` is true only for the label value `true`. A revision label that is empty, longer than 200 bytes or holds a space or a control character is left out.
5. Credentials and `CAFile` go only to clients of refs whose `registry.HostOf` is the description's; other hosts are read without credentials and with the system's CAs. The password is read once and again after `registry.ErrUnauthorized` (all clients are dropped).
6. What was read for an image is kept while `latest` keeps its digest (labels, the file, an `ErrBadImage`); the two digests are asked at every `Read`.

- [ ] **Step 1: Write the failing tests** (fake registry; refs `…/crafter/deploy-config`, `…/crafter/api`, `…/crafter/web`)
  - `TestReadReadySet`: description version `4`; api `15` with revision and `io.onebuilder.modified=true`; web `32` → `State == SetReady`, `Key() == "description=4\n"+api+"=15\n"+web+"=32"`, `Images[0].Modified`, `Spec != nil`.
  - `TestReadWaitsForTheDescription`, `TestReadWaitsForAnImage` (api is still read), `TestReadWaitsForTheVersionTag` (only `latest` pushed: waiting, `…/api:15 does not exist (latest is version 15)`; after `TagAs(…, "15", digest)` the next `Read` is ready).
  - `TestReadUnusable`: one row per unusable problem of the table, with the exact `Reason`; the invalid product file is a service without `artifact` → `description: service "web": artifact is required: the service is in an environment`.
  - `TestUnusableBeatsWaiting`, `TestReasonListsThreeProblems`.
  - `TestReadSkipsFixedVersionsAndDisabledServices` (`reg.Count("HEAD", "/redis/") == 0`), `TestReadReadsASharedImageOnce`.
  - `TestCredentialsOnlyToTheDescriptionHost` (two fakes; the second receives no `Authorization`).
  - `TestReadAsksAnUnchangedImageOnlyForItsDigests` (second `Read`: no `GET`, two `HEAD` per image).
  - `TestReadFailsWhenTheRegistryFails` (`Fail(500)` → error, nil set), `TestReadRereadsThePasswordAfterA401`.
  - `TestModifiedOnlyWhenTheLabelIsTrue` (`1`, `TRUE`, `yes` → false), `TestRevisionLabelIsBounded`.
  - `TestKeyIgnoresCommitsAndMarks`, `TestKeyOf` (`KeyOf(set.Release(…)) == set.Key()`; a release without description gives another key).
  - `TestSetRelease`: `release.Parse` of `rel.YAML()` succeeds; artifacts by ref with `modified`; `created` in UTC without fractions; revision and subject may be empty; a set that is not ready gives an error.
- [ ] **Step 2: Run** `go test ./internal/intake/ -run 'Read|Key|SetRelease|Credentials|Modified|Revision|Unusable|Reason'` — FAIL.
- [ ] **Step 3: Implement.** Keep `Read` under the complexity limit: one function per image, one for the description, one that turns problems into state and reason.
- [ ] **Step 4: Run** `make check` — PASS.
- [ ] **Step 5: Commit** `git commit -m "chg: read the set of a product from the registry"`.

### Task 6: `release: auto | approve`, the `registry` section, the watcher of the set

Replaces `products.<p>.release.ref` and the intake of the release image in one step: nothing reads `release.yaml` from a registry afterwards.

**Files:**
- Modify: `internal/server/config/config.go`, `internal/intake/watcher.go` (rewritten), `internal/intake/intake.go` (`File`, `NewClient` removed; `ReadPassword` errors say `registry.password_file`), `internal/registry/registrytest/registrytest.go` (`PushRelease` removed), `internal/registry/registry.go` (error texts and comments that name the release image name the description image), `internal/server/server.go`, `internal/server/releases.go` (`checkReleases`), `internal/cli/server.go` (`validate`, the check of the registry files), `internal/cli/cmd_release.go` (help of `release`, `release check`), `internal/api/api.go` (comment of `CheckResult.Ref`), `internal/server/openapi.json`, `examples/server.yaml`, `AGENTS.md` (row `internal/intake`)
- Test: `internal/server/config/config_test.go`, `internal/intake/intake_test.go` (watcher tests rewritten), `internal/server/releases_test.go`, `internal/cli/cli_client_test.go`, `internal/cli/server_run_test.go`, `internal/e2e/e2e_test.go` (`newMasterWith` takes the new lines; `TestE2EReleaseFromRegistry` is deleted, Task 12 brings the registry back end to end)
- Docs: `docs/server.md` (Products), `docs/configuration.md`, `docs/release-document.md` (intro; "How a release reaches the master", "The ping" and "Who can deploy" replaced by "What the master reads in the registry"), `docs/cli.md` (`server validate`, `release`, `release check`), `docs/api.md` (Ping), `docs/development.md` (layout row)

**Interfaces:**
- Consumes: `intake.NewReader(Source) *Reader`, `(*Reader).Read(ctx) (*Set, error)`, `(*Reader).Check() error`, `(*Set).Key() string`, `Set.State`, `Set.Reason` (Task 5); `registrytest.PushLabelled`, `TagAs`, `RefOf`, `Hold`, `Fail` (Task 3).
- Produces:

```go
// package config
const ( ReleaseAuto = "auto"; ReleaseApprove = "approve" )
const (
	DefaultRegistryInterval = 30 * time.Second
	MinRegistryInterval     = 5 * time.Second
	DefaultRegistryWait     = 10 * time.Minute
	MinRegistryWait         = time.Second
)
type Product struct {
	Release      string   // ReleaseAuto or ReleaseApprove (the default)
	Registry     Registry // zero without the section: releases come only by "onedeploy release push"
	Environments map[string]Environment
}
type Registry struct {
	Description            string        // host[:port]/path of the description image; "" without the section
	Interval, Wait         time.Duration
	Username, PasswordFile string
	CAFile                 string
}
// package intake
type Look struct {
	Set   *Set      // what the last successful look read; nil before the first
	At    time.Time // when that look ended
	Since time.Time // when the first of the consecutive looks that read a set of this Key ended
	Err   string    // why the newest look failed; "" when Set is of the newest look
}
func SourceOf(product string, r config.Registry) Source
func NewWatcher(st *store.Store, cfg *config.Config, log *slog.Logger) *Watcher
func (w *Watcher) Run(ctx context.Context)          // one loop per product with a registry section
func (w *Watcher) Check(product string)             // the ping; never blocks
const AskTimeout = 15 * time.Second
// Look looks now and answers what the watcher then remembers; ok is false
// for a product without a registry section. It waits for a look that runs,
// and answers the last look without another when that ended under 2 s ago.
// It waits at most AskTimeout: then it answers what is remembered, with Err
// "the registry did not answer within 15s" in the answer only.
func (w *Watcher) Look(ctx context.Context, product string) (Look, bool)
func (w *Watcher) Remembered(product string) (Look, bool)
func (w *Watcher) Now() time.Time // the watcher's clock: looks, reports and decisions share it
// unexported fields the tests of the package set: now func() time.Time, maxDelay, pingFloor, askTimeout
```

`server.yaml`, the example of the spec:

```yaml
products:
  crafter:
    release: auto             # auto | approve; default approve
    registry:
      description: registry.example.internal/crafter/deploy-config
      interval: 30s           # at least 5s
      wait: 10m               # at least 1s
      username: crafter-pull
      password_file: /etc/onedeploy/crafter-registry.password
      ca_file: ""
    environments: { testing: { deploy: auto }, production: { deploy: approve, after: testing } }
```

Config errors, each prefixed `product "crafter": `: `release "sometimes": must be auto or approve`; a mapping under `release` → `release must be auto or approve; the registry is described by the registry section`; `release: auto needs the registry section: without it releases come only by "onedeploy release push"`; `registry.description is required`; `registry.description <the error of registry.CheckRef>`; `registry.interval "1s": must be at least 5s`; `registry.wait "0s": must be at least 1s`; `registry.username and registry.password_file go together: give both or neither`; `registry.ca_file is only for https; <ref> is on a loopback host, reached by http`. The warning of a readable password file says `registry.password_file`.

The watcher: per product a `Reader`; the first look after a random delay of at most 1 s, then every `Interval` (default when 0) and on `Check`, the ping floor of 2 s as today, each look within `CheckTimeout` (2 min), looks of one product never at the same time. A look that fails keeps `Set`, `At` and `Since` and sets `Err`; it is logged at warn once per distinct text (`reading the registry failed`, with `product`, `description`, `error`), and `the registry answers again` at info. A look that succeeds is logged at info when key, state or reason differ from the look before (`the registry was read`, with `product`, `state`, `reason`). This task makes no release: `release: auto` is read and checked here and acts from Task 11; the pages written in this task say only that the key exists and what its values are called.

Server and CLI: `POST …/releases/check` answers 409 `product crafter has no registry section: releases come only by "onedeploy release push"` or 202 with `Ref` = `registry.description`. `onedeploy server validate` prints per product `    release: approve` and, with the section, `    registry: <description>:latest every 30s, wait 10m0s`; the password and CA files of every registry section are checked at `validate` and at start (`Reader.Check`), the registry is not called.

- [ ] **Step 1: Write the failing tests**
  - config: `TestExampleServerConfig` (crafter: `ReleaseAuto`, the description above, 30 s, 10 min), `TestReleaseModeDefaultsToApprove`, `TestRegistryDefaults`, `TestRegistrySectionErrors` (one row per error above, exact text), the page test of the keys passes.
  - watcher: `TestWatcherRemembersTheSet`, `TestWatcherSinceMovesOnlyWhenTheSetChanges` (three equal looks keep `Since`; a new api version moves it; a failed look keeps `Set`, `At`, `Since`, sets `Err`), `TestWatcherSurvivesErrors` (one warn per distinct error, one info when it answers), `TestPingChecksNow` (interval 1 h), `TestPingFloor`, `TestLookReusesAFreshLook` (two `Look` calls within the floor: one read of the registry), `TestLookGivesUpAfterTheAskTimeout` (`registrytest.Hold`, `askTimeout` 50 ms: `Look` returns within a second with the set of the earlier look and the `did not answer` text; after `release()` the watcher works on), `TestLookWithoutARegistrySection` (`ok == false`).
  - server: `TestCheckReleases` (409 text; 202 with `Ref`); cli: `TestServerValidatePrintsTheRegistry`, `TestCLIReleaseCheck`, `TestServerCommandRefusesAMissingPasswordFile` (exit 2).
- [ ] **Step 2: Run** `go test ./internal/server/config/ ./internal/intake/ ./internal/server/ ./internal/cli/` — FAIL.
- [ ] **Step 3: Implement**; delete the old watcher's code and tests, `registrytest.PushRelease` and `TestE2EReleaseFromRegistry`.
- [ ] **Step 4: Docs.** `docs/release-document.md` gets "What the master reads in the registry": the two kinds of image, the label table (verbatim names), the version-tag rule, the set, when two sets are equal, the states ready / nothing new / waiting / unusable with the problem texts of Task 5, the bounds of reading (kept from the old text), credentials only to the description's host. `docs/server.md` and `docs/configuration.md` describe every key and error above.
- [ ] **Step 5: Run** `make check && make docs-build` — PASS.
- [ ] **Step 6: Commit** `git commit -m "chg: replace release.ref by the registry section and the watcher of the set"`.

### Task 7: `release push` refuses without storing; `release show` says how a release was made

**Files:**
- Modify: `internal/intake/intake.go`, `internal/store/releases.go` (`AddRejectedRelease`, `ReleaseRejected`, `ReleaseRow.Status`, `ReleaseRow.Reason` removed; the columns stay and are written `accepted`, ``), `internal/planner/target.go`, `internal/server/releases.go`, `states.go`, `notifications.go`, `errors.go`, `internal/api/api.go`, `internal/notify/text.go` (+ `testdata/release-rejected.txt` deleted), `internal/server/config/config.go` (`NotifyKinds`), `internal/cli/cmd_release.go`, `internal/server/openapi.json`
- Test: the tests beside each
- Docs: `docs/history.md` (Releases), `docs/notifications.md`, `docs/configuration.md` (`notify.on`), `docs/cli.md` (`release push`, `release show`, `releases`), `docs/api.md` (push, errors), `docs/release-document.md` ("onedeploy release push")

**Interfaces:**
- Consumes: `store.AddRelease(rel, doc, madeBy, by)`, `store.MadeByPush`, `ReleaseRow.MadeBy`, `ReleaseRow.By` (Task 4); `state.CommitText` (Task 1); `release.Parse` (Task 2).
- Produces:

```go
// package intake
type UnusableError struct{ Reason string } // a document that cannot be a release; nothing is stored
func (e *UnusableError) Error() string
func Accept(st *store.Store, cfg *config.Config, product string, doc []byte, by string) (store.ReleaseRow, bool, error)
// package api
type ReleaseImage struct {
	Ref      string `json:"ref"`
	Version  string `json:"version"`
	Revision string `json:"revision,omitempty"`
	Modified bool   `json:"modified,omitempty"`
}
type Release struct { // Status and Reason are gone
	Product string; Number int; Revision, Digest, Subject string; Created, Received time.Time
	MadeBy      string         `json:"made_by"`               // report | registry | create | push
	By          string         `json:"by,omitempty"`          // the token of create and push
	Description *ReleaseImage  `json:"description,omitempty"` // with the document only
	Artifacts   []ReleaseImage `json:"artifacts,omitempty"`   // with the document only, sorted by ref
	Document    string         `json:"document,omitempty"`
}
// api.Error.Number is removed.
```

A pushed document that cannot be used (it does not parse, it is of another product) is answered 422 with the reason as `error`, gets no number and is not stored; the audit entry of the call is not ok and carries the reason. The notification `release-rejected` is removed with everything that served it (`notify.ReleaseRejected`, `KindReleaseRejected`, `Server.releaseRejected`, `commitOf`, the planner's and the state route's "was rejected" answers); `config.NotifyKinds` is `plan-ready`, `plan-failed`, `apply-succeeded`, `apply-failed`, `agent-offline`, `agent-online`, and `notify.on: [release-rejected]` gets the existing unknown-kind error.

`onedeploy release push`: `release of crafter refused: <reason>`, exit 1. `onedeploy release show crafter 9`:

```text
release 9 of crafter  made by automation from the report of a1b2c3d
  commit       a1b2c3d4e5f60718293a4b5c6d7e8f9012345678
  subject      fix login redirect
  created      2026-12-05 10:22:07
  received     2026-12-05 10:22:07
  digest       5b0c…
  description  registry.example.internal/crafter/deploy-config  4 (77aa001)
  artifact     registry.example.internal/crafter/api            15 (a1b2c3d, modified tree)
  artifact     registry.example.internal/crafter/web            32 (a1b2c3d)
```

The head by `made_by`: `report` → `made by automation from the report of <7 characters>` (`from a report` without a commit); `registry` → `made by automation from the versions in the registry`; `create` → `made by <by> with "onedeploy release create"`; `push` → `made by <by> with "onedeploy release push"`. `onedeploy releases` has the columns `NUMBER  MADE  COMMIT  CREATED  SUBJECT`, MADE being the `made_by` word.

- [ ] **Step 1: Write the failing tests**: intake `TestAcceptRefusesWithoutStoring` (`*UnusableError`; `Releases` is empty; the next usable document is release 1); server `TestPushReleaseRefused` (422, the reason, no release listed, an audit entry `release.push` not ok with the reason), `TestPushRecordsWhoMadeIt`, `TestReleaseAnswerListsTheArtifacts`; cli `TestCLIReleaseShow` (the four heads, the `modified tree` line), `TestCLIReleasePushRefused`, `TestCLIReleasesList`; config `TestNotifyOnRefusesReleaseRejected`; notify `TestKindsAreTheConfigs`.
- [ ] **Step 2: Run** `go test ./internal/intake/ ./internal/server/... ./internal/cli/ ./internal/notify/ ./internal/planner/` — FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Docs.**
- [ ] **Step 5: Run** `make check && make docs-build` — PASS.
- [ ] **Step 6: Commit** `git commit -m "chg: refuse an unusable pushed release without storing it and show how a release was made"`.

### Task 8: The decision on a set and the API of the next release

**Files:**
- Create: `internal/intake/decide.go`, `internal/intake/decide_test.go`, `internal/server/next.go`, `internal/server/next_test.go`
- Modify: `internal/intake/watcher.go` (`Judge`, `Create`, `OnRelease`), `internal/server/server.go` (routes, wiring), `internal/api/api.go`, `internal/server/openapi.json`
- Docs: `docs/api.md` (flow "The next release", the routes table, the reasons of errors)

**Interfaces:**
- Consumes: `Look`, `(*Watcher).Look`, `Remembered` (Task 6); `Set`, `(*Set).Key`, `KeyOf`, `(*Set).Release` (Task 5); `store.BuildOutcomes`, `LastBuildReport`, `UseBuildReport`, `AddRelease`, `LatestRelease`, `MadeByCreate`, `BuildOutcome`, `BuildReport` (Task 4); `(*release.Release).YAML` (Task 2); `api.ReleaseImage` (Task 7); `Server.releaseAccepted(product string, number int)` (exists: it triggers automation).
- Produces:

```go
// package intake
const ( StateReady = "ready"; StateNothingNew = "nothing-new"; StateWaiting = "waiting"; StateUnusable = "unusable"; StateUnread = "unread" )
const ( RuleReport = "report"; RuleRegistry = "registry" ) // why automation may release a ready set
const ( HeldBuild = "build"; HeldReport = "report" )       // why it may not
type Input struct {
	Set        *Set
	Last       *release.Release // the last release; nil when none
	Outcomes   []store.BuildOutcome
	Report     *store.BuildReport
	Since, Now time.Time
	Wait       time.Duration
}
type Decision struct {
	State  string             // the set against the last release
	Reason string             // StateWaiting, StateUnusable: Set.Reason
	Rule   string             // StateReady: RuleReport or RuleRegistry; "" when held
	Held   string             // StateReady without a rule: HeldBuild or HeldReport
	Text   string             // StateReady: what the rule or the hold says
	Report *store.BuildReport // RuleReport: the report whose commit the release carries
}
func Decide(in Input) Decision
func (d Decision) Line() string
var ( ErrNoRegistry, ErrNotRead, ErrSetChanged, ErrNothingNew, ErrCannotBeMade error )
// Judge decides on the remembered look with what the store holds now, at
// Now(), with the product's registry.wait (the default when it is 0).
func (w *Watcher) Judge(product string) (Look, Decision, error)
// Create makes a release of the remembered set for a person, in any mode.
// key, when not empty, must be the Key of that set.
func (w *Watcher) Create(product, key, by string) (store.ReleaseRow, Decision, error)
func (w *Watcher) OnRelease(f func(product string, row store.ReleaseRow))
// package api
type NextImage struct {
	Ref         string        `json:"ref"`
	Description bool          `json:"description,omitempty"`
	Release     *ReleaseImage `json:"release,omitempty"`  // in the last release
	Registry    *ReleaseImage `json:"registry,omitempty"` // in the registry
	New         bool          `json:"new"`
}
type NextRelease struct {
	Product       string      `json:"product"`
	Mode          string      `json:"mode"`           // auto | approve
	State         string      `json:"state"`          // ready | nothing-new | waiting | unusable | unread
	Held          string      `json:"held,omitempty"` // build | report
	Line          string      `json:"line"`
	Key           string      `json:"key,omitempty"`
	Last          int         `json:"last"`           // the number of the last release; 0 when none
	Looked        *time.Time  `json:"looked,omitempty"`
	RegistryError string      `json:"registry_error,omitempty"`
	New           bool        `json:"new"`            // a version in the registry differs from the last release's
	Images        []NextImage `json:"images"`         // the followed images by ref, then the description
}
type CreateRequest struct{ Key string `json:"key,omitempty"` }
type CreatedRelease struct{ Number int `json:"number"`; Bypassed string `json:"bypassed,omitempty"` }
const ( ReasonNothingNew = "nothing_new"; ReasonSetChanged = "set_changed"; ReasonNoRegistry = "no_registry" )
```

`Decide`, in this order:

```text
Set == nil                                   → StateUnread
Set.State is waiting or unusable             → that state, Reason = Set.Reason
Last != nil and Set.Key() == KeyOf(Last)     → StateNothingNew
otherwise StateReady, and:
  1. Report is clean, not used, and Now - Report.Received < Wait
       → Rule = RuleReport, Report = it, Text = "every build of a1b2c3d is done"
         (a report without a commit: "every build of the last report is done")
  2. an outcome is not done, or Report.BuildsError is not empty
       → Held = HeldBuild, Text = "web failed at a1b2c3d (reported 10:12 UTC)" per build, by build name,
         joined by "; ", the first three, then " (and N more)";
         for BuildsError: "the builds of a1b2c3d could not be read (reported 10:12 UTC)"
  3. Now - Since >= Wait
       → Rule = RuleRegistry, Text = "no report named these versions within 10m0s, and no build is recorded as not done"
  4. otherwise
       → Held = HeldReport, Text = "the report of the build until 10:22 UTC"   (Since + Wait)
```

Rule 1 comes before rule 2 on purpose: a clean report that names only `api` releases although `web` is recorded as failed (the emergency path of the spec). Rule 2 has no time limit. `Line()`: `ready: <Text>`; held by a build `waiting: <Text>`; held for a report `waiting for <Text>`; `waiting: <Reason>`; `cannot be made: <Reason>`; `nothing new`; `the registry has not been read yet`. Times are UTC, `15:04 UTC`; commits are their first 7 characters.

`Create`, under the lock that serialises the looks of the product: `Judge`; unread → `ErrNotRead`; a key that is not the set's → `ErrSetChanged`; nothing new → `ErrNothingNew`; waiting or unusable → `ErrCannotBeMade`; ready → the document of `Set.Release(now, revision, subject)` with the commit and subject of `Decision.Report` when the rule is `RuleReport`, else none; `AddRelease(…, MadeByCreate, by)`; `UseBuildReport` for that report; the `OnRelease` function. No refusal spends a number.

Routes (user tokens only):

- `GET /api/v1/products/{product}/releases/next` — not audited. Looks now (`Watcher.Look`, under the request's context); with `?remembered=true` it asks the registry nothing. Answers `NextRelease` from `Judge`: `Images` pair every image of the set with the same ref of the last release (`New` when the versions differ or the last release lacks it), the description last; `Looked` = `Look.At`, `RegistryError` = `Look.Err`. No registry section: 409, reason `no_registry`, `product crafter has no registry section: releases come only by "onedeploy release push"`.
- `POST /api/v1/products/{product}/releases/next` — audit action `release.create`; body empty, `{}` or `CreateRequest`. 201 `CreatedRelease` (`Bypassed` = `Decision.Text` when the set was held), audit detail `release 9 made from the registry` plus `, around: <Text>`; the server then calls `releaseAccepted`. 409 `nothing_new`: `nothing new: the registry holds what release 8 of crafter has`. 409 `set_changed`: `the registry changed since it was shown: run "onedeploy release next crafter" again`. 422: `Decision.Line()`. 503: `the registry of crafter has not been read yet` plus `: <Look.Err>`. 409 `no_registry` as above.

- [ ] **Step 1: Write the failing tests**
  - `TestDecide`, a table asserting `State`, `Rule`, `Held` and the exact `Line()`: unread; waiting; unusable; nothing new; a clean report in force → `ready: every build of a1b2c3d is done`; no report, `Since + Wait` ahead → `waiting for the report of the build until 10:22 UTC`; the same, past → `ready: no report named these versions within 10m0s, and no build is recorded as not done`; `web` failed, no report in force, `Now` a hundred hours later → still `waiting: web failed at a1b2c3d (reported 10:12 UTC)`; `web` failed and a clean report naming only `api` in force → `RuleReport`; a used clean report, a clean report older than `Wait`, a report that is not clean → not in force; `BuildsError`; a last release without description (pushed by hand) → ready; an unknown status stored with `Done == false` holds.
  - watcher: `TestCreateMakesTheRelease` (number 1, `MadeByCreate`, `alice`, the stored document parses and has the artifacts by ref; with a clean report in force it carries the report's commit and the report is used afterwards; without one it has no commit), `TestCreateRefusals` (every sentinel; the store has no release after any), `TestCreateWithAnOldKey`, `TestCreateTwiceMakesOneRelease` (two goroutines: one row, the other `ErrNothingNew`).
  - server: `TestNextRelease` (images, `new`, `line`, `key`), `TestNextRememberedAsksNoRegistry` (the fake's request count does not change), `TestNextShowsTheLastLookWhenTheRegistryFails` (`Fail(500)`: 200, `registry_error` set, `looked` of the earlier look, the images of that look), `TestCreateRelease` (201; again 409 `nothing_new`; 422 for a waiting set; 409 `set_changed`; 409 `no_registry`; 503 before the first look), `TestCreateTriggersAutomation`, `TestPublisherMayNotAskForTheNextRelease` (403 on both routes), the OpenAPI and API-page tests pass.
- [ ] **Step 2: Run** `go test ./internal/intake/ ./internal/server/ -run 'Decide|Create|Next'` — FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Docs.**
- [ ] **Step 5: Run** `make check && make docs-build` — PASS.
- [ ] **Step 6: Commit** `git commit -m "chg: add the decision on a set and the api of the next release"`.

### Task 9: `release next`, `release create`, the hint of `status` and `plan`

**Files:**
- Create: `internal/cli/cmd_release_next.go`, `internal/cli/cli_release_next_test.go`
- Modify: `internal/cli/cmd_release.go` (subcommands, help of the group), `internal/cli/cmd_status.go`, `internal/cli/cmd_plan.go`
- Docs: `docs/cli.md` (`### onedeploy release next`, `### onedeploy release create`, the hint under `status` and `plan`), `docs/release-document.md` (section "Making a release by hand"), `docs/plan-and-apply.md` (one sentence on the hint)

**Interfaces:**
- Consumes: `GET` and `POST /api/v1/products/{product}/releases/next`, `api.NextRelease`, `api.NextImage`, `api.ReleaseImage`, `api.CreateRequest`, `api.CreatedRelease`, the error reasons (Task 8); `state.CommitText` (Task 1); the CLI's `session.do`, `newTable`, `outf`, `safe`, `isTerminal`, `usageErrorf`, `exitError`, `timeText`. `internal/client` is a generic HTTP client and needs no change.
- Produces: the commands and `func (a *app) hintNewVersions(s *session, product string)`.

`onedeploy release next <product> [-o text|json]`:

```console
$ onedeploy release next crafter
               RELEASE 8      IN REGISTRY
api            14  9f8e7d6    15  a1b2c3d, modified tree   new
web            31  9f8e7d6    32  a1b2c3d                  new
deploy-config  4   77aa001    4   77aa001

ready: every build of a1b2c3d is done
create it:  onedeploy release create crafter
```

A row is named by the last path element of its ref; rows that would share a name show the whole ref. A cell is the version and `state.CommitText`, `-` when the image is absent on that side; the first header is `NO RELEASE` when `last` is 0; the description is the last row. After an empty line: with `registry_error`, `registry: <error>; this is the look of <timeText(looked)> UTC`; then `line`; then, for state `ready`, `create it:  onedeploy release create <product>` (`create it anyway:  …` when `held` is set). Exit 0 whenever the call succeeded.

`onedeploy release create <product> [--yes]`: asks for the next release (the master looks), prints the table and the line as above without the `create it` line. A state other than `ready`: exit 1, `no release made: <line>`. A held set prints `automation would not make this release: <line>` first. Without `--yes` the input must be a terminal (else exit 2, `refusing to make a release without --yes: the input is not a terminal`) and the command asks on stderr `Make a release of crafter from these versions? [y/N]`; anything but `y`/`yes` is exit 1. Then `POST` with the `key` it showed: `release 9 of crafter made`; a 409 or 422 prints the master's message, exit 1.

The hint: after their text output (never with `-o json`), `status` (once per product shown) and `plan` (for its product, also after "nothing to change") call `GET …/releases/next?remembered=true` and, when the answer has `new: true`, print on stderr `crafter: the registry holds versions newer than release 8: onedeploy release next crafter` (no release yet: `crafter: the registry holds versions and no release is made yet: onedeploy release next crafter`). Any failure of that call, a product without a registry section included, prints nothing and changes no exit code.

- [ ] **Step 1: Write the failing tests** (a CLI test environment whose product has a `registry` section on a `registrytest` fake): `TestCLIReleaseNext` (the exact lines above), `TestCLIReleaseNextStates` (`nothing new`; `waiting: …:latest does not exist`; `cannot be made: description: …`; held → `create it anyway:`), `TestCLIReleaseNextSameNames`, `TestCLIReleaseNextNoReleaseYet`, `TestCLIReleaseNextWhenTheRegistryFails` (the `registry:` line with the time of the look, exit 0), `TestCLIReleaseNextJSON`, `TestCLIReleaseCreate` (`--yes` → `release 1 of crafter made`, `releases` lists it with MADE `create`), `TestCLIReleaseCreateNeedsATerminal` (exit 2, no release), `TestCLIReleaseCreateRefused` (nothing new → exit 1, `no release made: nothing new`), `TestCLIReleaseCreateSaysWhatItGoesAround`, `TestCLIStatusHint` (on stderr; absent with `-o json`, when nothing is new, without a registry section), `TestCLIPlanHint`, `TestHintAsksNoRegistry`, `TestEveryCommandHasExample` and the CLI page test pass.
- [ ] **Step 2: Run** `go test ./internal/cli/ -run 'ReleaseNext|ReleaseCreate|Hint'` — FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Docs.**
- [ ] **Step 5: Run** `make check && make docs-build` — PASS.
- [ ] **Step 6: Commit** `git commit -m "chg: add release next, release create and the hint of new versions"`.

### Task 10: The builder's report; the publisher token reports and nothing else

**Files:**
- Create: `internal/intake/report.go`, `internal/intake/report_test.go`, `internal/server/builds.go`, `internal/server/builds_test.go`
- Modify: `internal/server/server.go` (route table), `internal/server/auth.go`, `internal/api/api.go`, `internal/server/openapi.json`, `internal/cli/server_token.go`, `internal/cli/cmd_release.go` (help: who may push and check)
- Docs: `docs/release-document.md` (section "The builder's report"), `docs/api.md` (flow, tokens, routes), `docs/server.md` (Tokens: what a publisher token may do), `docs/cli.md` (`server token create`, `release push`, `release check`)

**Interfaces:**
- Consumes: `store.RecordBuildReport(product, BuildReport, []BuildOutcome) (bool, error)`, `store.BuildReport`, `store.BuildOutcome` (Task 4); `(*Watcher).Check(product)`, `(*Watcher).Now() time.Time` (Task 6); `Decision.Line()` through `GET …/releases/next` (Task 8).
- Produces:

```go
// package intake
const ReportFormat = 1
const ( MaxReportBuilds = 500; MaxBuildName = 200 )
type ReportBuild struct{ Build, Status string }
type Report struct {
	Digest            string // sha256 (hex) of the bytes received
	Revision, Subject string
	Complete          bool
	BuildsError       string
	Builds            []ReportBuild // by build, each once
}
func ParseReport(data []byte) (*Report, error)
func Done(status string) bool // true for "built" and "skipped" only
func (r *Report) Clean() bool // no BuildsError and every build Done
// package api
type BuildReportResult struct { Clean bool `json:"clean"`; NotDone []string `json:"not_done"` }
```

`ParseReport`: a JSON object; unknown keys are ignored at every level; `format` other than 1 → `unsupported report format 2`; a build needs a `build` name of 1 to 200 bytes without control characters (`build 3: the name is missing`), its `status` is a string (absent: empty, so not done); the same build twice: the last entry counts; more than 500 builds is an error; `builds_error` with any value but null, `false` or `""` means the builds could not be read (`BuildsError` is the string, else `the builds could not be read`); `revision` longer than 200 bytes is an error; `subject` is cut to 300 characters and its control characters become spaces. `failed`, `gave_up`, `blocked` and every status the master does not know are not done.

`POST /api/v1/products/{product}/builds/report`: tokens user and publisher, audit action `build.report`. The body is read as it is (not with the strict decoder). 400 with the parser's message; 404 for an unknown product; else `RecordBuildReport` (Received = `Watcher.Now()`, to the second, `Clean` = `Report.Clean()`, one outcome per build with `Done(status)`), then `Watcher.Check(product)` when the report changed something, and 202 `BuildReportResult` (`NotDone`: `web failed`, …). Audit detail: `report of a1b2c3d: 3 builds, clean`, `report of a1b2c3d: 3 builds, not done: web failed`, or `the same report again`. A product without a registry section takes reports too.

The routes `POST …/releases` and `POST …/releases/check` take user tokens only. A publisher token on another product: 403 `the publisher token of crafter may report the builds of crafter only, not of shop`.

- [ ] **Step 1: Write the failing tests**
  - `TestParseReport`: the example of the spec, byte for byte, gives revision `a1b2c3d4e5f60718293a4b5c6d7e8f9012345678`, subject `fix login redirect`, complete, `api built`, `web failed`, `deploy-config skipped`, not clean.
  - `TestParseReportIgnoresUnknownKeys` (the builder's full example: `config`, `source`, `module`, `ref`, `attempt`, `attempts`, `reason`), `TestDone` (`built`, `skipped` true; `failed`, `gave_up`, `blocked`, ``, `published` false), `TestParseReportBuildsError` (a string, `true`, an object → not clean; null, `false`, `""` → clean), `TestParseReportRefuses` (not JSON, an array, format 2, no format, a build without a name, 501 builds, a control character in a name), `TestParseReportLastEntryWins`, `TestEmptyReportIsClean`.
  - server: `TestBuildReport` (202 with the publisher token; the outcomes are stored; a complete report replaces them, a partial one updates), `TestBuildReportMakesTheMasterLook` (interval 1 h: the fake registry is asked within a second), `TestSameReportTwiceChangesNothing` (after `UseBuildReport` the same bytes again leave it used and ask the registry nothing), `TestBuildReportErrors` (400, 404), `TestBuildReportAudited`, `TestPublisherTokenReportsOnly` (push, check, the next release: 403; another product's report: the message above), `TestNextSaysWhichBuildIsNotDone` (`line` == `waiting: web failed at a1b2c3d (reported … UTC)`).
- [ ] **Step 2: Run** `go test ./internal/intake/ ./internal/server/ -run 'Report|Done|Publisher|NotDone'` — FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Docs.** "The builder's report": the request, the keys the master reads, done and not done, what is stored and for how long, that versions come from the registry and the report only says how a run ended, the answer, the token.
- [ ] **Step 5: Run** `make check && make docs-build` — PASS.
- [ ] **Step 6: Commit** `git commit -m "chg: take the builder's report and narrow the publisher token to it"`.

### Task 11: Releases made automatically; `RELEASE FAILED`

**Files:**
- Modify: `internal/intake/watcher.go`, `internal/notify/text.go` (+ `internal/notify/testdata/release-failed.txt`), `internal/server/config/config.go` (`NotifyKinds`), `internal/server/server.go`, `internal/server/notifications.go`
- Test: `internal/intake/auto_test.go` (new), `internal/notify/notify_test.go`, `internal/server/notifications_test.go`, `internal/server/automation_test.go`
- Docs: `docs/release-document.md` (section "When a release is made"), `docs/automation.md`, `docs/notifications.md` (`### release-failed`), `docs/configuration.md` (`notify.on`, `release`, `registry.wait`), `docs/server.md`

**Interfaces:**
- Consumes: `Decide`, `Decision`, `(*Watcher).Judge`, `OnRelease`, the lock `Create` uses (Task 8); `store.AddRelease`, `UseBuildReport`, `MadeByReport`, `MadeByRegistry`, `store.Audit(api.AuditEntry)` (exists); `intake.By` = `"registry"`, the reserved audit name (exists); `config.ReleaseAuto`; `state.CommitText`.
- Produces:

```go
// package intake
func (w *Watcher) OnUnusable(f func(product string, set *Set))
// package notify
const KindReleaseFailed = "release-failed"
type Image struct { Ref, Version, Revision string; Modified bool }
func ReleaseFailed(product, reason string, description Image, images []Image) Message
```

After every successful look of a product with `release: auto`, under the product's lock:

- the decision is ready with a rule → the release is made: commit and subject of the report for `RuleReport`, none for `RuleRegistry`; `AddRelease(…, MadeByReport | MadeByRegistry, "")`; `UseBuildReport` for `RuleReport`; an audit entry under the token name `registry`, action `release.create`, detail `release 9 made from the report of a1b2c3d` or `release 9 made from the versions in the registry`; the log line `release made` (info); the `OnRelease` function. A store that fails is logged and the next look tries again.
- the decision is unusable → once per `Set.Key()` and `Reason` (remembered in memory only: after a restart it may be told once more): the log line `a release cannot be made` (warn) and the `OnUnusable` function. No number is spent.
- anything else → nothing. A product with `release: approve` gets neither a release nor a notification from a look.

The notification (level error; the kind takes the place `release-rejected` had in `config.NotifyKinds` and `notify.Kinds`):

```text
RELEASE FAILED crafter
error

reason: description: service "web": artifact is required: the service is in an environment
description: registry.example.internal/crafter/deploy-config 5 (77aa001)
registry.example.internal/crafter/api: 15 (a1b2c3d, modified tree)
registry.example.internal/crafter/web: not read
look: onedeploy release next crafter
```

`look:` is a footer line; an image without a version is `not read`; at most 30 image lines.

- [ ] **Step 1: Write the failing tests** (the watcher's clock is its `now` field; `Wait` and `Interval` are set on `config.Registry` directly)
  - `TestAutoReleasesOnACleanReport`: release 1, `MadeByReport`, the report's commit and subject, the report used; another look makes nothing.
  - `TestAutoWaitsForAnUnreportedVersion`: nothing before `Wait`; then a release `MadeByRegistry` without a commit.
  - `TestAutoNeverReleasesWhileABuildIsNotDone`: `web` failed; the clock a hundred `Wait`s on, ten looks: no release. Then a clean report naming only `api`: a release. Then a new `api` version without a report, the clock far on: no release.
  - `TestCleanReportCoversALateTag` (report first, the tag two looks later, within `Wait`), `TestCleanReportExpires`, `TestCleanReportIsUsedOnce` (a second new version within `Wait` waits for rule 3), `TestNotCleanReportCancelsTheCleanOne`.
  - `TestCleanReportInForceReleasesWhatAppearsWithinWait`: a clean report that found nothing new, then a new `api` version within `Wait` → released by it (the spec's rule, pinned).
  - `TestReportInForceSurvivesARestart` (a new `Watcher` on the same store releases at its first look, `MadeByReport`).
  - `TestApproveNeverReleases` (the same inputs; `Judge` says ready).
  - `TestUnusableSetIsToldOnce` (five looks: one call; another unusable set: one more; `release: approve`: none; the store has no release), `TestNoFailureNoticeWhileTheVersionTagIsMissing` (waiting: no call; the tag appears: a release).
  - `TestAutoReleasesTheRegistrySetAfterAPush`: a release pushed by hand differs from the set; nothing is recorded as not done and the set is older than `Wait` → the next look makes a release of the registry's set; with `web` recorded as failed it makes none.
  - `TestAutoAndCreateMakeOneRelease`, `TestAutoReleaseIsAudited`.
  - notify: the golden above, `TestKindsAreTheConfigs`, the text survives `TestTextsAreSafe`; server: `TestReleaseFailedIsNotified` (one message titled `RELEASE FAILED crafter`), `TestAutoReleaseTriggersAutomation` (testing gets its plan with no command).
- [ ] **Step 2: Run** `go test ./internal/intake/ ./internal/notify/ ./internal/server/ -run 'Auto|CleanReport|Approve|Unusable|ReleaseFailed|NoFailureNotice|ReportInForce|Kinds'` — FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Docs.** "When a release is made" states the rules as the spec does: the clean report, in force for `wait` from its arrival and used once; versions nobody reported after `wait` without a change; never by itself while a build is recorded as not done and no clean report is in force, also after a release made around it; `approve`; no number for an unusable set. It says plainly that whatever becomes ready while a clean report is in force is released by it, so `wait` should be shorter than the time between two runs of the builder. The section "onedeploy release push" says that in a product with `release: auto` a document pushed by hand is followed, at the next look, by a release of what the registry holds (the set is compared with the last release, whoever made it), unless a build is recorded as not done.
- [ ] **Step 5: Run** `make check && make docs-build` — PASS.
- [ ] **Step 6: Commit** `git commit -m "chg: make releases automatically and notify a set that cannot be released"`.

### Task 12: Releases from the registry, end to end

**Files:**
- Modify: `internal/e2e/e2e_test.go`, `internal/e2e/doc.go`
- Docs: `docs/development.md` ("The test of master and agents")

**Interfaces:**
- Consumes: the commands `release next`, `release create [--yes]`, `release show`, `releases`, `release check`, `release push`, `status`, `plan`, `history`; `POST /api/v1/products/shop/builds/report` with the publisher token (plain `net/http`: the CLI has no command for it); `registrytest.New`, `PushLabelled(repo, tag, labels, files...) string`, `TagAs(repo, tag, digest)`, `RefOf(repo)`; the labels `org.opencontainers.image.version`, `org.opencontainers.image.revision`, `io.onebuilder.modified`; the file `.onedeploy.yaml`; `server.yaml` keys `release`, `registry.description`, `registry.interval`, `registry.wait`.

- [ ] **Step 1: Write the tests** (helpers: `publish(repo, version, commit string, modified bool)` pushes a labelled image as `<version>` and `latest`; `describe(version, productFile)` does it for `shop/deploy-config`; `report(json)` posts and expects 202)
  - `TestE2EReleasesFromRegistry` — `release: auto`, `registry: { description: <fake>/shop/deploy-config, interval: 1h, wait: 2s }`, `testing` auto, `production` approve after testing:
    1. description 1, web 1, worker 1 and a clean complete report → release 1 with no command; `release show shop 1` starts `release 1 of shop  made by automation from the report of`; testing is synced, production has a ready plan.
    2. web 2 with `io.onebuilder.modified=true` and a clean report naming only `web` (`"complete": false`) → release 2; the plan of production, `status shop testing` and `history shop testing` show `2 (<7 characters>, modified tree)`.
    3. worker 2 with no report, then `release check`: no release at once (the report of step 2 is used), `release next shop` prints `waiting for the report of the build until`; once `wait` has passed the test pings again and release 3 appears, `release show` says `made by automation from the versions in the registry`.
    4. a report with `worker` `failed`, then web 3 and `release check`: after three times `wait` and two more pings there is no release 4; `release next shop` prints `waiting: worker failed at`; `status shop` prints the hint on stderr; `release create shop --yes` prints `automation would not make this release:` and `release 4 of shop made`.
    5. a description whose product file has a service without `artifact` → the list of releases does not grow, `release next shop` prints `cannot be made: description:`, and after two more `release check` the master's log holds `a release cannot be made` exactly once.
  - `TestE2EReleaseApprove` — `release: approve`: images and a clean report make no release; `release next shop` shows `new` rows and `ready: every build of`; `release create shop` without `--yes` and without a terminal exits 2; with `--yes` it makes release 1; again: exit 1, `nothing new`.
  - `TestE2EPublisherToken`: `release push` and `release check` with the publisher token are refused (403); its report is accepted; the audit lists `build.report` under `shop (publisher)`.
- [ ] **Step 2: Run** `go test ./internal/e2e/ -count=1` — PASS (a failure here is a bug of Tasks 1–11: fix it in the package that owns it, with a test there).
- [ ] **Step 3: Run** `make check && make docs-build` — PASS.
- [ ] **Step 4: Commit** `git commit -m "chg: cover releases from the registry end to end"`.

### Task 13: The local demo and the pages that walk through the whole flow

**Files:**
- Modify: `scripts/local-demo.sh`, `docs/getting-started.md` ("From zero to an automatic release", "The local demo", the master-and-agent tour), `docs/index.md`, `docs/automation.md` (where releases come from), `docs/development.md` ("The local demo", layout), `README.md`, `AGENTS.md` (repository map: `internal/release`, `internal/registry`, `internal/intake`, `internal/store`, `internal/e2e`, `scripts/local-demo.sh`, `examples/`)

**Interfaces:**
- Consumes: everything above, as a person uses it. Docker rules of Global Constraints, restated because they bind this task most: only objects named `onedeploy-demo*`, removed one by one by exact name, never a prune; `docker build --pull=false`, `docker run --pull=never`; the base image is `busybox:1.37` when present, else built from the host's static busybox as today; the registry is `onedeploy-test-registry`, a process of the demo; no onebuilder.

What the demo becomes (the stages on secrets, pin, hold, rollback, the token check and the search for secret values stay as they are, on the releases this flow makes):

- Images: the service `127.0.0.1:<port>/onedeploy-demo/app` and the description `127.0.0.1:<port>/onedeploy-demo/deploy-config` (`FROM scratch`, `COPY .onedeploy.yaml /.onedeploy.yaml`), each pushed as `<n>` and then `latest`, labelled with `docker build --label org.opencontainers.image.version=<n> --label org.opencontainers.image.revision=<commit>`. The product file gives `web` the artifact `{ ref: <app> }`. `demo_tags` matches exactly `^127\.0\.0\.1:[0-9]+/onedeploy-demo/(app|deploy-config):([0-9]+|latest)$` and the tags `release:(r[0-9]+|latest)` an earlier version of the demo left.
- A publisher token for the product, kept in a file of mode 0600; a report is posted with `curl -sf -H @<header file> --data-binary @<report file>` — the token is never on a command line and is added to the values the last stage searches for. The reports name two builds, `web` and `docs`.
- The master starts with `release: approve` and `registry: { description: …, interval: 5s, wait: 10s }`. Release 1: images, a clean complete report; the demo shows that no release exists, runs `release next` (expects `new` and `ready: every build of`), then `release create --yes`.
- The master is stopped and started again on the same address with `release: auto` (the agents reconnect). Releases 2 and 3 come from an image and a clean report each, with no command; `release show` says `made by automation from the report of`.
- A version nobody reported, built from a modified tree (the report of release 3 is used and nothing is recorded as not done): an app image built with `--label io.onebuilder.modified=true` is pushed and no report follows. `release next` says `waiting for the report of the build until`; after `wait` the release appears, `made by automation from the versions in the registry`; the plan, `status`, `history` and the `APPLIED` notification of testing show `modified tree`.
- A build that is not done: a report with `docs` `failed`, then a new app image: `release next` says `waiting: docs failed at`, `status` prints the hint, and after two more looks (counted in the registry's log) and more than `wait` there is still no release; `release create --yes` makes it and says what it went around.
- A release whose image does not exist, while `docs` is still recorded as failed (so automation makes no release of its own meanwhile): a document written by hand, naming version 9 that is never built, given with `onedeploy release push -f`: the plan of testing fails its checks, one `PLAN FAILED` notification, and over two more looks no release appears although the registry's set differs from the last release.
- A clean complete report: the master makes the next release of what the registry holds, by the report; testing is in sync again.
- A description that cannot be used (its product file lacks the artifact of `web`): one `RELEASE FAILED onedeploy-demo` notification over three looks, the number of releases unchanged, `release next` says `cannot be made: description:`; a good description under a new version and a clean report then lead to the next release.

- [ ] **Step 1: Rewrite the script** to the stages above; every stage checks what it expects with the script's bounded waits; `shellcheck scripts/local-demo.sh` is clean.
- [ ] **Step 2: Run** `make demo` — it ends without `local-demo: FAILED`, and `docker ps -a`, `docker images`, `docker network ls` show no `onedeploy-demo` object afterwards; nothing was pulled.
- [ ] **Step 3: Docs.** "From zero to an automatic release" follows the spec's picture: the `.onebuilder.yaml` build of the description image and its two-line Dockerfile, `server.yaml` with `release` and `registry`, the publisher token as the builder's `report.token_file` and the report URL, what happens on a commit, `release next` and `release create`. The other pages and both maps describe the product as it is now.
- [ ] **Step 4: Run** `make check && make e2e && make docs-build` — PASS (`make e2e` is the docker module's own test; this plan does not change it).
- [ ] **Step 5: Commit** `git commit -m "chg: rewrite the demo for releases from the registry and finish the documentation"`.

---

## Decisions where the spec was silent or looked wrong

- **Done statuses.** The spec says both "the other statuses are done" and "an unknown status is not done": done is `built` and `skipped` only (Task 10).
- **A missing version tag** waits; a version tag that names another image is unusable (Task 5). Otherwise a push of `latest` before the version tag would send `RELEASE FAILED`.
- **`release next` reads the registry**; the hint of `status` and `plan` asks with `?remembered=true` and reads nothing. `release create` sends back the key of the set it showed, so the release is made of what the person saw (Tasks 8, 9).
- **A clean report in force releases whatever becomes ready within `wait`**, also the first image of a following run while its other builds still run. That is the spec's rule and it sits beside its anti-goal; the plan follows the rule, pins it with a test and documents the limit (Task 11).
- **The report in force lives in the database** (it survives a restart); the "unchanged for `wait`" clock and the told unusable sets are in memory (Tasks 4, 6, 11).
- **The same report delivered twice** changes nothing, by the digest of its bytes (Task 4).
- **`builds_error`** has no type in the contract: any value but null, `false` and `""` counts; it leaves the stored outcomes and holds releases until the next report (Tasks 4, 10).
- **`release-rejected` and rejected documents are removed**: a pushed document that cannot be used is refused with 422, gets no number and is not stored; `release-failed` is the one notification of a release that cannot be made (Tasks 7, 11).
- **A release pushed by hand in an `auto` product** is followed by a release of the registry's set at the next look (the spec compares the set with "the last release"); followed as written, tested and documented (Task 11).
- **A person's `release next` waits 15 s for the registry**, then shows the last look with the error (Task 6).
- **`description` may carry `modified`** like an artifact (Task 2).
- **`apply-failed` shows no commit of a service**, so it has no mark; the agent's journal gets one (Task 1).
- **`ca_file`**, like the credentials, applies to the description's host only (Task 5).
- **A database of 0.1.0** is one with schema version 1 to 3; the refusal is in `store.Open`, so the token commands refuse too (Task 4).
- **"In an environment"** means enabled in at least one (Task 2).
- **A release made by a person** carries a report's commit only when a clean report is in force (Task 8).
- **Times in texts are UTC** (`10:12 UTC`), as everywhere in the CLI; `registry.wait` is at least `1s`.
- **The demo shows `approve`** by starting the master in that mode and restarting it with `auto` (Task 13).
