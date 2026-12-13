---
title: The agent
description: Running onedeploy agent on a host - agent.yaml, labels and what an agent serves, the modules directory, the state directory, online and offline, the journal, systemd.
---

An agent runs on every host that services are deployed to. It connects to
the [master](/server), waits for tasks, runs them one at a time with the
[modules](/module-protocol) installed on the host, keeps its own record of
what it released on disk, and reports the state of its services. It never
decides anything: every task comes from the master, as part of a plan
(`check`, `status`) or of a deployment (`prepare`, `release`, `remove`).

The agent only ever calls the master; the master never connects to a host.
A host behind NAT or a firewall works as long as it can reach the master's
URL.

## Running the agent

```
onedeploy agent [-c <file>]
```

The agent reads its configuration and its token, registers with the master
(its hello: name, version, the [master-agent protocol](/api#the-master-agent-protocol)
it speaks, its instance, the environments it serves, its labels and its
modules), and then loops: deliver the results it still holds, report its
services when that is due, wait for a task by long poll, run it. It runs
until SIGINT or SIGTERM; a task that runs then is stopped (the module's
process group is killed) and reported as failed.

| Exit code | When |
|---|---|
| `0` | stopped by SIGINT or SIGTERM |
| `1` | it cannot use its log directory or its state directory |
| `2` | the configuration or the token file is missing, cannot be read or is invalid |

It logs to stderr and, when `log.dir` is set, also to
`<log.dir>/onedeploy-agent.log`:

```
time=2026-12-03T09:58:07.079Z level=INFO msg="the agent starts" name=web-1 master=https://deploy.example.org:8443 serves=crafter/testing modules=/usr/lib/onedeploy/modules state=/var/lib/onedeploy-agent
time=2026-12-03T09:58:07.104Z level=INFO msg="registered with the master" master=https://deploy.example.org:8443 heartbeat=30s modules=1
```

The token is never logged or printed.

`onedeploy agent validate` checks the configuration without contacting the
master: it prints the name, the master, what the agent serves, the paths, the
secrets provider (`none` without one) and every module of the modules
directory with its version, and warns about a file there that is not a
usable module, about a token file (the agent's or the secrets provider's)
that others can read and about results the master refused (see [the state
directory](#the-state-directory)). It reads the token file of the secrets
provider but does not contact the provider.

```console
$ onedeploy agent validate -c /etc/onedeploy/agent.yaml
OK /etc/onedeploy/agent.yaml
  name: web-1
  master: https://deploy.example.org:8443
  serves: crafter/testing
  modules: /usr/lib/onedeploy/modules
  state: /var/lib/onedeploy-agent
  secrets: openbao
  module docker 0.2.0
```

## Configuration

The agent is configured by a YAML file, by default
`/etc/onedeploy/agent.yaml` for root and `$HOME/.config/onedeploy/agent.yaml`
for anybody else; `-c` / `--config` names another. Unknown keys are errors
that name the key; relative paths are taken from the directory of the file.
This is `examples/agent.yaml`:

```yaml
# /etc/onedeploy/agent.yaml: the agent of one host.
name: crafter-testing                      # the name of the agent and of its token
master: https://deploy.example.org:8443    # the URL of the master
token_file: /etc/onedeploy/agent.token     # one line: the token the master issued
ca_file: ""                                # a CA of the master's certificate, if it has its own

serves:                                    # the products and environments of this host
  - { product: crafter, environment: testing }
  - { product: flat683, environment: production }

labels: { role: web }                      # services select hosts by these

paths:
  modules: /usr/lib/onedeploy/modules      # where the modules are
  state: /var/lib/onedeploy-agent          # the agent's own files

log:
  level: info
  dir: /var/log/onedeploy                  # also writes onedeploy-agent.log there
  format: text

status_interval: 30s                       # how often the services are reported
poll_wait: 30s                             # the longest wait of one poll for tasks

secrets:                                   # the values of the secrets of this host's services
  provider: openbao
  params:
    addr: https://openbao.example.org:8200
    token_file: /etc/onedeploy/openbao-agent.token
    mount: kv
```

| Key | Meaning | Default |
|---|---|---|
| `name` | the name of the agent: the name its token was made with; follows the [name rules](/product-file#names) | required |
| `master` | the URL of the master, `http://` or `https://` | required |
| `token_file` | a file holding the agent token on one line; keep it `0600`: when its group or anybody can read it, the agent logs a warning at its start (`<file> holds the token and can be read by others than its owner: chmod 600 <file>`) and `agent validate` prints it | required |
| `ca_file` | a PEM CA to trust for the master's certificate | the system's CAs |
| `serves` | the pairs `{product, environment}` of this host; at least one, none repeated | required |
| `labels` | a mapping of strings that services select hosts by (`where`) | none |
| `paths.modules` | the modules directory | `$ONEDEPLOY_MODULES`, else `/usr/lib/onedeploy/modules` |
| `paths.state` | the agent's own files | `/var/lib/onedeploy-agent` for root, else `$HOME/.local/state/onedeploy-agent` |
| `log.level` | `debug`, `info`, `warn` or `error` | `info` |
| `log.dir` | a directory for `onedeploy-agent.log`; empty: stderr only | empty |
| `log.format` | `text` or `json` | `text` |
| `status_interval` | how often the agent reports its services | `30s` |
| `poll_wait` | the longest wait of one poll for tasks; the master's heartbeat caps it | `30s` |
| `secrets.provider` | the secrets provider the agent reads the values of secrets from: `openbao`, the only one. Without it, a task that needs a secret file the host does not have fails with `secret <name>: this agent has no secrets provider` | none |
| `secrets.params.addr` | the URL of OpenBao, `https://` (an `http://` address of another host is a warning: the token travels in clear) | required |
| `secrets.params.token_file` | a file holding OpenBao's token on one line; the token reads the values (see [secrets](/secrets#the-agents-token)); keep it `0600`: when its group or anybody can read it, the agent logs a warning at its start and `agent validate` prints it | required |
| `secrets.params.mount` | the mount of the KV version 2 engine | `kv` |
| `secrets.params.ca_file` | a PEM CA to trust for OpenBao's certificate (https only) | the system's CAs |

The agent has no `secrets.interval` and no `secrets.params.path`: the
master sends the path of every secret with the task. A token file of the
provider that is missing or cannot be read is a configuration error (exit
`2`) of `onedeploy agent` and `onedeploy agent validate`. Where the files
land and when they are removed: [secrets](/secrets#on-the-host).

The token is made on the master's host:

```sh
onedeploy server token create --kind agent --name web-1 --serve crafter/testing > agent.token
```

**One name and one token per host.** Do not copy an agent's `agent.yaml`
and token to a second host (a cloned VM image, a copied configuration):
while the first host is online, the master refuses the second one's hello,
`agent web-1 is already connected from another host; give every host its own
name and token (a host that replaces it is accepted once the old one has been
silent for 1m30s)`, and logs it at WARN; the duration is the master's
`agent_timeout`. Each agent has an instance id, made once in its state
directory (the file `instance`).

Two ordinary cases also get this refusal for a while, and need nothing but
waiting:

- **A replaced host.** A new host takes over the name and token of one that
  is gone, with a new state directory. The master accepts it once the old
  host has been silent for `agent_timeout`; until then the new agent logs
  `the hello failed; trying again` with the refusal and keeps trying. Then
  it comes in, and the master logs and audits `instance changed`.
- **A wiped state directory.** The same host lost its `instance` file (a
  reinstall, a cleaned `paths.state`) and made a new one: to the master it is
  a replacing host, accepted once the old instance has been silent for
  `agent_timeout`.

Right after a restart of the master no agent counts as offline until
`agent_timeout` has passed (see [online and offline](#online-and-offline)),
so a replacing host that says hello then waits that long from the master's
start.

Do not copy the state directory either. An agent that restarts within a
heartbeat of its last call replaces a session the master still counts as
live: the master logs `the session of agent web-1 was replaced while it was
live` at WARN, once, which is harmless. An ordinary reconnect of a running
agent sends its session along and is logged only at DEBUG (`the agent says
hello again`). Repeated warnings can mean that two agents have copies
of the same instance ID. The agent takes an exclusive, nonblocking lock
on its state directory before recovering tasks. A second process using
that directory fails to start with `cannot lock the agent state directory`.
Check for another running agent before restarting it.

## What an agent serves

`serves` names the environments of the host. Every pair must be allowed by
the agent's token (the `--serve` of `server token create`) and configured on
the master; otherwise the master refuses the hello with 403 (`the token of
agent web-1 does not allow serving crafter/production`, `the master has no
environment crafter/staging`). The agent does not give up: it logs `the hello
failed; trying again` with the error and tries again, waiting longer each
time, so fix the token or the configuration and it comes in by itself. The
same holds while the master is down or unreachable.

When the master plans an environment, a service goes to every agent that
serves the environment, is not disabled, and whose `labels` contain every
entry of the service's `where`. A service without
`where` goes to every agent of the environment; two agents serving the same
environment both get it. A service no agent matches fails the plan's
placement check (`service web: no agent matches where {role: web}`). See
[how a plan is made](/plan-and-apply#how-a-plan-is-made).

`onedeploy agents` lists the agents with what they serve, their labels and
modules:

```console
$ onedeploy agents
NAME  STATUS  LAST SEEN            VERSION  SERVES           LABELS    MODULES
a     online  2026-12-03 09:50:24  dev      shop/testing     role=web  fake 0.0.1
b     online  2026-12-03 09:50:24  dev      shop/testing     role=web  fake 0.0.1
c     online  2026-12-03 09:50:24  dev      shop/production  role=web  fake 0.0.1
```

### Disabling an agent

`onedeploy agents disable <name>` takes an agent out of every environment it
serves, as if it served none: plans leave it out, it gets no tasks, and
`onedeploy status` shows what it still reports as left. The agent itself
keeps running. `onedeploy agents enable <name>` brings it back. Disable an
agent that is down for a while, so that plans of its environments do not
fail their placement check.

## The modules directory

A module is an executable `onedeploy-<name>` in `paths.modules`, such as
`onedeploy-docker`. The agent lists the directory at its start and sends the
modules with their versions in its hello; the master checks a service's
params against the schema of the module the agent has (the state check of a
plan). For every task the agent looks the module up again, so a module copied
in is used by the next task. The master learns about it at the agent's next
hello: restart the agent after you install or update a module. `onedeploy agent validate` and
`onedeploy module list --modules <dir>` show what is there. How modules are
found and called is in [the module protocol](/module-protocol).

## The state directory

The agent keeps its own record in `paths.state` (mode `0700`); it needs no
master to know what it released:

| Path | What it is |
|---|---|
| `services/<product>/<environment>/<service>/` | the module's directory of the service (the `dir` of the protocol): the docker module keeps its compose files, `state.json` and a `.lock` there |
| `services/<product>/<environment>/<service>.json` | the module the service was set up with and the state that was last released with success: the agent's record, which `onedeploy status` compares with the desired state; `previous_secrets` are the secret versions of the release that completed before it |
| `services/<product>/<environment>/<service>.secrets/<name>/<version>` | the value of one version of a secret (the `secrets_dir` of the protocol): directories `0700`, files `0444`, written once and never rewritten; see [secrets](/secrets#on-the-host) |
| `services/<product>/<environment>/<service>@<slot>/`, `<service>@<slot>.json`, `<service>@<slot>.secrets/` | the same three paths for a slot, one version of a service with `keep_versions` that runs beside the plain service of the same name; the module's request carries the service name and the slot in its `slot` field (see [state](/state#kept)) |
| `tasks/<id>.running` | a task is running (a marker holding the task; a task found with it at a start was interrupted) |
| `tasks/<id>.json` | the result of a task not yet accepted by the master |
| `tasks/<id>.log` | log lines of that task the master could not take while it ran; sent before the result |
| `tasks/<id>.refused` | a result the master refused for good, kept for a person to look at; `agent validate` counts them |
| `journal.log`, `journal.log.1` | the journal, see below |
| `instance` | the agent's instance id, a random hex string made at the first start (mode `0600`); it tells the master this host from another one that uses the same name and token |

Results are delivered with a retry and a backoff. A result that cannot be
delivered (the master is down, the network is gone) does not stop the agent
from taking the next tasks; it is kept in `tasks/<id>.json` and sent again,
also after a restart of the agent. A task the agent finds already carried
out is not run twice: the stored result is delivered instead.

The log lines of a task are sent while it runs, in batches that carry the
number of their first line, so that the master ignores a batch it already
has. Lines the master cannot take (it is down, the network is gone) are
kept: at most the last 1000 of a task, older ones are dropped and replaced
by one line, `<n> earlier lines of the log were dropped: the master could not
be reached`; what is left when the task ends is kept in `tasks/<id>.log` and
sent before the result. The master refuses lines of a task that has ended
(409, reason `task_ended`), for example one it failed because the agent was
offline; the agent drops them.

Two limits keep a result deliverable: the error text of a module is cut at
16 KiB, and a result whose JSON is larger than 1 MiB is replaced by a failed
result, `the module's answer is too large (<n> bytes)`.

## The journal

Every `release` and `remove` the agent carries out, successful or not, is
appended to `journal.log` in the state directory, one JSON object per line:

```json
{"time":"2026-12-03T09:58:14.580155222Z","product":"crafter","environment":"testing","service":"web","action":"release","from":null,"to":{"version":"14","revision":"rev-14"},"ok":true,"deployment":1}
```

An entry for a slot of a `keep_versions` service has the field `slot`
(omitted for a plain service): `"service":"web","slot":"7"`. `from` and `to`
are the version and commit before and after; `from` is `null` for the first
release of a service and `to` is `null` for a remove; a failed entry has
`"ok":false` and the `error`. A `release` or `remove` the agent finds
interrupted when it starts (the agent died while it ran) is written as
failed with the error `interrupted: the agent restarted during the task`: the
module may have finished it, but the agent did not record it, and the next
plan updates the record (see [how a plan is
made](/plan-and-apply#how-a-plan-is-made)). When the journal exceeds 10 MB it
is renamed to `journal.log.1` (one generation is kept). Read it with
`onedeploy agent history`, newest first; it reads the files, so the agent
does not have to run:

```console
$ onedeploy agent history -c agents/a/agent.yaml
TIME                  SERVICE              ACTION   FROM       TO                       RESULT                              DEPLOYMENT
2026-12-03T09:51:26Z  shop/testing/web     release  2 (rev-2)  3 (rev-3)                failed: release failed as scripted  4
2026-12-03T09:51:24Z  shop/testing/worker  release  1 (rev-1)  1-hotfix (rev-1-hotfix)  ok                                  3
2026-12-03T09:51:24Z  shop/testing/extra   release  -          9 (rev-9)                ok                                  3
```

The journal is the host's own view; the master keeps the history of the
environment (see [history](/history)).

## Online and offline

The master counts an agent online when it heard from it within
`agent_timeout` (`90s` by default): any request of the agent counts, a poll,
a log line, a result, a status report. To stay online the agent polls at
least every heartbeat, a third of `agent_timeout`, which the master sends in
the answer to the hello; `poll_wait` is capped by it. During a long task the
agent streams the module's log and, when there is nothing to send for a
heartbeat, an empty batch, so it stays online while a release waits for
containers.

When an agent goes offline:

- a task the master waits for on it fails with `agent <name> went offline`
  (checked every second): the plan's check fails, or the deployment's step
  fails and the deployment stops;
- plans of its environments fail their placement check, `agent b is offline
  (last seen 2026-12-03T09:51:27Z)`, until it is back or
  [disabled](#disabling-an-agent);
- `onedeploy status` shows `agent offline, last report ...` for its services.

The agent reports its services every `status_interval` and right after every
`prepare`, `release` or `remove` it ran: for each service it has a
`<service>.json` of, it asks the module for its `status` and sends what is
released and what runs. That report is what `onedeploy status` shows, so the
status of a service can lag a deployment by the time the report takes.

## systemd

`examples/systemd/onedeploy-agent.service` runs the agent with
`/etc/onedeploy/agent.yaml` and the state in `/var/lib/onedeploy-agent`
(`StateDirectory`, mode `0700`). It runs as root, because the docker module
needs the docker daemon (and access to docker is root access anyway); the
file says how to run it as a user of the group `docker` instead. It restarts
the agent on a failure, but not after a configuration error (exit `2`).

The unit keeps systemd's default `KillMode=control-group` on purpose: when
the agent stops or dies, every process of the unit goes with it, the modules
it runs and the `docker` commands they started included. Do not set
`KillMode=process`: a module left running would go on changing containers
that no agent watches. A release that was cut off this way is finished or
rolled back by the next call of the module ([a release that was
interrupted](/modules/docker#a-release-that-was-interrupted)).

```sh
sudo cp examples/systemd/onedeploy-agent.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now onedeploy-agent
journalctl -u onedeploy-agent -f
```
