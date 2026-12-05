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
| `user` | a person, through the client commands | everything below `/api/v1/` except the routes of the agents: releases, plans, deployments, states, status, pins, hold, agents, audit; it may also push releases |
| `publisher` | the CI of one product | only `POST /api/v1/products/{product}/releases` and `POST /api/v1/products/{product}/releases/check`, and only for its own product: `the publisher token of crafter may push releases of crafter only, not of flat683` |
| `agent` | one agent | only the routes below `/api/v1/agent/`, and in its hello only the pairs `<product>/<environment>` given when the token was made |

Without a token or with an unknown one the answer is 401: `a token is
required: send it as Authorization: Bearer <token>`, `the token is unknown
or revoked`. A token of the wrong kind is 403: `a publisher token may not
call GET /api/v1/agents`. The master stores only the SHA-256 hash of a
token; tokens and the `Authorization` header never appear in its logs, its
answers or the audit log.

## Errors

A failure is answered with a status code and a JSON body with one field,
`error`, a sentence for a person:

```json
{"error":"plan 2 is cancelled: only a ready plan can be applied"}
```

A release push that is refused is a 422 with the reason as `error`:
`{"error":"release: created is required"}`. Decide by the status code,
never by the text:

| Code | When |
|---|---|
| 400 | a bad request: a body that is not the expected JSON (`request body: json: unknown field "colour"`), a bad number or duration in the path or the query (`limit "0": must be a number from 1 to 1000`) |
| 401 | no token, or an unknown or revoked one |
| 403 | a token of a kind the route does not allow, a publisher of another product, an agent that names pairs its token does not allow |
| 404 | an unknown product, environment, release, revision, plan, deployment, agent or task; an unknown route: `no such route: GET /api/v1/nope` |
| 405 | a known path with another method; the `Allow` header lists the methods |
| 409 | a conflict with the current state: `nothing to roll back to`, `plan 2 is cancelled: only a ready plan can be applied`, `the environment changed since this plan was built; build a new plan`, `deployment 4 is running for crafter/testing`, `agent web-2 is not registered: send hello first`; for an agent also another protocol or another host (see [the agents' side](#the-agents-side)) |
| 413 | a body larger than 4 MiB |
| 422 | a request the master understood but cannot carry out: a release document that cannot be used, `unknown source "bogus"`, `nothing to retry: the last plan of crafter/testing did not fail`, a state file for another environment |
| 500 | an internal error, `internal error; see the log of the master` |
| 503 | `the master is stopping` |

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

A publisher (or a user) sends the release document as it is:

```sh
curl -s -X POST -H "Authorization: Bearer $PUBLISHER_TOKEN" \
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

A build system that published images asks the master to read the
[set of the product](/release-document#what-the-master-reads-in-the-registry)
in the registry now instead of at its next `registry.interval`. The call
carries no data (no body, or `{}`): the master reads the images itself. It
answers at once and looks in the background:

```sh
curl -s -X POST -H "Authorization: Bearer $PUBLISHER_TOKEN" \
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
| `retry` | none |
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

The deployment's `status` ends as `applied` or `failed`; a failed one names
its `stage` and `error`, and its failed step the `serves` the module
reported.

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
On an environment on hold already nothing changes: the answer gives the
first holder and reason with `already: true`:

```json
{"by":"alice","reason":"db migration","already":false}
```

`resume` with `confirm: false` changes nothing and is not audited, also when
it is refused (an unknown environment is 404, unaudited, as for any read).
On an environment on hold, `automation` says what automation will do once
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
service with the desired and the actual artifact. The second answers the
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
pair the agent's hello did not declare). Every one of these calls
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
WARN. Once after an agent restart is normal; two processes that share one
agent's name, token and state directory keep replacing each other's session
and log it again and again.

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
[OpenAPI document](#the-reference) forbids them (the user and publisher
routes refuse them: `request body: json: unknown field "colour"`). Anything else (a new
required field, a field whose meaning changes, a new rule) is a new number.
Upgrade the master first, then the agents.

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
| `POST /api/v1/products/{product}/releases` | user, publisher | `release.push` | Push a release document (YAML body); 201 new (triggers automation), 200 known, 422 refused (not stored) |
| `POST /api/v1/products/{product}/releases/check` | user, publisher | `release.check` | The ping: read the set of the product in the registry now; no body or `{}`; 202 `{"checking":true,"ref":"…"}`, 409 without a `registry` section |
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
