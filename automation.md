---
title: Automation
description: What the master does by itself - the one rule of reconciliation, deploy auto and approve, after and the verified release, what starts a pass, the failure policy, hold and pins, the events and what status shows.
---

The master reconciles every environment that is not on hold by one rule:
it works out the **target**, the state the *eligible release* gives the
environment with its [pins](/plan-and-apply#pins-and-hold) and the latest
versions of the secrets; when the target differs from what the environment
has (its desired revision), it builds a plan, exactly the plan `onedeploy
plan <product> <environment>` (without a source) builds. What happens to
that plan is the environment's `deploy` mode, set in
[server.yaml](/server#products). Automation acts on a new target only: see
[what automation does not do](#what-automation-does-not-do). The
[`kept`](/state#kept) versions of a service with `keep_versions` are
computed for automation's target by the same rule as for any plan (see
[versions side by side](/plan-and-apply#versions-side-by-side)), so a
target whose release says nothing about them still matches the desired
revision once the versions run.

Plans and deployments of automation carry the name `automation` where a
person's carry the name of their token (`by automation` in `plans`,
`deployments` and `history`).

With [require_deploy_config](/configuration#complete-deploy-config), only a
verified release is eligible. A report, a timeout and a pushed document
cannot stand in for the manifest. Pins cannot change its versions.

By default, automation treats releases from three sources alike:

- the master makes them itself, with `release: auto` in
  [server.yaml](/server#products), of the images the builder pushed to the
  registry ([what the master reads in the
  registry](/release-document#what-the-master-reads-in-the-registry)), when
  the builder's [report](/release-document#the-builders-report) says every
  build is done, or when nobody reported the versions within
  `registry.wait` and no build is recorded as not done ([when a release is
  made](/release-document#when-a-release-is-made));
- a person makes them with [`onedeploy release
  create`](/cli#onedeploy-release-create), in either mode, after
  [`onedeploy release next`](/cli#onedeploy-release-next) showed what the
  release would hold;
- a person or a pipeline pushes a document with [`onedeploy release
  push`](/cli#onedeploy-release-push).

So who can make automation deploy is whoever holds a `user` token, and,
with `release: auto`, whoever can push images to the registry of the
product (the builder's `publisher` token only reports how its runs ended).

A master upgraded from a version without automation starts with
automation on for every environment: at the first start an environment
with `deploy: auto` is taken to its eligible release, also one a person
rolled back. Where that is not wanted, start the upgraded master with
`deploy: approve` (the default) for those environments, which only leaves
plans ready, put them on [hold](#hold-and-pins), then set `deploy: auto`
again.

## Auto and approve

- `deploy: auto`: the plan is applied at once.
- `deploy: approve` (the default): the plan waits, `ready`, for a person to
  apply it with `onedeploy apply <id>`. It is not built again while it
  waits; a newer plan of automation (a new release, a pin) replaces it, and
  the old one becomes `superseded`. A plan a person builds without a source
  is a plan of automation like any other: automation's next plan of the
  environment supersedes it while it is not applied. A pass that finds the
  environment already at its target (a pin removed again, an agent back
  online, a release whose content is that of the desired revision)
  supersedes, without a notification, every ready plan of automation whose
  target is not the desired revision: it would bring the environment away
  from its target. A ready plan whose target is the desired revision, such
  as the one `onedeploy plan <product> <environment>` builds to repair
  hosts that drifted, is kept until it is applied or a new target comes. A
  plan a person built with a source (`--release`, `--revision`, `-f`) is
  never superseded.

Applying a plan of automation by hand, or a plan made by `onedeploy plan`
without a source, does not put the environment on hold: it is what
automation would do. Any other plan applied by hand does (see
[hold](#hold-and-pins)).

## After and the verified release

The eligible release of an environment without `after` is the latest
accepted release of the product. An environment with `after: testing` gets
only what was verified on testing: its eligible release is the **last
verified release** of testing. A release is verified on testing when
automation finds testing **not on hold**, at that release, with nothing to
change, whoever applied it:

- a deployment of automation (or of a plan made without a source) that
  applies release 14 on testing verifies it at once, unless testing was put
  on hold while it ran;
- a release applied by hand (`--release 14`, which puts testing on hold)
  is verified once testing is given back to automation with `onedeploy
  resume` and automation finds it at release 14 with nothing to change;
- a state file, a revision or a rollback is not a release: it verifies
  nothing.

A release that changes nothing on testing is verified there all the same:
when all of release 15's changes are for production (a param, a replica
count, a service that runs in production only), automation finds testing
with nothing to change, builds no plan and starts no deployment, verifies
release 15 on testing, and production gets its plan. `onedeploy status`
of testing then says `automation: applied: release 15 changes nothing
here; revision 9 (release 14) runs`.

While testing is on hold nothing is verified there, so the environments
after it get no new candidates.

The verified release only grows: a rollback on testing, a manual state,
hold or testing going out of sync do not lower it. So automation never
lowers the versions of production by itself. Whenever the verified release
of testing grows, the environments after it are reconciled at once.

A plan for an environment with `after` warns about every service whose
version is not the one in the desired revision of the `after`
environment, on any target from a release or a file: not what that
environment runs now. The version may have run there before (a rollback,
a pin to an older version since); the warning only says it is not what
runs there now:

```text
  warning: service web: version 14 is not what testing runs now (testing runs 12)
  warning: service api: version 3 is not what testing runs now (testing does not run api)
```

`onedeploy status <product> <environment>` shows the verified release in its
head line.

## What starts a pass

An environment is reconciled when:

- a release of its product is accepted: pushed, made by `release create`,
  or made by the master itself (`release: auto`);
- one of its pins is set or removed;
- a deployment of the environment ends;
- the verified release of the environment its `after` names grows;
- `onedeploy resume` gives it back to automation;
- an agent that serves it comes online (a hello) or goes offline (silent
  for `agent_timeout`; disabling an agent counts as offline): the master
  looks at the agents' presence every 10 seconds (every heartbeat, a third
  of `agent_timeout`, when that is shorter), and also tells it as
  [notifications](/notifications) `agent-offline` and `agent-online`;
- a secret changed in OpenBao: the master looks every `secrets.interval`
  (see [secrets](/secrets#versions)), only at environments without hold,
  at the secrets of the desired revision and of the plan automation works
  on, and reconciles an environment only when what it sees changed since
  it last looked (a new version, a missing secret that now exists), or
  when OpenBao answers again after it did not and the environment's last
  plan failed its checks. A version that stays unapplied (a plan waiting
  for a person) is one pass, not one pass per look;
- the master starts (every environment, after the deployments a stopped
  master left running are resumed).

One environment is reconciled by one pass at a time. A trigger during
a pass makes one more pass after it. During [deployment recovery](/plan-and-apply#deployment-recovery)
a newer eligible release can replace a running deployment. With `approve`
the operator confirms the replacement. Until then the master keeps trying
the approved release even if the environment named by `after` has moved on.

## When something fails

- **An attempt fails**. The master retries under the same ID until the
  configured deadline. A plan for a newer release that fails checks
  leaves this recovery running.
- **The deployment ends as failed**. Automation waits for a new target
  or a manual `retry`, `rollback` or apply.
- **A plan of automation for a new target fails its checks** (nothing was
  done on the hosts): it is built again only when the target or the set of
  online agents of the environment changes, or when the secrets check sees
  a change of the secrets it names (a missing secret was written, OpenBao
  answers again after it did not); the same target with the same agents is
  otherwise not checked again, and no new plan is stored. A plan that
  fails again for the same target is not told again. The failed plan
  supersedes every ready plan of automation of the environment whose
  target is another one, so that a person cannot apply what automation no
  longer aims at; a ready plan of the same target (a plan waiting on
  `deploy: approve` whose rebuild failed during an outage) is kept, and
  once the checks pass again it is that plan that waits: no second plan is
  stored and nobody is told again.
- **The agents do not answer** in time (they are busy with another task,
  for example a long release of another product on a shared host, or they
  are silent): this is not a failed plan. Automation tries again by itself
  after 30 seconds, then waits twice as long each time, up to 5 minutes,
  and at once on any of the triggers above.
- **One notice per failed target**: a target that failed is reported once,
  not on every pass; the notice says how to retry.

## What automation does not do

After a deployment succeeds, automation acts on a new target only. When its target is the desired
revision the environment has already, it builds nothing, stores no plan,
starts nothing and tells nobody, also when the plan would not be "nothing
to change":

- it does not repair hosts that drifted from the desired revision (a
  container removed or changed by hand, a service that is not converged);
- it does not place the release on a host added to the environment later;
- an agent of the environment that is offline (the checks fail) is no
  failed plan;
- OpenBao not answering is no failed plan either: while it does not
  answer, a plan keeps the versions of the desired revision for the
  secrets it cannot read, so the target looks like the desired revision
  even when it is not (a rotated secret). Automation then changes nothing
  at all: it stores no plan, supersedes none (a plan of a rotation waiting
  for `apply` stays ready), writes no outcome, verifies nothing and tells
  nobody, until OpenBao answers again.

The next release (or pin) does all of it, as part of its new target; until
then `onedeploy plan <product> <environment>` and `onedeploy apply <id>` do
it now (a plan made without a source puts the environment on no hold).
Status shows such an environment out of sync and says so (see [what status
shows](#what-status-shows)).

## Hold and pins

[Hold](/cli#onedeploy-hold) turns automation off for an environment:
releases are still accepted and shown, plans and applies by hand work as
always, and automation builds nothing there. Applying by hand a plan that
is not automation's puts the environment on hold by itself (`manual apply
of plan <id>`), so that automation does not take it back to its release at
once. Hold is checked again when automation starts a deployment, in the
same step: a hold set while automation was building its plan wins.

An explicit hold also pauses a deployment that has retries enabled.
Resume that deployment first and check `status` for a separate hold on
automation. When no deployment is paused,
[`onedeploy resume`](/cli#onedeploy-resume) says what automation will do
once the environment is given back, by the same rules as its passes, and
asks first: apply the plan it shows (`deploy: auto`), leave it ready for a
person (`approve`), nothing (nothing to change, or the environment is at
its target), nothing because the target failed to deploy before (no plan
is shown: `release 15 failed to deploy here; automation will not apply it
again: onedeploy retry crafter testing, or wait for a new release`),
nothing because the plan fails its checks (shown with its failures), or
that it waits (and why: also `the secrets provider cannot be read`). The
last line, after the yes or with `--yes`, says it again, as the master
says once hold is cleared.

A [pin](/cli#onedeploy-pin) keeps a service of an environment at a version:
the target of automation takes the pinned version instead of the
release's. Setting or removing a pin reconciles the environment, so a pin
is also the short way to put a version on an environment with `deploy:
auto`.

## Events

Automation reports what it does as events, written to the master's log
(INFO, `msg=event`), one line each: `plan-ready`, `plan-failed`,
`apply-succeeded`, `apply-failed` and `apply-superseded` (the last three for every deployment,
also one a person applied):

```text
crafter/testing: plan 12 for release 14 is ready: 2 to update; applying it
crafter/production: plan 13 for release 14 is ready: 1 to update; apply with: onedeploy apply 13
crafter/testing: deployment 7 of plan 12 (release 14) applied: revision 9
crafter/testing: deployment 8 of plan 15 (release 15) failed in release: release failed as scripted; retry with: onedeploy retry crafter testing
crafter/testing: plan 16 for release 16 failed its checks (secrets); retry with: onedeploy plan crafter testing
```

When notify is enabled, each event is also sent as a
[notification](/notifications) through onenotify, with the changed
services, the source, and any remaining problems; an agent that goes offline or comes back is notified
too, and so is, with `release: auto`, a set in the registry that cannot
make a release (`release-failed`, before automation of the environments
has anything to do).

## What status shows

`onedeploy status <product> <environment>` says what automation did last,
so that you can see why it does nothing:

```text
crafter/testing  auto  revision 9 (release 14), verified release 14  OUT OF SYNC
  automation: deploy-failed: release 15 failed on this environment; automation waits for a new release, a rollback or a retry
```

| Outcome | Meaning |
|---|---|
| `applied` | the environment is at automation's target |
| `waiting` | a plan waits for `onedeploy apply` (`deploy: approve`) |
| `plan-failed` | the plan failed its checks; it is built again when the target, the online agents or its secrets change |
| `deploy-failed` | the deployment failed; automation waits for a new release, a rollback or a retry |

When the environment is at automation's target but out of sync (hosts that
drifted, a host added later, an agent offline), the line says that
automation will not act on it:

```text
  automation: at release 14; the hosts differ from revision 9; automation acts on a new release only: onedeploy plan crafter testing
```

When automation can build no plan at all, the line says what keeps it from
building one now, in one line: no release is eligible yet (on an
environment with `after`, nothing has been verified on that environment
yet), the eligible release cannot be found, the agents did not answer
(`the plan was not built: no answer within 2m30s from: agent web1`; it is
tried again), or the planner cannot build the target, in the planner's
words. It takes the place of the outcome above,
also before automation ever acted on the environment:

```text
crafter/production  approve  no revision yet  EMPTY
  automation: waiting; no release has been verified on testing yet
```

The line goes away at the first pass that has a target again (a release
verified on testing, a pin removed, the agents answering), and while a
deployment of the environment runs. On hold the line is `automation: off
(hold)` whatever the reason, from the moment hold is set. The reason is
kept in the master's memory: right after a master start `status` shows no
reason until the first pass of the environment ran, a moment later.

The API gives the same as `automation` in the [status of an
environment](/api#pins-and-hold) (`at_target` true for the line above), and
the reason as `automation_waiting`.
