# onedeploy

onedeploy is a release and deploy service of the one* family (onecheck,
onenotify, onebuilder). It rolls out the artifacts built by onebuilder to
servers, by product and environment, carefully and without downtime: it
remembers what should run where and what ran before, shows a plan before it
touches anything, keeps a journal of every change, rolls back, and depends
neither on an infrastructure repository nor on Ansible.

A **master** (`onedeploy server`) keeps the releases, the desired state of
every environment and its history, behind an HTTP API. An **agent**
(`onedeploy agent`) on every host carries out what the master asks with
**modules**, separate executables that know one kind of target; the bundled
`docker` module replaces containers without downtime. The product describes
itself in a `.onedeploy.yaml` file in its repository.

Documentation: <https://alekzonder.github.io/onedeploy>

## Status

Under construction. Every change is planned and applied by a person today.

| Works today | Not yet |
|---|---|
| the master: store, HTTP API, tokens, audit log, releases, plans with checks, deployments, revisions, rollback, retry, pins and hold | releases taken from the registry, `deploy: auto` and `after` |
| the agent: tasks, status reports, its own state and journal | the failure policy |
| the client commands (`release push`, `plan`, `apply`, `rollback`, `retry`, `status`, `history`, ...) and `validate`, `module list` | secrets from OpenBao |
| the module protocol, the SDK `pkg/module`, the `docker` module with a rolling update | notifications through onenotify |

## Install

There is no release yet, so build from a clone (`examples/` is in it):

    git clone https://github.com/alekzonder/onedeploy && cd onedeploy
    make build   # dist/onedeploy and dist/modules/onedeploy-docker

Once a release exists, `install.sh` installs it:

    curl -fsSL https://raw.githubusercontent.com/alekzonder/onedeploy/main/install.sh | sh

## Quick start

To see a master, an agent and the docker module deploy, update and roll
back a small web service on your local docker, in one command, from a
clone:

    make demo

It needs Go, Docker with the `docker compose` plugin, `curl`, `sha1sum`,
`pgrep`, and either a statically linked `busybox` in `PATH` (Debian and
Ubuntu: `busybox-static`) or the image `busybox:1.37` already present. No
image has to be present and nothing is pulled: the registry is a process of
the demo, and the base image is built from the host's busybox. It creates
and removes only docker objects named `onedeploy-demo*`, by their exact
names.

[Getting started](https://alekzonder.github.io/onedeploy/getting-started)
does the same by hand, step by step: the master's `server.yaml`, the
tokens, the agent's `agent.yaml`, a release, plan, apply, status and
rollback.

## Development

    make check   # gofmt, go vet, golangci-lint, tests with the race detector
    make build   # binaries into dist/
    make e2e     # rollout test of the docker module on a real docker (not in CI)
    make demo    # master, agent and docker module on the local docker (not in CI)
    make docs-build

See [Development](https://alekzonder.github.io/onedeploy/development) and
AGENTS.md for the rules of the repository.
