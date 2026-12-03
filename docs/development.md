---
title: Development
description: Building, testing and releasing onedeploy, the end-to-end test of the docker module and how this documentation is built.
---

Rules for contributors (commit messages, merges, limits) are in
[AGENTS.md](https://github.com/alekzonder/onedeploy/blob/main/AGENTS.md).
This page is about how to build, test and release.

## Requirements

- Go (the version in `go.mod` or newer), `make`, and `git`
- network access the first time `make lint` runs: it installs a pinned
  `golangci-lint` into `./bin`
- for the documentation site only: Node.js 22 and npm
- for the end-to-end test only: Linux and Docker, see
  [the end-to-end test](#the-end-to-end-test)

## Make targets

| Target | What it does |
|---|---|
| `make build` | builds `dist/onedeploy` and `dist/modules/onedeploy-docker` |
| `make test` | `go test -race ./...` |
| `make fmt` | formats the code with `gofmt` |
| `make vet` | `go vet`, also over the end-to-end test, which is compiled but not run |
| `make lint` | `golangci-lint`, including cyclomatic complexity (at most 25) |
| `make check` | `fmt-check` + `go vet` + `lint` + `test`; **must pass before a change is done** |
| `make e2e` | the rollout test of the docker module on a real docker |
| `make demo` | a master, an agent and the docker module on the local docker, see [the local demo](#the-local-demo) |
| `make release-assets` | cross-builds release assets and `checksums.txt` into `dist/release/` |
| `make docs-build` | checks documentation links and builds the site into `docs/dist/` |
| `make docs` | builds the site and publishes it to branch `docs` |
| `make clean` | removes `dist/` |

`make help` lists them. Builds are static (`CGO_ENABLED=0`; the race
detector of `make test` is the one exception, it needs cgo). The version is
injected with `make build VERSION=1.2.3`; without it the version is `dev`.
Every directory `cmd/onedeploy-<name>` is built as a module.

## Layout

| Path | What lives there |
|---|---|
| `cmd/onedeploy` | the entrypoint of the core |
| `cmd/onedeploy-docker` | the bundled docker module |
| `pkg/module` | the SDK and the protocol types for module authors |
| `internal/version` | the version string |
| `internal/fsutil` | atomic file writes |
| `internal/names` | the name rules |
| `internal/params` | free-form params: read as written, merge, compare |
| `internal/spec` | the product file `.onedeploy.yaml` |
| `internal/release` | the release document |
| `internal/state` | the state document, deriving and diffing |
| `internal/schema` | JSON Schema validation of params |
| `internal/modules` | finding modules and running them |
| `internal/configfile` | what the configuration files of the master and the agent share (strict reading, paths, durations) |
| `internal/api` | the types the master, the agent and the client exchange over HTTP |
| `internal/store` | the master's SQLite database: the schema and its queries |
| `internal/server` | the master's HTTP API: routes, tokens, the audit log, the OpenAPI document |
| `internal/server/config` | the master's `server.yaml` |
| `internal/server/tasks` | the queue of tasks the master hands to agents |
| `internal/secrets` | the secrets provider, OpenBao KV v2: versions for the master, values for the agent |
| `internal/planner` | making plans: placement, checks, actions |
| `internal/deployer` | applying plans: deployments, their steps, resuming after a restart |
| `internal/reconciler` | automation: the eligible release, the plans and deployments of automation, the failure policy, the events |
| `internal/client` | the client of the HTTP API, used by the commands |
| `internal/agent` | the agent: hello, long polls, tasks, its state and journal |
| `internal/e2e` | the end-to-end test of the master, agents and the commands |
| `internal/testmods` | module executables for tests, including a fake one |
| `internal/cli` | the commands |
| `internal/installsh` | tests of `install.sh` |
| `docs/` | user documentation, built into the site by Blume; `docs/superpowers/` holds the design and the plans and is not published |
| `install.sh`, `scripts/`, `.github/workflows/` | the installer, documentation scripts, the local demo (`scripts/local-demo.sh`), CI |
| `examples/` | one document of each kind, checked by the tests; `examples/systemd/` the units of the master and the agent |

## How things are tested

- **The documents** with the examples in `examples/` and with the tests
  of each package.
- **Modules** with `internal/testmods/fakemod`, a real module executable
  that misbehaves on request: it fails, crashes, prints garbage or sleeps.
- **docker** with `cmd/onedeploy-docker/testdata/fakedocker.sh`, a `docker`
  put first in `PATH` that keeps its world in files, and with a fake behind
  the `engine` interface for the rollout logic.
- **The installer** against a local stand-in for GitHub.
- **`onedeploy validate`** on the examples and on documents broken in each
  way.
- **The master** through its HTTP API on a loopback listener with a
  database in `t.TempDir()`, and the planner and the deployer against
  scripted agents.
- **The agent** against a stand-in master on loopback and the fake module.
- **The whole path** by `internal/e2e`, see [below](#the-test-of-master-and-agents).
- **The command and API pages** by tests that read them: every command is
  a heading of [the command line](/cli) and every route is a row of [the
  HTTP API](/api), with its token kinds and audit action.

- **The wire format of protocol 1** with golden files in
  `pkg/module/testdata/`: every message with every field set, compared byte
  for byte. A changed tag fails the test; `go test ./pkg/module -run
  TestWireFormat -update` rewrites the files after a deliberate change.
- **The docs of the docker module** by tests that read them: the table of
  errors in params runs through the module and through its schema, and the
  compose file, file names and hashes shown for the request of Getting
  started are what the module renders.

No test uses the network (loopback is fine). Tests write below
`t.TempDir()`, with one exception: `internal/testmods` builds module
executables once per test binary into a directory below the system temp
directory (`onedeploy-testmods*`), and the `TestMain` of every package that
uses it removes that directory when the tests end. A new behaviour comes with
a test.

## The test of master and agents

`internal/e2e` runs a master and three agents in the test process, through
the same entry the binary uses (`cli.ExecuteContext`), over loopback HTTP on
ports the system picks, each with its own state directory, and with the
fake module instead of docker. It pushes releases, plans, applies, makes a
manual change, fails a release on purpose, rolls back, takes an agent
offline and disables it, and checks the plans, the files on the hosts, the
status, the history, the audit log and the agent's journal. It waits on
conditions, never on fixed sleeps, and stops every master and agent it
started. It is part of `make test` and needs nothing but Go.

## The end-to-end test

The rollout of the docker module is also tried on a real docker:

```sh
make e2e
```

It is **not run in CI**, and not by `make check`: it needs a machine with
Docker. It builds the module, builds small images of its own from a busybox
httpd and runs the module as a process, as the core does, while a probe reads
the service every half second. It checks that a rolling release never leaves
the service without a healthy container, that a release to an unhealthy
version leaves the previous one serving, that a release killed in the middle
is finished by the next call (`TestE2EResume`), and that `recreate` works
(`TestE2ERecreate`).

What it needs:

- Linux and Docker Engine 25 or newer with the `docker compose` plugin
  2.30.0 or newer; the user may use docker.
- The image `busybox:1.37` **present locally**: the test does not pull. When
  docker or the image is missing, the tests skip.

What it creates, all of it named `onedeploy-e2e…` (nothing else on the host is
touched): a network `onedeploy-e2e-<hex>` per test, the compose projects
`onedeploy-e2e-<hex>_test_<service>` with their containers, and the images
`onedeploy-e2e/app:1` to `:4`. The test removes them when it ends. After a
crashed run (a killed `go test`, a panic) clean up by hand:

```sh
docker ps -aq --filter name=onedeploy-e2e | xargs -r docker rm -f
docker network ls -q --filter name=onedeploy-e2e | xargs -r docker network rm
docker image rm -f onedeploy-e2e/app:1 onedeploy-e2e/app:2 onedeploy-e2e/app:3 onedeploy-e2e/app:4
```

The filters match only names that contain `onedeploy-e2e`.

## The local demo

`make demo` runs `scripts/local-demo.sh` (after `shellcheck`, when it is
installed): a real master, a real agent and the docker module against the
local docker, as a person would run them. What it does is described in
[Getting started](/getting-started#the-local-demo). It is not run in CI and
not by `make check`. It needs Go, Docker with the `docker compose` plugin
as above, `curl`, `sha1sum`, `pgrep` and `ps`, and the images `busybox:1.37`
and `registry:2` present locally; it checks for all of them before it
starts.

Rules the script keeps, and a change to it must keep:

- Every docker object it creates is named `onedeploy-demo*`: the registry
  container and its volume `onedeploy-demo-registry`, the project
  `onedeploy-demo_testing_web` with its containers and network, and the
  images `127.0.0.1:<port>/onedeploy-demo/app:<n>`.
- It removes only those: containers and networks listed with an anchored
  filter (`name=^onedeploy-demo`) and checked again against the prefix, then
  removed one by one by exact name; the volume and the images by their exact
  names. Never by label alone, never `docker ... prune`, never `rm` with a
  list that could be empty or wider. `busybox:1.37` and `registry:2` are
  never removed and never pulled.
- Ports are free loopback ports (`127.0.0.1::5000`, `127.0.0.1:0`).
- Its files live in a `mktemp -d` directory. A trap on `EXIT`, `INT` and
  `TERM` cleans up, and ignores `INT` and `TERM` while it does, so a second
  Ctrl-C does not stop it half way. It stops the master and the agent by
  pid: SIGTERM, then after 20 seconds SIGKILL, sent only to a pid that is
  still the script's own child running the demo's `onedeploy`. Then it
  removes the docker objects and the directory. It fails when a process of
  the demo still runs, or when a container, a network, the volume or an
  image named as above is left. Leftovers of an earlier run are removed at
  the start.
- `set -euo pipefail`, and every step checks what it expects.

## Rules the design rests on

- Names of products, environments, services and modules match
  `^[a-z0-9][a-z0-9-]*$` (at most 40 characters); names of secrets match
  `^[a-z][a-z0-9_]*$`.
- Files a program keeps are written atomically (a temporary file and a
  rename), with `internal/fsutil.WriteFileAtomic`; a file later work depends
  on (the `state.json` of the docker module) with `WriteFileDurable`.
- A state document never contains a secret value.
- The module protocol is versioned (`pkg/module.ProtocolVersion`). A breaking
  change of the JSON exchanged with modules needs a new protocol version.
- A module decides nothing, keeps no history, sends nothing; a failed
  `release` leaves the previous version serving; every command is idempotent.
- Everything the program prints, logs or sends is English.

## Continuous integration

`.github/workflows/check.yml` runs on every push to `main` and on every pull
request: `make check` and `make build` in one job, `make docs-build` in
another. The end-to-end test is not part of it.

## Releasing

Releases are built by GitHub Actions (`.github/workflows/release.yml`) when a
tag `vX.Y.Z` is pushed:

```sh
git tag v0.1.0
git push origin v0.1.0
```

The workflow runs `make check`, then `make release-assets VERSION=0.1.0`
(the tag without the `v`) and publishes a GitHub release with:

```text
onedeploy_<os>_<arch>
onedeploy-docker_<os>_<arch>
checksums.txt
```

for linux and darwin on amd64 and arm64. These names are what `install.sh`
looks for; a module is installed under its name without the suffix. After the
release is published, the workflow's `docs` job runs `make docs`, which
publishes the documentation of the tagged commit to branch `docs`.

`install.sh` (POSIX sh) is tested by `internal/installsh` against a local
stand-in for GitHub. Two variables point it at another server:

| Variable | Effect |
|---|---|
| `ONEDEPLOY_GITHUB_API` | API base URL instead of `https://api.github.com` |
| `ONEDEPLOY_DOWNLOAD_URL` | base URL of release downloads instead of `https://github.com/alekzonder/onedeploy/releases/download` |

A new bundled module is added to `MODULES` in `install.sh`; a test fails when
the list and `cmd/onedeploy-*` differ.

## Documentation site

The pages under `docs/` are published at <https://alekzonder.github.io/onedeploy>
by [Blume](https://useblume.dev). `docs/` is the Blume project and its own
content root:

| Path | What it is |
|---|---|
| `docs/blume.config.ts` | site settings: base `/onedeploy`, excluded folders |
| `docs/package.json`, `docs/package-lock.json` | the pinned Blume version |
| `docs/index.md` | the home page |
| `docs/meta.ts`, `docs/modules/meta.ts` | sidebar order |
| `docs/public/` | static files served at the site root |

Every `.md` page under `docs/` is published, except `docs/superpowers/`
(the design and the plans) and build folders. To keep a new folder off the
site, add it to `content.exclude` in `docs/blume.config.ts`. A new page is
also listed in `docs/meta.ts` (a module page in `docs/modules/meta.ts`).

**Links between pages use site routes, never `.md` paths:**
`[Configuration](/configuration#anchor)`, `[docker](/modules/docker)`. Blume
prefixes the base `/onedeploy` itself; it does not rewrite relative `.md`
links, so they would break on the site. `scripts/docs-check-links.sh` fails
the build when one appears. Links from outside the site (README, CLI
messages) use the full URL `https://alekzonder.github.io/onedeploy/<route>`.

**A page's title goes in the front matter, never in a `# ` heading:**

```markdown
---
title: Getting started
---

## Install
```

Blume renders the title above the page itself, so a `# Getting started` line
would show it a second time. Sections start at `##`. The same script fails
the build on a `# ` line outside code blocks.

Preview locally with `cd docs && npm ci && npm run dev`. `make docs-build`
runs the link check, `blume doctor` and `blume build`.

`make docs` (`scripts/publish-docs.sh`) builds the site and commits
`docs/dist` to branch `docs`, creating it on first use. GitHub Pages serves
branch `docs`, path `/`. The release workflow runs it for every tag, so the
site always shows the latest release.
