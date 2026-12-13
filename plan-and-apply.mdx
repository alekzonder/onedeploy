---
title: Plan and apply
description: How a change reaches the hosts - release, plan, apply; where a target comes from; the checks; how actions are decided; versions side by side; deployments, stages and steps; failures, rollback and retry; the manual mode; pins and hold.
---

Nothing changes on a host until a plan is applied: by a person, or by
[automation](/automation) on an environment with `deploy: auto`. The path
of every change is the same:

```text
release ──► plan ──► apply ──► deployment ──► new revision, hosts released
 (CI)      (checked,   (a person)  (prepare everywhere,
            stored)                 then release host by host)
```

1. A **release** reaches the master: CI pushes the [release
   document](/release-document) of a commit (`onedeploy release push`), and
   the master keeps it, numbered per product.
2. A **plan** is asked for one environment of a product (`onedeploy plan
   <product> <environment>`). The master builds the **target**, the full
   [state](/state) the environment should have, asks the agents of the
   environment about their hosts, decides what every agent would do to every
   service, runs the checks, and stores the plan. Nothing is touched.
3. A person (or automation) **applies** the plan (`onedeploy apply <id>`). The master starts
   a **deployment** that carries out exactly the stored plan, and records the
   target as the next **revision** of the environment, its desired state.

The desired revision is what the environment should be; what runs is what
the agents report. `onedeploy status` compares the two (see
[history](/history#status-of-an-environment)).

## When the environment requires deploy-config

With `require_deploy_config: true`, the master only plans releases it
verified in the registry. A pushed document, even one that names a
description, cannot establish that link. In a product with both kinds of
environment, the strict ones skip releases without proof. The usual
`after` and `approve` rules still apply. An explicit release for an
environment with `after` must match the release verified upstream.

The master checks the versioned tags of the description and all its
images against the stored digests when planning and again before starting
a deployment. If the registry is unavailable, automation waits and tries
again. You can apply an existing ready plan when the registry recovers.
A newer service `latest` alone does not invalidate an approval.

- Build a new plan after enabling the option. Plans made without proof,
  state files and new pins are refused. Remove any existing pin that
  overrides a release version.
- Retry and rollback work from a previously verified plan or revision
  while its exact images remain available. Older revisions remain in
  history without gaining proof.
- On the first deployment, a matching live image can show an update of
  `digest`. The agent records the pinned image for recovery without
  restarting healthy containers. Every agent must confirm the digest and version of each
  current image before an unchanged release can advance through `after`.
  The master checks unchanged units again when applying a saved plan.
- A kept slot uses the digest from the previous verified revision.
  A legacy slot without proof may stay in place until normal rotation.
  If a host would need to recreate it, the plan fails and identifies
  the slot and agent.

## Where the target comes from

| How you ask | Source of the plan | Target |
|---|---|---|
| `onedeploy plan p e` | `release N` | automation's target: the state the eligible release gives the environment (the latest accepted release, or for an environment with `after` the last release [verified](/automation#after-and-the-verified-release) there); applying it sets no hold |
| `onedeploy plan p e --release latest` | `release N` | the state the latest accepted release gives the environment |
| `onedeploy plan p e --release N` | `release N` | the state release `N` gives the environment |
| `onedeploy plan p e --revision N` | `rollback to N` | the state of revision `N` of the environment |
| `onedeploy plan p e -f state.yaml` | `manual` | the [state document](/state) in the file (`-` reads stdin) |
| `onedeploy retry p e` | the source of the failed plan | the target of the newest plan of the environment, which must have failed |
| `onedeploy rollback p e [--to N]` | `rollback to N` | the state of a past revision, see [rollback](#rollback) |

The state a release gives an environment is [derived](/state#deriving-a-state-from-a-release)
from the release's product file and artifacts, with the
[pins](#pins-and-hold) of the environment. A release whose product file
names an environment the master does not configure gives the warning
`environment "staging" of the product file is not configured on this
master`.

When the target is exactly what the environment already has and every host
already runs it, no plan is made: `nothing to change: crafter/testing is at
revision 3` (exit `0`).

Under its text output `onedeploy plan` (and `status`) says on stderr when
the registry holds versions newer than the last release of the product
(`crafter: the registry holds versions newer than release 8: onedeploy
release next crafter`): the plan is of releases, and
[`release create`](/release-document#making-a-release-by-hand) makes a new one.

The versions of the secrets: a release names none, so a plan of a release
takes the latest version of every secret. A state file, a revision (and so
a rollback) and a retry keep the versions they name; `--latest-secrets`
(`latest_secrets` in the API) takes the latest instead. A secret without a
version, or with version `0`, in a state file always takes the latest. The
target records the versions it took, and a new version of a secret is an
`update` of the service with the field `secrets`. See
[secrets](/secrets#versions).

## How a plan is made

The master takes the agents that serve the environment and are not
[disabled](/agent#disabling-an-agent) and places every service of the target:
a service goes to every such agent whose labels contain every entry of the
service's `where` (no `where`: to all of them). Then it asks each online
agent, for each service placed on it, two things through its module:
`check` (does the artifact exist, what commit is it built from, does the
release stop the service, how long may it take) and `status` (what runs on
the host now). The agents answer concurrently; one agent answers for its
services one after another. The whole plan waits at most `check_timeout` of
the [master's configuration](/server#keys) plus 30 seconds.

An agent runs **one task at a time**. A host that serves two products, or
two environments, answers the checks of a plan only after the task it runs:
a plan of one product waits behind a long release of the other on the same
host (an urgent rollback included). When an agent did not answer in time, no
plan is made and the error names every such agent and what it runs, `the
plan was not built: no answer within 2m30s from: agent a (busy with
deployment 12: release web), agent b (no task running)` (exit `1`): try
again when that deployment ended; an agent with no task running is broken or
cut off.

**The action of every agent and service is decided from that fresh
`status`, not from what the master stored**:

| Action | When | Shown as |
|---|---|---|
| none | the module says the service is exactly the target and serves (`converged`), and the agent's record of what it released last is the same release | `=` |
| create | the module has nothing of the service on the host (`present: false`) | `+` |
| update | anything else; the fields that differ from what the agent released last are named, `unknown` when the agent remembers no release, `health` when they are equal and the service does not serve as it should, `record` when the service runs the target but the agent recorded no release | `~` |
| remove | the agent reported the service in its last status report, but the target does not place it on that agent | `-` |

The host decides whether anything must be done to a service, but the
agent's record (its `<service>.json`, see [the state
directory](/agent#the-state-directory)) must also say what runs, because
the [status](/history#status-of-an-environment) compares it with the desired state. So a
service that is converged while the agent recorded another release, or
none (the agent died during a release the module finished, or could not
write its record), is an `update` with the fields of the record that differ,
or `changed: record` when there is no record. Its release changes nothing on
the host (a module's `release` of what already runs does nothing) and makes
the agent record it.

**Where** is placement, not part of what a host has released: a change of
`where` alone, on a host that still matches, is `none` (the new revision is
recorded, the services are not touched), and an agent that released a
service under another `where` is in sync with it.

A host whose status cannot be learned (the module failed, the agent did not
answer) is never taken as empty: the plan fails its state check. Removals
come from the agent's last report, which an agent sends right after every
task it ran and every `status_interval`.

**A service with [`keep_versions`](/state#keep_versions)** runs its current
version and the versions of its [`kept`](/state#kept) side by side, each in
its own *slot*. Such a service is placed as one, but checked, asked about
and acted on **per version**: every agent it is placed on gets a `check` and
a `status` for every slot, each with the artifact of that version, and every
slot has its own action, with the same four signs:

| Sign | For a slot |
|---|---|
| `+` | the slot of this version is not on the host |
| `=` | it runs and is the target |
| `~` | it differs or is not healthy (its `params` or secrets changed, or it does not serve as it should): an ordinary release of this slot by its module |
| `-` | the agent reports a slot the target does not have (a version that left `kept`) |

The actions of an agent are listed by service; within a service, the slot
of the current version first, then those of `kept` in their order, then the
slots to remove. A service that gets `keep_versions`, or loses it, is a `-`
of what ran and a `+` of what comes: the plain service and its slots are
named differently on the host (`static` and `static@8`). A commit the agents
find for a kept version is written to its entry of `kept`, as it is to the
artifact for the current one.

### The checks

A plan lists four checks; a plan is **ready** only when all four pass, and
**failed** otherwise. A failed plan is stored too, with the reasons:

| Check | What it checks |
|---|---|
| `state` | every placed service's module is installed on its agent and its params pass the module's schema; the status of every placed service (of every slot of a service with `keep_versions`) could be learned; for a service with `keep_versions`, the module runs several versions of a service on every agent of the service (it says [`slots`](/module-protocol#describe)), else `service static: module fake does not run several versions of a service (keep_versions)`, and no two of its versions share a slot (`service static: versions "1.2" and "1-2-77ac319b" share the slot "1-2-77ac319b"`). The agents are not asked about a service that fails either |
| `placement` | every service has at least one agent; every agent of the environment is online (`agent b is offline (last seen 2026-12-03T10:05:16Z)`; `service web: no agent matches where {role: web}`) |
| `artifact` | every agent's module found the artifact (`service web on web-1: the artifact registry.example.org/crafter/web:15 does not exist`); the commit the artifact is built from is the one the target names; all agents agree on its commit and digest |
| `secrets` | every secret of every service exists in the secrets provider in the version the target takes; the master reads only the metadata of a secret, never its value (`service web: secret db_password does not exist`, `service web: secret db_password version 9 does not exist`, `service web: secret db_password version 3 is deleted or destroyed`, `service web: secret db_password cannot read: <error>`). Without a secrets provider on the master a service with `secrets` cannot be planned: `service web: secrets need a secrets provider, none is configured`. The agents are not asked about a service whose secrets failed |

When the target names no commit for an artifact, the plan fills in the one
the agents found, so the revision records it.

`keep_versions` needs a master, its agents and their modules of 0.3.0 or
newer: an older module does not say `slots`, and the plan fails its `state`
check rather than run the versions as the plain service; an older agent
does not pass `slots` on to the master either, with the same result.
The detail `module … does not run several versions of a service
(keep_versions)` does not name the host: `onedeploy agents` shows the
modules and their versions of every agent, so the agent of the service with
an older module (or an older onedeploy) is the one to upgrade.

### Warnings

Warnings do not fail a plan; they are shown with it:

- the release names an environment the master does not configure;
- a file exported from an older revision: `the file was exported from
  revision 2, the environment is at 4; changed since: ~ web  2 (rev-2) -> 3
  (rev-3)`, or `the file names revision 9, which this master does not have`;
- an empty target that removes everything: `the target has no services:
  every service of crafter/testing is removed`;
- a [pin](#pins-and-hold) the target took: `service web: pinned to version
  12`, and one that matches no service of the release: `pin of service api
  (version 3) matches no service of release 118 in production` (also when
  the release has the service in another environment);
- for an environment with `after`, a service whose version is not the one
  in the desired revision of the `after` environment, what it runs now (on
  a target from a release or a file):
  `service web: version 14 is not what testing runs now (testing runs 12)`,
  or `(testing does not run web)`;
- what a module warns about in its `check`, for the docker module for
  example a missing healthcheck;
- a kept version whose artifact is gone from the registry where its slot
  would have to be created or updated: `service dev-static: kept version 5
  is gone from the registry and is not kept`, see [a kept version that is
  gone](#a-kept-version-that-is-gone).
- a state file that changes the version of a `keep_versions` service and
  whose `kept` leaves out the version that runs now (its slot is removed):
  `service static: version 8 runs now and is not in kept: its slot is
  removed; delete the key kept to have the list computed`, see [the manual
  mode](#the-manual-mode). A file that changes the image (`artifact.ref`) too
  gets no such warning: a computed list would not keep that version either.

### Reading a plan

```console
$ onedeploy plan shop testing
plan 4  shop/testing  (release 3, from revision 3)  READY
  a
    - extra   9 (rev-9)
    ~ web     2 (rev-2) -> 3 (rev-3)
      changed: params
    ~ worker  1-hotfix (rev-1-h) -> 1 (rev-1)
  b
    - extra   9 (rev-9)
    ~ web     2 (rev-2) -> 3 (rev-3)
      changed: params
    ~ worker  1-hotfix (rev-1-h) -> 1 (rev-1)
  checks: state ok, placement ok, artifact ok, secrets ok
apply with: onedeploy apply 4
```

The header has the id, the environment, the source, the revision the plan
was made against (`from revision 3`) and the status. Then per agent every
service with its action, version and first 7 characters of the commit
(`16 (a1b2c3d, modified tree)` for an artifact built from a tree with
uncommitted changes);
`(stops the service)` when the module says the release stops it (for docker
`rollout.strategy: recreate`). A failed check lists its reasons:

```console
plan 6  shop/testing  (release 3, from revision 5)  FAILED
  ...
  checks:
    state ok
    placement FAILED
      agent b is offline (last seen 2026-12-03T10:05:16Z)
    artifact ok
    secrets ok
```

A service with [keep_versions](#versions-side-by-side) has a line for each
of its slots, named `<service>@<slot>`, in the order and with the signs of
[how a plan is made](#how-a-plan-is-made): here version 8 comes beside 7
and 6, and 5 drops out:

```console
$ onedeploy plan crafter testing
plan 12  crafter/testing  (release 9, from revision 11)  READY
  web-1
    ~ dev           7 (1a2b3c4) -> 8 (9f8e7d6)
    + dev-static@8  8 (9f8e7d6)
    = dev-static@7  7 (1a2b3c4)
    = dev-static@6  6
    - dev-static@5  5
  checks: state ok, placement ok, artifact ok, secrets ok
apply with: onedeploy apply 12
```

`onedeploy plan` exits `1` for a failed plan. `onedeploy plans` lists the
stored plans and `onedeploy plans show <id>` shows one again.

### Statuses of a plan

| Status | Meaning |
|---|---|
| `ready` | passed its checks; can be applied |
| `failed` | failed its checks, or its deployment failed |
| `applying` | its deployment runs |
| `applied` | its deployment applied |
| `stale` | another plan of the environment was applied and recorded a revision after this one was made; build a new plan |
| `superseded` | a ready plan of automation that a newer plan of automation replaced; a plan a person made without a source counts as one of automation, so automation's next plan of the environment supersedes it too while it is not applied; a pass of automation that finds the environment at its target supersedes those whose target is not its desired revision (a plan that repairs drift is kept) |
| `cancelled` | cancelled with `onedeploy plans cancel <id>` |

Only a `ready` plan can be applied (`plan 2 is cancelled: only a ready plan
can be applied`). A plan made against a revision that is no longer the
desired one is refused and becomes stale: `the environment changed since
this plan was built; build a new plan`.

## Versions side by side

A service with [`keep_versions: N`](/state#keep_versions) runs its current
version and up to `N` earlier ones, the versions of its
[`kept`](/state#kept). Which versions those are is part of the target, and
where `kept` comes from depends on the source of the plan:

| Source of the target | `kept` |
|---|---|
| a release (also automation's target), a revision (`--revision`), `rollback` | computed by the rule below; the `kept` the source has is not used |
| a state file (`plan -f`) | as written in the file; without the key `kept`, computed by the rule |
| `retry` | as stored in the target of the failed plan, like the rest of it |

The list says what ran just before, not what ran once: after a rollback from
8 to 7 the pages of version 8 are still open, so its slot stays, although
the revision rolled back to did not have it.

**The rule**, for a service of the target with `keep_versions: N`:

1. The base is the same service in the desired revision of the environment
   (the one the plan is made against). When there is no desired revision,
   no such service, or it has another `artifact.ref` or no
   `keep_versions`, the base is empty.
2. The candidates are the version of the base, then its `kept`, in that
   order.
3. A candidate stays only when **at least one agent recorded a successful
   release of the slot of that version** (an agent of the environment that
   is not disabled: the agents the plan is made for). A version whose
   release failed never enters the list, so it does not fail the next
   deployments.
4. `kept` of the target is the first `N` candidates left, without the
   version of the target and without repeats.

With `N` = 2, for versions whose slots were released successfully:

| Desired revision | Target | `kept` of the target |
|---|---|---|
| none | 8 | empty |
| 7, kept 6, 5 | 8 | 7, 6 |
| 8, kept 7, 6 | 8 (`params` changed) | 7, 6 |
| 8, kept 7, 6 | 7 (rollback) | 8, 6 |
| 8, kept 7, 6 | 9, `keep_versions: 1` | 8 |

The base is the desired revision, not the last one applied: a deployment
that failed on another service may already have released the slot of the
new version, and its pages may have reached visitors. A kept entry carries
the commit (and `modified`) the base has for that version.

A computed `kept` is checked like a written one: a version whose slot is
that of the target's version fails the `state` check (`service static:
versions "1-2-77ac319b" and "1.2" share the slot "1-2-77ac319b"`).

### A kept version that is gone

A slot of a kept version that runs and is the target needs no registry: a
`check` that answers "the artifact does not exist" is ignored for it. When
the slot would have to be created or updated on some agent (a new host,
changed `params`) and the `check` there answers that the artifact does not
exist, the version leaves `kept` of the target with the warning `service
dev-static: kept version 5 is gone from the registry and is not kept`; the
plan does not fail, and the slot is removed where it runs. No older version
takes its place. So the list changes only together with a change that needs
a deployment anyway, never by itself. The current version is checked as
always, and a `check` that fails otherwise (the registry does not answer)
fails the `artifact` check, for a kept version too.

### Removing a kept version by hand

The step of a kept version's slot (created on a new host, updated after
`params` changed) is an ordinary step: when it fails, the deployment stops.
Take the version out of `kept` by hand:

```sh
onedeploy state get crafter testing > state.yaml
$EDITOR state.yaml          # delete the version from kept; kept: [] keeps none
onedeploy plan crafter testing -f state.yaml
onedeploy apply 13
```

The plan removes the slot of that version. The following targets are
computed from the new desired revision, so the version does not come back.
A version written into `kept` brings it back: its slot is created where no
agent runs it.

A state file keeps `kept` as written, also `kept: []`; `kept:` with no
value, left when you delete its last entry, keeps none as well. Delete the
key to have the master compute it.

### What this does not do

- It does not tell a proxy which version is the current one. A service with
  `keep_versions` fits where the request itself names the version (the
  address of static files, `/_a/<version>/`); where to send a request
  without a version, onedeploy does not decide. So a warm rollback of an
  application and long connections are not covered by it.
- A version lives by count only: not for a time, not until it is idle.
- A kept version has no `params` of its own: all versions of a service run
  with the same `params` and secrets of the state, as written (no
  `${version}` in `params`; a module reads the version from the label
  `io.onedeploy.version`).
- There is no explicit order between services: the order of a deployment is
  the rule under [Apply: the deployment](#apply-the-deployment).
- It needs a master, agents and modules of 0.3.0 or newer, see
  [the checks](#the-checks).

## Apply: the deployment

```console
$ onedeploy apply 4 --yes
...
deployment 4 started
10:05:15  b  web  step 3 prepare web on b: started
10:05:15  a  web  step 1 prepare web on a: started
10:05:15  b  web  fake: prepare web 3
...
10:05:15  a  web  step 5 release web on a: started
10:05:15  a  web  fake: release web 3
10:05:15  a  web  step 5 release web on a: failed: release failed as scripted
10:05:15  deployment 4 failed in release: release failed as scripted
deployment 4 failed in release at step 5 (release web on a): release failed as scripted; serves: previous
```

A deployment runs on the master, in two **stages**:

1. **prepare**: every agent prepares every service it creates or updates
   (for docker: pull the image, render the files), the agents at the same
   time, each agent one service after another. Nothing that runs is touched.
2. The target becomes the **desired revision** of the environment (unless it
   already is, as after a failed release that is retried). Every other
   ready plan of the environment becomes `stale`.
3. **release**, in two parts:
   1. The slots of the current version of the services with
      [`keep_versions`](#versions-side-by-side) that are created or updated
      (`+` and `~`), one agent after another (by name), on every agent of
      the environment. Usually these are only `+`: new containers next to
      the running ones. A `~` is here too, so that a retry after an
      interrupted deployment also brings the slot of the new version to
      every host first.
   2. The rest: one agent after another (by name), and on each agent one
      service after another: first the services and slots it creates or
      updates (the slots of kept versions among them), then the ones it
      removes (the slots that fell out of `kept` among them).

   Services whose action is `=` get no step. A plan without a
   `keep_versions` service has only the second part.

The first part is there because a slot only adds: the static files of
version 8 are on every host before the application of version 8 starts on
the first one, whichever host a page of version 8 then asks for them. A step
of a slot names the unit, `release static@8 on a`, and the log line and the
step carry the slot.

Once a `release` step succeeds the master notes the release in what it
knows of the agent's services, before the agent's next report: a plan made
right after the deployment (automation with the next release waiting) then
keeps the version just released instead of removing its slot.

A failed step stops the current attempt. The remaining steps are
`skipped`. With retries disabled, the deployment ends here. This example
shows a failed deployment from before retries were introduced.

```console
$ onedeploy deployments show 4
deployment 4  shop/testing  plan 4  FAILED in release  revision 4
  by alice, started 2026-12-03 10:05:15, finished 2026-12-03 10:05:15
  error: release failed as scripted
SEQ  STAGE    KIND     AGENT  SERVICE  STATUS   SERVES    ERROR
1    prepare  prepare  a      web      done     -         -
2    prepare  prepare  a      worker   done     -         -
3    prepare  prepare  b      web      done     -         -
4    prepare  prepare  b      worker   done     -         -
5    release  release  a      web      failed   previous  release failed as scripted
6    release  release  a      worker   skipped  -         -
7    release  remove   a      extra    skipped  -         -
8    release  release  b      web      skipped  -         -
9    release  release  b      worker   skipped  -         -
10   release  remove   b      extra    skipped  -         -
```

| | Values |
|---|---|
| Status of a deployment | `running`, `applied`, `failed`, `superseded` |
| Stage | `prepare`, `release`: where it is, or where it failed |
| Kind of a step | `prepare`, `release`, `remove` |
| Status of a step | `pending`, `running`, `done`, `failed`, `skipped` |

Each step is one task of an agent and may take at most `step_timeout`; a
`release` step takes the module's own `release_timeout_ms` instead, when the
module's `check` gave one (the docker module computes it from its rollout
params). One deployment runs per environment at a time; a second
plan requires explicit confirmation to replace the first.
The deployment does not depend on the command that started it: Ctrl-C of
`apply` stops only the following, and `onedeploy logs <id> -f` follows it
again. A master that stops leaves it running and continues it at its next
start (see [the master](/server#stopping-and-restarting)).

### Deployment recovery

When upgrading from 0.5, install the new agent and Docker module on every
host before updating the master. Back up the master database before it
migrates. Deployments already running keep their previous behavior.
In environments with recovery enabled, plans need to identify the approved
agent instances. Rebuild manual plans created by older masters. Automation
offers a fresh plan for approval when it encounters an old offer without
those identities.

New deployments retry by default. A failed plan still ends before deployment.
For a deployment, the first failure starts a 12-hour window. The master waits
30 seconds after the first failed attempt, then 1, 2, 5, 10 and 15 minutes
after successive failures. It keeps waiting 15 minutes between attempts
until the deadline. A different error or partial progress leaves that
deadline unchanged. Time spent retrying or restarting the master counts.
After a restart the master skips missed waits and runs at most one due
attempt. See [settings](/configuration#deployment-retries).

Each attempt uses the same deployment, plan, artifacts, digest evidence,
secret versions and placement. The master checks fresh agent status before
retrying and repeats only the work the target still needs. A previously
healthy replica can be repaired within the approved target. A change to
placement or an additional removal needs a new plan. The same deployment
records at most one desired revision. Only a fresh check of the full target,
including every replica and every removal, permits `applied` and promotion
through `after`.

```sh
onedeploy status crafter testing
onedeploy deployments show 44
onedeploy logs 44 -f
onedeploy hold crafter testing --reason "replace a failed disk"
onedeploy resume crafter testing
```

A deployment stays `running` through waits and pauses. The detail shows
the attempt, last error, time left, next retry and progress by unit.
An explicit hold freezes the window, wait and reminders immediately.
An issued task can finish. Resume continues with the remaining time. If a
manual deployment already held automation, resume the deployment first and
run `resume` again after it ends to return the environment to automation.

At the deadline the deployment fails. Healthy services keep running. A
late success cannot promote the release. A lost reply can leave an operation
unresolved even after timeout. Check its agent and task ID, restore contact
and make sure the old executor has stopped before retrying. Confirmation
cannot override an unresolved conflicting operation. If a removal is
blocked because the previous release never completed, inspect the agent
journal and the service on that host. Complete the interrupted rollout
before planning its removal. The Docker module refuses to delete an
unfinished target whose identity the approved plan cannot establish.

During recovery a newer eligible release can replace the deployment.
In `auto` the master considers the latest one. In `approve` the existing
approval covers retries of the same target only. Review the new plan and
confirm the displayed deployment ID. With `--yes`, pass `--replace 44` to
`apply` or `rollback`. A failed check leaves the original deployment in
place. If the actions change, review a fresh plan before confirming again.
The old deployment ends as `superseded` and links to the new ID. Each has
its own clock. Failure of the replacement never resumes its predecessor.

### What a failure leaves behind

The following describes a deployment that ended as `failed`.

- **A failure in prepare** changes nothing: no revision is recorded, the
  desired revision stays, nothing that runs was touched. Fix the cause and
  apply a new plan (or `retry`).
- **A failure in release** happens after the target became the desired
  revision: the history shows that revision with `deployment N failed`, and
  the environment is `out of sync` until a later deployment succeeds. The
  services released before the failure run the target; those after it were
  not touched. For the failed step the module says what serves now:

  | `serves` | Meaning |
  |---|---|
  | `previous` | the version before the release still serves (the docker module rolled back) |
  | `target` | the new version serves, but the release did not finish |
  | `mixed` | some instances of each serve |
  | `none` | nothing serves |

  An agent that went offline during a step fails it with `agent <name> went
  offline`.

  Slots already created stay: they are in the recorded revision (as the
  current version or in `kept`), and the next deployment keeps them.

## Rollback

```sh
onedeploy rollback crafter production            # the last state that worked
onedeploy rollback crafter production --to 40    # a revision you name
```

A rollback plans the content of a past revision, shows the plan, asks, applies
it and follows it, like `apply`. The result is a **new** revision with the
source `rollback to N`: the history stays linear and nothing is erased.

Without `--to` the master picks the newest revision whose deployment
**applied** and whose content **differs** from the desired one, among the
revisions older than a starting point. The starting point is the desired
revision; when the desired revision is itself a rollback (source `rollback
to M`), it is `M`. Revisions whose deployment failed or still runs, and
revisions no deployment recorded, are skipped.

So repeated `rollback` walks back through the states that were applied, one
per call, until there is nothing left (`nothing to roll back to`, exit `1`).
With revisions 1 = A, 2 = B, 3 = C, all applied:

| Call | Picks | New revision |
|---|---|---|
| `rollback` | 2 | 4 = B, `rollback to 2` |
| `rollback` | 1 (below 2) | 5 = A, `rollback to 1` |
| `rollback` | nothing below 1 | none: `nothing to roll back to` |
| `rollback --to 3` | 3 | 6 = C, `rollback to 3` |

After a failed apply the first rollback goes to the last state that worked
(1, 2 applied, 3 failed: `rollback` gives `rollback to 2`, the next one
`rollback to 1`). Any other new revision, from a release or a state file,
starts the walk again from itself: after the table, a release recorded as
7 = D makes `rollback` pick 6 (8 = C, `rollback to 6`). Only the source of
the desired revision counts, one level: 6 was itself `rollback to 3`, but
the next `rollback` walks on below 6, to 5 (9 = A), not below 3.

`--to N`, with the numbers of `onedeploy history`, goes anywhere: back,
forward again, or to a revision whose deployment failed.

The [`kept`](/state#kept) of a rollback's target is computed anew (see
[versions side by side](#versions-side-by-side)): rolling back from 8 to 7
keeps the slot of 8. For the same reason, choosing a revision without
`--to` does not compare `kept`: a revision that differs from the desired one
only in `kept` (a version removed by hand) does not count as different.

## Retry

```sh
onedeploy retry crafter testing
onedeploy retry crafter testing --deployment 44
```

Use `--deployment` to select a failed deployment after another plan was
created. A running deployment or a later successful deployment prevents
this retry. Use `rollback` to return to an earlier revision. Confirming a
retry starts a linked deployment with a fresh window. If the target
already runs, a fresh verification can suffice.

Without that option, `retry` plans again the target of the newest plan of the environment, which
must have failed, its checks or its deployment (otherwise `nothing to retry:
the last plan of crafter/testing did not fail`). It takes that target as it
was stored, including the commits the first plan filled in, and keeps its
source; the warnings of the original source are not repeated. The plan is
checked anew against the agents, so a target that failed because of a host
(offline, a full disk, a registry that was down) can be retried once the
host is fixed. After a failed release the target is already the desired
revision, so a successful retry records no new revision.

## The manual mode

A state file is the way to deploy something no release says: a hotfix
version, a changed param, a service of your own. Export the desired state,
edit it, plan it and apply it:

```sh
onedeploy state get shop testing > state.yaml   # the desired revision, here 2
$EDITOR state.yaml
onedeploy plan shop testing -f state.yaml
onedeploy apply 3 --yes
```

Here `worker` gets another version (its `revision` line is deleted, so the
plan fills in the commit the agents find) and a service `extra` is added:

```yaml
format: 1
product: shop
environment: testing
revision: 2
source: release 2
services:
  web:
    module: fake
    artifact:
      ref: shop/web
      version: "2"
      revision: rev-2
    where:
      role: web
    params: {}
  worker:
    module: fake
    artifact:
      ref: shop/worker
      version: "1-hotfix"
    params: {}
  extra:
    module: fake
    artifact:
      ref: shop/extra
      version: "9"
    params: {}
```

```console
$ onedeploy plan shop testing -f state.yaml
plan 3  shop/testing  (manual, from revision 2)  READY
  a
    + extra   9 (rev-9)
    = web     2 (rev-2)
    ~ worker  1 (rev-1) -> 1-hotfix (rev-1-h)
  b
    + extra   9 (rev-9)
    = web     2 (rev-2)
    ~ worker  1 (rev-1) -> 1-hotfix (rev-1-h)
  checks: state ok, placement ok, artifact ok, secrets ok
apply with: onedeploy apply 3
```

The applied file becomes revision 3 with the source `manual`. The file must
be for the same product and environment (`the file is for shop/production,
the plan is for shop/testing`). Its `revision` says which revision it was
exported from: when the environment has moved on since, the plan warns and
lists what changed (see [warnings](#warnings)), so an old export does not
silently undo a newer deployment. `source` is ignored. `onedeploy state get
--release N` writes the state a release would give, a draft to edit the same
way.

For a service with `keep_versions`, the file's `kept` is used as written;
without the key the master computes it (see [removing a kept version by
hand](#removing-a-kept-version-by-hand)). When you change the version of a
`keep_versions` service in an exported file, delete the key `kept` so that
the list is computed: the exported list does not hold the version that runs
now, and as written it would remove that version's slot (the plan warns).

The next plan from a release goes back to what the release says: a manual
change lasts until the next release is applied. Applying the file puts the
environment on [hold](#pins-and-hold), so automation leaves it there.

## Pins and hold

A **pin** is a rule of an environment, kept by the master and not part of
any state: this service stays at this version.

```sh
onedeploy pin crafter production web 12
onedeploy pins crafter production
onedeploy unpin crafter production web
```

Every target derived from a release (a plan without a source or with
`--release`, and automation) takes the pinned version of the service instead
of the release's: the artifact's `version` is replaced, its `ref` stays and
its commit is cleared. The plan says so with the warning `service web:
pinned to version 12`. A pin of a service the release does not have in the
environment changes nothing and warns: `pin of service api (version 3)
matches no service of release 118 in production`. Targets that name exact versions (a state file, a revision, a
rollback, a retry) are not affected. A pin may be set before its service
appears in a release. Setting or removing a pin makes automation reconcile
the environment.

`onedeploy state get <product> <environment> --release N` prints the state
release `N` gives with the pins too, and says so on stderr, never in the
document:

```text
service web: pinned to version 12 (release 118 has 14)
the state holds the pinned versions; run "onedeploy unpin crafter production <service>" first to get the release's own
```

A file made from it and planned with `plan -f` keeps the pinned versions as
exact versions: a later `unpin` does not change it.

**Hold** turns automation off for an environment: releases are still
accepted and shown, and plans and applies by hand work as always.

```sh
onedeploy hold crafter production --reason "db migration"
onedeploy resume crafter production
```

Applying by hand a plan that is not automation's (`rollback`, `retry`, a
plan from `--release`, a revision or a file) puts the environment on hold
by itself, with the reason `manual apply of plan <id>`, in the same step
that starts the deployment: otherwise automation would take the environment
back to its release at once. A plan built by automation, or by `onedeploy
plan` without a source, has automation's target and sets no hold. The
command says so:

```text
the environment is now on hold (manual apply of plan 57): run "onedeploy resume crafter production" to give it back to automation
```

With retries enabled, an explicit hold also pauses the active deployment.
A separate manual automation hold survives resuming that deployment.
See [deployment recovery](#deployment-recovery).

When no deployment is paused, `resume` shows the plan automation would build now and asks
for a confirmation, also on an environment with `deploy: auto`; after a yes
it clears hold and automation reconciles the environment. `onedeploy
status` shows `HOLD (by alice: db migration)` and marks pinned services
with `pinned <version>`.

See [automation](/automation) for what reconciles an environment and when.

## In scripts

`apply`, `rollback`, `retry` and `resume` need `--yes` when the input is
not a terminal (exit `2` without it). `/dev/null` counts as a terminal: with
`< /dev/null` the command asks, reads nothing and exits `1` with `not
applied`. Exit codes: `0` applied (or started, with `--detach`), `1` it
failed. See [the command line](/cli#scripts-and-ci).

## Not there yet

These parts of the design do not exist in this version:

- retention of old plans and deployments: the master removes only old
  logs and tasks (see [retention](/server#retention));
- a web interface: the [command line](/cli) and the [HTTP API](/api) are
  the ways in.
