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
| `internal/release` | the release document, its digest and how it was made |
| `internal/state` | the state document, deriving and diffing |
| `internal/schema` | JSON Schema validation of params |
| `internal/modules` | finding modules and running them |
| `internal/configfile` | what the configuration files of the master and the agent share (strict reading, paths, durations) |
| `internal/api` | the types the master, the agent and the client exchange over HTTP |
| `internal/store` | the master's SQLite database: the schema, its migrations and its queries (releases with who made them, the builder's reports and the outcomes of builds) |
| `internal/server` | the master's HTTP API: routes, tokens, the audit log, the OpenAPI document |
| `internal/server/config` | the master's `server.yaml` |
| `internal/server/tasks` | the queue of tasks the master hands to agents |
| `internal/secrets` | the secrets provider, OpenBao KV v2: versions for the master, values for the agent; `baotest`: a KV v2 mount in memory for the tests and [the OpenBao stand-in](#the-openbao-stand-in) |
| `internal/registry` | the minimal client of a docker registry: the digest of a tag, the labels of an image, one file of an image; `registrytest`: a fake registry for tests that serves every repository pushed to |
| `internal/intake` | taking releases in: pushed ones; the reader of the set of a product in the registry; the builder's report; the decision on a set; the watcher that looks at the registry and makes the releases of `release: auto` |
| `internal/notify` | the texts of the notifications and their sender, `onenotify send` |
| `internal/planner` | making plans: placement, checks, actions |
| `internal/deployer` | applying plans: deployments, their steps, resuming after a restart |
| `internal/reconciler` | automation: the eligible release, the plans and deployments of automation, the failure policy, the events |
| `internal/client` | the client of the HTTP API, used by the commands |
| `internal/agent` | the agent: hello, long polls, tasks, its state and journal |
| `internal/e2e` | the end-to-end test of the master, agents and the commands: automation, releases from a fake registry with the builder's reports, secrets with fakes |
| `internal/testmods` | module executables for tests, including a fake one; `registry`: [the test registry](#the-test-registry); `openbao`: [the OpenBao stand-in](#the-openbao-stand-in); `fakeonenotify`: an onenotify that records its calls |
| `internal/cli` | the commands |
| `internal/installsh` | tests of `install.sh` |
| `docs/` | user documentation, built into the site by Blume; `docs/superpowers/` holds the design and the plans and is not published |
| `install.sh`, `scripts/`, `.github/workflows/` | the installer, documentation scripts, the local demo (`scripts/local-demo.sh`: releases from the test registry and the builder's reports played with `docker build`, `docker push` and `curl`), CI |
| `examples/` | one document of each kind (the product file, a release, a state) and the configuration files of the master and the agent, checked by the tests; `examples/systemd/` the units of the master and the agent |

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
status, the history, the audit log and the agent's journal. Further tests
there run automation (`TestE2EAutomation`); make releases from the images
in a fake registry (`internal/registry/registrytest`) and the builder's
reports, sent to the master as the builder sends them: with `release:
auto` a clean report releases at once, a build from a modified tree is
marked in the plan, the status and the history, versions nobody reported
are released after `registry.wait`, a failed build holds every release
until `release create`, and a description that cannot make a release takes
no number and is logged once (`TestE2EReleasesFromRegistry`); with
`release: approve` only `release create` makes one (`TestE2EReleaseApprove`);
the publisher token sends reports and nothing else
(`TestE2EPublisherToken`); and they follow a secret from a fake
OpenBao (`internal/secrets/baotest`) to its file on the host through two
rotations, with notifications to the fake onenotify, and search every log,
answer of the API, state, notification and file of the master and the
agent for the values; the master has a token of its own that the fake
accepts for metadata only, and every read of a value carried the agent's
(`TestE2ESecrets`); and they run a service with `keep_versions: 2` beside a
plain one on the same image (`TestE2EVersionsSideBySide`): every version
gets a slot of its own on each agent, the new slot is released on every
agent before the plain service changes anywhere, a kept slot is left
alone, the slot beyond `keep_versions` is removed with its files, a
rollback keeps the version it leaves, a version dropped by hand with
`kept: []` does not come back, and an agent whose module runs no slots
(`testmods.BuildFakeNoSlots`) fails the plan of its environment and gets
nothing. It waits on
conditions, and on real time only where the master's clock decides: the
tests of the registry use `registry.wait: 5s`, the least value, and lower
the 2 s floor between two looks to 200 ms (`intake.SetPingFloor`), about
30 s in all. It stops every master and agent it
started. It is part of `make test` and needs nothing but Go.

## The end-to-end test

The rollout of the docker module is also tried on a real docker:

```sh
make e2e
```

It is **not run in CI**, and not by `make check`: it needs a machine with
Docker. It builds the module, builds small images of its own from a busybox
httpd (on [the base image](#the-base-image)) and runs the module as a process, as the core does, while a probe reads
the service every half second. It checks that a rolling release never leaves
the service without a healthy container, that a release to an unhealthy
version leaves the previous one serving, that a release killed in the middle
is finished by the next call (`TestE2EResume`), that `recreate` works
(`TestE2ERecreate`), that a service with `ports` answers on its port of the
host after a release, gets the port back when the next version never
becomes healthy, and frees it on remove (`TestE2EPorts`, on a free port of
`127.0.0.1`), that a first release whose container crashes and is restarted
by docker fails, says that nothing serves and leaves no container
(`TestE2ECrashLoop`), and that two versions of one service run side by side
in slots of their own (`TestE2ESlots`): the release of slot 2 leaves the
container of slot 1 as it was, each version answers through its own alias
(`<service>-<slot>`) on the shared network, and the remove of slot 1
leaves slot 2 serving and nothing of slot 1.

What it needs:

- Linux and Docker Engine 25 or newer with the `docker compose` plugin
  2.30.0 or newer; the user may use docker.
- A statically linked `busybox` in `PATH` (Debian and Ubuntu:
  `busybox-static`), or the image `busybox:1.37` already present. No image
  has to be present and nothing is pulled, see [the base
  image](#the-base-image). When docker or both are missing, the tests skip
  with a message that names both ways; they log which base they use. A
  base image that should build and does not is a failure, not a skip.

What it creates, all of it named `onedeploy-e2e…` (nothing else on the host is
touched): a network `onedeploy-e2e-<hex>` per test, the compose projects
`onedeploy-e2e-<hex>_test_<service>` (`…_test_<service>_<slot>` for a
slot) with their containers, the images
`onedeploy-e2e/app:1` to `:4`, and the base image `onedeploy-e2e-base:local`
when it built one. The test removes them when it ends. After a crashed run
(a killed `go test`, a panic) clean up by hand:

```sh
docker ps -aq --filter name=onedeploy-e2e | xargs -r docker rm -f
docker network ls -q --filter name=onedeploy-e2e | xargs -r docker network rm
docker image rm -f onedeploy-e2e/app:1 onedeploy-e2e/app:2 onedeploy-e2e/app:3 onedeploy-e2e/app:4
docker image rm -f onedeploy-e2e-base:local
```

The filters match only names that contain `onedeploy-e2e`.

## The base image

`make e2e` and `make demo` pull no image, and need none to be present. The
images they build (`cmd/onedeploy-docker/testdata/e2e/Dockerfile`, a busybox
httpd) are built with `--pull=false` on a base chosen by one rule:

1. `busybox:1.37`, when `docker image inspect busybox:1.37` finds it;
2. else an image built `FROM scratch` (`cmd/onedeploy-docker/testdata/base/Dockerfile`)
   from the `busybox` found in `PATH`, copied to `/bin/busybox` with its
   applets as links in `/bin`: `onedeploy-e2e-base:local` for the tests,
   `onedeploy-demo-base:local` for the demo. That busybox must be BusyBox
   (`busybox --list` works) with the applets the images use, and statically
   linked: both are checked before the build (the tests read the ELF
   header; the demo learns it from the build, whose failure it reports
   with the static-linking rule), and after the build `docker run --rm
   --pull=never <image> /bin/busybox true` checks it again;
3. else the demo fails before it creates anything and the tests skip, with
   a message that names both ways. A build of the base that fails for
   another reason fails the tests and the demo.

Both say which base they use (`base image: busybox:1.37`, or `base image:
built from /usr/bin/busybox (BusyBox v1.36.1 …)`). A base they built is
removed at the end by its exact name; `busybox:1.37` is never removed. What
runs inside the containers (`sh`, `httpd`, `wget`, `sleep`, `test`, `touch`,
`cat`, `printf`, `mkdir`, `echo`) is what the busybox of Debian and Ubuntu
(1.36) and the image `busybox:1.37` both have: `printenv`, for one, is not
in the former.

## The test registry

`internal/testmods/registry` is `onedeploy-test-registry`, a docker
registry for `make demo` (and the tests that need one): the Registry HTTP
API v2 on a loopback address, plain HTTP, without auth. It is a test helper:
not a release asset, not installed by `install.sh`. The demo builds it with
`go build`, tests with `testmods.BuildRegistry`.

```sh
onedeploy-test-registry --dir <dir> [--listen 127.0.0.1:0] [--addr-file <path>]
```

- `--listen` must be a loopback address (another one is refused, exit 2);
  port `0` lets the system pick one.
- `--dir` holds the content: blobs by digest, manifests and tags as files,
  each written by a rename. A blob is at most 512 MiB, a manifest 4 MiB.
- `--addr-file` receives the address listened on (`127.0.0.1:<port>`) once
  it accepts connections, written atomically: a script waits for the file.
- It logs one line per request to stderr (method, path, status, bytes) and
  ends on SIGTERM or SIGINT. Uploads a run left unfinished are removed
  when it starts; idle connections are closed after 2 minutes.

It serves what a docker client and the product's registry client
(`internal/registry`) ask: `GET /v2/`; `HEAD`/`GET` of blobs (with ranges);
uploads (`POST`, also monolithic with `?digest=`; a cross-repository
`?mount=` starts a normal upload; `PATCH` chunks; `PUT ?digest=`, checked
against the sha256 of what was received; `GET` status; `DELETE`); `PUT`,
`GET` and `HEAD` of manifests by tag or digest, with the media type they
were pushed with (an OCI index with the attestation manifest of `docker
build` is stored like any manifest); `GET .../tags/list`. Repository names
may have several path components. Errors are the registry's JSON errors
(`BLOB_UNKNOWN`, `MANIFEST_UNKNOWN`, `NAME_UNKNOWN`, `DIGEST_INVALID`,
`UNSUPPORTED`, …). The referrers API is not served: docker falls back to
the tag schema, as it does with other registries. Its tests replay what
Docker 29 sends for a push and a pull and read the result with
`internal/registry`; they use no docker.

The images it stores are read by the registry client with `Labels` (the
labels of the image config, which is read like a layer, by its digest and
at most 1 MiB), `Digest` and `File`. The fake registry of the Go tests
(`internal/registry/registrytest`) is not this program: it serves every
repository pushed to (`PushLabelled` stores an image with a labelled
config and one layer of files), can tag and untag a manifest, and can hold
every request until a test releases it.

## The OpenBao stand-in

`internal/testmods/openbao` is `onedeploy-test-openbao`, a stand-in for
OpenBao that `make demo` runs when the image `openbao/openbao` is not
present (nothing is pulled): one KV version 2 mount in memory
(`internal/secrets/baotest`, the same code the tests use) on a loopback
address, plain HTTP. It accepts the token of `--token-file` for everything
(the agent's, which reads values; the demo writes with it too) and the
token of `--metadata-token-file` for reading metadata only (the master's,
as the policy in [secrets](/secrets) gives it), and answers anything else
with 403.
It is a test helper: not a release asset, not installed by `install.sh`.

```sh
onedeploy-test-openbao --token-file <file> [--metadata-token-file <file>]
    [--listen 127.0.0.1:0] [--mount kv] [--addr-file <path>]
```

It serves what the secrets provider asks (`GET /v1/<mount>/metadata/<path>`,
`GET /v1/<mount>/data/<path>?version=<n>`) and the write of a new version,
`POST /v1/<mount>/data/<path>` with `{"data":{"value":"..."}}`, so the
demo writes a secret with the same `curl` that works against a real
OpenBao. A read of data without a version is refused: the agent always
names one. It logs the method, the path, the status and the role of the
token of every request (`token=full`, `token=metadata` or `token=none`),
never a body or a header, and ends on SIGTERM or SIGINT. `--listen` must be
a loopback address; `--addr-file` receives the address once it accepts
connections.

## The local demo

`make demo` runs `scripts/local-demo.sh` (after `shellcheck`, when it is
installed): a real master with automation, two real agents and the docker
module against the local docker, as a person would run them. What it does
is described in [Getting started](/getting-started#the-local-demo). It is
not run in CI and not by `make check`; it takes four to five minutes, most of
them the waits of `registry.wait` (10 s in the demo) and of the looks at
the registry (every 5 s). It runs
one replica of the service to keep that short: the rolling release of
several replicas is proved by `make e2e` (`TestE2ERollout`). It
needs Go, Docker with the `docker compose` plugin as above, `curl`,
`sha1sum`, `sha256sum`, `pgrep`, `ps`, `find` and `awk`, and [a base
image](#the-base-image): a static `busybox` in `PATH` or `busybox:1.37`
present; it checks for all of them before it starts. No image has to be
present and nothing is pulled from outside: the registry is [the test
registry](#the-test-registry), a process of the demo, from which the docker
module pulls the demo's own images. The demo needs no onebuilder: it plays
the builder with `docker build --label` (the labels
`org.opencontainers.image.version`, `org.opencontainers.image.revision`,
`io.onebuilder.build` and `io.onebuilder.modified` that onebuilder sets),
`docker push` of the version tag and then `latest`, and the report posted
with `curl` and the product's publisher token. The secrets provider is OpenBao's dev
server when the image `openbao/openbao` is present (it is never pulled),
else [the OpenBao stand-in](#the-openbao-stand-in), and the demo says which.
The OpenBao branch has not been run on the machine the demo was written on
(the image was not there); the stand-in branch is the one tested. The
master and the agents get different tokens: with the stand-in the
master's reads metadata only and the demo checks, in the stand-in's log,
that every read of a value carried the agents' token and none the
master's; OpenBao's dev server has only its root token, which both use
there.
Notifications go to the fake onenotify,
`internal/testmods/fakeonenotify/onenotify`, which records every call in
the demo's directory.

Rules the script keeps, and a change to it must keep:

- Every docker object it creates is named `onedeploy-demo*`: the projects
  `onedeploy-demo_testing_web` and `onedeploy-demo_production_web`, and
  `onedeploy-demo_testing_static_<version>` and
  `onedeploy-demo_production_static_<version>` (a project per version of
  the service `static`), with their containers and networks, the images
  `127.0.0.1:<port>/onedeploy-demo/app:<n>` and
  `127.0.0.1:<port>/onedeploy-demo/deploy-config:<n>`, each also tagged
  `:latest` (every version has its own tag, so that moving `latest` leaves
  no image without a name), the base image `onedeploy-demo-base:local` when
  it builds one, and the container `onedeploy-demo-openbao` when OpenBao's
  image is present. (The images `127.0.0.1:<port>/onedeploy-demo/release:r<n>`
  and `:latest`, the container and the volume `onedeploy-demo-registry` of
  earlier versions of the demo are still removed when a run left them.)
- It removes only those: containers and networks listed with an anchored
  filter (`name=^onedeploy-demo`) and checked again against the prefix, then
  removed one by one by exact name; the volume and the images by their exact
  names. Never by label alone, never `docker ... prune`, never `rm` with a
  list that could be empty or wider. `busybox:1.37` and `openbao/openbao`
  are never removed, and nothing is pulled: `docker build --pull=false`,
  `docker run --pull=never`.
- Ports are free loopback ports (`127.0.0.1:0`).
- The values of the secret and the publisher token are random per run and
  never printed, nor put on a command line (they go to `curl` and `grep`
  through files of mode 0600: the token as the header file of `curl -H
  @file`): the demo compares the sha256 sums of the secrets, and at the end
  searches the logs of the master, the agents, the registry and the
  stand-in, the recorded notifications, the master's database, the agents'
  files (but the secret files and their token files) and its own output
  for them and for the user's and the agents' tokens.
- The master is restarted once, on the address it listened on, to switch
  from `release: approve` to `release: auto`; the agents reconnect by
  themselves, and the demo waits until both registered again.
- A check that nothing happened (no release while a build failed, one
  notification only) first waits for the looks of the master that could
  have made it happen, counted in the registry's log, or for the line of
  the master's log of the pass that could have.
- Its files live in a `mktemp -d` directory. A trap on `EXIT`, `INT` and
  `TERM` cleans up, and ignores `INT` and `TERM` while it does, so a second
  Ctrl-C does not stop it half way. It stops the agents, the master, the
  registry and the stand-in by pid: SIGTERM, then after 20 seconds SIGKILL,
  sent only to a pid that is still the script's own child running the
  demo's `onedeploy`, `onedeploy-test-registry` or `onedeploy-test-openbao`.
  Then it removes the docker objects and the directory. It fails when a
  process of the demo still runs, or when a container, a network, the old
  volume or an image named as above is left. Leftovers of an earlier run
  are removed at the start.
- `set -euo pipefail`, waits with bounds instead of sleeps, and every step
  checks what it expects; a failed check ends the demo with `local-demo:
  FAILED: <what>`, and the clean-up still runs.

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
- The schema of the master's database changes only by a new migration (the
  next `internal/store/schemaN.sql`, added to `migrations`; the last one is
  `schema5.sql`, the slot); the migrations already there are frozen. A
  database made by 0.1.0 (schema versions 1 to 3) is not migrated:
  `store.Open` refuses it with `store.ErrOldDatabase`.
- Everything the program prints, logs or sends is English.

## Continuous integration

`.github/workflows/check.yml` runs on every push to `main` and on every pull
request: `make check` and `make build` in one job, `make docs-build` in
another. The end-to-end test is not part of it. It publishes nothing: the
site is built only to check it, and is published by the release workflow.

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
