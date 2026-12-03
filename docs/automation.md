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
[what automation does not do](#what-automation-does-not-do).

Plans and deployments of automation carry the name `automation` where a
person's carry the name of their token (`by automation` in `plans`,
`deployments` and `history`).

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

- a release of its product is accepted;
- one of its pins is set or removed;
- a deployment of the environment ends;
- the verified release of the environment its `after` names grows;
- `onedeploy resume` gives it back to automation;
- an agent that serves it comes online (a hello) or goes offline (silent
  for `agent_timeout`; disabling an agent counts as offline): the master
  looks at the agents' presence every 10 seconds (every heartbeat, a third
  of `agent_timeout`, when that is shorter), and also tells it as
  [notifications](/notifications) `agent-offline` and `agent-online`;
- a secret its desired revision names has a new version in OpenBao: the
  master looks every `secrets.interval` (see
  [secrets](/secrets#versions)), only at environments without hold, and
  reconciles only when a version really changed;
- the master starts (every environment, after the deployments a stopped
  master left running are resumed).

Nothing else reconciles on a timer, except a plan whose agents did not
answer (below). One environment is reconciled by one pass at a time: a trigger
during a pass makes one more pass after it. An environment where a
deployment runs is left alone until it ends.

## When something fails

- **A deployment of automation fails** (in prepare or in release): that
  target is never tried again by itself, also after a restart of the
  master. The next attempt comes with a new target (a new release, a pin,
  a new version of a secret) or from a person: `onedeploy retry`,
  `onedeploy rollback`, or a plan applied by hand.
- **A plan of automation for a new target fails its checks** (nothing was
  done on the hosts): it is built again only when the target or the set of online
  agents of the environment changes; the same target with the same agents
  is not checked again, and no new plan is stored.
- **The agents do not answer** in time (they are busy with another task,
  for example a long release of another product on a shared host, or they
  are silent): this is not a failed plan. Automation tries again by itself
  after 30 seconds, then waits twice as long each time, up to 5 minutes,
  and at once on any of the triggers above.
- **One notice per failed target**: a target that failed is reported once,
  not on every pass; the notice says how to retry.

## What automation does not do

Automation acts on a new target only. When its target is the desired
revision the environment has already, it builds nothing, stores no plan,
starts nothing and tells nobody, also when the plan would not be "nothing
to change":

- it does not repair hosts that drifted from the desired revision (a
  container removed or changed by hand, a service that is not converged);
- it does not place the release on a host added to the environment later;
- an agent of the environment that is offline (the checks fail) is no
  failed plan.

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
[`onedeploy resume`](/cli#onedeploy-resume) shows the plan automation would
build and asks before it gives the environment back.

A [pin](/cli#onedeploy-pin) keeps a service of an environment at a version:
the target of automation takes the pinned version instead of the
release's. Setting or removing a pin reconciles the environment, so a pin
is also the short way to put a version on an environment with `deploy:
auto`.

## Events

Automation reports what it does as events, written to the master's log
(INFO, `msg=event`), one line each: `plan-ready`, `plan-failed`,
`apply-succeeded` and `apply-failed` (the last two for every deployment,
also one a person applied):

```text
crafter/testing: plan 12 for release 14 is ready: 2 to update; applying it
crafter/production: plan 13 for release 14 is ready: 1 to update; apply with: onedeploy apply 13
crafter/testing: deployment 7 of plan 12 (release 14) applied: revision 9
crafter/testing: deployment 8 of plan 15 (release 15) failed in release: release failed as scripted; retry with: onedeploy retry crafter testing
crafter/testing: plan 16 for release 16 failed its checks (secrets); retry with: onedeploy retry crafter testing
```

When notify is enabled, each event is also sent as a
[notification](/notifications) through onenotify, with the changed
services, the source, and for a failure the step, its error and the last
lines of its log; a rejected release and an agent that goes offline or
comes back are notified too.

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
| `plan-failed` | the plan failed its checks; it is built again when the target or the online agents change |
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
