---
title: onedeploy
description: Rolls out artifacts to servers by product and environment, carefully and without downtime.
sidebar:
  label: Introduction
---

onedeploy rolls out the artifacts built by
[onebuilder](https://github.com/alekzonder/onebuilder) to servers, by product
and environment, carefully and without downtime: it remembers what should run
where and what ran before, shows a plan before it touches anything, rolls
back, and depends neither on an infrastructure repository nor on Ansible. It
is a part of the one* family (onecheck, onenotify, onebuilder).

A **master** (`onedeploy server`) keeps the releases, the desired state of
every environment and the history of every change. An **agent**
(`onedeploy agent`) on every host carries out what the master asks, with
**modules**: separate executables that know one kind of target. The first
one is [docker](/modules/docker): it replaces the containers of a service
with new ones without a moment in which fewer healthy containers than wanted
serve. People and CI talk to the master with the [client commands](/cli) or
its [HTTP API](/api).

The product describes itself in a `.onedeploy.yaml` file in its repository.

Everything in this documentation describes what is in the code now; what
the first version leaves out is listed under [Status](#status).

## The model in short

| Term | What it is |
|---|---|
| Product | The services of one repository, for example `crafter`. |
| Environment | A named place a product runs in: `testing`, `production`. Everything is tracked per pair product and environment. |
| Service | One thing the product runs, deployed by one module. |
| Product file | `.onedeploy.yaml` in the repository: the services, the module and the params of each, and the environments each one is in. See [the product file](/product-file). |
| Release | A document the master makes of what the registry holds: the product file read from the description image and the version (and commit) of every image the services follow. It never changes; the master numbers them per product. See [the release document](/release-document). |
| Report | What the builder tells the master after a run: how every build of a commit ended. A clean report lets the master release; a failed build holds it. See [the builder's report](/release-document#the-builders-report). |
| State | The complete, self-contained description of what should run in one environment of one product. It holds no reference to a release. See [the state document](/state). |
| Revision | One state an environment was given, numbered per environment. The newest is the desired state. See [history](/history). |
| Plan | What an apply would change on every host, with the results of checks, stored before anything is touched. See [plan and apply](/plan-and-apply). |
| Apply, deployment | The execution of exactly one stored plan: prepare everywhere, record the new revision, then release host by host. |
| Master | `onedeploy server`: keeps everything above, makes plans and runs deployments. See [the master](/server). |
| Agent | `onedeploy agent` on a host: runs the tasks of the master with the modules of the host. See [the agent](/agent). |
| Slot | One version of a service that keeps several versions side by side (`keep_versions`), with its own containers on a host; shown as `service@slot`, for example `dev-static@14`. See [versions side by side](/plan-and-apply#versions-side-by-side). |
| Module | An executable `onedeploy-<name>` that deploys one kind of service. It decides nothing and keeps no history. See [the module protocol](/module-protocol). |

A service with `keep_versions: N` runs its current version and up to `N`
earlier ones at the same time, each in its own containers (a slot). The
master keeps the list of the earlier versions in the state, so the plan, the
history and `status` show it, and a release of a new version leaves the
containers of the kept ones alone. See [the product file](/product-file#versions-side-by-side).

The path of a change:

```text
git ─► onebuilder ─► registry: the images of the services
            │                  and the image with .onedeploy.yaml
            │ the report of a run      ▲
            ▼                          │ the master reads labels and the file
          master: release N ◄──────────┘ (by itself, or "onedeploy release create")
            │  plan ─► apply ─► new revision
            │  tasks
            ▼
          agent on each host ─► module (docker) ─► containers
```

## Status

| | Works today | Not yet |
|---|---|---|
| Documents | The product file, the release and the state document: strict parsing, merging, `validate`, deriving a state from a release, comparing two states; `keep_versions` and the `kept` versions of a service. | |
| Master | `onedeploy server`: the store, the HTTP API with its OpenAPI document, tokens of three kinds, the audit log, releases made from the registry by the master itself or by a person, and pushed ones (see [the release document](/release-document)), the builder's reports, plans with checks (with the versions of secrets in OpenBao), deployments, revisions, rollback and retry; services that run several versions side by side (the new version first on every agent). | Retention of old plans and deployments. |
| Agent | `onedeploy agent`: registration, long polls, tasks, its own state and journal, status reports, [secret files](/secrets) read from OpenBao. | |
| Commands | The client commands: `release`, `plan`, `apply`, `rollback`, `retry`, `status`, `history`, `state`, `releases`, `plans`, `deployments`, `logs`, `agents`, `audit`, `pin`, `unpin`, `pins`, `hold`, `resume`; and `validate`, `module list`, `version`. See [the command line](/cli). | |
| Modules | The protocol and the SDK `pkg/module`; the `docker` module with the rolling update and a project per version (`slots`). | |
| Automation | [Automation](/automation): `deploy: auto` and `approve`, `after` and the verified release, the failure policy, the periodic look at the versions of secrets; [pins and hold](/plan-and-apply#pins-and-hold); [notifications](/notifications) through onenotify. | Healing a drift on the hosts, and acting for a host added to an environment: `status` shows both, a person plans and applies (see [what automation does not do](/automation#what-automation-does-not-do)). |
| Interface | The [command line](/cli) and the [HTTP API](/api). | A web interface. |

## Where to go next

- [Getting started](/getting-started): install, drive the docker module by
  hand, then run a master and an agent and deploy with them; `make demo`.
- [Plan and apply](/plan-and-apply): how a change reaches the hosts, what is
  checked, what happens on a failure, rollback and retry.
- [History and status](/history): what is remembered and how to read it.
- [The master](/server) and [the agent](/agent): configuration, running them,
  systemd.
- [The command line](/cli) and [the HTTP API](/api): every command and route.
- [The product file](/product-file), [the release document](/release-document)
  and [the state document](/state): every key of the three documents.
- [docker](/modules/docker): every param and the rollout step by step.
- [The module protocol](/module-protocol): how a module is found and called,
  and how to write one.
- [Development](/development): `make check`, the tests, the demo, releasing.
