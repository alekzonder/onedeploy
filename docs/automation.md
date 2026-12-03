---
title: Automation
description: What the master does by itself - the one rule of reconciliation, deploy auto and approve, after and the verified release, what starts a pass, the failure policy, hold and pins, the events and what status shows.
---

The master reconciles every environment that is not on hold by one rule:
it works out the **target**, the state the *eligible release* gives the
environment with its [pins](/plan-and-apply#pins-and-hold) and the latest
versions of the secrets; when the target differs from what the environment
has, it builds a plan, exactly the plan `onedeploy plan <product>
<environment>` (without a source) builds. What happens to that plan is the
environment's `deploy` mode, set in [server.yaml](/server#products).

Plans and deployments of automation carry the name `automation` where a
person's carry the name of their token (`by automation` in `plans`,
`deployments` and `history`).

## Auto and approve

- `deploy: auto`: the plan is applied at once.
- `deploy: approve` (the default): the plan waits, `ready`, for a person to
  apply it with `onedeploy apply <id>`. It is not built again while it
  waits; a newer plan of automation (a new release, a pin) replaces it, and
  the old one becomes `superseded`.

Applying a plan of automation by hand, or a plan made by `onedeploy plan`
without a source, does not put the environment on hold: it is what
automation would do. Any other plan applied by hand does (see
[hold](#hold-and-pins)).

## After and the verified release

The eligible release of an environment without `after` is the latest
accepted release of the product. An environment with `after: testing` gets
only what was verified on testing: its eligible release is the **last
verified release** of testing, the last release that a plan of automation
(or one made without a source) applied there. A release applied with
`--release`, a state file or a rollback verifies nothing.

The verified release only grows: a rollback on testing, a manual state,
hold or testing going out of sync do not lower it. So automation never
lowers the versions of production by itself, and while testing is on hold
production gets no new candidates. When testing verifies a release, the
environments after it are reconciled at once.

A plan for an environment with `after` warns about every service whose
version is not the one the `after` environment's desired revision has, on
any target from a release or a file:

```text
  warning: service web: version 14 has not run on testing (testing has 12)
  warning: service api: version 3 has not run on testing (testing does not have it)
```

`onedeploy status <product> <environment>` shows the verified release in its
head line.

## What starts a pass

An environment is reconciled when:

- a release of its product is accepted;
- one of its pins is set or removed;
- a deployment of the environment ends (and, when it applied, every
  environment whose `after` is this one);
- `onedeploy resume` gives it back to automation;
- an agent that serves it comes online (a hello) or goes offline (silent
  for `agent_timeout`; disabling an agent counts as offline);
- the master starts (every environment, after the deployments a stopped
  master left running are resumed).

Nothing reconciles on a timer, except a plan whose agents did not answer
(below). One environment is reconciled by one pass at a time: a trigger
during a pass makes one more pass after it. An environment where a
deployment runs is left alone until it ends.

## When something fails

- **A deployment of automation fails** (in prepare or in release): that
  target is never tried again by itself, also after a restart of the
  master. The next attempt comes with a new target (a new release, a pin,
  a new version of a secret) or from a person: `onedeploy retry`,
  `onedeploy rollback`, or a plan applied by hand.
- **A plan of automation fails its checks** (nothing was done on the
  hosts): it is built again only when the target or the set of online
  agents of the environment changes; the same target with the same agents
  is not checked again, and no new plan is stored.
- **The agents do not answer** in time (they are busy with another task,
  for example a long release of another product on a shared host, or they
  are silent): this is not a failed plan. Automation tries again by itself
  after 30 seconds, then waits twice as long each time, up to 5 minutes,
  and at once on any of the triggers above.
- **One notice per failed target**: a target that failed is reported once,
  not on every pass; the notice says how to retry.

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

Notifications through onenotify are [not there yet](/plan-and-apply#not-there-yet).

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

The API gives the same as `automation` in the [status of an
environment](/api#pins-and-hold).
