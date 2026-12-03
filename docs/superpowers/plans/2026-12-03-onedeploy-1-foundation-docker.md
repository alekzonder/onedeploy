# onedeploy, stage 1: foundation, formats and the docker module — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A repository that builds, checks and releases like onebuilder, the three document formats of onedeploy (`.onedeploy.yaml`, release, state) with deriving and diffing, the module protocol, and a `docker` module that rolls a service out without downtime on one host.

**Architecture:** Stage 1 of 3. Everything here works without a network: pure packages for the formats, a module SDK (`pkg/module`) mirroring onebuilder's, a module runner, and the executable `onedeploy-docker` that renders one compose project per service and performs the rollout itself through the `docker` CLI. Stage 2 adds the master, the agent, plan/apply and the client CLI on top of these packages; stage 3 adds automation, release intake from the registry, secrets and notifications.

**Tech Stack:** Go 1.26 (same `go` line as onebuilder's `go.mod`), `github.com/spf13/cobra` v1.10.2, `gopkg.in/yaml.v3`, `github.com/santhosh-tekuri/jsonschema/v6`; the `docker` CLI with the compose plugin at run time.

**Spec:** `docs/superpowers/specs/2026-12-03-onedeploy-design.md` (Russian). Read it first; this plan does not repeat its tables. Reference implementation of every convention: `~/github/onebuilder` at `f685efa`.

## Global Constraints

- Module path `github.com/alekzonder/onedeploy`. Builds are static: `CGO_ENABLED=0`; no cgo dependency may be added.
- `make check` must pass before a task is done: gofmt, `go vet`, golangci-lint (gocyclo ≤ 25, never `//nolint:gocyclo`), `go test -race ./...`.
- Tests use no network (loopback is fine) and write only below `t.TempDir()`. `docker` is a fake executable put first in `PATH`, or a fake behind an interface.
- Everything the programs print, log or send is English.
- Unknown keys in any YAML or JSON document read from a person are errors that name the key.
- Names of products, environments and services: `^[a-z0-9][a-z0-9-]*$`, at most 40 characters (they form a compose project name `<product>_<environment>_<service>`; the underscore is the separator, so it is not allowed in a name, and neither are dots). Secret names: `^[a-z][a-z0-9_]*$`. *(Changed during execution: the first version allowed `_` and joined with `-`, which let two different triples give one project name.)*
- Files a program keeps are written atomically (temp file + rename): `internal/fsutil.WriteFileAtomic`.
- A module decides nothing, keeps no history, sends nothing; a failed `release` leaves the previous version serving; every module command is idempotent.
- Secret values never appear in output, logs, errors or rendered documents; errors name the secret.
- Commits: `chg: …` / `fix: …` / `docs: …`, lower case, imperative; no `Co-Authored-By` or similar trailers; linear history.
- User-visible behaviour is described in `docs/` (English, Blume: title in front matter, no `# ` heading, links by site route).

## Review Focus

1. A rollout interrupted half-way (module killed after the new containers started) and run again: it must converge to exactly `replicas` healthy containers of the target, with the old ones drained, never leaving both generations serving. → Task 9, `TestReleaseResumesInterruptedRollout`.
2. YAML scalars a person writes without quotes: `version: 7.4` must be an error telling to quote it (7.40 would silently become 7.4); `env` values written as numbers or booleans (`YANDEX_METRIKA_ID: 114716117`, `DEBUG: true`) are accepted and reach the container as the same text. → Task 2, `TestParseUnquotedVersionIsError`; Task 7, `TestRenderEnvScalars`.
3. `env` and label values with `$`, `#`, quotes or spaces must reach the container verbatim (compose interpolates `$` in compose files); a value with a newline is an error that names the key. → Task 7, `TestRenderEscapesDollar`, `TestRenderRejectsNewlineInEnv`.
4. A registry or docker daemon that cannot be asked (login expired, daemon down) must not be reported as "the artifact does not exist". → Task 8, `TestCheckDistinguishesUnreachableFromMissing`.
5. A secret named by the service whose file is missing in the secrets directory: `prepare` and `release` fail before any container is touched, naming the secret. → Task 8, `TestPrepareFailsOnMissingSecretFile`; Task 9, `TestReleaseFailsOnMissingSecretFileBeforeTouching`.

---

## File Structure

```
go.mod  Makefile  .golangci.yml  .gitignore  AGENTS.md  README.md  install.sh
.github/workflows/check.yml  release.yml
scripts/docs-check-links.sh  docs-check-links-test.sh  publish-docs.sh
cmd/onedeploy/main.go                 entry: os.Exit(cli.Execute(...))
cmd/onedeploy-docker/                 the docker module (package main)
  main.go        module.Main wiring
  params.go      Params, defaults, JSON Schema, decode
  render.go      compose.yaml + app.env text, config hash
  engine.go      interface engine + type container
  dockercli.go   engine over the docker CLI
  check.go prepare.go status.go remove.go release.go
  testdata/fakedocker.sh  testdata/e2e/Dockerfile
pkg/module/protocol.go  run.go        public SDK and protocol types
internal/version/version.go           Version (ldflags), String()
internal/fsutil/fsutil.go             WriteFileAtomic (copied from onebuilder)
internal/names/names.go               name rules
internal/spec/                        .onedeploy.yaml: types, Parse, Merge
internal/release/                     the release document: types, Parse, Digest
internal/state/                       State: types, Parse, YAML, ContentHash, Derive, Diff
internal/schema/schema.go             Validate(schema, value)
internal/modules/                     module discovery and execution
internal/testmods/                    builds module executables for tests; fakemod
internal/cli/                         cobra commands: root, version, module, validate
internal/installsh/install_test.go    tests of install.sh
docs/                                 Blume site
examples/                             onedeploy.yaml (a product's file), release.yaml, state.yaml
```

---

### Task 1: Repository scaffolding, `onedeploy version`, the check workflow

**Files:**
- Create: `go.mod`, `Makefile`, `.golangci.yml`, `.gitignore`, `AGENTS.md`, `README.md`, `.github/workflows/check.yml`, `cmd/onedeploy/main.go`, `internal/version/version.go`, `internal/fsutil/fsutil.go`, `internal/fsutil/fsutil_test.go`, `internal/names/names.go`, `internal/names/names_test.go`, `internal/cli/root.go`, `internal/cli/version.go`, `internal/cli/cli_test.go`

**Interfaces:**
- Produces: `cli.Execute(args []string, stdin io.Reader, stdout, stderr io.Writer) int` (exit codes `0` ok, `1` operation failed, `2` usage or configuration error; on a usage error the command's full help goes to stderr); `version.Version string`, `version.String() string`; `fsutil.WriteFileAtomic(path string, data []byte, perm os.FileMode) error`; `names.Check(kind, value string) error` (kinds `product`, `environment`, `service`), `names.CheckSecret(value string) error`.

- [ ] **Step 1: Copy the conventions from onebuilder.** `Makefile`, `.golangci.yml`, `.gitignore`, `internal/fsutil/*`, `.github/workflows/check.yml` are taken from `~/github/onebuilder` with `onebuilder` → `onedeploy` (Makefile: `PKG`, binary names, `MODULES := $(patsubst cmd/onedeploy-%,%,$(wildcard cmd/onedeploy-*))`; add target `e2e: ## Rollout test on a real docker` running `go test -tags e2e -count=1 ./cmd/onedeploy-docker/ -run E2E -v`). The `docs` job of `check.yml` and the `docs-build`/`docs` targets are added in Task 11; leave them out now. `AGENTS.md`: onebuilder's, with the repository map of the File Structure above and these design rules: the module rules of Global Constraints; state documents never contain secret values; the module protocol is versioned.
- [ ] **Step 2: Write the failing tests** in `internal/cli/cli_test.go` and `internal/names/names_test.go`:

```go
func TestVersionCommand(t *testing.T) {
	var out, errb bytes.Buffer
	code := Execute([]string{"version"}, strings.NewReader(""), &out, &errb)
	// code == 0; out == "onedeploy dev\nmodule protocol 1\n"
}
func TestUnknownCommandIsUsageError(t *testing.T) {
	// Execute([]string{"nope"}, ...) == 2; stderr contains "unknown command" and "Usage:"
}
func TestNames(t *testing.T) {
	// ok: "crafter", "dev-2"; errors: "", "Dev", "a.b", "a_b", "-a", 41 chars
	// error text: `service name "a.b": must match ^[a-z0-9][a-z0-9-]*$ and be at most 40 characters`
	// CheckSecret: ok "db_password"; error "DB", "1a", "a-b"
}
```

- [ ] **Step 3: Run** `go test ./...` — FAIL (packages do not exist).
- [ ] **Step 4: Implement** `version` (`String()` returns `Version`, default `dev`), `names`, the cobra root (`SilenceUsage`, `SilenceErrors`, an `exitError{code int}` type the commands return, usage errors mapped to `2`), `version` command. `module protocol` is printed from `module.ProtocolVersion`; until Task 5 use a local constant `1` and switch in Task 5.
- [ ] **Step 5: Run** `make check && make build` — PASS, `dist/onedeploy version` prints `onedeploy dev`.
- [ ] **Step 6: Commit** `chg: add the repository scaffolding and the version command`.

### Task 2: `.onedeploy.yaml` (`internal/spec`)

**Files:** Create `internal/spec/spec.go`, `internal/spec/merge.go`, `internal/spec/spec_test.go`, `examples/onedeploy.yaml` (the example of the spec's section «Файл в репозитории продукта»).

**Interfaces:**
- Consumes: `names.Check`, `names.CheckSecret`.
- Produces:

```go
type File struct {
	Product  string             `yaml:"product" json:"product"`
	Defaults Defaults           `yaml:"defaults,omitempty" json:"defaults,omitempty"`
	Services map[string]Service `yaml:"services" json:"services"`
}
type Defaults struct {
	Module string         `yaml:"module,omitempty" json:"module,omitempty"`
	Params map[string]any `yaml:"params,omitempty" json:"params,omitempty"`
}
type Artifact struct{ Ref, Version string } // yaml/json: ref, version
type Service struct {
	Module       string                 // module
	Build        string                 // build
	Artifact     *Artifact              // artifact
	Params       map[string]any         // params
	Secrets      []string               // secrets
	Where        map[string]string      // where
	Environments map[string]Environment // environments
}
type Environment struct {
	Enabled *bool              // enabled
	Params  map[string]any     // params
	Secrets *[]string          // secrets: present replaces the service's list
	Where   *map[string]string // where: present replaces the service's map
}
func Parse(data []byte) (*File, error)
func (f *File) Validate() error
func Merge(base, over map[string]any) map[string]any // maps merge by key, anything else is replaced; inputs are not modified
// Resolved is one service in one environment after defaults and merging.
type Resolved struct {
	Module   string
	Build    string    // "" when Artifact is set
	Artifact *Artifact // the service's own artifact, or nil
	Params   map[string]any
	Secrets  []string // sorted
	Where    map[string]string
}
func (f *File) Resolve(environment string) (map[string]Resolved, error) // only services present and enabled in the environment
```

- [ ] **Step 1: Write the failing tests:**

```go
func TestParseExample(t *testing.T)            // examples/onedeploy.yaml parses; Product == "crafter"; 3 services
func TestParseUnknownKeyNamesIt(t *testing.T)  // `services: {dev: {imge: x}}` -> error contains "imge"
func TestParseUnquotedVersionIsError(t *testing.T) // artifact: {ref: redis, version: 7.4} -> error contains `version must be a quoted string`
func TestValidate(t *testing.T) // table: empty product; service name "a.b"; environment name "Prod"; secret "DB"; module "" with no default;
                                // both build and artifact set; artifact without ref or version -> each error names the service
func TestMerge(t *testing.T) {
	// Merge({a:1, m:{x:1,y:2}, l:[1,2]}, {m:{y:3,z:4}, l:[9]}) == {a:1, m:{x:1,y:3,z:4}, l:[9]}; base is unchanged
}
func TestResolve(t *testing.T) {
	// with the example: Resolve("testing") has dev, probe, redis; Resolve("production") has only dev
	// dev/testing: Module "docker", Build "dev", Params port 3000 (service), networks [crafter] (defaults), replicas 1 (environment)
	// probe/testing: Build "probe" (defaults to the service name)
	// redis/testing: Artifact {redis, 7.4}, Build ""
	// `enabled: false` removes the service from that environment
	// environment `secrets: []` replaces the service's [db_password] with none
}
```

- [ ] **Step 2: Run** `go test ./internal/spec/` — FAIL.
- [ ] **Step 3: Implement.** Decode with `yaml.Decoder.KnownFields(true)`. The unquoted version is caught by a custom `UnmarshalYAML` of `Artifact` that requires the `version` node to have tag `!!str`. `Params` values are kept as decoded (`map[string]any`); normalise nested `map[any]any` if any appear so that values are JSON-encodable.
- [ ] **Step 4: Run** — PASS. **Step 5: Commit** `chg: read the product file .onedeploy.yaml`.

### Task 3: The release and state documents (`internal/release`, `internal/state`)

**Files:** Create `internal/release/release.go`, `release_test.go`, `internal/state/state.go`, `state_test.go`, `examples/release.yaml`, `examples/state.yaml`.

**Interfaces:**
- Consumes: `spec.File`, `spec.Parse` logic (strict decoding of the embedded `spec`), `names`.
- Produces:

```go
// package release
const Format = 1
type Artifact struct{ Module, Ref, Version, Revision string } // yaml/json lower case
type Release struct {
	Format    int                 // format
	Product   string              // product
	Revision  string              // revision: the full commit
	Subject   string              // subject
	Created   time.Time           // created
	Spec      *spec.File          // spec
	Artifacts map[string]Artifact // artifacts, by onebuilder build name
}
func Parse(data []byte) (*Release, error) // strict; validates format, revision non-empty, spec valid, spec.product == product
func (r *Release) Digest() string         // sha256 hex of the canonical JSON encoding of the document

// package state
const Format = 1
type Artifact struct{ Ref, Version, Revision string } // revision omitempty
type Secrets map[string]int // name -> version; 0 means "the latest at plan time"
type Service struct {
	Module   string            // module
	Artifact Artifact          // artifact
	Where    map[string]string // where, omitempty
	Secrets  Secrets           // secrets, omitempty; YAML accepts a list of names or a map name -> version (null = 0)
	Params   map[string]any    // params
}
type State struct {
	Format      int                // format
	Product     string             // product
	Environment string             // environment
	Revision    int                // revision, omitempty
	Source      string             // source, omitempty: "release 118" | "manual" | "rollback to 40"
	Services    map[string]Service // services
}
func Parse(data []byte) (*State, error) // strict; names; module, artifact.ref, artifact.version required; quoted version
func (s *State) YAML() ([]byte, error)  // deterministic: services and keys sorted; secrets always as a map
func (s *State) ContentHash() string    // sha256 hex over Services only (canonical JSON); Revision and Source do not count
func (s Service) Equal(o Service) bool
```

- [ ] **Step 1: Write the failing tests:**

```go
// release
func TestParseReleaseExample(t *testing.T)   // examples/release.yaml: Product crafter, Artifacts["dev"].Version == "14", Spec.Services has dev
func TestParseReleaseRejects(t *testing.T)   // table: format 2 -> `unsupported release format 2`; no revision; spec.product != product; unknown top-level key; invalid embedded spec (error starts with "spec: ")
func TestDigestIsStable(t *testing.T)        // the same document with keys in another order and other whitespace has the same Digest; a changed artifact version changes it
// state
func TestParseStateExample(t *testing.T)     // examples/state.yaml
func TestSecretsListAndMap(t *testing.T)     // `secrets: [a, b]` -> {a:0,b:0}; `secrets: {a: 3, b: }` -> {a:3,b:0}; YAML() writes `secrets: {a: 3, b: 0}` form as a block map
func TestYAMLRoundTrip(t *testing.T)         // Parse(s.YAML()) equals s; two calls give identical bytes
func TestContentHashIgnoresRevisionAndSource(t *testing.T)
func TestParseStateRejects(t *testing.T)     // unknown key; service without module; version: 14 unquoted; bad names; secret name "DB"
```

- [ ] **Step 2: Run** — FAIL. **Step 3: Implement.** Canonical JSON: `encoding/json` of a value built from sorted maps (Go's `json.Marshal` sorts map keys; structs are converted to maps so field order does not matter). **Step 4: Run** — PASS. **Step 5: Commit** `chg: add the release and state documents`.

### Task 4: Deriving a state from a release, and the difference of two states

**Files:** Create `internal/state/derive.go`, `derive_test.go`, `internal/state/diff.go`, `diff_test.go`.

**Interfaces:**
- Consumes: `release.Release`, `spec.File.Resolve`, the types of Task 3.
- Produces:

```go
// Derive builds the state of one environment from a release. pins: service -> version.
// Secret versions are left 0; Artifact.Revision is the release's, or "" for a pinned or fixed version.
func Derive(rel *release.Release, number int, environment string, pins map[string]string) (*State, error)

type Action string
const ( Create Action = "create"; Update Action = "update"; Remove Action = "remove"; None Action = "none" )
type Change struct {
	Service string
	Action  Action
	Fields  []string // for Update, sorted: "module", "version", "secrets", "where", "params.<top-level key>"
	From    *Service // nil for Create
	To      *Service // nil for Remove
}
func Diff(from, to map[string]Service) []Change // sorted by service name; unchanged services are listed with None
func (c Change) Summary() string // "~ dev  14 (9f8e7d6) -> 12 (4c1a0b2)", "+ probe  3 (77d0e1a)", "- old  5", "~ dev  params.env, secrets: db_password 3 -> 4"
```

- [ ] **Step 1: Write the failing tests:**

```go
func TestDeriveFromExample(t *testing.T) {
	// Derive(example release, 118, "testing", nil): Source "release 118", Environment "testing", services dev, probe, redis
	// dev.Artifact == {ref of artifacts.dev, "14", revision of artifacts.dev}; dev.Secrets == {db_password: 0}; dev.Params merged
	// redis.Artifact == {"redis", "7.4", ""}
	// Derive(..., "production", nil) has only dev with replicas 2
}
func TestDerivePin(t *testing.T)          // pins {dev: "12"} -> version "12", Revision ""; a pin of a service not in the environment is ignored
func TestDeriveMissingArtifact(t *testing.T) // spec service probe, artifacts without probe -> error `service probe: the release has no artifact of build "probe"`
func TestDeriveModuleMismatch(t *testing.T)  // spec module docker, artifact module command -> error naming both
func TestDeriveUnknownEnvironmentIsEmpty(t *testing.T) // "staging": a state with no services, no error
func TestDiff(t *testing.T) {
	// create, remove, none; update with Fields ["version"]; ["params.env","params.replicas"]; ["secrets"]; ["where"]
	// a revision-only difference (same ref and version) is None
}
func TestSummary(t *testing.T) // the four lines of the Produces block; revisions are shortened to 7 characters, omitted when empty
```

- [ ] **Step 2: Run** — FAIL. **Step 3: Implement** (`reflect.DeepEqual` on JSON-normalised params is enough for field comparison). **Step 4: Run** — PASS. **Step 5: Commit** `chg: derive a state from a release and compare states`.

### Task 5: The module protocol and SDK (`pkg/module`)

**Files:** Create `pkg/module/protocol.go`, `pkg/module/run.go`, `pkg/module/run_test.go`; modify `internal/cli/version.go` (use `module.ProtocolVersion`).

**Interfaces:**
- Produces:

```go
const ProtocolVersion = 1
type Description struct { // json: protocol, name, version, description, params_schema
	Protocol int; Name, Version, Description string; ParamsSchema json.RawMessage
}
type Artifact struct{ Ref, Version, Revision, Digest string } // json lower case, revision and digest omitempty
type Error struct{ Message string }                            // json: message
type Request struct { // one shape for check, prepare, release, remove, status
	Protocol       int             `json:"protocol"`
	Product        string          `json:"product"`
	Environment    string          `json:"environment"`
	Service        string          `json:"service"`
	Artifact       Artifact        `json:"artifact"`
	Params         json.RawMessage `json:"params"`
	Dir            string          `json:"dir"`             // the service's own directory; the module keeps its files here
	SecretsDir     string          `json:"secrets_dir"`     // one file per secret, written by the core before the call
	Secrets        map[string]int  `json:"secrets"`         // name -> version
	TimeoutMS      int64           `json:"timeout_ms"`
}
type CheckResponse struct {
	Artifact *Artifact `json:"artifact"` // what was found: revision and digest filled; nil with Error
	Missing  bool      `json:"missing"`  // true: the artifact does not exist; false with Error: could not find out
	Warnings []string  `json:"warnings,omitempty"`
	Error    *Error    `json:"error"`
}
type Response struct { // prepare, release, remove
	Changed bool   `json:"changed"`
	Error   *Error `json:"error"`
}
type Instance struct { // json: id, name, version, config_hash, state, health, started_at, restarts
	ID, Name, Version, ConfigHash string
	State  string // running | exited | created | restarting | dead
	Health string // healthy | unhealthy | starting | none
	StartedAt time.Time; Restarts int
}
type StatusResponse struct {
	Present    bool       `json:"present"`
	Version    string     `json:"version,omitempty"`  // of the newest instances
	Revision   string     `json:"revision,omitempty"`
	ConfigHash string     `json:"config_hash,omitempty"`
	Instances  []Instance `json:"instances"`
	Error      *Error     `json:"error"`
}
type Module struct {
	Description Description
	Check   func(ctx context.Context, req Request, log io.Writer) CheckResponse
	Prepare func(ctx context.Context, req Request, log io.Writer) Response
	Release func(ctx context.Context, req Request, log io.Writer) Response
	Remove  func(ctx context.Context, req Request, log io.Writer) Response
	Status  func(ctx context.Context, req Request, log io.Writer) StatusResponse
}
func Main(m Module)
func Run(m Module, args []string, stdin io.Reader, stdout, stderr io.Writer) int
func DecodeParams(raw json.RawMessage, v any) error // strict: unknown fields are errors
func Errorf(format string, a ...any) *Error
```

Commands: `describe`, `check`, `prepare`, `release`, `remove`, `status`. Exit code `0`: stdout holds a valid answer, also when the answer carries `error`. Exit `2`: unknown command, unreadable request, or a request whose `protocol` is not `ProtocolVersion` (message on stderr). `log` is stderr. The context carries the deadline `TimeoutMS` (none when `0`).

- [ ] **Step 1: Write the failing tests** (`run_test.go`, a `Module` of closures): `TestDescribe` (stdout decodes to the description, `protocol` forced to `ProtocolVersion`), `TestCommandRoundTrip` (each of the five commands gets the request and its response is written), `TestWrongProtocol` (exit 2, stderr contains `protocol 7`), `TestUnknownCommand` (exit 2), `TestDeadline` (the context passed to `Release` has a deadline when `timeout_ms` > 0), `TestDecodeParamsUnknownField`.
- [ ] **Step 2: Run** — FAIL. **Step 3: Implement**, following `~/github/onebuilder/pkg/module/run.go`. **Step 4: Run** — PASS. **Step 5: Commit** `chg: add the module protocol`.

### Task 6: Running modules (`internal/modules`, `internal/schema`, `internal/testmods`), `onedeploy module list`

**Files:** Create `internal/schema/schema.go`, `schema_test.go`, `internal/modules/modules.go`, `exec.go`, `modules_test.go`, `internal/testmods/testmods.go`, `internal/testmods/fakemod/main.go`, `internal/cli/module.go`; modify `internal/cli/root.go`, `cli_test.go`.

**Interfaces:**
- Consumes: `pkg/module`.
- Produces:

```go
// package schema
func Validate(schemaJSON json.RawMessage, value any) error // nil schema: nil; the error lists every violation with its path

// package modules
type Info struct{ Path string; module.Description }
func (i *Info) CompatError() error
func Path(dir, name string) string // <dir>/onedeploy-<name>
func List(ctx context.Context, dir string) (infos []*Info, errs []error)
func Load(ctx context.Context, dir, name string) (*Info, error)
type Call struct {
	Log     io.Writer     // receives the module's stderr as it is produced
	Env     []string      // nil: the caller's environment
	Timeout time.Duration // of the process; 0: none. The request's timeout_ms is set from it.
}
func Check(ctx context.Context, i *Info, req module.Request, c Call) (*module.CheckResponse, error)
func Prepare(ctx context.Context, i *Info, req module.Request, c Call) (*module.Response, error)
func Release(ctx context.Context, i *Info, req module.Request, c Call) (*module.Response, error)
func Remove(ctx context.Context, i *Info, req module.Request, c Call) (*module.Response, error)
func Status(ctx context.Context, i *Info, req module.Request, c Call) (*module.StatusResponse, error)

// package testmods
func BuildFake() (dir string, err error) // builds fakemod as onedeploy-fake into a temp dir, once per test binary
func Build(names ...string) (string, error) // builds cmd/onedeploy-<name>
```

A returned `error` means the module itself failed (not started, non-zero exit, output that is not the expected JSON, timeout: the process is killed and the error says `timed out after <d>`); an answer with `Error` set is returned as a response. `fakemod` is driven by `params`: `{"fail": "release"}` answers that command with an error, `{"crash": "prepare"}` exits 3, `{"garbage": "check"}` prints text, `{"sleep_ms": 500}` sleeps, `{"missing": true}` makes `check` answer `missing`; it records every call as a line `<command> <service> <version>` appended to `<dir>/calls` (the request's `dir`) and keeps "what is released" in `<dir>/released` so that `status` reports the version last released. Its schema allows exactly these params.

`onedeploy module list [--modules <dir>]` prints `NAME  VERSION  PROTOCOL  DESCRIPTION` rows, incompatible modules with the reason, exit `1` if any module could not be described. Default dir: `/usr/lib/onedeploy/modules` for root, `$HOME/.local/lib/onedeploy/modules` otherwise.

- [ ] **Step 1: Write the failing tests:** `TestValidateSchema` (ok; a violation names `/port`), `TestListFindsModules` (fake dir: one module; a non-executable file and a file not named `onedeploy-*` are ignored), `TestLoadMissing` (error contains `onedeploy-nope` and the dir), `TestCallRoundTrip` (release then status reports the version), `TestCallModuleError` (response with `Error`, nil error), `TestCallCrash` (error contains `exit code 3`), `TestCallGarbage`, `TestCallTimeout` (Timeout 50ms, `sleep_ms` 2000 → error contains `timed out`, returns within 1s), `TestCallStreamsLog` (stderr lines reach `Call.Log`), `TestModuleListCommand`.
- [ ] **Step 2: Run** — FAIL. **Step 3: Implement**, following `~/github/onebuilder/internal/modules`. **Step 4: Run** — PASS. **Step 5: Commit** `chg: discover and run modules`.

### Task 7: docker module: params and rendering

**Files:** Create `cmd/onedeploy-docker/main.go` (describe only for now; the five commands answer `not implemented` until Tasks 8–9), `params.go`, `render.go`, `params_test.go`, `render_test.go`.

**Interfaces:**
- Consumes: `module.Request`, `module.DecodeParams`.
- Produces (package `main`):

```go
type Healthcheck struct { Test []string; Interval, Timeout, StartPeriod duration; Retries int }
type Params struct {
	Port        int               // port; 0: none
	Replicas    int               // replicas; default 1; >= 1
	Env         map[string]any    // env: string, number or bool values
	Volumes     []string          // volumes
	Networks    []string          // networks: existing docker networks
	Labels      map[string]string // labels
	Healthcheck *Healthcheck      // healthcheck; nil: the image's own
	Drain       struct{ Command string; Wait duration } // drain; default wait 10s
	StopGrace   duration          // stop_grace; default 10s
	Rollout     struct{ Strategy string; Timeout, Settle duration } // rolling|recreate; 120s; 5s
	KeepImages  int               // keep_images; default 3; >= 0
	Extra       map[string]any    // extra: compose service keys merged as they are
}
func decodeParams(raw json.RawMessage) (Params, error) // defaults applied; validation errors name the key
var paramsSchema json.RawMessage                       // additionalProperties false at every level except env, labels, extra
func project(req module.Request) string                // <product>-<environment>-<service>
type rendered struct {
	Compose string // compose.yaml text
	Env     string // app.env text
	Hash    string // config hash, 16 hex characters
}
func render(req module.Request, p Params) (rendered, error)
```

Rendering rules: one compose service `app`; `image: <ref>:<version>`; `restart: unless-stopped`; `env_file: [{path: ./app.env, format: raw}]`; no `container_name`, no `ports`; `stop_grace_period`; `healthcheck` when given; `volumes`; networks listed as `external: true` with alias `<service>` on each; secrets as compose `secrets` with `file: <SecretsDir>/<name>` and an env line `<NAME>_FILE=/run/secrets/<name>`; labels: the caller's plus `io.onedeploy.product`, `.environment`, `.service`, `.version`, `.revision`, `.config-hash`; `extra` keys are merged into the service last, except that `ports`, `container_name`, `image`, `labels`, `env_file` in `extra` are validation errors. Every `$` in a compose value is written `$$`. `app.env`: `KEY=value` lines sorted by key, values as text (`true`, `114716117`); a value with a newline is an error naming the key; keys must match `^[A-Za-z_][A-Za-z0-9_]*$`. Hash: sha256 over the compose text rendered with an empty `config-hash` label, the env text and the sorted `name=version` secret list; `replicas`, `rollout`, `drain.wait`, `keep_images` do not enter it.

- [ ] **Step 1: Write the failing tests:** `TestDecodeDefaults`; `TestDecodeRejects` (table: `replicas: 0`, `rollout.strategy: blue`, unknown key `prot`, `extra.ports`, `extra.image`); `TestSchemaAcceptsExample` (the dev params of `examples/onedeploy.yaml` after merging pass `schema.Validate(paramsSchema, …)`); `TestRenderGolden` (a full request → compare with `testdata/golden-compose.yaml` and `testdata/golden-app.env`); `TestRenderEnvScalars` (`{"A": 114716117, "B": true, "C": "x y"}` → lines `A=114716117`, `B=true`, `C=x y`); `TestRenderEscapesDollar` (label value `a$b` → `a$$b` in compose; env value `p$ss#1 "q"` verbatim in app.env); `TestRenderRejectsNewlineInEnv` (error contains `env.KEY`); `TestRenderSecrets` (`DB_PASSWORD_FILE=/run/secrets/db_password`, compose secret file path under SecretsDir); `TestHashStability` (same input twice → equal; changed replicas → equal; changed env value, version, or secret version → different); `TestProjectName`.
- [ ] **Step 2: Run** — FAIL. **Step 3: Implement** (compose text is produced by marshalling a `map[string]any` with `yaml.v3`, which keeps keys sorted and the output stable). **Step 4: Run** — PASS. **Step 5: Commit** `chg: render the compose project of a docker service`.

### Task 8: docker module: the engine, `check`, `prepare`, `status`, `remove`

**Files:** Create `cmd/onedeploy-docker/engine.go`, `dockercli.go`, `dockercli_test.go`, `testdata/fakedocker.sh`, `fake_engine_test.go`, `check.go`, `prepare.go`, `status.go`, `remove.go`, `commands_test.go`; modify `main.go`.

**Interfaces:**
- Produces:

```go
type container struct {
	ID, Name, Image string
	Labels    map[string]string
	State     string // docker state
	Health    string // healthy | unhealthy | starting | none
	StartedAt time.Time
	Restarts  int
}
func (c container) hash() string    // label io.onedeploy.config-hash
func (c container) version() string // label io.onedeploy.version
type remoteImage struct{ Digest string; Labels map[string]string }
var errNotFound = errors.New("not found")
type engine interface {
	Containers(ctx context.Context, project string) ([]container, error) // every container of the compose project, also stopped
	ComposeUp(ctx context.Context, dir, project, file string, scale int, log io.Writer) error // up -d --no-recreate --no-deps --scale app=<scale>
	ComposeDown(ctx context.Context, dir, project, file string, log io.Writer) error
	Exec(ctx context.Context, id, command string) error                 // sh -c in the container
	Stop(ctx context.Context, id string, grace time.Duration) error
	Remove(ctx context.Context, id string) error
	Pull(ctx context.Context, image string, log io.Writer) error
	Inspect(ctx context.Context, image string) (remoteImage, error)     // the registry; errNotFound when the tag does not exist
	LocalImages(ctx context.Context, ref string) ([]string, error)      // local tags of ref, newest first
	RemoveImage(ctx context.Context, image string) error
}
type dockerCLI struct{ bin string } // implements engine
type fakeEngine struct{ … }         // in-memory, in the test file; see below
```

`dockerCLI.Inspect` uses `docker buildx imagetools inspect --format '{{json .}}'` when buildx exists, else `docker manifest inspect` for existence plus `docker pull` + `docker image inspect` for labels (as onebuilder's docker module does; read `~/github/onebuilder/cmd/onebuilder-docker/current.go`). "manifest unknown", "not found" and "no such manifest" in the output mean `errNotFound`; anything else (denied, timeout, daemon down) is an ordinary error.

`fakeEngine` models containers of projects: `ComposeUp` reads the compose file it is given, creates containers up to `scale` with the image and labels of that file, health `starting`; hooks `healthyAfter map[image]bool` / `neverHealthy map[image]bool`, a call log `calls []string`, and `tick()` advancing health. It lets Task 9 assert sequences.

Commands:
- `check`: `Inspect(ref:version)`; found → `Artifact{Ref, Version, Revision: label org.opencontainers.image.revision, Digest}`; `errNotFound` → `Missing: true` with error `image <ref>:<version> does not exist`; other error → `Missing: false`, error `cannot read <ref>:<version>: <last line>`. Warnings: `no healthcheck: …` when params have none (the image's own is unknown to check; warn only when `Healthcheck == nil`, text `no healthcheck in params: the image's own HEALTHCHECK is used; without one a container counts as healthy after rollout.settle`).
- `prepare`: every secret of the request has its file in `SecretsDir` (else error `secret <name>: file is missing`), `Pull(ref:version)`. `Changed: false` always.
- `status`: containers of the project → `Present` when any; `Version`, `Revision`, `ConfigHash` of the most recently started; `Instances` sorted by name.
- `remove`: `ComposeDown` when the directory has `compose.yaml`, then any containers of the project still there are stopped and removed, then the module's files in `Dir` are removed; `Changed` when anything was there. No containers and no files → `Changed: false`, no error.

- [ ] **Step 1: Write the failing tests:** `TestDockerCLIContainers` (fake script prints `docker ps`/`inspect` JSON; parsed fields), `TestDockerCLIInspectNotFound` (stderr `manifest unknown` → `errors.Is(err, errNotFound)`), `TestDockerCLIInspectDenied` (→ not `errNotFound`), `TestCheckFound`, `TestCheckDistinguishesUnreachableFromMissing` (missing → `Missing true`; denied → `Missing false`, message starts `cannot read`), `TestCheckWarnsWithoutHealthcheck`, `TestPrepareFailsOnMissingSecretFile` (no `Pull` call recorded), `TestPreparePulls`, `TestStatusAbsent`, `TestStatusReportsNewest`, `TestRemoveIsIdempotent`.
- [ ] **Step 2: Run** — FAIL. **Step 3: Implement.** **Step 4: Run** — PASS. **Step 5: Commit** `chg: add check, prepare, status and remove of the docker module`.

### Task 9: docker module: `release`

**Files:** Create `cmd/onedeploy-docker/release.go`, `release_test.go`; modify `main.go`.

**Interfaces:**
- Consumes: `engine`, `render`, `Params`, `fakeEngine`.
- Produces: `func release(ctx context.Context, e engine, req module.Request, p Params, log io.Writer, clock clock) module.Response` where `type clock interface{ Now() time.Time; Sleep(context.Context, time.Duration) error }` (tests pass a fake that calls `fakeEngine.tick()`).

Algorithm (each numbered action writes one line to `log`):

```
r := render(req, p); secrets files present, else error before anything else
old := containers whose hash != r.Hash;  cur := containers whose hash == r.Hash
write compose.next.yaml and app.env.next into Dir (atomic)

case len(old) == 0 and len(cur) == 0:            # first release
    promote files; ComposeUp(scale = replicas); wait healthy(cur)
    not healthy -> stop and remove the new ones, error
case len(old) == 0:                              # only replicas may differ
    more wanted -> ComposeUp(scale = replicas), wait healthy(new ones); failure removes the added ones
    fewer wanted -> drain, stop, remove the newest surplus ones
    equal and all healthy -> Changed false
case strategy == rolling:
    need := replicas - len(cur)                  # > 0 unless an earlier run was interrupted
    if need > 0: promote files; ComposeUp(scale = len(old) + replicas); wait healthy(all of cur)
        not healthy within rollout.timeout -> stop and remove every container of r.Hash, restore the previous files, error
    Sleep(rollout.settle)
    for each old: Exec(drain.command) if set (an exec error is logged, not fatal); then Sleep(drain.wait) once
    for each old: Stop(stop_grace), Remove
case strategy == recreate:
    keep compose.yaml as compose.prev.yaml; drain, stop, remove old; promote files; ComposeUp(scale = replicas); wait healthy
        not healthy -> remove the new ones, restore the previous files, ComposeUp with them (best effort), error
finally (success only): remove local images of ref beyond keep_images newest, never the running one
```

"healthy" for a container without a healthcheck (`Health == none`): `State == running` continuously for `rollout.settle`. A container that exits while being waited for fails the wait at once with its state in the error. "promote" renames `compose.next.yaml` → `compose.yaml` and `app.env.next` → `app.env` after copying the current ones to `compose.prev.yaml` / `app.env.prev`. Polling interval 1s through `clock`. Errors returned in `Response.Error` end with `; the previous version keeps serving` whenever old containers are still running.

- [ ] **Step 1: Write the failing tests** (all with `fakeEngine` and the fake clock):

```go
func TestReleaseFirst(t *testing.T)                // no containers -> 2 healthy of v1 with replicas 2; Changed true; compose.yaml exists
func TestReleaseNoChange(t *testing.T)             // same request again -> Changed false; no ComposeUp in calls
func TestReleaseRolling(t *testing.T) {
	// v1 x2 running -> release v2: call order is ComposeUp(scale 4) < Exec(drain) on both old < Stop < Remove;
	// at no tick are there fewer than 2 healthy containers; end: exactly 2, all v2
}
func TestReleaseRollingUnhealthyKeepsOld(t *testing.T) // neverHealthy v2 -> error contains "did not become healthy" and "the previous version keeps serving";
                                                       // end: 2 healthy v1, no v2 container; compose.yaml is v1's again
func TestReleaseNewContainerExits(t *testing.T)    // v2 container state exited -> fails without waiting for the timeout
func TestReleaseResumesInterruptedRollout(t *testing.T) // start: 2 v1 + 2 healthy v2 (same hash as target) -> no ComposeUp; old drained and removed; end 2 v2
func TestReleaseScaleUpAndDown(t *testing.T)       // replicas 2 -> 3: one created, none recreated; 3 -> 1: two drained and removed, the oldest stays
func TestReleaseRecreate(t *testing.T)             // strategy recreate: old removed before ComposeUp; plan of calls asserted
func TestReleaseRecreateFailureRestoresPrevious(t *testing.T) // neverHealthy v2 -> v1 running again, error set
func TestReleaseFailsOnMissingSecretFileBeforeTouching(t *testing.T) // error names the secret; calls is empty
func TestReleaseWithoutHealthcheckUsesSettle(t *testing.T)
func TestReleaseKeepsImages(t *testing.T)          // LocalImages returns 5 tags, keep_images 3 -> 2 RemoveImage calls, never the released version
func TestReleaseConfigOnlyChange(t *testing.T)     // same version, changed env -> rolling replacement
```

- [ ] **Step 2: Run** — FAIL. **Step 3: Implement** in small functions (`waitHealthy`, `drainAndRemove`, `promote`, `restore`, `pruneImages`) to stay under the complexity limit. **Step 4: Run** `make check` — PASS. **Step 5: Commit** `chg: release a docker service without downtime`.

### Task 10: The rollout on a real docker (`make e2e`)

**Files:** Create `cmd/onedeploy-docker/e2e_test.go` (build tag `e2e`), `cmd/onedeploy-docker/testdata/e2e/Dockerfile`; modify `docs` later (Task 11).

**Interfaces:** Consumes the built module through `modules.Release` etc. (`testmods.Build("docker")`).

The image (`FROM busybox`): `ARG VERSION`, writes `/www/index.html` with the version, `CMD httpd -f -p 3000 -h /www`, `HEALTHCHECK --interval=1s --timeout=1s --retries=1 --start-period=1s CMD test ! -e /tmp/drain && wget -qO- http://127.0.0.1:3000/ >/dev/null`, label `org.opencontainers.image.revision`. The test builds `onedeploy-e2e/app:1` and `:2` locally (no registry: `check` is not part of this test), creates a network, and plays the proxy itself: a goroutine lists the project's containers every 200 ms and keeps the addresses (container IP on the network, port 3000) of those that are `healthy`; a client goroutine sends a request every 20 ms to one of the current addresses.

- [ ] **Step 1: Write `TestE2ERollout`:** release v1 with `replicas: 2`, `drain: {command: "touch /tmp/drain", wait: 3s}`, `rollout: {timeout: 60s, settle: 2s}`; start the client; release v2; stop the client. Assert: zero failed requests, responses of both versions were seen, the last response is version 2, `status` reports 2 healthy instances of version 2. Then `TestE2EUnhealthy`: an image `:3` whose healthcheck always fails → `release` returns an error, requests kept succeeding, `status` still reports version 2. Then `remove` → no containers of the project. The test skips (`t.Skip`) when `docker info` fails and cleans up its containers, network and images.
- [ ] **Step 2: Run** `make e2e` — PASS on a host with docker. Fix whatever the real `docker compose` does differently from `fakeEngine`, and bring `fakeEngine` in line so the unit tests keep describing reality.
- [ ] **Step 3: Commit** `chg: test the rollout on a real docker`.

### Task 11: `onedeploy validate`, documentation site, release workflow, installer

**Files:** Create `internal/cli/validate.go`; `docs/` (`package.json`, `package-lock.json`, `blume.config.ts`, `meta.ts`, `.gitignore`, `public/favicon.svg`, `index.md`, `getting-started.md`, `product-file.md`, `release-document.md`, `state.md`, `modules/meta.ts`, `modules/docker.md`, `module-protocol.md`, `development.md`); `scripts/*` (copied); `.github/workflows/release.yml`; `install.sh`; `internal/installsh/install_test.go`; modify `Makefile` (`release-assets`, `docs-build`, `docs`), `.github/workflows/check.yml` (job `docs`), `README.md`, `internal/cli/cli_test.go`.

**Interfaces:**
- Produces: `onedeploy validate <file>... [--kind spec|release|state] [--modules <dir>]`: the kind is taken from the flag, else guessed (`format` + `artifacts` → release; `format` + `environment` → state; else spec). Prints `OK  <file>  (<kind>)` or `FAIL  <file>` followed by the error; with `--modules`, every service's params are checked against the schema of its module (a spec: for every environment after merging). Exit `0` all ok, `1` any failure, `2` usage.

- [ ] **Step 1: Write the failing tests:** `TestValidateExamples` (the three files of `examples/` → three `OK` lines, exit 0), `TestValidateReportsFailure` (a spec with an unknown key → `FAIL`, exit 1, the key named), `TestValidateParamsAgainstModule` (`--modules` of `testmods.BuildFake()`, a service of module `fake` with param `bogus` → `FAIL` naming `bogus`), `TestValidateUnknownModule` (module `nope` with `--modules` → `FAIL … module "nope" is not installed`).
- [ ] **Step 2: Run** — FAIL. **Step 3: Implement** the command. **Step 4: Run** — PASS.
- [ ] **Step 5: Copy and adapt** from onebuilder: `scripts/`, the docs toolchain files, `release.yml`, `install.sh` with its tests (`onebuilder` → `onedeploy`; the installer puts `onedeploy` into `/usr/local/bin` and the modules into `/usr/lib/onedeploy/modules`), the Makefile targets. Write the documentation pages: what stage 1 gives (formats, `validate`, the docker module used by hand with a JSON request), every key of the three documents, every docker param with the rollout described step by step, the module protocol, development (`make check`, `make e2e`, release by tag).
- [ ] **Step 6: Run** `make check && make build && make docs-build && make release-assets VERSION=0.0.0-test` — PASS; `dist/release/` holds `onedeploy_<os>_<arch>`, `onedeploy-docker_<os>_<arch>` for the four platforms and `checksums.txt`.
- [ ] **Step 7: Commit** `chg: add validate, the documentation site, the release workflow and the installer`.

---

## Changes made during execution

The reviews and the run on a real docker changed parts of Tasks 7–11 after this
plan was written. The code and `docs/` are the record; in short:

- Names and the compose project name: see Global Constraints.
- The docker module keeps explicit state: `compose.<hash>.yaml` and
  `app.<hash>.env` per version and `state.json` (`completed`, `target`,
  `drained`) instead of `compose.yaml` / `*.next` / `*.prev`.
- The failure path of `release` follows one rule, capacity first: a serving
  container is removed only when the completed version serves in full
  (`docs/modules/docker.md`, "When something fails").
- docker commands stay in the module's process group, so killing the module
  kills them.
- The e2e test asserts the minimum number of healthy backends during every
  release, kills the module at three points and was checked against five
  deliberate breakages of the rollout.
- Task 12 was added: `internal/params` — a scalar in `params` is delivered as
  written or refused (`VERSION: 1.10` stays `1.10`).
- The default modules directory on Linux is `/usr/lib/onedeploy/modules` for
  every user; `ONEDEPLOY_MODULES` overrides it.
- The review of the whole branch settled protocol 1 before anything depends on
  it (`docs/module-protocol.md`): `dir` is required and absolute; secret files
  are immutable `<secrets_dir>/<name>/<version>`; `check` answers `downtime`
  and `release_timeout_ms`; a failed `release` answers `serves`; `status`
  answers the last completed release, `in_progress`, `wanted`, `serving` and
  `converged`; module names follow the name rule; a release is accepted only
  when a state can be derived from it.
- The same review found that a new version dying during `rollout.settle` took
  the service down with a success answer; the module now reads the containers
  again after the settle. The same re-check after the drain wait, and `wanted`
  of `status` for a request without params, are Task 1 of stage 2.

## What stage 1 leaves for later stages

- Stage 2 (`…-2-master-agent.md`): the store (SQLite, pure Go), tokens, the HTTP API, the agent and its protocol, plan (checks through agents) and apply (prepare everywhere, then release host by host), history, logs, audit, the client CLI, the agent's local journal.
- Stage 3 (`…-3-automation.md`): release intake from the registry and the ping, the reconciliation rule with `auto`/`approve`/`after`, pins, hold and resume, the failure policy of automation, secrets (OpenBao: metadata on the master, values on the agent), notifications through onenotify, systemd units.
