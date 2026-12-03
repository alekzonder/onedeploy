# AGENTS.md

Rules for anyone (human or AI agent) changing this repository.

## Commits and merges

- Never add `Co-Authored-By`, `Co-Author`, `Signed-off-by: <AI>` or any similar
  attribution trailer to commit messages.
- Never create merge commits. Integrate branches with rebase only
  ("Rebase and merge" on GitHub, `git rebase` locally). History stays linear.
- Commit message style: `chg: <what changed>` / `fix: <what was fixed>` /
  `docs: <what was documented>`, lower case, imperative.

## Before you finish

- Run `make check`. It must pass: gofmt, `go vet`, `golangci-lint`, tests with
  the race detector.
- Cyclomatic complexity is limited to 25 (`gocyclo` in `.golangci.yml`).
  Do not raise the limit and do not add `//nolint:gocyclo`; split the function.
- New behaviour comes with a test. Tests must not use the network (loopback is
  fine) or write outside `t.TempDir()`. docker is tested with fake
  executables put first in `PATH`.
- User-visible changes (config keys, module params, CLI flags and output, the
  text of notifications, state file formats, the module protocol) must be
  reflected in `docs/`.
- `docs/` is published as a site (Blume). Pages link to each other by site
  route, `[Configuration](/configuration#anchor)`, never by `.md` path; a page
  sets its title in the front matter (`title: ...`) and has no `# ` heading.
  `make docs-build` must pass when `docs/` changes. See "Documentation site"
  in `docs/development.md`.
- Everything the program prints, logs or sends is English.

## Repository map

| Path | What lives there |
|---|---|
| `cmd/onedeploy` | core CLI entrypoint |
| `cmd/onedeploy-<name>` | bundled deploy modules (`docker`) |
| `pkg/module` | public SDK and protocol types for module authors |
| `internal/version` | version string |
| `internal/fsutil` | atomic file writes |
| `internal/names` | name rules |
| `internal/params` | free-form params: read as written, merge, compare |
| `internal/spec` | the product file `.onedeploy.yaml` |
| `internal/release` | the release document |
| `internal/state` | the state document, deriving and diffing |
| `internal/schema` | JSON Schema validation |
| `internal/modules` | module discovery and process execution |
| `internal/testmods` | module executables for tests, including a fake one |
| `internal/configfile` | what the config files of the master and the agent share: strict decoding, durations, paths |
| `internal/api` | JSON types of the HTTP API, shared by the master, the agent and the client |
| `internal/store` | the master's SQLite database: schema, migrations, queries |
| `internal/server` | the master's HTTP API: routes, token auth, audit, the OpenAPI document |
| `internal/server/config` | the master's config file `server.yaml` |
| `internal/server/tasks` | the queue of the tasks the master hands to agents |
| `internal/planner` | builds plans: source to target state, checks through the agents, actions |
| `internal/deployer` | applies plans: deployments, their steps, resuming after a restart |
| `internal/client` | the HTTP client of the master's API |
| `internal/agent` | the agent: registration, long poll, running tasks with modules, its state |
| `internal/configfile` | what the configuration files of master and agent share |
| `internal/api` | types exchanged by master, agent and client |
| `internal/store` | the master's SQLite database |
| `internal/server` | the master's HTTP API; `server/config`: `server.yaml`; `server/tasks`: the task queue |
| `internal/planner` | making plans |
| `internal/deployer` | applying plans, rollback, retry |
| `internal/client` | the HTTP client of the commands |
| `internal/agent` | the agent |
| `internal/e2e` | end-to-end test: master, agents and commands in one process, fake module |
| `internal/cli` | cobra commands |
| `internal/installsh` | tests of `install.sh` |
| `docs/` | user documentation (Blume site); `docs/superpowers/`: the design and the plans |
| `install.sh`, `scripts/`, `.github/workflows/` | installer, helper scripts, CI |
| `scripts/local-demo.sh` | `make demo`: master, agent and docker module on the local docker; creates and removes only `onedeploy-demo*` objects, by exact name, never prune |
| `examples/systemd/` | systemd units of the master and the agent |

## Design rules that must hold

- Names of products, environments, services and modules match
  `^[a-z0-9][a-z0-9-]*$` and are at most 40 characters; secret names match
  `^[a-z][a-z0-9_]*$`.
- Files a program keeps are written atomically (temp file + rename), with
  `internal/fsutil.WriteFileAtomic`.
- State documents never contain secret values.
- The module protocol is versioned (`pkg/module.ProtocolVersion`). A breaking
  change to the JSON exchanged with modules requires a new protocol version.
- Builds are static (`CGO_ENABLED=0`); no cgo dependency.
