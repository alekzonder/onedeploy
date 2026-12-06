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

## What it does

- **Releases from the registry.** The builder pushes the images of the
  services and an ordinary image that holds `.onedeploy.yaml`, and reports
  each run to the master. The master reads the versions in the registry and
  makes the release itself (`release: auto`), or a person makes it with
  `onedeploy release create` after `onedeploy release next` showed what it
  would hold (`release: approve`). A build that failed holds automation
  back. `onedeploy release push` takes a document directly.
- **Automation.** For every environment the master works out the target
  (the latest release, or for an environment with `after` the last release
  verified there, with its pins and the latest secret versions) and builds
  the plan: `deploy: auto` applies it, `deploy: approve` waits for
  `onedeploy apply`. A failed deployment is never retried by itself; `hold`
  turns automation off for an environment, `pin` keeps a service at a
  version, and `status` says why automation does what it does.
- **Plans before changes.** Every plan is checked through the agents
  (params, placement, the artifact, the secrets) before anything is
  touched; deployments are recorded as revisions, with `history`,
  `rollback` and `retry`.
- **Versions side by side.** A service with `keep_versions: N` runs its
  current version and up to `N` earlier ones at once, each in its own
  containers (`service@slot`); the new version is released on every agent
  first and the kept ones are left alone.
- **Secrets from OpenBao.** The master reads only which versions exist; the
  agent reads exactly the version of its task and writes it to a file the
  service mounts. A new version is deployed by automation like a release.
  Values never appear in logs, plans, states or notifications.
- **Notifications through onenotify**: a plan ready or failed, a
  deployment applied or failed, an agent offline or back.

Documentation: <https://alekzonder.github.io/onedeploy> — start with
[Getting started](https://alekzonder.github.io/onedeploy/getting-started),
then [automation](https://alekzonder.github.io/onedeploy/automation),
[secrets](https://alekzonder.github.io/onedeploy/secrets) and
[configuration](https://alekzonder.github.io/onedeploy/configuration).

## Status

The first version is released: every part above works and is tested, the
docker module on a real docker, the whole on the local demo. What it leaves
out is listed in the
[documentation](https://alekzonder.github.io/onedeploy/#status).

## Install

`install.sh` installs the latest release:

    curl -fsSL https://raw.githubusercontent.com/alekzonder/onedeploy/main/install.sh | sh

Or build from a clone (`examples/` is in it):

    git clone https://github.com/alekzonder/onedeploy && cd onedeploy
    make build   # dist/onedeploy and dist/modules/onedeploy-docker

## Quick start

To see all of it on your local docker in one command, from a clone:

    make demo

In a few minutes it runs a master, two agents (testing and production)
and the docker module. It pushes images to a registry of its own and
reports the builds as the builder does: the first release is made with
`release create`, the next ones by the master itself, and automation
deploys them to testing while production waits for an apply. It shows a
version built from a modified tree, a failed build that holds the releases
back, a release that fails its checks, a description that cannot be used,
a secret rotation, pin, hold and a rollback. Every step, the notifications
and the absence of the secret from every log are checked.

It needs Go, Docker with the `docker compose` plugin, `curl`, `sha1sum`,
`sha256sum`, `pgrep`, and either a statically linked `busybox` in `PATH`
(Debian and Ubuntu: `busybox-static`) or the image `busybox:1.37` already
present. No image has to be present and nothing is pulled from outside:
the registry and the secrets provider are processes of the demo (OpenBao
itself when its image is present), and the base image is built from the
host's busybox. It creates and removes only docker objects named
`onedeploy-demo*`, by their exact names.

[Getting started](https://alekzonder.github.io/onedeploy/getting-started)
does the same by hand, step by step.

## Development

    make check   # gofmt, go vet, golangci-lint, tests with the race detector
    make build   # binaries into dist/
    make e2e     # rollout test of the docker module on a real docker (not in CI)
    make demo    # master, agents, automation and the docker module on the local docker (not in CI)
    make docs-build

See [Development](https://alekzonder.github.io/onedeploy/development) and
AGENTS.md for the rules of the repository.
