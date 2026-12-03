---
title: onedeploy
description: Rolls out artifacts to servers by product and environment, carefully and without downtime.
sidebar:
  label: Introduction
---

onedeploy is meant to roll out the artifacts built by
[onebuilder](https://github.com/alekzonder/onebuilder) to servers, by product
and environment, carefully and without downtime: to remember what should run
where, to roll back, to pin versions, and to depend neither on an
infrastructure repository nor on Ansible. It is a part of the one* family
(onecheck, onenotify, onebuilder). Today the foundations exist: the formats,
`validate` and a docker module that replaces containers without downtime when
you drive it by hand. The remembering, rolling back and pinning come with
stages 2 and 3.

The product describes itself in a `.onedeploy.yaml` file in its repository.
The deployment itself is done by modules: separate executables that know one
kind of target. The first one is [docker](/modules/docker): it replaces the
containers of a service with new ones without a moment in which fewer
healthy containers than wanted serve.

**onedeploy is under construction.** The table [Status](#status) says what
works today and what does not exist yet. Everything in this documentation
describes what is in the code now; what is planned is marked as such.

## The model in short

| Term | What it is |
|---|---|
| Product | The services of one repository, for example `crafter`. |
| Environment | A named place a product runs in: `testing`, `production`. Everything is tracked per pair product and environment. |
| Service | One thing the product runs, deployed by one module. |
| Product file | `.onedeploy.yaml` in the repository: the services, the module and the params of each, and the environments each one is in. See [the product file](/product-file). |
| Release | A document onebuilder publishes for a commit: the product file of that commit and the artifact (image, version, commit) of every build. It never changes. See [the release document](/release-document). |
| State | The complete, self-contained description of what should run in one environment of one product. It holds no reference to a release. A state is derived from a release and then compared with another state. See [the state document](/state). |
| Plan | The difference between the wanted state and what actually runs, with the results of checks, saved before anything is touched. *Not implemented yet.* |
| Apply | The execution of exactly one saved plan: prepare everywhere, then release host by host. *Not implemented yet.* |
| Module | An executable `onedeploy-<name>` that deploys one kind of service. It decides nothing and keeps no history. See [the module protocol](/module-protocol). |

The path of a change, as designed:

```text
git ─► onebuilder ─► registry (images) + release document
                              │
                              ▼
                   master: state of the environment ─► plan ─► apply
                              │
                              ▼
                   agent on each host ─► module (docker) ─► containers
```

## Status

Stage 1 gives the foundations. There is no master and no agent yet, so
onedeploy cannot deploy anything on its own; a module can be driven by hand.

| | Works today (stage 1) | Stage 2 | Stage 3 |
|---|---|---|---|
| Documents | The product file, the release and the state document: strict parsing, merging, `validate`. Deriving a state from a release and comparing two states are implemented as library code and are tested, but have no command yet. | | |
| Commands | `onedeploy validate`, `onedeploy module list`, `onedeploy version` | The client commands: plan, apply, status, history, rollback | |
| Modules | The protocol and the SDK `pkg/module`. The `docker` module with the rolling update, driven by hand: a JSON request on stdin. | | |
| Master and agent | | The master with its store, the HTTP API, tokens, the agent and its protocol, plan and apply, history, logs, audit | |
| Automation | | | Taking releases from the registry and the ping, the rules `auto`, `approve`, `after`, pins and hold, the failure policy, secrets from OpenBao, notifications through onenotify, systemd units |

Secrets are part of the protocol already: a module receives a directory with
one file per secret. Where the files come from (a secret store and an agent
that writes them) belongs to stages 2 and 3; by hand you write the files
yourself.

## Where to go next

- [Getting started](/getting-started): install, validate the examples and
  deploy a service by hand with the docker module.
- [The product file](/product-file), [the release document](/release-document)
  and [the state document](/state): every key of the three documents.
- [docker](/modules/docker): every param and the rollout step by step.
- [The module protocol](/module-protocol): how a module is found and called,
  and how to write one.
- [Development](/development): `make check`, the end-to-end test, releasing.
