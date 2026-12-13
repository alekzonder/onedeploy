---
title: HTTP API
description: The master's HTTP API - tokens, errors, long polls, the flows with curl and a table of every route. The OpenAPI document is the reference.
---

Everything the client commands and the agents do goes through the master's
HTTP API, version 1, below `/api/v1/`. The [client commands](/cli) are the
usual way to use it; this page is for scripts, CI and other programs.
Requests and answers are JSON (`Content-Type: application/json`), with two
exceptions: a release is pushed as the YAML document it is, and the state of
an environment is answered as YAML (`application/yaml`). Times are UTC,
RFC 3339.

## The reference

The master serves its own description as an OpenAPI 3.1 document, without a
token:

```sh
curl -s http://127.0.0.1:8443/api/v1/openapi.json
```

It lists every route with its parameters and their limits, the request and
answer bodies, the status codes, the token kinds that may call it
(`x-onedeploy-token-kinds`) and the audit action it writes
(`x-onedeploy-audit-action`). It is the reference; this page explains how the
parts fit together. A test of the repository keeps the document equal to the
routes the master serves.

## Tokens

Every route except the OpenAPI document needs a token, sent as a bearer
token:

```
Authorization: Bearer od_3f6c...
```

Tokens are made on the master's host with [`onedeploy server token
create`](/server#tokens). There are three kinds, and a route says which kinds
may call it ([the table](#routes)):

| Kind | Who uses it | What it may call |
|---|---|---|
| `user` | a person, through the client commands | everything below `/api/v1/` except the routes of the agents: releases, plans, deployments, states, status, pins, hold, agents, audit; it may also push releases, ping and send build reports |
| `publisher` | the builder of one product | only `POST /api/v1/products/{product}/builds/report`, and only for its own product: `the publisher token of crafter may report the builds of crafter only, not of flat683`; pushing a release, the ping and the next release take a user token |
| `agent` | one agent | only the routes below `/api/v1/agent/`, and in its hello only the pairs `<product>/<environment>` given when the token was made |

Without a token or with an unknown one the answer is 401: `a token is
required: send it as Authorization: Bearer <token>`, `the token is unknown
or revoked`. A token of the wrong kind is 403: `a publisher token may not
call POST /api/v1/products/crafter/releases`. The master stores only the SHA-256 hash of a
token; tokens and the `Authorization` header never appear in its logs, its
answers or the audit log.

## Errors

A failure is answered with a status code and a JSON body whose field
`error` is a sentence for a person:

```json
{"error":"plan 2 is cancelled: only a ready plan can be applied"}
```

A release push that is refused is a 422 with the reason as `error`:
`{"error":"release: created is required"}`. Decide by the status code,
never by the text; where the code alone is not enough, a `reason` tells a
program what kind of failure it is:

| `reason` | Code | When |
|---|---|---|
| `agents_busy`, `agents_silent` | 503 | a plan was not built because agents did not answer in time (see [plan](#plan)) |
| `task_ended` | 409 | log lines of a task that has ended |
| `nothing_new` | 409 | a release of the next set asked for, and the last release has its versions (see [the next release](#the-next-release)) |
| `set_changed` | 409 | a release of the next set asked for with a `key` that is no longer the set's |
| `no_registry` | 409 | the next release of a product without a `registry` section |

The codes:

| Code | When |
|---|---|
| 400 | a bad request: a body that is not the expected JSON (`request body: json: unknown field "colour"`), a build report that cannot be read (`unsupported report format 2`), a bad number or duration in the path or the query (`limit "0": must be a number from 1 to 1000`) |
| 401 | no token, or an unknown or revoked one |
| 403 | a token of a kind the route does not allow, a publisher of another product, an agent that names pairs its token does not allow |
| 404 | an unknown product, environment, release, revision, plan, deployment, agent or task; an unknown route: `no such route: GET /api/v1/nope` |
| 405 | a known path with another method; the `Allow` header lists the methods |
| 409 | a conflict with the current state: `nothing new: the registry holds what release 8 of crafter has`, `nothing to roll back to`, `plan 2 is cancelled: only a ready plan can be applied`, `the environment changed since this plan was built; build a new plan`, `deployment 4 is running for crafter/testing`, `agent web-2 is not registered: send hello first`; for an agent also another protocol or another host (see [the agents' side](#the-agents-side)) |
| 413 | a body larger than 4 MiB |
| 422 | a request the master understood but cannot carry out: a release document that cannot be used, a release of a set that cannot make one (`waiting: …`, `cannot be made: …`), `unknown source "bogus"`, `nothing to retry: the last plan of crafter/testing did not fail`, a state file for another environment |
| 500 | an internal error, `internal error; see the log of the master` |
| 503 | `the master is stopping`; `the registry of crafter has not been read yet` |

## Long polls

Two routes wait for something to happen instead of being called in a loop.
`wait` is a Go duration such as `30s`.

- **`GET /api/v1/deployments/{id}/log?after=N&wait=30s`** answers the lines
  after line `N` (`after`, from 0, default 0) as soon as there is one, when
  the deployment finished, or when `wait` is over (0s to 60s, default 0: answer
  at once), whichever comes first. The answer is `{"lines": [...],
  "finished": bool}`; each line has its `seq`, so the next call asks for
  `after` = the last `seq`. The master keeps a log for `log.max_age` after
  the deployment ended (see [the master](/server#keys)): the log of a
  deployment that ended longer ago and has no line left is answered
  `{"lines": [], "finished": true, "removed": true, "max_age": "90d"}`;
  `removed` is absent otherwise. `limit` (1 to 1000, default 1000) caps the lines of
  one answer. This is how `onedeploy apply` and `onedeploy logs -f` follow a
  deployment.
- **`GET /api/v1/agent/tasks?wait=30s`** is how an agent waits for work: 200
  with the next task, or 204 when none came within the wait. A `prepare` or
  `release` of a service with secrets carries `secrets`: one reference per
  secret of the spec, `{"name", "path", "version"}`, the place in the
  secrets provider the agent reads it from (never a value; see
  [secrets](/secrets)). The wait is
  capped at the heartbeat, a third of the master's `agent_timeout`, which the
  master returns in the answer to the hello.

## The flows

The examples use a master on `127.0.0.1:8443` without TLS and tokens in
variables; with TLS add `--cacert ca.pem` when the certificate has its own CA.

### Push a release

A user sends the release document as it is (a publisher token may not):

```sh
curl -s -X POST -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/yaml' --data-binary @release.yaml \
  http://127.0.0.1:8443/api/v1/products/crafter/releases
```

```json
{"number":1,"added":true}
```

201 with `added: true` for a new release; 200 with `added: false` and the
number it already has when the master has the same content already; 422 with
the reason as `error` when the document cannot be a release (it does not
parse, or it is of another product): nothing is stored, it takes no number,
and the audit entry of the call (`release.push`) is not ok and carries the
reason. A release is listed with `made_by` (`report`, `registry`, `create`
or `push`) and `by`, the name of the token of `create` and `push`; the one
release asked for also lists its `description` and its `artifacts` (`ref`,
`version`, `revision`, `modified`), sorted by `ref`; see
[releases](/history#releases).

### Ping

A person or a pipeline with a user token asks the master to read the
[set of the product](/release-document#what-the-master-reads-in-the-registry)
in the registry now instead of at its next `registry.interval` (the builder
needs no ping: its [report](#build-report) makes the master look). The call
carries no data (no body, or `{}`): the master reads the images itself. It
answers at once and looks in the background:

```sh
curl -s -X POST -H "Authorization: Bearer $TOKEN" \
  http://127.0.0.1:8443/api/v1/products/crafter/releases/check
```

```json
{"checking":true,"ref":"registry.example.internal/crafter/deploy-config"}
```

`ref` is the product's `registry.description`. 202 always for a product
with a `registry` section; several pings while a look runs make one more
look, and a ping within 2 s of the end of the last look is served by one
look 2 s after it. A product without a `registry` section is 409: `product
flat683 has no registry section: releases come only by "onedeploy release
push"`. A lost ping loses nothing: the master looks every
`registry.interval` anyway.

### Build report

The builder sends one report per run, with the publisher token of the
product: how every build of a commit ended. The body is read as it is;
keys the master does not read are ignored. The keys, the statuses and what
the master keeps are in [the builder's
report](/release-document#the-builders-report).

```sh
curl -s -X POST -H "Authorization: Bearer $PUBLISHER_TOKEN" \
  -H 'Content-Type: application/json' --data-binary @report.json \
  http://127.0.0.1:8443/api/v1/products/crafter/builds/report
```

```json
{"clean":false,"not_done":["web failed"]}
```

202 with `clean` (the builds could be read and every build named is done)
and `not_done` (`web failed`, `the builds could not be read: <text>`;
empty when clean). A report that changed something makes the master look
at the registry now; the same bytes again change nothing. 400 with the
reason for a report that cannot be read (`unsupported report format 2`,
`build 3: the name is missing`), also for a status longer than 40 bytes or
with a space, a control or a format character, and for a control or format
character (U+2028 and U+2029 count as control characters) in `revision` or
a build's name; control and format characters of `subject` and
`builds_error` become spaces; 404 for an unknown product. A product keeps
at most 2000 build outcomes (a report that is not complete adds the builds
it names to the ones kept, a complete one replaces them): a report that
would make it keep more is answered 422 (`the report would make crafter
keep 2002 build outcomes, at most 2000: a complete report replaces them`)
and stores nothing. A product
without a `registry` section takes reports too. Versions never come from a
report.

### The next release

A person sees what a release made now would hold, and makes it. The master
looks at the set of the product in the registry and judges it against the
last release (whoever made it), the outcomes of the builds and the last
build report:

```sh
curl -s -H "Authorization: Bearer $TOKEN" \
  http://127.0.0.1:8443/api/v1/products/crafter/releases/next
```

```json
{"product":"crafter","mode":"approve","state":"ready","held":"report",
 "line":"waiting for the report of the build until 10:22 UTC",
 "key":"description=4\nregistry.example.internal/crafter/api=16\nregistry.example.internal/crafter/web=32",
 "last":8,"looked":"2026-12-05T10:12:30Z","new":true,
 "images":[
  {"ref":"registry.example.internal/crafter/api","release":{"ref":"registry.example.internal/crafter/api","version":"15"},
   "registry":{"ref":"registry.example.internal/crafter/api","version":"16","revision":"a1b2c3d"},"new":true},
  {"ref":"registry.example.internal/crafter/web","release":{"ref":"registry.example.internal/crafter/web","version":"32"},
   "registry":{"ref":"registry.example.internal/crafter/web","version":"32"},"new":false},
  {"ref":"registry.example.internal/crafter/deploy-config","description":true,
   "release":{"ref":"registry.example.internal/crafter/deploy-config","version":"4"},
   "registry":{"ref":"registry.example.internal/crafter/deploy-config","version":"4"},"new":false}]}
```

`state` is the set against the last release:

| `state` | `line` | A release can be made |
|---|---|---|
| `ready` | `ready: every build of a1b2c3d is done`, `ready: no report named these versions within 10m0s, and no build is recorded as not done` | yes; automation of a `release: auto` product makes it |
| `ready` with `held: build` | `waiting: web failed at a1b2c3d (reported 10:12 UTC)`, `waiting: the builds of a1b2c3d could not be read (reported 10:12 UTC)` | yes, by a person; automation does not while a build is recorded as not done |
| `ready` with `held: report` | `waiting for the report of the build until 10:22 UTC` | yes, by a person; automation waits for the report until `registry.wait` after the set last changed |
| `nothing-new` | `nothing new` | no: the last release has these versions |
| `waiting` | `waiting: <reason>` | no: an image or a version tag is missing; it may come |
| `unusable` | `cannot be made: <reason>` | no: what is published cannot make a release |
| `unread` | `the registry has not been read yet` | no |

A ready set is released by automation when a clean build report, not used
yet, arrived less than `registry.wait` ago (its commit goes into the
release), or else when no build is recorded as not done and the set has
not changed for `registry.wait`. A build recorded as not done holds the set
for as long as it stays recorded. Times are UTC; commits are shown by their
first 7 characters; at most three builds are named, then `(and N more)`.

`images` pair every image of the set with the same ref in the last release
(`release`, absent when it has none), the followed images by ref, then the
description (`description: true`); `new` is set on an image the registry
gave a version whose version differs from the last release's or that the
last release lacks (never on an image not pushed yet), and on the answer
when any image is new. `last` is the number of the last release, 0
when there is none. `looked` is when the set shown was read. When the
registry fails or does not answer within 15 s, the answer is still 200: the
set of the last look that worked, with `registry_error` saying why the
newest look failed. `?remembered=true` asks the registry nothing and
answers the set of the last look (`state: unread` before the first one). A
product without a `registry` section is 409 with the reason `no_registry`:
`product flat683 has no registry section: releases come only by "onedeploy
release push"`. Reading the next release is not audited.

To make the release, send the `key` that was shown (or no body, or `{}`, to
release whatever the master read at its last look; it does not look
again):

```sh
curl -s -X POST -H "Authorization: Bearer $TOKEN" \
  -d '{"key":"description=4\nregistry.example.internal/crafter/api=16\nregistry.example.internal/crafter/web=32"}' \
  http://127.0.0.1:8443/api/v1/products/crafter/releases/next
```

```json
{"number":9,"bypassed":"the report of the build until 10:22 UTC"}
```

201 with the number of the release, made by `create` under the name of the
token, in either release mode; the commit and subject of the release are
those of the clean report in force, none otherwise. `bypassed` says what
held the set when a person made the release anyway; it is absent when
nothing held it. The release triggers automation like a pushed one. The
audit entry (`release.create`) says `release 9 made from the registry`,
with `, around: <what held it>` when something did. A refusal spends no
release number:

| Code | `reason` | `error` |
|---|---|---|
| 409 | `nothing_new` | `nothing new: the registry holds what release 8 of crafter has` |
| 409 | `set_changed` | `the registry changed since it was shown: run "onedeploy release next crafter" again` |
| 409 | `no_registry` | `product flat683 has no registry section: releases come only by "onedeploy release push"` |
| 422 | | the `line` of the set: `waiting: <reason>` or `cannot be made: <reason>` |
| 503 | | `the registry of crafter has not been read yet`, followed by `: <why the look failed>` when one did |

### Plan

```sh
curl -s -X POST -H "Authorization: Bearer $TOKEN" -d '{}' \
  http://127.0.0.1:8443/api/v1/products/crafter/environments/testing/plans
```

The body names where the target comes from (see [the sources](/plan-and-apply#where-the-target-comes-from)):

| `source` | Other fields |
|---|---|
| `auto` (also an empty body `{}` or no `source`): automation's target, the [eligible release](/automation#after-and-the-verified-release) with the pins; the plan has `auto: true` and applying it sets no hold; 422 `no eligible release` (or `no release has been verified on testing yet`) when there is none | none |
| `latest`: the latest accepted release, with the pins | none |
| `release` | `release`: the number |
| `revision` | `revision`: the number |
| `file` | `state`: the state document as a YAML string |
| `retry` | optional `deployment`, a positive ID of a failed deployment of this environment. Omit for the latest failed plan when it is still the newest plan. |
| `rollback` | `revision`: optional |

`latest_secrets: true` asks for the latest versions of the secrets instead
of those the file or the revision names (see [secrets](/secrets#versions));
without a secrets provider on the master, a service with secrets cannot be
planned.
The answer is 201 with the plan (`status` `ready` or `failed`, the
`actions`, the `checks`, the `warnings` and the `target`), or 200 when
there is nothing to change:

```json
{"plan":null,"message":"nothing to change","revision":1}
```

An action may carry `slot` next to its `service`: the slot of a version of a
service that runs several versions side by side (`keep_versions`); see
[apply and follow](#apply-and-follow).

The request waits while the master asks the agents, at most `check_timeout`
plus 30 seconds. When agents did not answer by then, the answer is 503 and
names them and what each runs, with a `reason` a program can act on:

```json
{"error":"the plan was not built: no answer within 2m30s from: agent web-1 (busy with deployment 12: release web), agent web-2 (no task running)","reason":"agents_busy"}
```

`agents_busy` when at least one of them runs a task (try again later; an
agent runs one task at a time), `agents_silent` when none does (the agent or
its host is broken).

### Apply and follow

```sh
curl -s -X POST -H "Authorization: Bearer $TOKEN" http://127.0.0.1:8443/api/v1/plans/1/apply
```

202 with the deployment, `status: running`, and its steps, all `pending`.
The deployment runs on the master whether anybody follows it or not. Follow
its log with the long poll above, then read the end:

```sh
curl -s -H "Authorization: Bearer $TOKEN" "http://127.0.0.1:8443/api/v1/deployments/1/log?after=0&wait=30s"
curl -s -H "Authorization: Bearer $TOKEN" http://127.0.0.1:8443/api/v1/deployments/1
```

```json
{"lines":[{"seq":1,"time":"2026-12-03T09:58:14Z","agent":"web-1","service":"web","text":"step 1 prepare web on web-1: started"}],"finished":false}
```

An action of the plan, a step and a line of the log may carry `slot`: the
slot of a version of a service that runs several versions side by side
(`keep_versions`), next to its `service`. It is absent for an ordinary
service, so nothing changes for one.

The deployment stays `running` through waits and pauses. The log cursor
continues across attempts. It ends as `applied`, `failed` or `superseded`.
The deployment and environment status expose `recovery` when available.
It carries the effective policy (durations in nanoseconds), attempt number,
`started`, `attempt_finished`, `checking` during retry checks, `first_failure`,
`last_error`, `next_attempt`, `deadline`, per-unit
results and notice state. Subtract the current time from the deadline
for the remaining window. While paused, use `paused_at` instead for both
the deadline and the next retry. `pause_by` and `pause_reason` describe
the pause. Each unit names its agent, service, optional slot, version,
replica counts and status (`ready`, `failed`, `pending` or `unknown`).
The individual deployment carries current `steps`, including `task_id`
when issued, and previous attempts with their steps in `recovery.history`.

A plan with `replaces: 44` requires explicit confirmation via
`POST /api/v1/plans/{id}/apply?replace=44`. If the actions have changed, a 409 response can return a fresh plan URL
in `Location` for review and a new confirmation. A successful replacement
links the old and new deployments via `replaced_by` and `replaces`.
A manual retry links back to the failed deployment with `retry_of`.
See [recovery](/plan-and-apply#deployment-recovery).

Applying a plan that is not automation's (`auto` false: not built by
automation nor from the source `auto`) puts the environment on
[hold](/plan-and-apply#pins-and-hold), in the same transaction that starts
the deployment. When this apply set the hold, the answer carries it in
`hold_set`; it is absent when the environment was on hold already:

```json
{"id":1,"plan_id":1,"status":"running","hold_set":{"by":"alice","reason":"manual apply of plan 1"}}
```

### Pins and hold

```sh
curl -s -X PUT -H "Authorization: Bearer $TOKEN" -d '{"version":"12"}' \
  http://127.0.0.1:8443/api/v1/products/crafter/environments/testing/pins/web
curl -s -H "Authorization: Bearer $TOKEN" http://127.0.0.1:8443/api/v1/products/crafter/environments/testing/pins
curl -s -X DELETE -H "Authorization: Bearer $TOKEN" http://127.0.0.1:8443/api/v1/products/crafter/environments/testing/pins/web
```

A [pin](/plan-and-apply#pins-and-hold) makes a target derived from a release
take the pinned version of the service. `PUT` answers 200 with the pin
(`service`, `version`, `by`, `created`) and replaces a pin the service had;
the service need not be in any release yet. The version is checked as the
artifact version of a state is (not empty, no whitespace or control
characters, not beginning with `-`) and is at most 128 characters; a bad
version or service name is 400, an environment the master does not know
404. `DELETE` answers `{"removed":true}`, or `{"removed":false}` when the
service was not pinned. `GET` lists the pins by service.

```sh
curl -s -X POST -H "Authorization: Bearer $TOKEN" -d '{"reason":"db migration"}' \
  http://127.0.0.1:8443/api/v1/products/crafter/environments/testing/hold
curl -s -X POST -H "Authorization: Bearer $TOKEN" -d '{"confirm":false}' \
  http://127.0.0.1:8443/api/v1/products/crafter/environments/testing/resume
```

`hold` puts the environment on hold with the token's name as the holder and
the `reason` (may be empty; at most 256 characters, no control characters).
A hold also pauses an active deployment with retries enabled. The answer includes
`deployment_id` for a deployment pause. Repeating the hold keeps the
original pause. For an existing automation hold, the answer gives the
first holder and reason with `already: true`:

```json
{"by":"alice","reason":"db migration","already":false}
```

`resume` with `confirm: false` changes nothing and is not audited, also when
it is refused (an unknown environment is 404, unaudited, as for any read).
If a deployment is paused, the preview identifies its `deployment_id`.
Confirmation resumes that deployment first. A separate automation hold
leaves `hold: true` even with `resumed: true`. Call resume again after
the manual deployment to return the environment to automation.

Otherwise, on an environment on hold, `automation` says what automation will do once
it is resumed, by the rules of its passes: `action` and the same in one
line, `text`. `plan` is the plan it would act on (not stored), `null` when
there is none to show:

| `action` | What automation will do | `plan` |
|---|---|---|
| `apply` | apply the plan (`deploy: auto`) | the plan |
| `approve` | leave the plan ready for a person (`deploy: approve`) | the plan |
| `waits` | nothing: a ready plan of the same target waits for `apply` already (its id is in `text`) | the plan |
| `nothing` | nothing: nothing to change | `null` |
| `at-target` | nothing: the target is the desired revision, also when the hosts differ | `null` |
| `failed-before` | nothing: the target failed to deploy on the environment and is not applied again | `null` |
| `plan-failed` | nothing: the plan fails its checks | the plan |
| `waiting` | nothing: no plan can be built now (no eligible release, a deployment runs, the target cannot be planned), or the secrets provider cannot be read while the target looks like the desired revision (`automation waits: the secrets provider cannot be read`); `text` says why | `null` |

```json
{"plan":null,"automation":{"action":"failed-before","text":"release 15 failed to deploy here; automation will not apply it again: onedeploy retry crafter testing, or wait for a new release"},"resumed":false,"hold":true}
```

`automation` is absent and `plan` `null` when the environment is not on
hold, and when the master runs no automation; `hold` says whether the
environment is on hold. With `confirm: true` hold is cleared and automation
reconciles the environment; `resumed` is `false` when there was no hold to
clear. When this call cleared hold, `automation` says what automation will
do, by the same rules, worked out once hold is cleared and before
automation's pass (absent when it could not be worked out: hold is cleared
all the same); `plan` is `null`:

```json
{"plan":null,"automation":{"action":"apply","text":"automation will apply this plan of release 16 (deploy: auto)"},"resumed":true,"hold":false}
```

The status of an environment (`GET /api/v1/status` and the status of one
environment) carries `hold` (`by`, `reason`; absent when not on hold),
`pins` (version by service; absent when none), `verified_release` (0
when none) and `automation`, what [automation](/automation#what-status-shows)
did last (absent when it has not acted on the environment): `outcome` is
`applied`, `waiting`, `plan-failed` or `deploy-failed`, `target_release` the
release of that target, and `at_target` is true when the outcome is
`applied` and the desired revision is that target (automation acts again
only on a new target, also when the hosts are out of sync):

```json
{"automation":{"outcome":"deploy-failed","target_release":14}}
```

`automation_waiting` says, in one line, what keeps automation from building
a plan for the environment now: no release is eligible there yet (`no
release has been verified on testing yet`, `no release of crafter has been
accepted yet`), the eligible release cannot be found (the error), the
agents did not answer (`the plan was not built: no answer within 2m30s
from: agent web1`), or the planner cannot build the target, in its words.
It is absent when the last pass of automation got a target, while a
deployment of the environment runs, when the environment is on hold (also
when hold was set after the last pass), and right after a master start
until the first pass of the environment ran.
`onedeploy status` shows it as `automation: waiting; <reason>`:

```json
{"verified_release":0,"automation_waiting":"no release has been verified on testing yet"}
```

### Look

```sh
curl -s -H "Authorization: Bearer $TOKEN" http://127.0.0.1:8443/api/v1/products/crafter/environments/testing
curl -s -H "Authorization: Bearer $TOKEN" http://127.0.0.1:8443/api/v1/products/crafter/environments/testing/state
curl -s -H "Authorization: Bearer $TOKEN" "http://127.0.0.1:8443/api/v1/audit?product=crafter&limit=20"
```

The first answers the status of the environment: the desired revision, the
`sync` (`synced`, `applying`, `empty`, `out of sync`) and, per agent, every
service with the desired and the actual artifact. A service with
[keep_versions](/state#keep_versions) has a row for each of its slots, which
carries `slot` next to `service` (absent for an ordinary service), and so
does an entry of `left`. The second answers the
desired state as a YAML [state document](/state) (`?revision=N` a past one,
`?release=N` the draft a release would give, with the pins).
A draft that took pins says which in two headers, each a query string
`service=version` sorted by service (values are URL-encoded): the pinned
versions and the release's own versions of the same services. Both are
absent when the draft took no pin:

```text
X-Onedeploy-Pinned: web=12
X-Onedeploy-Release-Versions: web=14
```

Listings answer `[]` when they are empty, never `null`.

### The agents' side

A planned action can pin the agent `instance` and `module`. Such tasks use
a `guarded-` prefix before any `digest-` prefix so an older agent rejects
them. The task may include `from`, the prior service. A result can include
`recorded` and `released` to compare agent records with fresh status.
See [module status](/module-protocol#status).

An agent first sends its hello (`POST /api/v1/agent/hello`: its name, version,
the protocol it speaks, its instance, the pairs it serves, its labels and
modules); the answer holds the heartbeat, the master's protocol and a new
**session**. Then it loops: it waits for a task (`GET
/api/v1/agent/tasks`), runs it, streams its log lines (`POST
.../tasks/{id}/log`: each batch carries `first`, the number of its first line
within the task, so that a batch sent again is not stored twice; the lines of
a task that has ended are 409 with the reason `task_ended`), sends the
result (`POST .../tasks/{id}/result`) and reports its services (`POST
/api/v1/agent/status`; the report is checked whole and refused with 400, and
nothing of it stored, when a name breaks the
[name rules](/product-file#names), a service is in it twice, or a service is of a
pair the agent's hello did not declare). A task and a reported service may
carry `slot` next to `service`: the slot of a version of a service that runs
several versions side by side, absent for an ordinary service; a slot name
breaks the [name rules](/product-file#names) as well, and a service is
in the report twice when its service and slot repeat (`service
crafter/testing/web@7 is in the report twice`). Every one of these calls
carries the session in a header:

```
X-Onedeploy-Session: 6d1f0c...
```

A call of an agent that has not sent a hello yet, or was deleted, is 409
`agent web-2 is not registered: send hello first`; a call without the
session, or with the session of an earlier hello, is 409 `the session of
agent web-2 is missing or was replaced by another hello: send hello first`.
The agent then sends its hello again. Every accepted hello starts a new
session and ends the one before. A hello that carries the session it
replaces (the agent says hello again after a 409 or a lost connection) is an
ordinary reconnect. A hello without it, while that session was live (seen
within a heartbeat), comes from another process with the same instance: the
master logs `the session of agent web-2 was replaced while it was live` at
WARN. Once after an agent restart is normal; repeated warnings may indicate two agents
with copies of the same identity. The agent takes an exclusive lock on its
state directory to prevent concurrent use on the same host.

The **instance** is a random id the agent made once and keeps in its state
directory. A hello with another instance than the agent's current one (a
second host started with a copy of the agent's configuration and token) is
409 `agent web-2 is already connected from another host; give every host
its own name and token (a host that replaces it is accepted once the old one
has been silent for 1m30s)` while the current one is online (the duration is
the master's `agent_timeout`), logged at WARN and audited. When the
current one is offline, the new instance takes over (a replaced host):
logged at WARN and audited with `instance changed`.

Every request of an agent counts as a sign of life; see [online and
offline](/agent#online-and-offline).

### The master-agent protocol

The agent routes are a protocol of their own, version `1` (not the [module
protocol](/module-protocol)). The hello carries `protocol`, and the answer
the master's. A master refuses an agent that speaks another number, 409
`agent web-2 speaks protocol 0, this master speaks 1: upgrade the agent`; an
agent refuses a master that answers another, `the master speaks protocol 2,
this agent speaks 1: upgrade the agent`, and keeps trying with its backoff
(it logs the refusal once, not at every try).

The rule of compatibility: **adding an optional field** to a body of the
agent routes **does not change the number**, because on these routes both
sides ignore fields they do not know, and no schema of their bodies in the
[OpenAPI document](#the-reference) forbids them (the user routes refuse
them: `request body: json: unknown field "colour"`; the build report ignores
the keys it does not read, as a contract with the builder). `slot` of a
task, a service and a step is such a field, so the number stays 1. Anything
else (a new required field, a field whose meaning changes, a new rule) is a
new number. Upgrade the master first, then the agents.

## The audit log

Every call of a route with an audit action is written to the audit log, also
when the master refuses it: who (the token's name and kind), the action, the
product and environment, ok or refused, and a detail. This covers every call
of user and publisher tokens that changes something, and an agent's hello.
Reading (any `GET`) is not audited, and neither are an agent's polls, log
lines, results and status reports, nor a `resume` with `confirm: false`,
which only asks. Read it with `GET /api/v1/audit` or
[`onedeploy audit`](/history#the-audit-log).

## Routes

Every route of the master. Tokens: the kinds that may call it. Audit: the
action written to the audit log, `-` when the call is not audited.

| Route | Tokens | Audit | What it does |
|---|---|---|---|
| `POST /api/v1/products/{product}/builds/report` | user, publisher | `build.report` | The builder's report of a run (JSON, unknown keys ignored); 202 `{"clean":false,"not_done":["web failed"]}`, 400 unreadable; makes the master look at the registry |
| `POST /api/v1/products/{product}/releases` | user | `release.push` | Push a release document (YAML body); 201 new (triggers automation), 200 known, 422 refused (not stored) |
| `POST /api/v1/products/{product}/releases/check` | user | `release.check` | The ping: read the set of the product in the registry now; no body or `{}`; 202 `{"checking":true,"ref":"…"}`, 409 without a `registry` section |
| `GET /api/v1/products/{product}/releases/next` | user | - | The next release: the set in the registry against the last release; looks now unless `remembered=true`; 409 `no_registry` |
| `POST /api/v1/products/{product}/releases/next` | user | `release.create` | Make a release of the set of the last look; body none, `{}` or `{"key":"…"}`; 201 `{"number":9}` (triggers automation), 409 `nothing_new` / `set_changed` / `no_registry`, 422 the set cannot make one, 503 not read yet |
| `GET /api/v1/products/{product}/releases` | user | - | List the releases of a product, newest first; `limit` |
| `GET /api/v1/products/{product}/releases/{number}` | user | - | One release with its document; `number` may be `latest` |
| `POST /api/v1/agent/hello` | agent | `agent.hello` | Register an agent; answers the heartbeat, the protocol and a session |
| `GET /api/v1/agent/tasks` | agent | - | Wait for the next task; `wait`; 204 when none |
| `POST /api/v1/agent/tasks/{id}/log` | agent | - | Send log lines of a task |
| `POST /api/v1/agent/tasks/{id}/result` | agent | - | Send the result of a task |
| `POST /api/v1/agent/status` | agent | - | Report the services of the agent |
| `POST /api/v1/products/{product}/environments/{environment}/plans` | user | `plan.create` | Make a plan; 201 a plan, 200 nothing to change |
| `GET /api/v1/plans` | user | - | List plans, newest first; `product`, `environment`, `limit` |
| `GET /api/v1/plans/{id}` | user | - | One plan with its target |
| `POST /api/v1/plans/{id}/cancel` | user | `plan.cancel` | Cancel a ready plan |
| `POST /api/v1/plans/{id}/apply` | user | `plan.apply` | Apply a ready plan; 202 the deployment |
| `GET /api/v1/deployments` | user | - | List deployments, newest first; `product`, `environment`, `limit` |
| `GET /api/v1/deployments/{id}` | user | - | One deployment with its steps |
| `GET /api/v1/deployments/{id}/log` | user | - | The log of a deployment; `after`, `wait`, `limit` |
| `GET /api/v1/products/{product}/environments/{environment}/state` | user | - | The desired state as YAML; `revision`, `release` |
| `GET /api/v1/products/{product}/environments/{environment}/revisions` | user | - | The revisions, newest first, with the changes of each; `limit`, `service` |
| `GET /api/v1/status` | user | - | The status of every environment; `product` |
| `GET /api/v1/products/{product}/environments/{environment}` | user | - | The status of one environment, per agent and service |
| `GET /api/v1/products/{product}/environments/{environment}/pins` | user | - | The pins of an environment, by service |
| `PUT /api/v1/products/{product}/environments/{environment}/pins/{service}` | user | `pin.set` | Pin a service to a version; triggers automation |
| `DELETE /api/v1/products/{product}/environments/{environment}/pins/{service}` | user | `pin.remove` | Remove the pin of a service; `removed` false when there was none |
| `POST /api/v1/products/{product}/environments/{environment}/hold` | user | `hold.set` | Put an environment on hold; `already` when it was |
| `POST /api/v1/products/{product}/environments/{environment}/resume` | user | `hold.resume` | Show what automation would do (`confirm: false`, not audited) or clear hold (`confirm: true`) |
| `GET /api/v1/agents` | user | - | List the agents |
| `POST /api/v1/agents/{name}/disable` | user | `agent.disable` | Disable an agent |
| `POST /api/v1/agents/{name}/enable` | user | `agent.enable` | Enable an agent |
| `GET /api/v1/audit` | user | - | The audit log, newest first; `product`, `environment`, `limit` |
| `GET /api/v1/openapi.json` | none | - | The OpenAPI document |

The `limit` of a listing is 1 to 1000, default 50.
