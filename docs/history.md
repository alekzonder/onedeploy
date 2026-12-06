---
title: History and status
description: What the master and the agents remember - revisions, status, the state of an environment, releases, plans, deployments and their logs, the audit log and the agent's journal.
---

Every change goes through a plan and a deployment (see [plan and
apply](/plan-and-apply)), and every step of that path is kept. This page
shows how to read it back. All of it is on the master, except the journal
each agent keeps of its own host.

## Who keeps what

| What | Kept by | Read with |
|---|---|---|
| Releases, with their documents and how each was made | the master | `onedeploy releases`, `onedeploy release show` |
| Revisions: every desired state an environment had, with source, author and deployment | the master | `onedeploy history`, `onedeploy state get` |
| Plans with their targets, actions, checks and warnings | the master | `onedeploy plans`, `onedeploy plans show` |
| Deployments with their steps and logs, the output of the modules included | the master | `onedeploy deployments`, `onedeploy logs` |
| What every agent reported last about its services | the master | `onedeploy status` |
| The audit log: who changed what | the master | `onedeploy audit` |
| What one host released and removed, and what is released there now | the agent, in its [state directory](/agent#the-state-directory) | `onedeploy agent history` on the host |
| The files of a service (compose files, `state.json` of the docker module) | the module, in the service's directory on the host | [the module's page](/modules/docker#files-in-the-service-directory) |

The master's data is one SQLite file, `<paths.data>/onedeploy.db`; back it
up like any database (stop the master or use `sqlite3 .backup`). An agent can
lose its state directory without harm to the master's history, but it then
no longer knows what it released (the next plan shows `changed: unknown`).
Nothing is deleted yet: there is no retention of old logs, plans or
deployments in this version.

## Revisions

A revision is one desired state of one environment, numbered from 1 per
environment. A deployment records one when its prepare stage has passed;
the revision then names that deployment and how it ended. Its source is
`release N`, `manual` (a state file) or `rollback to N` (a rollback or a
plan of `--revision N`). A revision is never changed or removed: a rollback
records a new one.

```console
$ onedeploy history shop testing
revision 5  2026-12-03 09:52:34  rollback to 3  by alice  deployment 5 applied
  + extra  9 (rev-9)
  ~ web  3 (rev-3) -> 2 (rev-2), params.fail
  ~ worker  1 (rev-1) -> 1-hotfix (rev-1-h)
revision 4  2026-12-03 09:52:33  release 3  by alice  deployment 4 failed
  - extra  9
  ~ web  2 (rev-2) -> 3 (rev-3), params.fail
  ~ worker  1-hotfix (rev-1-h) -> 1 (rev-1)
revision 3  2026-12-03 09:52:32  manual  by alice  deployment 3 applied
  + extra  9 (rev-9)
  ~ worker  1 (rev-1) -> 1-hotfix (rev-1-h)
revision 2  2026-12-03 09:52:31  release 2  by alice  deployment 2 applied
  ~ web  1 (rev-1) -> 2 (rev-2)
revision 1  2026-12-03 09:52:30  release 1  by alice  deployment 1 applied
  + web  1 (rev-1)
  + worker  1 (rev-1)
```

Each revision lists what changed from the one before it: `+` a service
added, `~` changed (the version, with the first 7 characters of the commit,
and the params that changed; an artifact built from a tree with uncommitted
changes reads `16 (a1b2c3d, modified tree)`), `-` removed. `--service worker` shows only the
revisions that changed one service, which tells which versions of it ran
here and when:

```console
$ onedeploy history shop testing --service worker
revision 5  2026-12-03 10:07:44  rollback to 3  by alice  deployment 5 applied
  ~ worker  1 (rev-1) -> 1-hotfix (rev-1-h)
revision 4  2026-12-03 10:07:43  release 3  by alice  deployment 4 failed
  ~ worker  1-hotfix (rev-1-h) -> 1 (rev-1)
revision 3  2026-12-03 10:07:43  manual  by alice  deployment 3 applied
  ~ worker  1 (rev-1) -> 1-hotfix (rev-1-h)
revision 1  2026-12-03 10:07:42  release 1  by alice  deployment 1 applied
  + worker  1 (rev-1)
```

A service with [keep_versions](/state#keep_versions) also says which
earlier versions run beside the current one: `kept <versions> (was
<versions>)`, newest first, `none` when there are none, and
`keep_versions <n> (was <m>)` when that number changed:

```console
  ~ dev-static  7 (1a2b3c4) -> 8 (9f8e7d6), kept 7, 6 (was 6, 5)
```

The newest revision is the **desired** one. A revision whose deployment
failed in release is desired all the same: the environment should be like
that, and is `out of sync` until a deployment gets it there.

### The state of a revision

`onedeploy state get` prints a revision as a complete [state
document](/state):

```sh
onedeploy state get shop testing                  # the desired revision
onedeploy state get shop testing --revision 3     # a past one
onedeploy state get shop testing --release 3      # what release 3 would give: a draft
```

The output is what [`plan -f`](/plan-and-apply#the-manual-mode) takes back. A
service with `keep_versions` has its `keep_versions` and its
[kept](/state#kept) versions in it, as the master computed them.
`state get` fails (exit `1`) before the first revision.

## Status of an environment

`onedeploy status` compares the desired revision with what the agents
report:

```console
$ onedeploy status
PRODUCT  ENVIRONMENT  DEPLOY   REVISION  SOURCE         SYNC    AGENTS
shop     production   approve  -         -              empty   1/1
shop     testing      approve  5         rollback to 3  synced  2/2
```

| Sync | Meaning |
|---|---|
| `synced` | every agent the desired revision places a service on has released that service (its record names the same module, artifact, params and secrets; `where` does not count) and reports it converged, and no agent of the environment has a service the revision does not place on it; for a service with `keep_versions` this holds for every slot: the current version and each kept one, and no other slot of it |
| `applying` | a deployment runs |
| `empty` | no revision yet |
| `out of sync` | anything else |

With a product and an environment it shows every agent and service, the
desired and the released version (with the commit, and `modified tree` where
it applies), how many instances serve of how many are
wanted, and why a service is not in sync:

```console
$ onedeploy status shop testing
shop/testing  approve  revision 4 (release 3)  OUT OF SYNC
  a  online
    extra   -          9 (rev-9)           1/1  not in the desired state
    web     3 (rev-3)  2 (rev-2)           1/1  released 2, desired 3
    worker  1 (rev-1)  1-hotfix (rev-1-h)  1/1  released 1-hotfix, desired 1
  b  online
    extra   -          9 (rev-9)           1/1  not in the desired state
    web     3 (rev-3)  2 (rev-2)           1/1  released 2, desired 3
    worker  1 (rev-1)  1-hotfix (rev-1-h)  1/1  released 1-hotfix, desired 1
```

Other reasons are `not released`, `not converged: 1 of 2 serving`, `status
unknown: ...` and `agent offline, last report ...`. `not released` or
`released <x>, desired <y>` while the host runs the desired version means
the agent lost its record (it died during the release, or could not write
the file): the next plan shows `changed: record` and its apply brings the
record up to date without touching the service. Services that no agent
matches are listed, and so are the services still reported by agents that
no longer serve the environment or are disabled (`left`):

```console
  left
    b  web     2 (rev-2)           the agent is disabled
```

A service with [keep_versions](/state#keep_versions) has a row for each
of its slots, named `<service>@<slot>`: the current version first, then
the kept ones, newest first:

```console
$ onedeploy status crafter testing
crafter/testing  auto  revision 12 (release 9)  SYNCED
  web-1  online
    dev           8 (9f8e7d6)  8 (9f8e7d6)  1/1
    dev-static@8  8 (9f8e7d6)  8 (9f8e7d6)  1/1
    dev-static@7  7 (1a2b3c4)  7 (1a2b3c4)  1/1
    dev-static@6  6            6            1/1
```

A slot the agent reports beyond them (a version that dropped out of
`kept`, or a slot of a service that no longer has `keep_versions`) follows
them with `-` as the desired version and `not in the desired state`; so does
the plain service on a host where it now has `keep_versions`. A pin of the
service (`pinned 8`) shows on the row of the pinned version only.

The status is what the agents **reported last**. An agent reports right
after every task it ran and every `status_interval`, so right after an apply
the status may show the previous report for a moment (the [local
demo](/getting-started#the-local-demo) waits for `SYNCED`).

## Releases

The master keeps every release it has, numbered per product, and records
how each was made (`made_by`): `report` and `registry` by the master
itself, `create` and `push` by a person or a pipeline with the name of its
token (`by`). Pushing the same content again does not add a release
(`already known as release <n>`). A document that cannot be a release (it
does not parse, or it is of another product) is refused with the reason
and not kept: it takes no number, and the refusal is in the audit log.

```console
$ onedeploy releases shop
NUMBER  MADE  COMMIT   CREATED              SUBJECT
3       push  0000000  2026-12-03 10:00:00  release 3
2       push  0000000  2026-12-03 10:00:00  release 2
1       push  0000000  2026-12-03 10:00:00  release 1
$ onedeploy release show shop latest
release 3 of shop  made by alice with "onedeploy release push"
  commit    0000000000000000000000000000000000000003
  subject   release 3
  created   2026-12-03 10:00:00
  received  2026-12-03 10:07:43
  digest    156e188c988177dbc030b22e9dc4758f5540f16d90c179048cf08af30ed8ffb8
```

The head of `release show` says how the release was made:

| `made_by` | Head |
|---|---|
| `report` | `made by automation from the report of a1b2c3d` (`from a report` when the release names no commit) |
| `registry` | `made by automation from the versions in the registry` |
| `create` | `made by <token> with "onedeploy release create"` |
| `push` | `made by <token> with "onedeploy release push"` |

A release whose document names a description image and artifacts also
shows them, the artifacts sorted by image:

```text
  description  registry.example.internal/crafter/deploy-config  4 (77aa001)
  artifact     registry.example.internal/crafter/api            15 (a1b2c3d, modified tree)
  artifact     registry.example.internal/crafter/web            32 (a1b2c3d)
```

`latest` is the newest accepted release; `--document` prints the stored
document as well.

## Plans

```console
$ onedeploy plans shop
ID  CREATED              PRODUCT  ENVIRONMENT  SOURCE         STATUS     BY
7   2026-12-03 10:07:46  shop     testing      release 3      cancelled  alice
6   2026-12-03 10:07:46  shop     testing      release 3      failed     alice
5   2026-12-03 10:07:44  shop     testing      rollback to 3  applied    alice
4   2026-12-03 10:07:43  shop     testing      release 3      failed     alice
3   2026-12-03 10:07:43  shop     testing      manual         applied    alice
```

`onedeploy plans show <id>` shows a plan as `plan` printed it, with its
current status. The statuses are in [plan and
apply](/plan-and-apply#statuses-of-a-plan).

## Deployments and their logs

```console
$ onedeploy deployments shop testing
ID  ENVIRONMENT   PLAN  STATUS   STAGE    REVISION  BY     STARTED              FINISHED
5   shop/testing  5     applied  release  5         alice  2026-12-03 10:07:44  2026-12-03 10:07:44
4   shop/testing  4     failed   release  4         alice  2026-12-03 10:07:43  2026-12-03 10:07:44
3   shop/testing  3     applied  release  3         alice  2026-12-03 10:07:43  2026-12-03 10:07:43
```

`REVISION` is `-` for a deployment that failed in prepare: it recorded
none. `onedeploy deployments show <id>` lists the steps with their status,
what serves after a failed release, and the errors (an example is in [plan
and apply](/plan-and-apply#apply-the-deployment)).

The log of a deployment holds the deployer's lines (each step started, done
or failed, the end) and every line the modules wrote while they ran:

```console
$ onedeploy logs 2
10:07:42  a  web  step 1 prepare web on a: started
10:07:42  b  web  step 2 prepare web on b: started
10:07:42  b  web  fake: prepare web 2
10:07:42  a  web  fake: prepare web 2
10:07:42  b  web  step 2 prepare web on b: done
10:07:42  a  web  step 1 prepare web on a: done
10:07:42  a  web  step 3 release web on a: started
10:07:42  a  web  fake: release web 2
10:07:42  a  web  step 3 release web on a: done
10:07:42  b  web  step 4 release web on b: started
10:07:42  b  web  fake: release web 2
10:07:42  b  web  step 4 release web on b: done
10:07:42  deployment 2 applied
```

Each line is `<time, UTC>  <agent>  <service>  <text>`; a slot of a
`keep_versions` service is `<service>@<slot>` there, as in
`10:07:42  web-1  dev-static@8  step 3 release dev-static@8 on web-1: started`. `-f` follows a
running deployment to its end, as `apply` does; a lost connection is
retried from where the log stood.

## The audit log

`onedeploy audit [product [environment]]` lists every call that changed
something, newest first, with the token that made it, also the calls the
master refused. What is and is not recorded is described with [the
master](/server#the-audit-log).

```console
$ onedeploy audit shop
TIME                 WHO           ACTION        ENVIRONMENT   RESULT  DETAIL
2026-12-03 09:51:29  alice (user)  plan.create   shop/testing  ok      plan 7 ready
2026-12-03 09:51:29  alice (user)  plan.create   shop/testing  ok      plan 6 failed
2026-12-03 09:51:26  alice (user)  plan.apply    shop/testing  ok      deployment 5 of plan 5 started
2026-12-03 09:51:26  alice (user)  plan.create   shop/testing  ok      plan 5 ready (rollback to 3)
2026-12-03 09:51:25  alice (user)  plan.apply    shop/testing  ok      deployment 4 of plan 4 started
2026-12-03 09:51:25  alice (user)  release.push  shop          ok      release 3 added, revision 0000000000000000000000000000000000000003
```

## The agent's journal

Each agent appends every `release` and `remove` it carries out to its
journal, with the version and commit before and after (the first 12
characters, then `modified tree` for an artifact built from a tree with
uncommitted changes, as in `16 (a1b2c3d4e5f6, modified tree)`), the result and
the deployment. A slot of a `keep_versions` service is named
`<service>@<slot>`. It is the host's own record, read on the host:

```console
$ onedeploy agent history -c /etc/onedeploy/agent.yaml
TIME                  SERVICE              ACTION   FROM       TO                       RESULT                              DEPLOYMENT
2026-12-03T09:51:26Z  shop/testing/web     release  2 (rev-2)  3 (rev-3)                failed: release failed as scripted  4
2026-12-03T09:51:24Z  shop/testing/worker  release  1 (rev-1)  1-hotfix (rev-1-hotfix)  ok                                  3
2026-12-03T09:51:24Z  shop/testing/extra   release  -          9 (rev-9)                ok                                  3
```

See [the journal](/agent#the-journal) for its format and rotation.
