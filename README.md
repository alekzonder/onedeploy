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
| the master: store, HTTP API, tokens, audit log, releases, plans with checks, deployments, revisions, rollback, retry | releases taken from the registry, `deploy: auto` and `after` |
| the agent: tasks, status reports, its own state and journal | pins and hold, the failure policy |
| the client commands (`release push`, `plan`, `apply`, `rollback`, `retry`, `status`, `history`, ...) and `validate`, `module list` | secrets from OpenBao |
| the module protocol, the SDK `pkg/module`, the `docker` module with a rolling update | notifications through onenotify |

## Install

There is no release yet, so build from a clone (`examples/` is in it):

    git clone https://github.com/alekzonder/onedeploy && cd onedeploy
    make build   # dist/onedeploy and dist/modules/onedeploy-docker

Once a release exists, `install.sh` installs it:

    curl -fsSL https://raw.githubusercontent.com/alekzonder/onedeploy/main/install.sh | sh

## Quick start

    onedeploy server token create -c server.yaml --kind user --name alice > alice.token
    onedeploy server -c server.yaml &                 # the master
    onedeploy agent -c agent.yaml &                   # an agent on each host
    export ONEDEPLOY_SERVER=http://127.0.0.1:8443 ONEDEPLOY_TOKEN=$(cat alice.token)
    onedeploy release push -f release.yaml            # what CI does
    onedeploy plan shop testing                       # what would change
    onedeploy apply 1                                 # do it
    onedeploy status shop testing
    onedeploy rollback shop testing

[Getting started](https://alekzonder.github.io/onedeploy/getting-started)
walks through it with real files, on one machine. To see it all run against
your local docker in one command (it creates and removes only docker objects
named `onedeploy-demo*`, and needs `busybox:1.37` and `registry:2` locally):

    make demo

## Development

    make check   # gofmt, go vet, golangci-lint, tests with the race detector
    make build   # binaries into dist/
    make e2e     # rollout test of the docker module on a real docker (not in CI)
    make demo    # master, agent and docker module on the local docker (not in CI)
    make docs-build

See [Development](https://alekzonder.github.io/onedeploy/development) and
AGENTS.md for the rules of the repository.
