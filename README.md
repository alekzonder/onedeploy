# onedeploy

onedeploy is a release and deploy service of the one* family (onecheck,
onenotify, onebuilder). It is meant to roll out the artifacts built by
onebuilder to servers, by product and environment, carefully and without
downtime; to keep a detailed journal, remember what is deployed where, roll
back and pin versions; and to depend neither on an infrastructure repository
nor on Ansible. Today only the foundations work (see Status); the journal,
the memory, rollback and pins come with stages 2 and 3.

The product describes itself in a `.onedeploy.yaml` file in its repository.
The deployment itself is done by modules, separate executables that know one
kind of target.

Documentation: <https://alekzonder.github.io/onedeploy>

## Status

Under construction. **Stage 1** is done and gives the foundations; there is
no master and no agent yet, so onedeploy cannot deploy on its own.

| Works today (stage 1) | Coming |
|---|---|
| the formats: the product file, the release and the state document | stage 2: the master with its store and HTTP API, the agent, plan and apply, history, the client commands |
| `onedeploy validate`, `onedeploy module list`, `onedeploy version` | stage 3: automation (releases from the registry, pins, hold), secrets from OpenBao, notifications through onenotify, systemd units |
| the module protocol and the SDK for module authors (`pkg/module`) | |
| the `docker` module (`onedeploy-docker`): a rolling update without downtime, driven by hand with a JSON request on stdin | |

## Install

There is no release yet, so build from a clone (`examples/` is in it):

    git clone https://github.com/alekzonder/onedeploy && cd onedeploy
    make build   # dist/onedeploy and dist/modules/onedeploy-docker

Once a release exists, `install.sh` installs it:

    curl -fsSL https://raw.githubusercontent.com/alekzonder/onedeploy/main/install.sh | sh

Then see [Getting started](https://alekzonder.github.io/onedeploy/getting-started):
validating the examples in `examples/` and deploying a service by hand with
the docker module.

## Development

    make check   # gofmt, go vet, golangci-lint, tests with the race detector
    make build   # binaries into dist/
    make e2e     # rollout test of the docker module on a real docker (not in CI)
    make docs-build

See [Development](https://alekzonder.github.io/onedeploy/development) and
AGENTS.md for the rules of the repository.
