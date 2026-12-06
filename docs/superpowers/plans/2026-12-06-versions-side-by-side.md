# Versions of a service side by side — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A service with `keep_versions: N` runs its current version and up to N earlier ones at the same time, each in its own containers; the list of kept versions is part of the environment's state and is computed by the master.

**Architecture:** A version of a `keep_versions` service on a host is a **slot**. Everything that today works per (agent, service) works per (agent, **unit**): a unit is a plain service (slot `""`) or one slot of a `keep_versions` service, and `internal/state` is the one place that turns a service into its units. The slot travels as an explicit optional field `slot` through the HTTP API, the store, the agent and the module protocol (which stays version 1); a module sees a slot as an ordinary service with another name. The planner computes `kept` of a target from the desired revision and the agents' reports; the deployer releases the new version of such services on every agent before anything else.

**Tech Stack:** as before: Go, `modernc.org/sqlite`, cobra, `gopkg.in/yaml.v3`. No new dependency.

**Spec:** `docs/superpowers/specs/2026-12-06-versions-side-by-side-design.md` (Russian, binding; items marked «решение автора дизайна» are decided too). The spec's «экземпляр» is a **slot** here and in everything the program prints; the word "instance" is taken (containers in `status.instances[]`, the agent's instance id) and is never used for it.

## Global Constraints

The executor of a task is given this section together with the task.

- `AGENTS.md` rules. Commit messages are `chg: …` / `fix: …` / `docs: …`, lower case, imperative, **without any trailer** (no `Co-Authored-By`, no `Signed-off-by`). History is linear: no merge commits.
- `make check` passes at the end of every task (gofmt, `go vet`, `golangci-lint`, tests with the race detector). `gocyclo` is limited to 25: split a function, never raise the limit, never `//nolint:gocyclo`.
- New behaviour comes with a test. Tests use no network but loopback and write only under `t.TempDir()`. docker is tested with fake executables first in `PATH` (and the module's fake engine); only `make e2e` and `make demo` touch a real docker.
- Everything the program prints, logs or sends is English.
- **Docs go with the task that changes the behaviour** (each task lists its pages); Task 10 only finishes the overview pages and the repository map. `docs/` is a Blume site: pages link by site route (`[State](/state#kept)`), never by `.md` path; a page has its title in the front matter and no `# ` heading. `make docs-build` passes in every task that touches `docs/`. `internal/server/openapi.json` changes in the task that changes a type (`TestOpenAPISchemasMatchTheTypes` enforces it).
- `keep_versions` is an integer from 0 to 20 (`spec.MaxKeepVersions`); 0 or absent is a service as today, and **nothing changes for it**: no path, compose project, config hash, content hash of a stored revision, digest of a stored release, or JSON of a stored row may change for a service without `keep_versions`.
- A slot name matches `^[a-z0-9][a-z0-9-]*$` and is at most 40 characters; it is made from the version by `state.SlotName` only. A unit is shown as `service@slot`, a plain service as `service`. In data the slot is always its own field: JSON key `slot`, omitted when empty; never a combined string.
- The module protocol number and the master–agent protocol number stay 1; `slot` and `slots` are optional fields. A module or agent that does not know them must be **refused**, never run as the plain service.
- Texts the spec fixes, verbatim: check `state` detail `service dev-static: module fake does not run several versions of a service (keep_versions)`; plan warning `service dev-static: kept version 5 is gone from the registry and is not kept`; history line `~ dev-static  7 (1a2b3c4) -> 8 (9f8e7d6), kept 7, 6 (was 6, 5)`.
- The schema of the store changes only by the new migration `internal/store/schema5.sql`; migrations 1–4 are frozen. Rows written before it read as plain services (slot `""`).
- Files a program keeps are written atomically (`internal/fsutil.WriteFileAtomic`). State documents never hold secret values. Builds are static (`CGO_ENABLED=0`).
- docker on the development machine: `make e2e` creates and removes only objects named `onedeploy-e2e…`, `make demo` only `onedeploy-demo*` (images under `onedeploy-demo/`), by exact name or anchored filter, **never with a prune**; **nothing is pulled** (`docker build --pull=false`; the base is `busybox:1.37` when present, else built from the host's static busybox). If either needs an image that is not there, or docker is not available, skip that step and say so in the task's report; never run `docker pull`.
- `make e2e` and `make demo` keep passing after every task (a service without `keep_versions` is untouched); only Task 9 has to run them.
- This release is 0.3.0. The repository keeps no version file and no changelog (the version is the tag, `make release-assets VERSION=…`); tagging and publishing are not part of this plan.

## Review Focus

1. An agent or a module of 0.2.0 that does not know `slot`: it must be refused, never run as the plain service. → Task 2 `TestRunRefusesASlotTheModuleDoesNotTake`; Task 4 `TestTaskWithSlotIsRefusedWhenTheModuleHasNoSlots`; Task 5 `TestKeepVersionsNeedsAModuleWithSlots`.
2. A kept version whose slot never came up (its release failed everywhere) must not enter `kept`, and a version released a moment ago must not drop out because the agent's report is still on its way. → Task 6 `TestKeptOfTheDesignExamples` (case "never released"); Task 7 `TestADoneReleaseIsNotedForTheNextPlan`.
3. A deployment interrupted between the first part of the release stage and the rest, then a master restart: the rest runs in the stored order and no slot is released twice. → Task 7 `TestResumeAfterTheFirstPartRunsTheRest`.
4. `keep_versions` lowered, set to 0, or added to a running plain service: surplus slots are removed, the plain service and the slots are different units (`-` old, `+` new), nothing is left behind on the host. → Task 5 `TestPlainToKeepVersionsAndBack`; Task 6 `TestKeptOfTheDesignExamples` (cases "keep_versions lowered", "keep_versions 0"); Task 4 `TestAgentRemovesTheThreePathsOfASlot`.
5. A state file with `kept: []` (keep none now) against one without the key (compute it): a hand-removed version must not come back, and an export applied unchanged must change nothing. → Task 1 `TestKeptEmptyIsNotAbsent`; Task 6 `TestFileKeptIsUsedAsWritten`, `TestTheDesiredRevisionPlannedAgainIsNothingToChange`.
6. Two versions whose slot names collide after sanitising (`1.2` and a tag written to equal its slot name): refused when the state is read and when a plan is built, never two versions in one directory. → Task 1 `TestSlotName`, `TestParseRefusesVersionsThatShareASlot`; Task 5 `TestVersionsThatShareASlotFailTheStateCheck`; Task 6 `TestComputedKeptThatSharesASlotFailsTheStateCheck`.

## File structure

| File | Responsibility |
|---|---|
| `internal/spec/spec.go` | `keep_versions` of a service and of its environment entry, `Resolved.KeepVersions` |
| `internal/state/state.go`, `diff.go`, `derive.go` | `keep_versions`, `kept`; equality, hash, diff, summary |
| `internal/state/unit.go` (new) | `Unit`, `SlotName`, `UnitName`, `Service.Units`, `Service.CheckSlots` |
| `pkg/module/protocol.go`, `run.go` | `Request.Slot`, `Description.Slots`, the SDK's checks of a slot |
| `cmd/onedeploy-docker/render.go`, `main.go` | compose project, label and alias of a slot; `slots: true` |
| `internal/testmods/fakemod`, `testmods.go` | the fake module with slots, and a build without them |
| `internal/api/api.go`, `internal/server/openapi.json` | `slot` on tasks, actions, steps, reports, log lines, sync rows |
| `internal/store/schema5.sql`, `agents.go`, `deployments.go`, `logs.go` | the `slot` column; `NoteReleased` |
| `internal/agent/local.go`, `executor.go`, `agent.go`, `journal.go` | paths, tasks, reports and journal lines of a slot |
| `internal/planner/checks.go`, `planner.go` | checks, asks and actions per unit |
| `internal/planner/kept.go` (new) | the `kept` of a target; the version that is gone |
| `internal/deployer/steps.go` | steps per unit; the first part of the release stage |
| `internal/server/status.go`, `plans.go` | sync per unit; the revision of a rollback |
| `internal/cli/cmd_plan.go`, `cmd_status.go`, `cmd_deployments.go`, `cmd_logs.go`, `cmd_apply.go`, `agent.go` | units in the output |
| `internal/notify/text.go` | units in the texts |

---

### Task 1: `keep_versions` and `kept` in the product file and the state; units

**Files:**
- Modify: `internal/spec/spec.go`, `internal/state/state.go`, `internal/state/diff.go`, `internal/state/derive.go`, `internal/server/openapi.json` (schema `Service`: `keep_versions`, `kept`; new schema `Kept`), `examples/onedeploy.yaml`, `examples/release.yaml`, `examples/state.yaml`
- Create: `internal/state/unit.go`, `internal/state/unit_test.go`
- Test: `internal/spec/spec_test.go`, `internal/state/state_test.go`, `diff_test.go`, `derive_test.go`; the tests that count the services of the examples (`spec_test.go`, `state_test.go`, and whatever else `go test ./...` shows)
- Docs: `docs/product-file.md` (keys of a service and of an environment, "How environments are merged", "Rules and errors"), `docs/state.md` (keys, "Rules and errors", "Deriving a state from a release", "Comparing two states"; anchors `#keep_versions`, `#kept`)

**Interfaces:**
- Produces:

```go
// package spec
const MaxKeepVersions = 20
// Service:     KeepVersions int  `yaml:"keep_versions,omitempty" json:"keep_versions,omitempty"`
// Environment: KeepVersions *int `yaml:"keep_versions,omitempty" json:"keep_versions,omitempty"` // present replaces the service's, 0 included
// Resolved:    KeepVersions int

// package state
type Kept struct {
	Version  string `yaml:"version" json:"version"`
	Revision string `yaml:"revision,omitempty" json:"revision,omitempty"`
	Modified bool   `yaml:"modified,omitempty" json:"modified,omitempty"`
}
// Service, after Artifact:
//	KeepVersions int    `yaml:"keep_versions,omitempty" json:"keep_versions,omitempty"`
//	Kept         []Kept `yaml:"kept,omitempty" json:"kept,omitempty"` // newest first; nil: the key is absent
func (s *State) ContentHashWithoutKept() string // ContentHash with every kept left out

// unit.go
type Unit struct {
	Service string
	Slot    string  // "" for a service without keep_versions
	Current bool    // the unit of artifact.version
	Spec    Service // the service with this unit's artifact; KeepVersions 0, Kept nil
}
func (u Unit) Name() string                 // UnitName(u.Service, u.Slot)
func UnitName(service, slot string) string  // "service", or "service@slot"
func SlotName(version string) string
func (s Service) Units(name string) []Unit  // the current version first, then kept in order
func (s Service) CheckSlots() error         // two versions of the service share a slot name
```

- [ ] **Step 1: Write the failing tests**

```go
// spec_test.go
const keepDoc = "product: p\ndefaults: {module: docker}\nservices:\n  web:\n    artifact: {ref: shop/web}\n    keep_versions: 2\n" +
	"    environments:\n      testing: {}\n      production: {keep_versions: 3}\n      staging: {keep_versions: 0}\n"

func TestKeepVersionsOfAnEnvironmentReplacesTheServices(t *testing.T) {
	f, err := Parse([]byte(keepDoc))
	if err != nil { t.Fatal(err) }
	for env, want := range map[string]int{"testing": 2, "production": 3, "staging": 0} {
		r, _ := f.Resolve(env)
		if r["web"].KeepVersions != want { t.Errorf("%s: %d, want %d", env, r["web"].KeepVersions, want) }
	}
}
// TestKeepVersionsRange: 21 on the service -> `.onedeploy.yaml: service "web": keep_versions must be between 0 and 20, got 21`;
// -1 on an environment -> `.onedeploy.yaml: service "web": environment "testing": keep_versions must be between 0 and 20, got -1`.

// state_test.go — `head` is the file's constant (service "s" at version "1"); the errors of Parse, each prefixed
// "state: service \"s\": "
//	kept without keep_versions            -> kept needs keep_versions
//	3 entries, keep_versions: 2           -> kept lists 3 versions, keep_versions is 2
//	"7" twice                             -> kept version "7" is repeated
//	a kept version equal to the artifact's -> kept version "1" is the version of the artifact
//	keep_versions: 21                     -> keep_versions must be between 0 and 20, got 21
//	- { version: 7 }                      -> "line N: kept version must be a quoted string, got \"7\""
//	- { version: "7", colour: red }       -> "line N: kept: unknown key \"colour\""
func TestKeptEmptyIsNotAbsent(t *testing.T) {
	with, err1 := Parse([]byte(head + "    keep_versions: 2\n    kept: []\n"))
	without, err2 := Parse([]byte(head + "    keep_versions: 2\n"))
	if err1 != nil || err2 != nil { t.Fatal(err1, err2) }
	if k := with.Services["s"].Kept; k == nil || len(k) != 0 { t.Errorf("kept: [] reads as %#v", k) }
	if k := without.Services["s"].Kept; k != nil { t.Errorf("no key reads as %#v", k) }
}
// TestStateWithKeptRoundTrips: a state with keep_versions 2 and kept "7" (with a revision) and "6" is written by
// YAML() and read again by Parse into an equal state (the versions stay quoted strings): a revision is stored so.
// TestKeptCountsInEqualAndHash: services that differ in keep_versions, or in the versions of kept, are not Equal and
// hash differently; kept that differs only in revision/modified is Equal and hashes the same; ContentHashWithoutKept
// is the same for "kept 7, 6" and "kept 6"; a state of one service without keep_versions has the ContentHash it had
// before this task (a literal in the test: run the test on the unchanged code once to take it).

// diff_test.go
// TestSummaryOfKept: Fields are "keep_versions" and "kept"; the summaries are exactly
//	~ dev-static  7 (1a2b3c4) -> 8 (9f8e7d6), kept 7, 6 (was 6, 5)
//	~ dev-static  kept none (was 7)
//	~ dev-static  keep_versions 1 (was 2), kept 7 (was 7, 6)

// unit_test.go
func TestSlotName(t *testing.T) {
	h := func(v string) string { s := sha256.Sum256([]byte(v)); return hex.EncodeToString(s[:])[:8] }
	for v, want := range map[string]string{
		"8": "8", "1-hotfix": "1-hotfix", "1.2.3": "1-2-3-" + h("1.2.3"), "V2": "v2-" + h("V2"),
		"_x": "x-" + h("_x"), "...": "v-" + h("..."),
		strings.Repeat("a", 41): strings.Repeat("a", 31) + "-" + h(strings.Repeat("a", 41)),
	} {
		got := SlotName(v)
		if got != want || names.Check("slot", got) != nil { t.Errorf("%q: %q, want %q", v, got, want) }
	}
	if SlotName("1.2") == SlotName("1-2") || SlotName("V1") == SlotName("v1") { t.Error("different versions share a slot") }
}
func TestUnits(t *testing.T) {
	plain := Service{Module: "m", Artifact: Artifact{Ref: "r", Version: "8"}}
	if u := plain.Units("web"); len(u) != 1 || u[0].Slot != "" || u[0].Name() != "web" || !u[0].Current { t.Fatalf("%+v", u) }
	svc := plain
	svc.KeepVersions, svc.Kept = 2, []Kept{{Version: "7", Revision: "r7"}, {Version: "6"}}
	u := svc.Units("web")
	// want names web@8, web@7, web@6; only u[0].Current; u[1].Spec.Artifact == {r, 7, r7}; every Spec has
	// KeepVersions 0 and Kept nil; u[1].Spec.SameRelease(u[1].Spec of a service whose kept is another list) is true;
	// a keep_versions service with no kept has the one unit web@8.
}
func TestParseRefusesVersionsThatShareASlot(t *testing.T) {
	slot := SlotName("1.2")
	doc := fmt.Sprintf("format: 1\nproduct: p\nenvironment: e\nservices:\n  s:\n    module: docker\n"+
		"    artifact: {ref: r, version: \"1.2\"}\n    keep_versions: 1\n    kept: [{version: %q}]\n", slot)
	_, err := Parse([]byte(doc))
	want := fmt.Sprintf(`state: service "s": versions "1.2" and %q share the slot %q`, slot, slot)
	if err == nil || err.Error() != want { t.Fatalf("%v", err) }
}
// derive_test.go — TestDeriveCopiesKeepVersions: the derived service has KeepVersions of the resolved one and Kept nil.
```

- [ ] **Step 2: Run them** — `go test ./internal/spec/ ./internal/state/` — FAIL (unknown fields and functions).

- [ ] **Step 3: Implement.**
  - `spec`: the two keys, the range check in `validateService` (service, then each environment), `resolveService` (the environment's pointer replaces the service's value).
  - `state.Kept.UnmarshalYAML` reads strictly, like `Artifact.UnmarshalYAML` (mapping, known keys, `version` a quoted string). `validate`: the range, then the four `kept` errors in the order of the test list, each version by `names.CheckArtifact("kept.version", v)`, then `CheckSlots`. `Parse` must leave an empty non-nil `Kept` as it is.
  - `content()` adds `keep_versions` only when it is above 0 and `kept` (the versions, a list) only when it is not empty; `Equal` compares both the same way. `changedFields` adds `keep_versions` and `kept`. `Summary` renders the field `kept` as `kept <versions, ", "> (was <versions>)` with `none` for an empty list, and `keep_versions` as `keep_versions <to> (was <from>)`; create, remove and none lines are unchanged.
  - `SlotName`: the version itself when `names.Check("slot", v)` passes; otherwise lower-case it, replace every rune outside `[a-z0-9-]` by one `-`, trim leading `-`, cut to 31 bytes, use `v` when nothing is left, and append `-` and the first 8 hex characters of the sha256 of the original version.
  - `Units`: a service with `KeepVersions == 0` is one unit with slot `""`; otherwise the current version and every `Kept` entry, each with slot `SlotName(version)` and a `Spec` whose artifact is `{ref of the service, version, revision, modified}` of that entry.
  - `Derive` copies `KeepVersions`.
- [ ] **Step 4: Examples and OpenAPI.** Add the spec's service `dev-static` (same `artifact.ref` as `dev`, `keep_versions: 2`, `production: { keep_versions: 3 }`) to `examples/onedeploy.yaml` and to `spec:` of `examples/release.yaml`, and to `examples/state.yaml` with `keep_versions: 2` and `kept: [{version: "13", revision: …}, {version: "12"}]` (the state's `dev` is at 14). Fix the tests that count services. Add the properties and the `Kept` schema to `openapi.json`.
- [ ] **Step 5: Docs** — the pages above; `docs/state.md` says that `kept` is written by the master and where a person writes it (link to `/plan-and-apply#versions-side-by-side`, written in Task 6).
- [ ] **Step 6: Run** — `go test ./internal/spec/ ./internal/state/ ./internal/server/ ./internal/cli/ ./internal/release/ ./internal/store/` PASS; `make check`; `make docs-build`.
- [ ] **Step 7: Commit** — `git commit -m "chg: add keep_versions and kept to the product file and the state"`.

---

### Task 2: The slot in the module protocol, the docker module and the fake module

**Files:**
- Modify: `pkg/module/protocol.go`, `pkg/module/run.go`, `pkg/module/wire_test.go` + `testdata/request.json`, `testdata/description.json` (`go test ./pkg/module -run TestWireFormat -update`), `cmd/onedeploy-docker/main.go`, `render.go`, `internal/testmods/fakemod/main.go`, `internal/testmods/testmods.go`, `internal/server/openapi.json` (schema `ModuleDescription`: `slots`)
- Test: `pkg/module/run_test.go`, `cmd/onedeploy-docker/render_test.go`, `commands_test.go`, `internal/modules/modules_test.go`
- Docs: `docs/module-protocol.md` ("The request": `slot`; "describe": `slots`; "The rules a module keeps": everything a module names by the service on the host includes the slot; `dir` and `secrets_dir` are the slot's own), `docs/modules/docker.md` ("What the module builds": project, "Labels", "Networks and the alias", "keep_images", "Known limits")

**Interfaces:**
- Produces:

```go
// package module
// Description: Slots bool `json:"slots,omitempty"` // the module runs several versions of a service side by side
// Request, after Service: Slot string `json:"slot,omitempty"` // the version's slot; "" for an ordinary service

// package testmods
func BuildFakeNoSlots() (string, error) // onedeploy-fake built with -ldflags "-X main.slots=false": describe has no slots
```

- docker: compose project `<product>_<environment>_<service>_<slot>` with a slot, unchanged without; label `io.onedeploy.slot` only with a slot; network alias `<service>-<slot>` with a slot (the alias is the one other thing the module names by the service: without this every version would answer to one DNS name); `describe` says `slots: true`. Nothing else names the service: the lock, `state.json`, the compose and env files live in `dir`, which is the slot's own. `keep_images` is unchanged: slots share the local images of a ref, and docker refuses to remove an image a container of another slot uses (logged, as today).
- fake: `describe` has `slots: true` unless built by `BuildFakeNoSlots`; with a slot the line in `<dir>/calls` and on stderr names `<service>@<slot>` instead of `<service>`.

- [ ] **Step 1: Write the failing tests**

```go
// pkg/module/run_test.go — run(m, stdin, args...) is the file's helper: exit code, stdout, stderr.
func TestRunChecksTheSlot(t *testing.T) {
	ok := func(context.Context, Request, io.Writer) CheckResponse { return CheckResponse{} }
	m := Module{Description: Description{Name: "t", Slots: true}, Check: ok}
	if code, _, _ := run(m, `{"protocol":1,"dir":"/d","slot":"7"}`, "check"); code != 0 { t.Fatal(code) }
	code, _, stderr := run(m, `{"protocol":1,"dir":"/d","slot":"A_b"}`, "check")
	// code 2; stderr: invalid request: "slot" must match ^[a-z0-9][a-z0-9-]*$ and be at most 40 characters, got "A_b"
}
func TestRunRefusesASlotTheModuleDoesNotTake(t *testing.T) {
	called := false
	m := Module{Description: Description{Name: "t"}, Release: func(context.Context, Request, io.Writer) Response { called = true; return Response{} }}
	code, stdout, stderr := run(m, `{"protocol":1,"dir":"`+t.TempDir()+`","slot":"7"}`, "release")
	// code 2; stdout empty; !called; stderr: invalid request: module t does not run several versions of a service: it takes no "slot"
	// the same for check, prepare, remove and status.
}

// cmd/onedeploy-docker/render_test.go
func TestProjectNameOfASlot(t *testing.T) {
	req := testRequest(); req.Slot = "7"
	if got := project(req); got != "crafter_testing_dev_7" { t.Errorf("project %q", got) }
}
// TestRenderOfASlot: with Slot "7" and params.networks [crafter] the compose text has the label
// io.onedeploy.slot: "7" and the alias dev-7 (not dev); its Hash differs from the plain request's.
// TestRenderGolden stays as it is: without a slot the compose text has no slot label and the same hash.
// commands_test.go — TestReleaseOfTwoSlotsUsesTwoProjects: with the fake engine, releases of slot "1"
// (version 1) and slot "2" (version 2) into two dirs leave one serving container in each of
// crafter_testing_dev_1 and crafter_testing_dev_2; remove of slot "1" leaves the other untouched.
// TestDescribeSaysSlots: the description main registers has Slots true.

// internal/modules/modules_test.go — TestFakeWithoutSlots: Load from BuildFake() has Slots true,
// from BuildFakeNoSlots() false.
```

- [ ] **Step 2: Run them** — `go test ./pkg/module/ ./cmd/onedeploy-docker/ ./internal/modules/` — FAIL.
- [ ] **Step 3: Implement.** In `serve`, after `checkPaths`: the slot's pattern, then the refusal when `m.Description.Slots` is false (pass the description to `serve`); both exit 2 before the lock and the command, like a bad `dir`. The SDK keeps its own copy of the pattern (it imports nothing internal). docker: `project`, `composeText` (label, alias), `Description.Slots`. fake: `var slots = "true"`, the unit in its two lines; `BuildFakeNoSlots` builds once per test binary into its own directory, like `BuildFake`.
- [ ] **Step 4: Golden files, OpenAPI, docs** — set `Slot: "14"` and `Slots: true` in `wireMessages` and rewrite the two golden files; `openapi.json`; the pages above. `docs/modules/docker.md` says in "Known limits" that a proxy finds the version of a slot by the label `io.onedeploy.version`, and that `volumes` and published names in `params` are the same for every slot.
- [ ] **Step 5: Run** — the packages above and `./internal/server/` PASS; `make check`; `make docs-build`.
- [ ] **Step 6: Commit** — `git commit -m "chg: add the slot to the module protocol, the docker module and the fake module"`.

---

### Task 3: The slot in the API and the store

**Files:**
- Create: `internal/store/schema5.sql`
- Modify: `internal/api/api.go`, `internal/store/store.go` (embed and list migration 5), `agents.go`, `deployments.go` (`stepColumns`, `upsertStep`, `steps`), `logs.go`, `internal/server/agentapi.go` (`agentStatus`, `checkReported`), `internal/server/deployments.go` (the log lines), `internal/server/notifications.go` and `internal/deployer/deployer.go`, `steps.go` (new signatures, slot `""` for now), `internal/server/openapi.json`
- Test: `internal/store/store_test.go`, `agents_test.go`, `deployments_test.go`, `logs_test.go`, `internal/server/agentapi_test.go`, `internal/deployer/deployer_test.go` (`flakyStore.AppendLog`)
- Docs: `docs/api.md` ("Plan" and "Apply and follow": an action, a step and a log line may carry `slot`; "The agents' side": a task and a reported service; "The master-agent protocol": the field is optional and the number stays 1), `docs/server.md` ("Running the master": a database of 0.2.0 is migrated at the first start; an older program then refuses it), `docs/development.md` (the rule on migrations names `schema5.sql`)

**Interfaces:**
- Consumes: `names.Check("slot", …)`.
- Produces:

```go
// package api — one new field each, after Service:
//	Slot string `json:"slot,omitempty"` // the slot of a version of a keep_versions service; empty for an ordinary service
// on Task, Action, Step, ServiceStatus, DeploymentLogLine, ServiceSync, LeftService.

// package store
type LogRow struct { Seq int; Time time.Time; Agent, Service, Slot string; Text string }
func (s *Store) AppendLog(deploymentID int64, agent, service, slot string, lines []api.LogLine) error
func (s *Store) LogTail(deploymentID int64, agent, service, slot string, n int) ([]LogRow, error)
// ReplaceAgentServices and AgentServices carry ServiceStatus.Slot (ordered by agent, service, slot);
// steps carry Step.Slot; AppendTaskLog stores the slot of the task with its lines.
```

- `schema5.sql`: `ALTER TABLE steps ADD COLUMN slot TEXT NOT NULL DEFAULT ''`; the same for `logs`; `agent_services` is created again with the column `slot TEXT NOT NULL DEFAULT ''` after `service` and the primary key `(agent, product, environment, service, slot)`, its rows copied with slot `''`, the old table dropped, the new one renamed.

- [ ] **Step 1: Write the failing tests**

```go
// store_test.go
// TestOpenCreatesSchema expects version 5; the tests of a newer schema use version 6.
func TestMigrationFrom4KeepsTheRows(t *testing.T) {
	path := databaseOf010(t, 4) // the file's helper: migrations 1 to 4 as written, schema_version 4
	// with sql.Open on the same file, INSERT one agent web1, one agent_services row (crafter, testing, web),
	// one plan, one deployment 1 with one step and one log line of web; close it
	st, err := Open(path)
	if err != nil { t.Fatal(err) }
	svcs, _ := st.AgentServices("crafter", "testing")
	d, _ := st.Deployment(1)
	rows, _ := st.Log(1, 0, 0)
	if len(svcs["web1"]) != 1 || svcs["web1"][0].Slot != "" || svcs["web1"][0].Service != "web" { t.Errorf("services: %+v", svcs) }
	if len(d.Steps) != 1 || d.Steps[0].Slot != "" || len(rows) != 1 || rows[0].Slot != "" { t.Errorf("steps %+v, log %+v", d.Steps, rows) }
	// a second report of web1 with (web, "") and (web, "7") is stored: the new primary key is in force.
}
// agents_test.go — TestAgentServicesKeepSlotsApart: a report with (web, ""), (web, "7"), (web, "8") is stored and
// read back as three rows in that order, each with its own Released.
// deployments_test.go — TestStepsKeepTheSlot: a step with Slot "7" reads back with it, also after SetStep.
// logs_test.go — TestLogTailOfASlot: lines appended for (a, web, "7") and (a, web, "8"): LogTail(…, "web", "7", 10)
// returns only the first; Log returns Slot on every row; AppendTaskLog of a task with Slot "7" stores slot "7".
// agentapi_test.go — TestStatusReportWithSlots: a report with (web, "") and (web, "7") is 200; (web, "7") twice is
// 400 `service crafter/testing/web@7 is in the report twice`; Slot "A_b" is 400 and holds `slot name "A_b"`.
```

- [ ] **Step 2: Run them** — `go test ./internal/store/ ./internal/server/` — FAIL.
- [ ] **Step 3: Implement** — the migration, the queries, the fields; `agentStatus` keys "seen" by `pair/` + `state.UnitName(service, slot)`; every caller of the changed signatures passes `""` (the deployer passes the slot in Task 7).
- [ ] **Step 4: OpenAPI and docs** — the `slot` property on the seven schemas; the pages above.
- [ ] **Step 5: Run** — `go test ./internal/store/ ./internal/server/... ./internal/deployer/ ./internal/api/` PASS; `make check`; `make docs-build`.
- [ ] **Step 6: Commit** — `git commit -m "chg: carry the slot in the api and the store"`.

---

### Task 4: The agent runs slots

**Files:**
- Modify: `internal/agent/local.go`, `executor.go`, `agent.go`, `journal.go`, `secretfiles.go` (callers), `internal/cli/agent.go` (`printJournal`)
- Test: `internal/agent/agent_test.go`, `executor_test.go`, `journal_test.go`, `secrets_test.go`, `internal/cli/agent_test.go`
- Docs: `docs/agent.md` ("The state directory": the three paths of a slot; "The journal": `slot`), `docs/cli.md` (`onedeploy agent history`), `docs/history.md` ("The agent's journal")

**Interfaces:**
- Consumes: `api.Task.Slot`, `api.ServiceStatus.Slot`, `module.Request.Slot`, `modules.Info.Slots`, `state.UnitName`, `testmods.BuildFakeNoSlots`.
- Produces: the paths `services/<product>/<environment>/<service>@<slot>/`, `…@<slot>.json`, `…@<slot>.secrets/`; `JournalEntry.Slot string` (`json:"slot,omitempty"`, after `service`).

```go
// local.go — every path of a service takes the slot ("" = the paths of today):
func (l local) serviceDir(p api.Pair, service, slot string) string
func (l local) secretsDir(p api.Pair, service, slot string) string
func (l local) servicePath(p api.Pair, service, slot string) string
func (l local) readService(p api.Pair, service, slot string) (*serviceFile, error)
func (l local) writeService(p api.Pair, service, slot string, f *serviceFile) error
type unit struct{ service, slot string }
func (l local) units(p api.Pair) ([]unit, error) // replaces services: every <service>.json and <service>@<slot>.json, by service, then slot
```

- [ ] **Step 1: Write the failing tests** (`slotTask(kind, slot, version)` is `releaseTask` with `Kind` and `Slot` set)

```go
func TestAgentRunsASlotBesideThePlainService(t *testing.T) {
	// release web (plain, version 1), then web slot "7" (version 7)
	// state/services/crafter/testing/ has web/released, web.json, web@7/released, web@7.json;
	// web@7/calls holds "release web@7 7";
	// the master's AgentServices("crafter","testing")["web1"] has two rows: (web, "", version 1), (web, "7", version 7).
}
func TestAgentRemovesTheThreePathsOfASlot(t *testing.T) {
	// release slot "7", create web@7.secrets/x/1 by hand, then remove with Slot "7":
	// web@7, web@7.json and web@7.secrets are gone; a plain web released before is untouched;
	// the journal's newest entry is {Action: "remove", Service: "web", Slot: "7", OK: true}.
}
func TestTaskWithSlotIsRefusedWhenTheModuleHasNoSlots(t *testing.T) {
	// the agent's modules directory is testmods.BuildFakeNoSlots()
	r := m.run(slotTask("release", "7", "7"), nil)
	// !r.OK; r.Error == "service web: module fake does not run several versions of a service (keep_versions)";
	// neither web@7 nor web exists below state/services/crafter/testing (the module was not called);
	// the same error for kinds check, prepare and status.
}
func TestAgentRefusesABadSlotName(t *testing.T) {
	// Slot "../x": !r.OK, r.Error holds `slot name "../x"`; nothing is created outside the pair's directory.
}
// internal/cli/agent_test.go — TestAgentHistoryNamesTheSlot: the SERVICE column is crafter/testing/web@7.
```

- [ ] **Step 2: Run them** — `go test ./internal/agent/ ./internal/cli/ -run 'Slot|ThreePaths'` — FAIL.
- [ ] **Step 3: Implement.** `checkNames` checks a non-empty slot by `names.Check("slot", …)`. `withSpec` refuses a task with a slot whose loaded module has `Slots` false, before anything is written or called, with the text of the test (the service and the module by name). `request` sets `Slot`, `Dir` and `SecretsDir` of the unit. `remove` deletes the unit's three paths. `reportStatus` reports every unit of `units`, with `Slot`. `journalEntry`, `releasedBefore`, `journalInterrupted` and the log attributes use the unit (`service` attribute: `product/environment/` + `state.UnitName`). A file name whose service or slot part breaks the naming rule is skipped by `units`, as a bad name is today.
- [ ] **Step 4: Docs** — the pages above.
- [ ] **Step 5: Run** — `go test ./internal/agent/ ./internal/cli/` PASS; `make check`; `make docs-build`.
- [ ] **Step 6: Commit** — `git commit -m "chg: run the slots of a service on the agent"`.

---

### Task 5: Plans per unit

The planner takes the target's `kept` as it is given (Task 6 computes it); in this task a `kept` comes only from a state file.

**Files:**
- Modify: `internal/planner/checks.go`, `planner.go`
- Test: `internal/planner/fixture_test.go`, `planner_test.go`, `checks_test.go`
- Docs: `docs/plan-and-apply.md` ("How a plan is made": a `keep_versions` service is checked, asked about and acted on per version; the four signs per slot; a service that gets or loses `keep_versions` is `-` and `+`; "The checks": `state` fails when the module has no `slots`, with the compatibility note: master, agents and modules of 0.3.0)

**Interfaces:**
- Consumes: `Service.Units`, `Service.CheckSlots`, `Unit`, `module.Description.Slots`, `api.Task.Slot`, `api.Action.Slot`, `api.ServiceStatus.Slot`.
- Produces: `key struct{ agent, service, slot string }`; `build.units map[string][]state.Unit` (by service) and `build.runnable map[string][]state.Unit` (by agent); `func (b *build) action(agent string, u state.Unit, from *state.Service) (api.Action, bool)`. Actions carry `Slot`, and `From`/`To` are unit specs; within an agent they are ordered by service, then the target's units in their order (current, kept), then the units to remove by slot.

- [ ] **Step 1: Extend the fixture.** `slotModule()` is `fakeModule()` with `Slots: true`. `fakeRunner.set` and `fixture.reports` take a unit name (`static`, `static@7`) and split it at `@`. `keepState(version string, keep int, kept string) string` is a state of shop/prod with the one service `static` (module fake, `img/web`, `params: {port: 80}`), `keep_versions: keep`, and the key `kept: <kept>` when `kept` is not `""`. `describeActions` prints unit names.
- [ ] **Step 2: Write the failing tests**

```go
func TestActionsPerUnit(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", nil, slotModule())
	u := parseState(t, keepState("8", 2, `[{version: "7"}, {version: "6"}]`)).Services["static"].Units("static")
	old := parseState(t, keepState("5", 2, "")).Services["static"].Units("static")[0].Spec // the unit of version 5
	f.reports(t, "a", map[string]*state.Service{"static@7": &u[1].Spec, "static@6": &u[2].Spec, "static@5": &old})
	f.run.set("a", "static@7", "status", converged())
	f.run.set("a", "static@6", "status", presentNotConverged())
	p := f.build(t, fileSource(keepState("8", 2, `[{version: "7"}, {version: "6"}]`)))
	want := "a/static@8:create[] a/static@7:none[] a/static@6:update[health] a/static@5:remove[]"
	// describeActions(p) == want; p.Status == "ready"; every task the runner got has Slot set and a Spec with
	// KeepVersions 0 and the artifact version of its slot; no task was run for static@5.
}
func TestKeepVersionsNeedsAModuleWithSlots(t *testing.T) {
	f := newFixture(t)
	f.agent(t, "a", nil, fakeModule())
	f.agent(t, "b", nil, fakeModule())
	p := f.build(t, fileSource(keepState("8", 2, "")))
	wantCheck(t, p, "state", "service static: module fake does not run several versions of a service (keep_versions)")
	// one detail for two agents; p.Status == "failed"; the runner got no task.
}
func TestPlainToKeepVersionsAndBack(t *testing.T) {
	// reported: plain static at 7, converged. Target keepState("8", 2, ""): "a/static@8:create[] a/static:remove[]".
	// reported: static@8 and static@7, converged. Target: the same service without keep_versions at 9:
	// "a/static:create[] a/static@7:remove[] a/static@8:remove[]".
}
func TestVersionsThatShareASlotFailTheStateCheck(t *testing.T) {
	// a target built in memory (not parsed): version "1.2", kept [SlotName("1.2")], saved as a failed plan's target
	// and planned with Source{Kind: "retry"}: check state has
	// `service static: versions "1.2" and "<slot>" share the slot "<slot>"`; no task runs for static.
}
// (Task 6 adds the way a release reaches this: TestComputedKeptThatSharesASlotFailsTheStateCheck.)
// checks_test.go — TestRevisionsPerUnit: the check of static@7 answers revision "r7": the target's kept entry of 7
// gets Revision "r7", the artifact of the service keeps its own; a kept entry that names another revision gives
// `service static@7 on a: the artifact is built from r7, the state says x`.
```

- [ ] **Step 3: Run them** — `go test ./internal/planner/` — FAIL.
- [ ] **Step 4: Implement.** `newBuild` fills `units`. `checkModules` keeps its per-service checks (installed, schema) and adds, once per service whatever the number of agents, the `slots` detail and the `CheckSlots` detail (`service <name>: <error>`); a service that fails any of them is not asked about. `ask`/`askOne` run check and status per unit with the unit's `Spec` and `Slot`; details and warnings about a unit name it by `Unit.Name()`. `checkRevisions` works per unit and writes a found revision to the artifact (current unit) or to the kept entry. `actions` keys the reports by (service, slot) and removes every reported unit the target does not place on that agent. Keep every function under the complexity limit: one helper per concern.
- [ ] **Step 5: Docs** — the page above.
- [ ] **Step 6: Run** — `go test ./internal/planner/ ./internal/server/ ./internal/reconciler/` PASS; `make check`; `make docs-build`.
- [ ] **Step 7: Commit** — `git commit -m "chg: plan every version of a keep_versions service as its own unit"`.

---

### Task 6: The master computes `kept`

**Files:**
- Create: `internal/planner/kept.go`, `internal/planner/kept_test.go`
- Modify: `internal/planner/planner.go` (`Prepare`), `checks.go` (`askOne`/`checkAnswer`: a missing artifact of a kept unit), `internal/server/plans.go` (`rollbackTarget`)
, `internal/reconciler/reconciler_test.go`
- Docs: `docs/plan-and-apply.md` (new section "Versions side by side", anchor `#versions-side-by-side`: the table of sources, the rule with the spec's examples table, a kept version that is gone, removing a kept version by hand with `state get` / `kept: []` / `plan -f`, and that a file keeps `kept` as written: delete the key to have it computed; "Warnings"; "Rollback"; "The manual mode"), `docs/state.md` (link), `docs/automation.md` (one sentence: automation gets `kept` by the same rule)

**Interfaces:**
- Consumes: Task 5's `build`, `key`, `action`; `store.AgentServices`; `State.ContentHashWithoutKept`.
- Produces:

```go
// keptOf is the kept list of a target service by the rule of the design. base is the same service in the
// desired revision (nil when there is none); released reports whether an agent recorded a successful
// release of the slot of that version.
func keptOf(target state.Service, base *state.Service, released func(version string) bool) []state.Kept
// keep sets Kept of every service of the target: for kinds auto, latest, release and revision always by keptOf
// (what the source wrote is dropped); for file by keptOf only where Kept is nil; for retry nothing.
func (p *Planner) keep(t *target, kind string, desired *store.RevisionRow, reports map[string][]api.ServiceStatus)
// dropGone drops from the target every kept version whose check answered missing on an agent where its unit
// would be created or updated, with the warning; a missing answer where the unit is converged and recorded
// as the same release is ignored.
func (b *build) dropGone(reports map[string][]api.ServiceStatus)
```

- [ ] **Step 1: Write the failing tests.** The fixture gets `keepRelease(t, version string, keep int) int`: an accepted release whose product file has the one service `static` with the module, ref and params of `keepState`, `keep_versions: keep`, in prod, and the artifact `img/web` at the version.

```go
func TestKeptOfTheDesignExamples(t *testing.T) {
	svc := func(ref, version string, keep int, kept ...string) *state.Service { … } // kept entries carry Revision "r"+version
	all := func(string) bool { return true }
	for _, c := range []struct {
		name         string
		base, target *state.Service
		released     func(string) bool
		want         string // the versions, space separated
	}{
		{"no revision", nil, svc("img", "8", 2), all, ""},
		{"a new version", svc("img", "7", 2, "6", "5"), svc("img", "8", 2), all, "7 6"},
		{"params changed", svc("img", "8", 2, "7", "6"), svc("img", "8", 2), all, "7 6"},
		{"rollback", svc("img", "8", 2, "7", "6"), svc("img", "7", 2), all, "8 6"},
		{"keep_versions lowered", svc("img", "8", 2, "7", "6"), svc("img", "9", 1), all, "8"},
		{"keep_versions 0", svc("img", "8", 2, "7", "6"), svc("img", "9", 0), all, ""},
		{"never released", svc("img", "8", 2, "7", "6"), svc("img", "9", 2), func(v string) bool { return v != "8" }, "7 6"},
		{"the base was plain", svc("img", "8", 0), svc("img", "9", 2), all, ""},
		{"another ref", svc("other", "8", 2, "7"), svc("img", "9", 2), all, ""},
	} { /* versions(keptOf(*c.target, c.base, c.released)) == c.want */ }
	// "a new version": the entry of 7 has the revision and the modified mark of the base's artifact, the entry of 6 those of the base's kept entry.
}
func TestReleaseTargetGetsKept(t *testing.T) {
	// desired: keepState("7", 2, `[{version: "6"}, {version: "5"}]`); agent a reports static@7, @6, @5 released
	// (converged); a release whose product file gives static keep_versions 2 at version 8:
	// the plan's target has kept 7, 6; actions "a/static@8:create[] a/static@7:none[] a/static@6:none[] a/static@5:remove[]".
	// The same with no report of static@7 (its release never succeeded): kept 6, 5, and no action for static@7.
}
func TestRevisionSourceIgnoresItsOwnKept(t *testing.T) {
	// revisions: 1 = (7, kept 6), 2 = (8, kept 7, 6), all reported. Source revision 1: target 7 with kept 8, 6.
}
func TestFileKeptIsUsedAsWritten(t *testing.T) {
	// desired (8, kept 7, 6), all reported.
	// file (8, keep 2, kept: [])            -> kept none: "…static@8:none[] …static@6:remove[] …static@7:remove[]"
	// file (8, keep 2, no key)              -> kept 7, 6 (computed)
	// file (8, keep 2, kept: [{version: "4"}]) -> kept 4, never reported: "…static@4:create[] …"
}
func TestTheDesiredRevisionPlannedAgainIsNothingToChange(t *testing.T) {
	// desired (8, kept 7, 6) recorded from release N, every unit reported and converged:
	// f.p.Build(…, Source{Kind: SourceRelease, Release: N}, …) returns nil, nil.
}
func TestKeptVersionGoneFromTheRegistry(t *testing.T) {
	// desired (8, kept 7, 6); agents a and b; a reports all three converged; b reports none (a new host).
	// The check of static@6 answers Missing on both. Planned from a file without the key kept:
	// -> warning exactly "service static: kept version 6 is gone from the registry and is not kept" (once);
	//    check artifact ok; the target's kept is 7; a/static@6:remove[]; b gets static@8 and static@7 created.
	// With b reporting all three converged too, Build returns nil (nothing to change): the answer is ignored.
	// A check of static@6 that fails otherwise (res.OK false, not missing) fails check artifact as before.
	// Missing for the current unit static@8 fails check artifact as before.
}
func TestComputedKeptThatSharesASlotFailsTheStateCheck(t *testing.T) {
	// desired: static at "1.2", reported and converged; a release with static at the version state.SlotName("1.2"):
	// the computed kept is "1.2"; the plan is failed by check state with
	// `service static: versions "<slot>" and "1.2" share the slot "<slot>"`; no task runs for static.
}
// internal/reconciler/reconciler_test.go — TestAutomationSettlesOnAKeepVersionsService: automation applies a release
// whose product file gives static keep_versions 2 over a desired (7, kept 6); once the units are reported and
// converged, the next cycles build no plan and start no deployment (the derived target has no kept of its own:
// it must not read as a change forever).
// internal/server/rollback_test.go — TestRollbackPicksWithoutComparingKept: revisions 1 (7, kept none),
// 2 (8, kept 7), 3 (8, kept none; a hand-removed version), each applied by a deployment:
// a rollback without a revision goes to 1, not to 2 (2 differs from the desired one only in kept).
```

- [ ] **Step 2: Run them** — `go test ./internal/planner/ ./internal/server/ -run 'Kept|Rollback|NothingToChange|Gone'` — FAIL.
- [ ] **Step 3: Implement.**
  - `keptOf`: an empty list when the target has `KeepVersions` 0. The base counts only when it exists, has the target's `artifact.ref` and `KeepVersions` above 0. Candidates: the base's version, then its kept, in order; a candidate stays when `released(version)`; the result is the first `KeepVersions` of those left, without the target's version and without repeats.
  - `released` for a service: some agent's stored report of the pair has that service with slot `state.SlotName(version)` and a `Released` of that version.
  - `Prepare` reads the reports before the target is completed, calls `keep`, and after `ask` calls `dropGone` (before `checkRevisions`), then reads the reports again for the actions as today. A kept unit's `missing` answer adds no detail by itself (`answers.missing bool`); `dropGone` decides with `b.action`; a dropped version leaves `units`, `runnable` and the answers, and is not replaced by an older one.
  - `rollbackTarget` compares `ContentHashWithoutKept()` of the revisions' states instead of the stored hashes.
- [ ] **Step 4: Docs** — the pages above.
- [ ] **Step 5: Run** — `go test ./internal/planner/ ./internal/server/ ./internal/reconciler/` PASS; `make check`; `make docs-build`.
- [ ] **Step 6: Commit** — `git commit -m "chg: compute the kept versions of a target"`.

---

### Task 7: The deployer: steps per unit, the new version first

**Files:**
- Modify: `internal/deployer/steps.go`, `deployer.go` (`Store`), `internal/store/agents.go`
- Test: `internal/deployer/deployer_test.go`, `internal/store/agents_test.go`
- Docs: `docs/plan-and-apply.md` ("Apply: the deployment": the two parts of the release stage and why; "What a failure leaves behind": slots already created stay, they are in the recorded revision)

**Interfaces:**
- Consumes: `api.Step.Slot`, `api.Task.Slot`, `api.Action.Slot`, `store.AppendLog(…, slot, …)`, `state.SlotName`, `state.UnitName`.
- Produces:

```go
// buildSteps: stage prepare as today (one step per unit to create or update). Stage release:
// first the release steps of the units to create or update that are the current version of a keep_versions
// service of the target (a.Slot == state.SlotName(target.Services[a.Service].Artifact.Version)), agent by
// agent; then, agent by agent, the other releases in action order, then the removes.
func buildSteps(p *api.Plan) []api.Step

// package store — NoteReleased records in the stored report of the agent that it released the unit: the row's
// module and released are set, a new row gets an empty status. An unknown agent stores nothing and is no error.
func (s *Store) NoteReleased(agent, product, environment, service, slot string, released *state.Service) error
```

`NoteReleased` is this plan's addition to the design: `kept` is computed from the agents' stored reports, and the report of a release reaches the master a moment after the result that ends the deployment; without it a plan built in that moment (automation, with the next release waiting) would not keep the version just released and would remove its slot.

- [ ] **Step 1: Write the failing tests** (the test file's `key{kind, agent, service}` gets `slot`; `slotPlan` builds a plan for agents a and b, both registered in the store with `UpsertAgent`, whose target is `static` at 8 with `keep_versions: 2`, kept 7, and `web`)

```go
func TestCurrentVersionsOfKeepVersionsServicesGoFirst(t *testing.T) {
	// actions, on a and on b: static@8 create (on b: update), static@7 update, static@5 remove, web update
	want := []string{
		"release a/static@8", "release b/static@8",
		"release a/static@7", "release a/web", "remove a/static@5",
		"release b/static@7", "release b/web", "remove b/static@5",
	}
	// the release-stage steps of buildSteps, as "kind agent/unit", equal want; the prepare stage has six steps;
	// a plan without a keep_versions service gives exactly the steps it gave before (TestRemoveStepsComeLast passes unchanged).
}
func TestStepsTasksAndLogLinesCarryTheSlot(t *testing.T) {
	// after an applied deployment of slotPlan: the task of "release a/static@8" has Slot "8", Spec.Artifact.Version "8",
	// Spec.KeepVersions 0 and the secret refs of the service; the task of "remove a/static@5" has Slot "5";
	// the stored step has Slot "8"; the log has the line "step N release static@8 on a: started" stored with slot "8".
}
func TestResumeAfterTheFirstPartRunsTheRest(t *testing.T) {
	// block "release a/static@7"; wait until the runner waits for it (both static@8 steps are done);
	// end the deployer's lifetime and Wait; a new Deployer over the same store: Resume; unblock.
	// The deployment is applied; the runner was asked exactly once for each of release a/static@8 and
	// release b/static@8; the steps finished in the order of TestCurrentVersionsOfKeepVersionsServicesGoFirst.
}
func TestADoneReleaseIsNotedForTheNextPlan(t *testing.T) {
	// after an applied deployment of slotPlan, with no status report from any agent:
	// st.AgentServices("shop", "prod")["a"] has a row (static, "8") whose Released is version 8;
	// a failed release step notes nothing.
}
// store/agents_test.go — TestNoteReleased: a new row; an existing row keeps its status and gets the new released;
// an unknown agent: no row, no error.
```

- [ ] **Step 2: Run them** — `go test ./internal/deployer/ ./internal/store/ -run 'Slot|First|Noted|NoteReleased|Resume'` — FAIL.
- [ ] **Step 3: Implement.** `run.actions` is keyed by agent, service and slot; `task` sets `Slot`; `line` names the unit and stores the slot; `resumedTask` matches the slot too; `await` calls `NoteReleased` with the task's spec when a release task succeeded, **before** the step is stored as done: a failure of the store there interrupts the run like any other, the step is still running on the next cycle, its result is read again and the call repeated. A plan without a target has no first part. A resumed deployment keeps the stored steps: their order is never rebuilt.
- [ ] **Step 4: Docs** — the page above.
- [ ] **Step 5: Run** — `go test ./internal/deployer/ ./internal/store/ ./internal/server/` PASS; `make check`; `make docs-build`.
- [ ] **Step 6: Commit** — `git commit -m "chg: release the new version of keep_versions services on every agent first"`.

---

### Task 8: Status, plans, deployments, logs and notifications show units

**Files:**
- Modify: `internal/server/status.go`, `internal/server/plans.go` (`busyWith`), `internal/server/notifications.go` (`LogTail` with the step's slot), `internal/cli/cmd_plan.go`, `cmd_status.go`, `cmd_deployments.go`, `cmd_logs.go`, `cmd_apply.go`, `internal/notify/text.go`
- Create: `internal/notify/testdata/plan-ready-slots.txt`
- Test: `internal/server/status_test.go`, `internal/cli/cli_client_test.go`, `cli_deploy_test.go`, `internal/notify/notify_test.go`
- Docs: `docs/history.md` ("Status of an environment" with the spec's status example, "Deployments and their logs", "Revisions": the `kept` part of a change line), `docs/plan-and-apply.md` ("Reading a plan" with the spec's plan example), `docs/cli.md` (`plan`, `status`, `deployments show`, `logs`, `history`, `state get`), `docs/notifications.md` (the new text, shown as `TestDocsShowTheTexts` wants), `docs/api.md` ("Look": `slot` on a row of the status)

**Interfaces:**
- Consumes: `Service.Units`, `state.UnitName`, the `Slot` fields of `api`.
- Produces: `environmentSync` rows per unit: on an agent, the units of every desired service placed on it (in the target's order), then the reported units beyond them (by service, slot). A row is in sync by today's rules applied to the unit's spec; a reported unit that the desired revision does not have on that agent has the reason `not placed on this agent` (the service is desired, not placed there) or `not in the desired state` (anything else, also a surplus slot or a plain service that now has `keep_versions`).

- [ ] **Step 1: Write the failing tests**

```go
// status_test.go
func TestStatusOfSlots(t *testing.T) {
	// desired: static at 8, keep_versions 2, kept 7, 6, placed on web1.
	// reports static@8 and static@7 (same release, converged): out of sync; rows static@8, static@7, static@6 with
	//   Slot "8", "7", "6"; the row of static@6 has the reason "not released".
	// + static@6: synced.
	// + static@5: out of sync, a fourth row with Slot "5", Desired nil, reason "not in the desired state".
	// a plain row (static, "") instead of static@5: the same reason.
	// an agent outside the environment that reports static@7: Left has Service "static", Slot "7".
}
// cli_client_test.go — against the test master's JSON:
// TestPlanShowsUnits: the action lines are exactly
//	    ~ dev           7 (1a2b3c4) -> 8 (9f8e7d6)
//	    + dev-static@8  8 (9f8e7d6)
//	    = dev-static@7  7 (1a2b3c4)
//	    = dev-static@6  6
//	    - dev-static@5  5
// TestStatusShowsUnits: the rows of web-1 are dev, dev-static@8, dev-static@7, dev-static@6 with the columns of the
// spec's example; a pin of dev-static shows "pinned 8" on the row of dev-static@8 only.
// cli_deploy_test.go — TestDeploymentAndLogNameTheUnit: `deployments show` has dev-static@8 in the SERVICE column;
// `logs` prints "<time>  web-1  dev-static@8  <text>"; a failed apply says "… step 3 release dev-static@8 on web-1 …".
// notify_test.go — goldenMessages gets "plan-ready-slots" (a plan with the five actions above; written by
// `go test ./internal/notify -run TestTexts -update`, then read: it must have the lines
//	dev-static@8: - -> 8 (9f8e7d6)
//	dev-static@5: 5 -> -
// ); TestFailureNamesTheUnit: an apply-failed text of a step with Slot "8" says "failed at: release dev-static@8 on web-1" and lists "dev-static@8 on web-1".
```

- [ ] **Step 2: Run them** — `go test ./internal/server/ ./internal/cli/ ./internal/notify/` — FAIL.
- [ ] **Step 3: Implement.** One place per package turns (service, slot) into the shown name with `state.UnitName`. The CLI keeps the order of the actions within a service (its sort is stable by agent and service only) and computes the column width from the unit names. `serviceNote` shows a pin on a row with a slot only when the row's desired version is the pinned one. `busyWith` names the unit. `history` and `state get` need no change: they print what `state` gives them (cover each with one assertion in `cli_client_test.go`: the history line of the Global Constraints, and `keep_versions`/`kept` in the exported YAML).
- [ ] **Step 4: Docs** — the pages above.
- [ ] **Step 5: Run** — the three packages PASS; `make check`; `make docs-build`.
- [ ] **Step 6: Commit** — `git commit -m "chg: show the versions of a service in status, plans, deployments and notifications"`.

---

### Task 9: End to end, the docker e2e and the demo

**Files:**
- Modify: `internal/e2e/e2e_test.go` (or a new `internal/e2e/slots_test.go`), `internal/e2e/doc.go`, `cmd/onedeploy-docker/e2e_test.go`, `scripts/local-demo.sh`, `Makefile` (the help text of `e2e`)
- Docs: `docs/development.md` ("The test of master and agents", "The end-to-end test", "The local demo"), `docs/getting-started.md` (the local demo: what it shows now)

**Interfaces:**
- Consumes: everything above; `testmods.BuildFakeNoSlots`.

- [ ] **Step 1: `internal/e2e`: `TestE2EVersionsSideBySide`.** A world like `newWorld` (plans by hand), agents `a` and `b` on shop/testing, agent `c` on shop/production started with the modules directory of `BuildFakeNoSlots` (give `world` a per-agent modules directory). Releases are pushed documents whose product file has `web` and `static` on the same image `shop/web`, `static` with `keep_versions: 2`. Wait for `SYNCED` after every apply. The assertions:
  - release 1: the plan has, for a and for b, a line beginning `+ static@1` and one beginning `+ web`; after the apply `state/services/shop/testing/static@1/released` exists on a and b; status has `static@1`.
  - release 2: `+ static@2`, `= static@1`, `~ web`; the release steps of deployment 2 are, in order, static@2 on a, static@2 on b, web on a, web on b; afterwards `static@1/calls` on a has exactly one line `release static@1 1` and one `prepare static@1 1` (the kept slot was not touched).
  - releases 3 and 4: the plan of 4 has `+ static@4`, `= static@3`, `= static@2`, `- static@1`; after it `static@1`, `static@1.json` and `static@1.secrets` are gone on a and b; `history` has `~ static  3 (rev-3) -> 4 (rev-4), kept 3, 2 (was 2, 1)`.
  - rollback to the revision of release 3: `state get` shows `version: "3"` with kept 4, 2; `static@4` stays on the hosts; only `web` changes.
  - by hand: `state get`, the file with `kept: []`, `plan -f`: `- static@4`, `- static@2`, `= static@3`; after the apply, release 5: its plan has `+ static@5` and `= static@3` and no line of `static@4` or `static@2` (a version removed by hand does not come back).
  - production: the plan is `FAILED` with `state: service static: module fake does not run several versions of a service (keep_versions)`; nothing is created on c.
- [ ] **Step 2: Run** — `go test ./internal/e2e/ -run TestE2EVersionsSideBySide -count=1` — it is expected to pass on the code of Tasks 1–8. A failure here is a bug of an earlier task: reproduce it with a test in the package that owns the code, fix it there, and keep both in this commit.
- [ ] **Step 3: `cmd/onedeploy-docker/e2e_test.go`: `TestE2ESlots`** (build tag `e2e`, objects named `onedeploy-e2e…`, the helpers of the file with a `slot` on `e2eService`): release slot `1` (version 1) and slot `2` (version 2) of one service on one network; each project has one healthy container with the label `io.onedeploy.slot`; the container of slot 1 has the same id before and after the release of slot 2; both answer their version through their alias; `remove` of slot 1 leaves slot 2 serving and no container, network or file of slot 1. Add the test to the `e2e` help line of the `Makefile`.
- [ ] **Step 4: `scripts/local-demo.sh`.** Add the service `static` to `product_file`: the same image and params as `${SERVICE}`, no secrets, `keep_versions: 1`. Extend `OWN_CONTAINERS` and `OWN_NETWORKS` with the anchored names `${PREFIX}_(testing|production)_static_[a-z0-9-]+-app-[0-9]+` and `…_static_[a-z0-9-]+_default`; nothing else about cleanup changes (exact names, no prune). New helper `expect_slots env "<versions>"`: exactly those compose projects `${PRODUCT}_${env}_static_<v>` have one running container, each answers its version over HTTP. Call it: after release 1 on testing (`1`); after release 2 (`2 1`, and the container of version 1 has the id it had before); after release 3 (`3 2`: the slot of 1 is gone); after the rollback stage (the version rolled back from is still there). Show `status` once where two slots run, and expect `static@2` in it. Every existing stage must still pass; where a stage counts actions, plans or notifications, count again with the second service.
- [ ] **Step 5: Run the real-docker checks** — `make e2e` and `make demo`. They need: a docker daemon the user can use, the `docker compose` plugin, and `busybox:1.37` present or a static busybox in `PATH`; `make demo` also `curl`, `sha1sum`, `sha256sum`, `pgrep`, `ps`, `find`, `awk`. Nothing is pulled. If docker or the base is missing, skip this step and report it; do not pull. After the demo, `docker ps -a --filter name=^onedeploy-demo` and `docker network ls --filter name=^onedeploy-demo` list nothing.
- [ ] **Step 6: Docs** — the pages above; `internal/e2e/doc.go` names the new test.
- [ ] **Step 7: Run** — `make check`; `go vet -tags e2e ./cmd/onedeploy-docker/` (part of `make check`); `make docs-build`.
- [ ] **Step 8: Commit** — `git commit -m "chg: cover versions side by side end to end and in the demo"`.

---

### Task 10: Finish the documentation

**Files:**
- Modify: `docs/index.md` ("The model in short": one paragraph on versions side by side; the "Status" table: rows Documents, Master, Modules), `docs/product-file.md` (a short "Versions side by side" section that tells the whole story in one place and links to `/state#kept`, `/plan-and-apply#versions-side-by-side`, `/modules/docker`), `docs/meta.ts` only if a page was added (none is planned), `AGENTS.md` (repository map: `internal/state` — units and slot names; `internal/planner` — the kept versions; `internal/deployer` — the order of the release stage; `internal/testmods` — the fake module with and without slots; `internal/e2e`; `scripts/local-demo.sh` — the `static` service with `keep_versions`; `examples/`), `README.md` if it lists features
- Test: none new.

**Interfaces:**
- Consumes: the pages written in Tasks 1–9; nothing in the code changes.

- [ ] **Step 1: Read the ten pages the spec lists** (`product-file`, `state`, `plan-and-apply`, `history`, `module-protocol`, `modules/docker`, `agent`, `api`, `cli`, `index`) against the spec, section by section, and against the program's real output (run the commands of `TestE2EVersionsSideBySide` by hand or copy from its log): every sample shows `service@slot`, the word is "slot" everywhere (never "instance" for it), every link is a site route. State once, in `docs/plan-and-apply.md#versions-side-by-side`, what this does not do (the spec's non-goals: no routing of requests without a version, no lifetime by time, the same `params` and secrets for every version) and that `keep_versions` needs master, agents and modules of 0.3.0.
- [ ] **Step 2: Write the overview pages and the map** — the files above.
- [ ] **Step 3: Run** — `make docs-build` (links and build); `make check`.
- [ ] **Step 4: Commit** — `git commit -m "docs: finish the documentation of versions side by side"`.

---

## Notes for the executor

- **Order.** Tasks build on each other in the order given; each leaves the tree compiling and `make check` green. Between Task 5 and Task 8 a plan of a `keep_versions` service is correct but printed without `@slot`; no test depends on that output before Task 8.
- **Unit specs.** Wherever a service is compared with what an agent released (`SameRelease`, `ReleaseFields`), both sides are unit specs (`Unit.Spec`, the agent's `Released`): they never carry `keep_versions` or `kept`, so a change of the list alone never changes a unit.
- **What stays as it is.** The reconciler (it compares content hashes, which now include `keep_versions` and `kept`), secrets (one set per service, the same references for every slot; the files are per slot), pins, placement, `internal/intake`.
- **Evidence for `kept`** is only the stored reports (`store.AgentServices`), kept current by `NoteReleased`; a plan built while a deployment still runs sees what was released so far.
