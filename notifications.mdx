---
title: Notifications
description: How the master tells people what happens through onenotify - the notify section of server.yaml, the nine kinds of notifications with their texts, what is never sent, and how to test the setup.
---

The master tells people what happens: a set of images in the registry
cannot make a release, a plan is ready or failed, a deployment ended, an
agent went offline or came back. It hands every notification to
[onenotify](https://github.com/alekzonder/onenotify), the tool of the same
family that delivers to Telegram, mail or ntfy with its own queue and
retries, as [onebuilder](https://github.com/alekzonder/onebuilder) does.
The master runs

```text
onenotify [--config=<notify.config>] send --title=<title> --level=<level> --text-file=- [--tag=<tag>]... [--channel=<name>]...
```

with the text on standard input. Every value is passed in the
`--flag=value` form, without a shell, so that nothing in a title or a tag
is read as a flag. The host name in front of a title (`[deploy-01]` below)
is added by onenotify. The master must run as the same user as onenotify,
or as one that can write to its spool.

## Configuration

The `notify` section of [server.yaml](/server#keys):

```yaml
notify:
  enabled: true
  command: onenotify        # a name in PATH or a path
  config: ""                # onenotify's --config; empty: its default
  channels: []              # empty: every enabled channel of onenotify
  tags: [deploy]
  on: [release-failed, plan-ready, plan-failed, apply-succeeded, apply-failed, apply-recovering, apply-superseded, agent-offline, agent-online]
```

| Key | Meaning | Default |
|---|---|---|
| `notify.enabled` | send notifications; without the section, or with `false`, nothing is sent (the events are still in the master's log) | `false` |
| `notify.command` | onenotify: a name looked up in `PATH`, or a path (relative to the directory of server.yaml) | `onenotify` |
| `notify.config` | onenotify's configuration file, relative to the directory of server.yaml | onenotify's default |
| `notify.channels` | the channels to send to (`--channel`, repeated) | every enabled channel |
| `notify.tags` | tags of every message (`--tag`, repeated) | none |
| `notify.on` | the kinds to send, from the table below; an unknown kind is an error that names it (`release-rejected`, which an earlier version sent, is one) | all nine |

When notify is enabled and the command cannot be found, `onedeploy server
validate` and the start of the master say so as a warning (`notify.command
"onenotify": not found in PATH; notifications will fail until it is
installed`); the master starts anyway.

## What is sent

| Kind | Level | Title | When |
|---|---|---|---|
| `release-failed` | `error` | `RELEASE FAILED crafter` | the set a product with `release: auto` reads in the registry cannot make a release; when the set and reason are first read (see [release-failed](#release-failed)) |
| `plan-ready` | `info` | `PLAN crafter/production` | automation built a plan: it applies it now (`deploy: auto`) or it waits for `onedeploy apply` (`deploy: approve`) |
| `plan-failed` | `error` | `PLAN FAILED crafter/testing` | a plan of automation failed its checks; once per target (see [automation](/automation#when-something-fails)) |
| `apply-succeeded` | `ok` | `APPLIED crafter/testing` | a deployment applied, of automation or of a person |
| `apply-failed` | `error` | `APPLY FAILED crafter/testing` | a deployment failed, of automation or of a person |
| `apply-recovering` | `warning` | `PARTIALLY APPLIED crafter/testing` or `BLOCKED crafter/testing` | a deployment is still recovering |
| `apply-superseded` | `info` | `SUPERSEDED crafter/testing` | a new deployment replaced this one |
| `agent-offline` | `warning` | `AGENT OFFLINE host-b` | an agent was silent for `agent_timeout` |
| `agent-online` | `ok` | `AGENT ONLINE host-b` | an agent that was offline calls again |

A changed service is one line: `dev: 12 (4c1a0b2) -> 14 (9f8e7d6)` (the
version and the short commit before and after), `api: - -> 14 (9f8e7d6)`
for a service created, `old: 12 (4c1a0b2) -> -` for one removed, `worker:
record of 14 is refreshed` when only the agent's record of what runs is
updated; the versions of its secrets that change follow on a line `secrets:
db_password 3 -> 4`. A service on several hosts with the same change is one
line. `source` is the release with its short commit and the first line of
the commit message.

An artifact built from a working tree with uncommitted changes carries the
mark `modified tree` after its commit, `api: 14 (9f8e7d6) -> 16 (a1b2c3d,
modified tree)`, or alone when the commit is unknown, `16 (modified tree)`.
The mark is information for people: it changes nothing in what is deployed.

### release-failed

A product with `release: auto` whose set in the registry cannot make a
release (see [When a release is made](/release-document#when-a-release-is-made)):
the reason, the description image and every image its services follow,
with the version and the short commit read from their labels, `not read`
for an image whose version was not read. No release number is spent on
such a set.

```text
[deploy-01] RELEASE FAILED crafter

reason: description: service "web": artifact is required: the service is in an environment
description: registry.example.internal/crafter/deploy-config 5 (77aa001)
registry.example.internal/crafter/api: 15 (a1b2c3d, modified tree)
registry.example.internal/crafter/web: not read
look: onedeploy release next crafter
```

It is sent when a set (the versions read) and reason is read for the
first time: the next looks at the same set are quiet, another set that
cannot make a release is told about again. The master remembers only the
last set and reason it told about, in memory only: a set that comes back
after another one was told about is told again, and after a restart the
same set may be told about once more. A set that waits for a
tag that may still come (`waiting`) is not a failure and is not sent. A
product with `release: approve` gets no `release-failed`: a person sees
the reason in `onedeploy release next`. At most 30 images are listed, then
`… and <k> more`.

### plan-ready

With `deploy: approve`, with the command that applies it:

```text
[deploy-01] PLAN crafter/production

api: - -> 14 (9f8e7d6)
dev: 12 (4c1a0b2) -> 14 (9f8e7d6)
  secrets: api_key - -> 1, db_password 3 -> 4
old: 12 (4c1a0b2) -> -
worker: record of 14 is refreshed
source: release 118 (a1b2c3d fix login redirect)
warning: service dev: version 14 is not what testing runs now (testing runs 12)
apply: onedeploy apply 57
```

With `deploy: auto` the last line is `applying now`:

```text
[deploy-01] PLAN crafter/testing

api: - -> 14 (9f8e7d6)
dev: 12 (4c1a0b2) -> 14 (9f8e7d6)
  secrets: api_key - -> 1, db_password 3 -> 4
old: 12 (4c1a0b2) -> -
worker: record of 14 is refreshed
source: release 118 (a1b2c3d fix login redirect)
warning: service dev: version 14 is not what testing runs now (testing runs 12)
applying now
```

A plan with an artifact built from a modified tree:

```text
[deploy-01] PLAN crafter/testing

api: 14 (9f8e7d6) -> 16 (a1b2c3d, modified tree)
dev: 12 (4c1a0b2) -> 14 (9f8e7d6)
  secrets: api_key - -> 1, db_password 3 -> 4
old: 12 (4c1a0b2) -> -
worker: record of 14 is refreshed
source: release 118 (a1b2c3d fix login redirect)
warning: service dev: version 14 is not what testing runs now (testing runs 12)
applying now
```

A service with [keep_versions](/state#keep_versions) changes by its
slots, each named `<service>@<slot>`: here `dev-static@8` is the new
version beside the running ones and `dev-static@5` drops out of the kept
versions. The slots that stay as they are (`dev-static@7`, `dev-static@6`)
are not listed:

```text
[deploy-01] PLAN crafter/testing

dev: 7 (1a2b3c4) -> 8 (9f8e7d6)
dev-static@8: - -> 8 (9f8e7d6)
dev-static@5: 5 -> -
source: release 118 (a1b2c3d fix login redirect)
applying now
```

### plan-failed

```text
[deploy-01] PLAN FAILED crafter/testing

source: release 118 (a1b2c3d fix login redirect)
failed checks:
- placement: service dev: no agent of testing matches where role=web
- secrets: service dev: secret db_password: not found at onedeploy/crafter/testing/dev/db_password
retry: onedeploy plan crafter testing
```

### apply-succeeded

```text
[deploy-01] APPLIED crafter/testing

api: - -> 14 (9f8e7d6)
dev: 12 (4c1a0b2) -> 14 (9f8e7d6)
  secrets: api_key - -> 1, db_password 3 -> 4
old: 12 (4c1a0b2) -> -
worker: record of 14 is refreshed
source: release 118 (a1b2c3d fix login redirect)
deployment: 9
revision: 42
took: 1m 12s
by: alice
```

`took` is the time from the start of the deployment to its end; `by` is the
token that applied the plan, `automation` for automation.

### apply-recovering and apply-superseded

If you use an explicit `notify.on` list, add both kinds to receive these
messages. The first warning comes `retry.notify_after` after the first
failure, even during an attempt. A material change of progress or reason
triggers an update. Otherwise the master waits `retry.remind_every`.
Pauses stop reminders. A deployment that ends before the first warning
sends only its final outcome.

```text
[deploy-01] PARTIALLY APPLIED crafter/testing

source: release 118
deployment: 44
attempt: 4
last error: health check timed out
failed: dev 14 (1/2) on host-b — unhealthy
unknown: api on host-c — offline
pending: worker 14 on host-b
ready: static@14 (1/1) on host-a
next retry: 2026-12-03 10:08:30 UTC
time left: 11h 55m
pause: onedeploy hold crafter testing
```

A replacement plan names the active deployment in `replaces deployment`
before the apply command. Confirm that ID when you approve the plan.

Only confirmed progress on an approved change counts, including part of
the target replica set. Image preparation and unchanged healthy services
alone yield `BLOCKED`. A replacement ends the old deployment with
`SUPERSEDED`, its ID and duration, and `replaced by: 45`.

### apply-failed

The master sends this only on terminal failure. A recovering deployment
reports its attempt, remaining problems, duration and a command such as
`onedeploy retry crafter testing --deployment 44`. Deployments without
recovery information use the step log as shown below.

```text
[deploy-01] APPLY FAILED crafter/testing

failed at: release dev on host-b
error: the new containers did not become healthy
log of the step:
  dev-2 health: starting (1/20)
  dev-2 health: starting (2/20)
  dev-2 health: starting (3/20)
  dev-2 health: starting (4/20)
  dev-2 health: starting (5/20)
  dev-2 health: starting (6/20)
  dev-2 health: starting (7/20)
  dev-2 health: starting (8/20)
  dev-2 health: starting (9/20)
  dev-2 health: starting (10/20)
  dev-2 health: starting (11/20)
  dev-2 health: starting (12/20)
  dev-2 health: starting (13/20)
  dev-2 health: starting (14/20)
  dev-2 health: starting (15/20)
  dev-2 health: starting (16/20)
  dev-2 health: starting (17/20)
  dev-2 health: starting (18/20)
  dev-2 health: starting (19/20)
  dev-2 health: starting (20/20)
applied: dev on host-a
not applied: dev on host-b, remove old on host-a
source: release 118 (a1b2c3d fix login redirect)
deployment: 9
revision: 42
took: 1m 12s
by: alice
retry: onedeploy retry crafter testing
rollback: onedeploy rollback crafter testing
```

`failed at` is the step that failed (its kind, service and host), followed
by its error and the last 20 lines of its log, then what was applied and
what was not. A slot of a `keep_versions` service is named
`<service>@<slot>` there too: `failed at: release dev-static@8 on web-1`.

### agent-offline and agent-online

```text
[deploy-01] AGENT OFFLINE host-b

serves: crafter/production, crafter/testing
last seen: 2026-12-03 09:58:25 UTC
```

```text
[deploy-01] AGENT ONLINE host-b

serves: crafter/production, crafter/testing
last seen: 2026-12-03 09:58:25 UTC
```

The master does not tell about agents when it starts: every agent it knows
counts as online until `agent_timeout` after the start, so one that stays
silent is reported offline once, then. An agent that goes away and comes
back gives one `agent-offline` and one `agent-online` for each time.
Disabling an agent (`onedeploy agents disable`) and enabling it again are
not notified: they are an operator's acts, written to the master's log and
the audit log; after an enable the agent is told about again when it goes
offline or comes back.

## What is never sent

- secret values: the master never has them; a text names secrets and their
  versions at most (`db_password 3 -> 4`);
- tokens of any kind;
- anything the log lines of a failed step do not already hold: they are
  sent as the master stored them (the agent keeps secret values out of
  them).

Texts are built partly from what comes from outside (names, versions,
commit messages, module errors, log
lines), and none of it can pass for a line of the master's own, such as
`apply:` or `retry:`:

- a value that belongs on one line (a commit subject, a check's detail, a
  log line, a name) is kept on one line: its line breaks (also U+0085,
  U+2028 and U+2029) and other control characters become spaces, and it
  is cut to 300 characters, ending with `…`;
- the further lines of an error or of a reason are indented by four
  spaces (at most 10 lines and 1000 bytes);
- the lists `applied:`, `not applied:` and `serves:` show at most 10
  entries, then `… and <k> more`;
- control characters (but line breaks and tabs) and format characters
  such as U+202E are dropped; a title stays on one line and is cut to 200
  characters.

A text is at most 4000 bytes. The master's own lines at the end (`apply:`,
`applying now`, `retry:`, `rollback:`, `revision:`, `took:`, `by:`,
`look:`) are
always kept: when the rest is too long, the oldest log lines of a failed
step are left out first (a line `  …` says so), then the rest is cut and
ends with `… (cut)`, just before those lines.

## When onenotify fails

A notification that cannot be handed over stops nothing: it is a warning
in the master's log with the kind, the title and what onenotify printed on
stderr (cut, its control characters escaped), and the master goes on.

- onenotify gets 15 seconds per message (longer than the 10 seconds it
  waits itself for another run of onenotify); one that does not finish is
  stopped.
- Exit code `1` of onenotify means the message is queued but a channel did
  not deliver it yet: it goes out with onenotify's next run, or lies in its
  failed store when the channel keeps failing. That is no failure of the
  master: it is an INFO line (`notification queued by onenotify: a channel
  did not deliver it yet`) with the kind and the title.
- The master never waits for onenotify: notifications wait in a queue of
  256 and are sent one after another. When the queue is full, a
  notification is dropped with a warning that counts the drops
  (`notification dropped: too many are waiting`).
- When the master stops, what is queued is sent for at most 5 seconds; the
  rest is dropped with a warning.

## Test the setup

Send a message by hand, as the user the master runs as, with the values of
the `notify` section:

```sh
echo "a test from the master" | onenotify --config=/etc/onenotify/config.yaml send --title="TEST onedeploy" --level=info --text-file=- --tag=deploy
```

`onedeploy server validate` checks the section and warns about a command
it cannot find. The events of automation are also in the master's log, one
line each (`msg=event`), whether or not notifications are on; see
[automation](/automation#events).


## Waiting for deploy-config

For products with [strict environments](/configuration#complete-deploy-config),
the `release-failed` subscription also carries `RELEASE WAITING <product>`
when a manifest is overdue by `registry.wait`. It includes the reason,
the poll interval and the command to inspect the set. The master remembers
the wait across restarts. A changed reason can generate a new warning.
After a warning it sends `DEPLOY-CONFIG READY <product>` once on recovery.
