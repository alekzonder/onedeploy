---
title: The master
description: Running onedeploy server - its configuration file server.yaml, tokens, logging, one master per database, stopping and restarting, the audit log.
---

The master is the one place that knows every product and environment: it
keeps the releases, the revisions (the desired state of each environment),
the plans, the deployments with their logs, the agents and the audit log in
one SQLite database. It makes plans by asking the agents, carries out
deployments through them, and serves the [HTTP API](/api) that the [client
commands](/cli) and the [agents](/agent) use. It never reads a git
repository and never reads secret values.

You run one master, `onedeploy server`, on a machine the agents and the
people can reach; [Getting started](/getting-started#a-master-and-an-agent)
starts one by hand, and `examples/systemd/onedeploy-server.service` is a unit
for systemd (see [below](#systemd)).

## The configuration file

The master is configured by a YAML file. By default it is
`/etc/onedeploy/server.yaml` for root and
`$HOME/.config/onedeploy/server.yaml` for anybody else; `-c` / `--config`
names another. Unknown keys are errors that name the key and the line, and a
file with more than one YAML document is an error. Relative paths (`tls.cert`,
`tls.key`, `paths.data`, `log.dir`) are resolved against the directory of the
file.

## A complete example

This is `examples/server.yaml` of the repository:

```yaml
listen: 0.0.0.0:8443
tls:
  cert: /etc/onedeploy/tls/server.crt
  key: /etc/onedeploy/tls/server.key

paths:
  data: /var/lib/onedeploy

log:
  level: info
  dir: /var/log/onedeploy
  format: text

agent_timeout: 90s    # an agent that was silent this long is offline
step_timeout: 15m     # one task of a deployment
check_timeout: 2m     # the checks of one plan

notify:               # notifications through onenotify (docs: notifications)
  enabled: true
  command: onenotify
  config: /etc/onenotify/config.yaml
  tags: [deploy]

secrets:              # the values of secrets live in OpenBao (docs: secrets)
  provider: openbao
  interval: 60s       # how often new versions are looked for
  params:
    addr: https://openbao.example.org:8200
    token_file: /etc/onedeploy/openbao.token   # this token reads metadata only
    mount: kv

products:
  crafter:
    release:          # the master reads <ref>:latest (docs: release document)
      ref: registry.example.org/crafter/onedeploy-release
      interval: 30s
    environments:
      testing:
        deploy: auto
      production:
        deploy: approve
        after: testing
```

## Keys

All keys of both configuration files are also on one page,
[configuration](/configuration).

| Key | Meaning | Default |
|---|---|---|
| `listen` | address the master listens on | `127.0.0.1:8443` |
| `tls` | required: `off`, or a mapping with both `cert` and `key` | none |
| `paths.data` | directory where the master keeps its data | `/var/lib/onedeploy` for root, else `$HOME/.local/state/onedeploy` |
| `log.level` | `debug`, `info`, `warn` or `error` | `info` |
| `log.dir` | directory for log files; empty: stderr only | empty |
| `log.format` | `text` or `json` | `text` |
| `log.max_age` | how long the logs of deployments and the agents' tasks are kept after they ended: days (`90d`) or a Go duration of at least a day (`36h`); `0` keeps them for ever. See [retention](#retention) | `90d` |
| `agent_timeout` | an agent silent this long is offline | `90s` |
| `step_timeout` | one task of a deployment | `15m` |
| `check_timeout` | the checks of one plan | `2m` |
| `retry` | [Deployment retries](/configuration#deployment-retries). Each environment can override individual fields. | enabled for 12 hours from the first failure |
| `notify.enabled` | send [notifications](/notifications) through onenotify; without the section nothing is sent | `false` |
| `notify.command` | onenotify: a name in `PATH` or a path; not found while enabled is a warning | `onenotify` |
| `notify.config` | onenotify's configuration file (`--config`), relative to this file | onenotify's default |
| `notify.channels` | onenotify's channels to send to | every enabled channel |
| `notify.tags` | tags of every message | none |
| `notify.on` | the kinds to send: `release-failed`, `plan-ready`, `plan-failed`, `apply-succeeded`, `apply-failed`, `apply-recovering`, `apply-superseded`, `agent-offline`, `agent-online`; an unknown kind is an error (`release-rejected` is no kind any more) | all nine |
| `secrets.provider` | the secrets provider: `openbao`, the only one. Without a `secrets` section there is no provider, and a service with secrets cannot be planned | none |
| `secrets.interval` | how often the master looks at the latest versions of the secrets of every environment without hold (those of its desired revision and of the plan automation works on); it reconciles an environment when what it sees changed since its last look, or when the secrets provider answers again after it did not and the environment's last plan failed its checks (see [secrets](/secrets#versions) and [what starts a pass](/automation#what-starts-a-pass)) | `60s` |
| `secrets.params.addr` | the URL of OpenBao, `https://` (an `http://` address of another host is a warning: the token travels in clear) | required |
| `secrets.params.token_file` | a file holding OpenBao's token on one line, relative to this file; the token may read metadata only (see [secrets](/secrets#the-masters-token)); keep it `0600` | required |
| `secrets.params.mount` | the mount of the KV version 2 engine | `kv` |
| `secrets.params.ca_file` | a PEM CA to trust for OpenBao's certificate (https only), relative to this file | the system's CAs |
| `secrets.params.path` | the template of a secret's path, of `{product}`, `{environment}`, `{service}` and `{name}`; must contain `{name}` | `onedeploy/{product}/{environment}/{service}/{name}` |
| `products` | the products, see below | none (may be empty) |
| `products.<p>.release` | `auto` or `approve`: whether the master makes the releases of the sets it reads in the registry by itself or a person makes them (see [when a release is made](/release-document#when-a-release-is-made)); `auto` needs the `registry` section | `approve` |
| `products.<p>.registry.description` | the description image of the product in a docker registry, `host[:port]/path`, without a scheme, a tag or a digest; see [what the master reads in the registry](/release-document#what-the-master-reads-in-the-registry) | none: releases come only by `onedeploy release push` |
| `products.<p>.registry.interval` | how often the master reads the set of the product; at least `5s` | `30s` |
| `products.<p>.registry.wait` | how long the master waits for the report of a build of versions no report named, and how long a clean report is in force from its arrival; at least `5s`. Keep it longer than the longest run of the builder from its first push to its report (else automation releases a part of a run without the report) and shorter than the pause between the end of one run and the first push of the next (else the report of a run releases images of the next one); a product whose runs do not fit uses `release: approve`, see [choosing the wait](/release-document#choosing-the-wait) | `10m` |
| `products.<p>.registry.username` | the user of the registry of the description; given together with `password_file` | none: no credentials |
| `products.<p>.registry.password_file` | a file holding that registry's password, relative to this file; one trailing line break is not part of it; keep it `0600` | none |
| `products.<p>.registry.ca_file` | a PEM CA to trust for that registry's certificate, relative to this file (https only) | the system's CAs |

Durations are Go duration strings (`90s`, `15m`) and must be positive
(`log.max_age` also takes days, `90d`, and `0`; `registry.interval` and
`registry.wait` have the least values given above).

```yaml
notify:
  enabled: true
  command: onenotify
  config: /etc/onenotify/config.yaml
  channels: []
  tags: [deploy]
  on: [plan-ready, plan-failed, apply-succeeded, apply-failed, agent-offline, agent-online]
```

The master hands every notification to `onenotify send` and never waits
for it; a notification that cannot be sent is a warning in the log and
stops nothing. See [notifications](/notifications) for the texts.

```yaml
secrets:
  provider: openbao
  interval: 60s
  params:
    addr: https://openbao.example.org:8200
    token_file: /etc/onedeploy/openbao.token   # metadata only
    mount: kv
    path: "onedeploy/{product}/{environment}/{service}/{name}"
```

An unknown key under `secrets` or `secrets.params`, or a provider other
than `openbao`, is an error that names it. The master reads the token file
when it starts; a token file that is missing or cannot be read keeps it
from starting (exit `2`), and one that its group or anybody can read is a
warning in its log (`<file> holds the token and can be read by others than
its owner: chmod 600 <file>`). After OpenBao refuses the token (403), the
master reads the file again, so a rotated token is picked up without a
restart. The token never appears in a log or an error. See
[secrets](/secrets).

`tls` must be given as `off` or with `cert` and `key`; the files are not
opened when the file is validated.

### Products

A product name follows the same rule as in the [product file](/product-file):
`^[a-z0-9][a-z0-9-]*$`, at most 40 characters. A product has `environments`
(at least one) and optionally `release` and `registry`, how its releases
are made and where the master reads its set (below). Each environment has:

- `deploy`: `auto` or `approve` (default `approve`): whether
  [automation](/automation#auto-and-approve) applies the plans it builds
  for the environment, or leaves them ready for `onedeploy apply`;
- `after`: another environment of the same product, never itself, and the
  chain of `after` must not form a cycle. The environment then gets only
  releases [verified](/automation#after-and-the-verified-release) on that
  one.

Only the products and environments of this file can be planned, have agents
and take releases.

```yaml
products:
  crafter:
    release: auto             # auto | approve; default approve
    registry:
      description: registry.example.internal/crafter/deploy-config
      interval: 30s           # at least 5s
      wait: 10m               # at least 5s
      username: crafter-pull
      password_file: /etc/onedeploy/crafter-registry.password
      ca_file: ""
    environments:
      testing:    { deploy: auto }
      production: { deploy: approve, after: testing }
```

With a `registry` section the master reads the set of the product, the
description image `<description>:latest` and the images its services
follow, every `interval` and when [pinged](/cli#onedeploy-release-check)
(see [what the master reads in the registry](/release-document#what-the-master-reads-in-the-registry)).
Without the section the product takes releases only by `onedeploy release
push`.

`release` says who makes a release of a set the master read: `approve` (the
default) a person, `auto` the master by itself, after a look, by a clean
report of the builder or when versions nobody reported have not changed
for `wait`, never while a build is recorded as not done and no clean
report is in force (see [when a release is made](/release-document#when-a-release-is-made)).
With `auto` a set that cannot make a release gets no number and is
notified when it is first read (`release-failed`, see [notifications](/notifications#release-failed)).
`release: auto` needs the `registry` section.

A registry on a loopback host (`localhost`, `127.0.0.1`, `[::1]`) is reached
by `http`, any other by `https`: credentials never travel in clear to
another host, so there is no plain-http warning to give. `ca_file` is
therefore only for a registry that is not on a loopback host. The
credentials and the CA go only to the host of `description`; images on
other hosts are read without them. The product file in the description
image names the images the master then reads, on any host: whoever can
push the description image decides which registries the master asks (a
loopback host included), though credentials go only to the description's
host.

Errors, each after `product "<p>": `:

| Error | Why |
|---|---|
| `release "sometimes": must be auto or approve` | another value of `release` |
| `release must be auto or approve; the registry is described by the registry section` | a mapping under `release` (the release image of earlier versions is gone) |
| `release: auto needs the registry section: without it releases come only by "onedeploy release push"` | `release: auto` without `registry` |
| `registry.description is required` | a `registry` section without `description` |
| `registry.description ref "<ref>": must be host[:port]/path, ...` | a `description` with a scheme, a tag, a digest or no path |
| `registry.interval "1s": must be at least 5s` | an `interval` under `5s` |
| `registry.wait "0s": must be at least 5s` | a `wait` under `5s` |
| `registry.username and registry.password_file go together: give both or neither` | one of the two alone |
| `registry.ca_file is only for https; <ref> is on a loopback host, reached by http` | `ca_file` for a registry on a loopback host |

An unknown key under `registry` is an error that names it and its line.

The master reads the password file when it starts; a password file that is
missing or cannot be read, or a CA file that holds no certificate, keeps it
from starting (exit `2`), and a password file that its group or anybody can
read is a warning (`product <p>: registry.password_file <file> holds the
password of the registry and can be read by others than its owner: chmod
600 <file>`). After the registry refuses the credentials (401) the master
reads the file again at the next look, so a rotated password is picked up
without a restart. The password never appears in a log or an error.

## onedeploy server validate

```
onedeploy server validate [-c <file>]
```

Reads the file and prints `OK <file>` followed by the products and their
environments (with the value of `release`, and for a product with a
`registry` section the description image, its interval and its wait), the
secrets provider (`none` without one) and, with one, the template of the
secrets' paths:

```
OK ./server.yaml
  product crafter: production, testing
    release: auto
    registry: registry.example.internal/crafter/deploy-config:latest every 30s, wait 10m0s
  secrets: openbao
  secrets path: onedeploy/{product}/{environment}/{service}/{name}
```

A token file of the secrets provider or a password file of a registry that
its group or anybody can read is listed as `  warning: ...`. Neither OpenBao
nor a registry is contacted.

On an invalid or unreadable file, a token file of the secrets provider or a
password file of a registry that is missing or cannot be read, or a CA file
of a registry that holds no certificate, it prints the error on stderr and exits
with `2`. It does not take the [lock](#one-master-per-database), so it works
while the master runs.

## Tokens

Every caller of the master presents a token. There are three kinds:

| Kind | Name | Used by |
|---|---|---|
| `user` | the name of a person | the client commands of that person |
| `agent` | the name of an agent | one agent; it may serve only the pairs `<product>/<environment>` given when the token is created |
| `publisher` | a product of the configuration | the builder of that product, to send its [reports](/release-document#the-builders-report); it may call nothing else (`POST /api/v1/products/<product>/builds/report` of its own product only); pushing a release and the ping take a `user` token |

A token is `od_` followed by 40 hexadecimal characters. It is shown once,
when it is created; the master stores only its SHA-256 hash, so a lost token
cannot be shown again and must be replaced. The plain text and the hash never
appear in listings, logs or the audit log.

The master keeps its data in a SQLite database, `onedeploy.db` in
`paths.data`. The file is created with mode `0600` in a directory with mode
`0700`; it holds the token hashes and, later, everything else the master
knows. The token commands open this file directly, so the master does not have
to be running, and they also work while it runs (they do not take [the
lock](#one-master-per-database)); they read the configuration with `-c` /
`--config`. A token made while the master runs works at once.

### onedeploy server token create

```
onedeploy server token create --kind user|agent|publisher --name <name> [--serve <product>/<environment>]... [-c <file>]
```

Prints the token alone on stdout, so a script can capture it, and a note on
stderr that it is shown only once.

- `--kind` and `--name` are required. A publisher's `--name` must be a
  product of the configuration; other names follow the usual name rule.
- `--serve` is required for an agent token and not allowed for the others. It
  may be repeated and must name an environment of the configuration.
- The name of a token is unique per kind among the tokens that are not
  revoked.
- No token, of any kind, can be named `automation`: plans and deployments
  of [automation](/automation) carry that name. Nor can it be named
  `registry`: the audit log names the releases the master took from the
  registry by it. A product of one of these names gets no publisher token
  (`--name "automation" is reserved: ...`, exit `2`).

```
onedeploy server token create --kind agent --name web-1 --serve crafter/testing
```

Usage errors exit with `2`.

### onedeploy server token list

```
onedeploy server token list [--output text|json] [-c <file>]
```

Shows id, kind, name, the pairs of an agent token, the creation time and the
revocation time (UTC, RFC 3339), revoked tokens included. With `--output json`
it prints an array of objects with the keys `id`, `kind`, `name`, `pairs`
(each with `product` and `environment`), `created` and `revoked` (`null` for a
token in use).

### onedeploy server token revoke

```
onedeploy server token revoke <id> [-c <file>]
```

Revokes the token at once. Revoking an agent token also deletes the agent of
that name and the services it reported. An unknown or already revoked id is an
error and exits with `1`.

One edge: an agent whose token is revoked, or that is
[disabled](/agent#disabling-an-agent), can still receive one task through a
long poll that was already open when it happened. The task's result is
refused, and the agent gets nothing more.

## Running the master

```
onedeploy server [-c <file>]
```

`onedeploy server` reads the configuration, takes [the
lock](#one-master-per-database), opens the database
`<paths.data>/onedeploy.db` (creating it and the directory when they are
missing), fails the tasks a previous run left without an answer, listens on
`listen` (with TLS unless `tls` is `off`), continues the deployments a
previous run left running, and serves the API until it gets SIGINT or
SIGTERM.

| Exit code | When |
|---|---|
| `0` | stopped by SIGINT or SIGTERM |
| `1` | it cannot start: the log directory, the lock (`another onedeploy server is using <database>`), the database, the listen address (`listen on 127.0.0.1:8443: ...`), the TLS files; or it failed while running |
| `2` | a usage error, or a configuration file that is missing, cannot be read or is invalid (the same message as `server validate`) |

The first lines it logs say what it runs with and where it listens:

```
time=2026-12-03T09:57:59.360Z level=INFO msg="the master starts" version=0.2.0 config=/etc/onedeploy/server.yaml database=/var/lib/onedeploy/onedeploy.db listen=0.0.0.0:8443 tls=true products=1 environments=2 secrets=none notify=onenotify
time=2026-12-03T09:57:59.363Z level=INFO msg=listening address=[::]:8443 tls=true
```

With `listen: 127.0.0.1:0` the system picks a free port; the `listening`
line names it. Clients reach the master by its URL, `https://<host>:<port>`
(or `http://` with `tls: off`); with a certificate of its own CA they need
`--ca-file` or `ca_file` (see [connecting to the master](/cli#connecting-to-the-master)).
`tls: off` is meant for a master on loopback, a test or a network you trust:
the tokens travel in the clear, and the client commands warn about it.

### Logging

The master logs to stderr, and when `log.dir` is set also to
`<log.dir>/onedeploy-server.log` (created `0640`, appended to; the directory
is created `0750` when it is missing). `log.format` is `text` (the lines
above) or `json`; `log.level` is `debug`, `info`, `warn` or `error`. At `info`
it logs its start and stop, every deployment started and finished, every
release it made by itself (`release made`), and failures; at `warn` a set
of the registry that cannot make a release (`a release cannot be made`); at `debug` also one line per request with the method, path,
status, duration and the name of the token. A token and the
`Authorization` header are never logged.

onedeploy does not rotate the log file: use `logrotate` with `copytruncate`,
or leave `log.dir` empty and let systemd's journal keep stderr.

### Retention

The logs of deployments and the agents' tasks grow with every plan and
deployment (automation adds a `check` and a `status` task per service for
each plan it builds). A minute after the start, and then once a day, the
master deletes

- the log lines of the deployments that ended more than `log.max_age` ago;
- the tasks that ended more than `log.max_age` ago and belong to no
  deployment or to a deployment that ended that long ago.

A task that has not ended, or belongs to a deployment that runs, is never
deleted. Plans, deployments with their steps, revisions and the audit log
are kept. The rows are deleted in batches of 5000, so that the API is not
held up, and one line is logged when something was deleted:

```
time=2026-12-04T09:58:59.360Z level=INFO msg="old logs and tasks removed" max_age=90d log_lines=48213 tasks=9120
```

The log of such a deployment then answers `onedeploy logs` with `the log of
deployment <id> was removed after 90d`. `log.max_age: 0` keeps everything
for ever.

### One master per database

A running master holds a lock on `<paths.data>/onedeploy.db.lock`. A second
`onedeploy server` with the same `paths.data` does not start:

```
onedeploy: another onedeploy server is using /var/lib/onedeploy/onedeploy.db
```

`server validate` and `server token ...` do not take the lock, so they work
while the master runs. Keep the database on a local disk; the lock is not
meant for network file systems.

### A database of 0.1.0

The database of onedeploy 0.1.0 cannot be used by this version, and nothing
is migrated. The master (and `server token ...`) refuses to start on it and
exits 1, without changing the file:

```
onedeploy: database /var/lib/onedeploy/onedeploy.db: the database was made by onedeploy 0.1.0 (schema version 3): this version cannot use it and migrates nothing. Stop the master, move the file away and start again: the new database starts empty (tokens, releases, history)
```

Stop the master, move `onedeploy.db` (and its `-wal` and `-shm` files) away
and start again. The new database starts empty: create the tokens again, and
the releases and the history begin anew.

### A database of 0.2.0

The database of onedeploy 0.2.0 (schema version 4) is migrated at the first
start of this version, without losing a row: the new `slot` columns of the
steps, the log lines and the services the agents reported read as an empty
slot, that is, a service as before. Once migrated, the file is at schema
version 5 and an older program refuses it (`the schema version is 5, this
program knows up to 4: use a newer onedeploy`): keep a copy of the file before
the upgrade if you may go back.

### Stopping and restarting

On SIGINT or SIGTERM the master stops gracefully: it stops taking new
calls (a call that comes in meanwhile gets 503 `the master is stopping`),
ends the open long polls, waits for the calls in flight, and logs
`the master stopped running_deployments=N`. A deployment that runs is
**left running**, not failed: the next start of the master continues it from
the step it was in. A step that was waiting for an agent gets its full
timeout again after the restart; the agent delivers the result of a
task it carried out meanwhile when it reaches the master again. The checks
of a plan that was being made when the master stopped are failed at the next
start (`the master restarted`): ask for the plan again.

After a start no agent counts as offline until `agent_timeout` has passed,
so a restart does not make every agent offline; the agents keep polling and
reconnect on their own.

If the database fails in the middle of a deployment (a full disk, a lock
held too long, a file system remounted read-only), the deployment is not
failed and not abandoned: the master logs one `ERROR` (`the store failed; the
deployment is continued when the store answers again`), waits and continues
it from what is stored, again and again until the database answers. The
wait is 1 s and doubles with every try up to 30 s; it counts across the
tries of one outage, also when the database can be read but not written, and
starts again from 1 s only after a try that got further than the one before
(a step changed its status, the revision was recorded, the deployment
ended). Once such a try succeeds the master logs one `INFO`, `the store
answers again; the deployment continues`: one `ERROR` and one `INFO` per
outage, however long it lasts. Meanwhile the deployment
stays `running` and the environment is busy (`deployment N is running for
p/e`). A task is not queued twice and a step whose result could not be read
is not failed for it: its task is waited for again. A line of the
deployment's log whose write failed is not written again.

### The audit log

Every call that changes something is written to the audit log, together
with the calls the master refused: a release push, a release made with
`release create`, a ping (`release.check`), a builder's report
(`build.report`), a pin set or removed, a hold set or cleared, a plan made
or cancelled, a plan applied, an agent's
hello, an agent disabled or enabled. A release the master made by itself
(`release: auto`) is written as well, under the name `registry` without a
kind, with the action `release.create` and the detail `release 9 made from
the report of a1b2c3d` or `release 9 made from the versions in the
registry`; a look at the registry that makes no release writes nothing.
Each entry has the time (UTC), the token's name and kind, the
action (`release.push`, `release.check`, `release.create`, `build.report`, `pin.set`, `pin.remove`, `hold.set`, `hold.resume`, `plan.create`, `plan.cancel`, `plan.apply`, `agent.hello`, `agent.disable`,
`agent.enable`), the product and environment, `ok` or `refused`, and a
detail such as `deployment 3 of plan 3 started` or `plan 5 ready (rollback to
3)`. Reading is not audited, and neither are an agent's polls, log lines,
results and status reports. An agent retries a refused hello on and on: a
refused hello is written only when its detail differs from the agent's
newest entry, so the log holds one entry per change of the reason, not one
per try.

```console
$ onedeploy audit onedeploy-demo
TIME                 WHO                         ACTION          ENVIRONMENT                RESULT   DETAIL
2026-12-05 21:19:08  demo (user)                 plan.apply      onedeploy-demo/testing     ok       deployment 10 of plan 14 started; hold set: manual apply of plan 14
2026-12-05 21:19:08  demo (user)                 plan.create     onedeploy-demo/testing     ok       plan 14 ready (rollback to 5)
2026-12-05 21:19:07  registry                    release.create  onedeploy-demo             ok       release 8 made from the report of 977de53
2026-12-05 21:19:06  onedeploy-demo (publisher)  build.report    onedeploy-demo             ok       report of 977de53: 2 builds, clean
2026-12-05 21:18:45  registry                    release.create  onedeploy-demo             ok       release 7 made from the report of 70f3926
2026-12-05 21:18:44  onedeploy-demo (publisher)  build.report    onedeploy-demo             ok       report of 70f3926: 2 builds, clean
2026-12-05 21:18:34  demo (user)                 pin.remove      onedeploy-demo/testing     ok       unpin absent
2026-12-05 21:18:33  demo (user)                 pin.set         onedeploy-demo/testing     ok       pin absent to version 1
2026-12-05 21:18:32  demo (user)                 release.push    onedeploy-demo             ok       release 6 added, revision 8704e8eb9e385c042077d220a81c8d0df2d7ed83
2026-12-05 21:18:32  demo (user)                 release.push    onedeploy-demo             refused  unsupported release format 2
2026-12-05 21:18:20  demo (user)                 release.create  onedeploy-demo             ok       release 5 made from the registry, around: docs failed at f7b1d2b (reported 21:18 UTC)
2026-12-05 21:18:08  onedeploy-demo (publisher)  build.report    onedeploy-demo             ok       report of f7b1d2b: 2 builds, not done: docs failed
2026-12-05 21:17:55  registry                    release.create  onedeploy-demo             ok       release 4 made from the versions in the registry
2026-12-05 21:17:45  demo (user)                 release.check   onedeploy-demo             ok       check 127.0.0.1:34185/onedeploy-demo/deploy-config now
...
2026-12-05 21:16:17  demo (user)                 release.create  onedeploy-demo             ok       release 1 made from the registry
2026-12-05 21:16:17  onedeploy-demo (publisher)  build.report    onedeploy-demo             ok       report of f2c85f5: 2 builds, clean
```

(The newest entries and the first two of one run of the [local
demo](/getting-started#the-local-demo); `...` stands for the entries left
out. The publisher token of the builder sends reports; the releases are
made by the master itself (`registry`) or by a person with `release
create`, and `release.push` is a document a person pushed.)

The audit log holds the calls of people and tokens (and the releases the
master made by itself) only. A deployment that automation started
is not in it: it is recorded with the name `automation` in the deployment
and in its plan (`by automation` in `onedeploy deployments`, `plans` and
`history`). Who can make automation deploy is whoever can give the master a
release: see [where releases come from](/automation).

See [`onedeploy audit`](/cli#onedeploy-audit) and [history](/history#the-audit-log).

## systemd

`examples/systemd/onedeploy-server.service` runs the master as the user
`onedeploy` with `/etc/onedeploy/server.yaml`, the database in
`/var/lib/onedeploy` (`StateDirectory`, mode `0700`) and the log in
`/var/log/onedeploy` (`LogsDirectory`). It restarts the master on a failure
(`Restart=on-failure`) but not after a configuration error (exit `2`), and
stops it with SIGTERM:

```sh
sudo useradd --system --home-dir /var/lib/onedeploy --shell /usr/sbin/nologin onedeploy
sudo cp examples/systemd/onedeploy-server.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now onedeploy-server
journalctl -u onedeploy-server -f
```

`server.yaml` must then name `paths.data: /var/lib/onedeploy` and be
readable by the user `onedeploy`, and so must the TLS files. Make the first
tokens as that user, so that the database stays its own:
`sudo -u onedeploy onedeploy server token create -c /etc/onedeploy/server.yaml --kind user --name alice`.
