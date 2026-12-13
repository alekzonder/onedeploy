---
title: The module protocol
description: How onedeploy finds, calls and kills a module, the JSON of every command, the rules a module keeps and how to write one with pkg/module.
---

A module is a separate executable that knows how to deploy one kind of
service. onedeploy does not know docker or anything else: it asks a module.
The protocol is deliberately small: one command per process, one JSON request
on stdin, one JSON answer on stdout, and a log on stderr.

The current version is **protocol 1**. `onedeploy version` prints the version
a build speaks.

## How a module is found

A module is a file named `onedeploy-<name>` in the modules directory:

- The directory is, in this order: the flag `--modules <dir>`, the
  environment variable `ONEDEPLOY_MODULES`, the default. The default is
  `/usr/lib/onedeploy/modules` on Linux for every user (where `install.sh`
  puts the bundled modules) and `~/.local/lib/onedeploy/modules` on macOS.
- The file must be a regular file with an executable bit; anything else (a
  directory, a copy such as `onedeploy-docker.bak` without the executable
  bit) is ignored. Files that do not start with `onedeploy-`, and names
  ending in `.tmp` (a half-copied file), are ignored too. A missing
  directory is an empty list.
- onedeploy looks into the directory every time it runs, nothing is
  registered: copy a module there and the next run uses it.
- The part of the file name after `onedeploy-` is the module's name and
  follows the [name rules](/product-file#names): lower-case letters, digits
  and `-`, at most 40 characters. An executable file with another name is
  reported, not used, and a product file cannot name a module outside the
  directory.
- The module has to call itself by the name in its file name: a file
  `onedeploy-docker` whose `describe` says `"name": "other"` is rejected.
- The protocol of the module must be in the range this onedeploy supports
  (today `1..1`). Otherwise the module is listed as `incompatible` and never
  called:
  `incompatible protocol: module "x" speaks protocol 2, this onedeploy supports 1..1; update the module or onedeploy`.

`onedeploy module list` shows what is found.

## How a module is run

The [agent](/agent) runs the modules: `describe` when it starts, `check` and
`status` when the master makes a plan, `prepare`, `release` and `remove` in a
deployment, and `status` for its reports. The local commands only call
`describe` (`onedeploy module list` and `onedeploy validate --modules`). You
can also run a module by hand, see [Getting
started](/getting-started#deploy-a-service-by-hand-with-the-docker-module).
The rest of this section describes how the agent runs a module
(`internal/modules`).

```text
onedeploy-<name> <command>      # command: describe, check, prepare, release, remove, status
```

- The **command** is the first argument.
- The **request** is one JSON document on **stdin** (not for `describe`).
- The **answer** is one JSON document on **stdout**, and nothing else is
  written there. onedeploy reads at most 4 MiB of it; more is an error.
- **stderr** is a log for people. onedeploy passes it on as it is produced.
- The module runs in a **process group of its own**, with the environment of
  the process that called it.

### Exit codes and timeouts

A module that did what it could exits with **0** and puts the outcome into
its JSON, including a failure (`"error": {"message": ...}`). A non-zero exit
means the module itself broke and is reported as
`module "x" release failed with exit code 3`; so is output that is not JSON
(`module "x" returned invalid JSON`). The SDK exits with 2 when it cannot do
anything with the call: an unknown command, a command the module does not
implement, an empty or malformed request or a protocol version other than its
own, or a request whose `dir` is missing or not an absolute path, or whose
`secrets_dir` is not an absolute path while there are `secrets` (see
[the request](#the-request)). In these cases it explains itself on stderr,
for example `invalid request: "dir" must be an absolute path, got ""`.

The request carries `timeout_ms`, the time the module has. When it is not 0:

- the SDK cancels the context given to the command after `timeout_ms`, and
  also when the process gets `SIGTERM` or `SIGINT`; a module should stop
  what it does and answer;
- onedeploy waits `timeout_ms` plus 10 seconds, and then kills the whole
  process group with `SIGKILL`, so nothing the module started survives or
  holds the pipe open. The 10 seconds are for the module itself: after its
  context is cancelled it stops what it runs and says what serves;
- the call fails with `module "x" timed out after 2m0s`.

`describe` has a fixed time of 5 seconds. When onedeploy itself is told to
stop, it kills the module the same way. A module is therefore never sure to
finish: see [the rules](#the-rules-a-module-keeps).

### One process at a time

Only one process at a time changes a service. `prepare`, `release` and
`remove` hold an exclusive lock of the service's `dir` from before the
command runs until its answer is written: an `flock` of the file
`<dir>/.lock` (mode `0600`, opened close-on-exec so that nothing the module
starts inherits it). `prepare` and `release` create `dir` with mode `0700`
when it is missing; `remove` of a `dir` that does not exist runs without a
lock. A call that finds the lock taken does not wait and does nothing. It
is an ordinary module failure: exit code 0, one line on stderr, and the
answer
`{"changed":false,"error":{"message":"another process is working on /var/lib/onedeploy-agent/services/crafter/production/dev"}}`.
Any other failure to take the lock (the directory cannot be created, the
lock file cannot be opened) is answered the same way with its own message;
on a system without `flock` the SDK answers `locking the service directory
is not supported on <os>`. `check` and ordinary `status` take no lock.
A `status` request with `guarded: true` takes the same nonblocking lock
when the service directory exists. A busy lock gives a status error.
This prevents a release that outlived its agent from being mistaken for
a completed operation.

The lock belongs to the process: it ends when the process ends, also when it
is killed, so a module left running by an agent that died is never joined by
a second one on the same service, and the next call after it works. The SDK
of `pkg/module` does this for every module built with it; a module in
another language has to do the same. Nobody else deletes or rewrites
`.lock`, and a module's `remove` leaves it: the core deletes the service
directory only after `remove` answered. A `remove` of a directory that does
not exist yet takes no lock, so it could run beside a first `release` that
is creating the directory: the core never sends `remove` and `release` for
one service at the same time (the agent runs the tasks of a service one at
a time).

## Commands

| Command | What it does |
|---|---|
| `describe` | Says who the module is and publishes the JSON Schema of its params. |
| `check` | Is the artifact there and what is it? Changes nothing. |
| `prepare` | Does everything that can be done ahead of a release without touching what runs (for docker: pull the image). |
| `release` | Brings the service to the request, without downtime if the kind of service allows it. |
| `remove` | Takes the service off the host, with its files. |
| `status` | Says what runs now. |

### The request

The request of `check`, `prepare`, `release`, `remove` and `status` has the
same fields:

```json
{
  "protocol": 1,
  "product": "crafter",
  "environment": "production",
  "service": "dev",
  "artifact": {
    "ref": "registry.example.internal/crafter/dev",
    "version": "14",
    "revision": "9f8e7d6c5b4a39281706f5e4d3c2b1a098765432",
    "digest": "sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec"
  },
  "params": { "port": 3000, "replicas": 2 },
  "dir": "/var/lib/onedeploy-agent/services/crafter/production/dev",
  "secrets_dir": "/var/lib/onedeploy-agent/services/crafter/production/dev.secrets",
  "secrets": { "db_password": 3 },
  "timeout_ms": 345000
}
```

| Field | Type | Meaning |
|---|---|---|
| `protocol` | integer | The protocol version of the call. A module that does not speak it exits with 2. onedeploy sends the version the module itself announced in `describe`. |
| `product`, `environment`, `service` | string | Which service. They follow the [name rules](/product-file#names). |
| `slot` | string, may be missing | The version's slot, when the service runs several versions side by side (`keep_versions` in the [product file](/product-file)); omitted for an ordinary service. It follows the name rules and has at most 40 characters. See [The rules a module keeps](#the-rules-a-module-keeps). |
| `artifact.ref` | string | Where the artifact is: for docker the image name without a tag. |
| `artifact.version` | string | The version to run. |
| `artifact.revision` | string, may be missing | The commit the artifact was built from. |
| `artifact.digest` | string, may be missing | An immutable image digest required by the master. Only modules advertising `digests` receive it. |
| `params` | JSON | The params of the service for this environment, already merged. Their content is the module's business and is checked against its `params_schema`. |
| `dir` | string | Required, an absolute path: the service's own directory. The module keeps its files here, and only here. It may not exist yet. |
| `secrets_dir` | string | The directory of the service's secret files, see [Secret files](#secret-files). An absolute path, required when `secrets` is not empty. |
| `secrets` | mapping name to integer | The secrets of the service and their versions. |
| `timeout_ms` | integer | The time the call has, see above. `0` is no limit. For `release` the core gives at least the `release_timeout_ms` that `check` returned. |

The SDK ignores fields it does not know, so a newer onedeploy can talk to an
older module; adding a field is not a new protocol version. A field added to
an answer is omitted when its zero value means "not said".

The master sends tasks that require a digest with a `digest-` prefix on
the task kind. Older agents reject the unknown task. The agent checks the
module capability and calls the usual module command, such as `release`.
The module protocol remains version 1.

#### Secret files

The core writes each version of a secret once, as the file
`<secrets_dir>/<name>/<version>`, before the `prepare` or `release` that
names it, and never rewrites it. Every command about a service with secrets
(`check`, `prepare`, `release`, `status`, `remove`) gets the same
`secrets_dir` and the versions of the release it is about; only `prepare`
and `release` can rely on the files being there. It removes a version only when no completed and no unfinished
release of the service names it. A file is therefore immutable and carries
its version in its path: `prepare` touches nothing that runs, a running
instance never sees another version of a secret, and when a module falls
back to the version that completed last, that version gets the secrets it
was released with.

The core creates the directories `0700`, so only the agent's user can reach
them on the host, and the files `0444`, so that a process in a container that
does not run as root can read a secret bind-mounted into it (compose cannot
change the owner of a file-based secret). For example, version 3 of
`db_password`:

```text
/var/lib/onedeploy-agent/services/crafter/production/dev.secrets/db_password/3
```

### describe

No stdin. The answer:

```json
{
  "protocol": 1,
  "name": "docker",
  "version": "0.1.0",
  "description": "Runs a service as a docker compose project with a rolling update",
  "params_schema": { "type": "object", "additionalProperties": false, "properties": { "port": { "type": "integer" } } }
}
```

| Field | Meaning |
|---|---|
| `protocol` | The protocol version the module implements. Required. |
| `name` | The name of the module, equal to the part of its file name after `onedeploy-`. Required. |
| `version` | The version of the module. |
| `description` | One line for `onedeploy module list`. |
| `params_schema` | A JSON Schema for `params`. With none, or `null`, any params are accepted. `validate --modules` uses it. |
| `digests` | Optional. Set to `true` when the module checks, prepares and releases the requested digest and verifies it on every live instance in `status`. Requests without a digest work as before. |
| `slots` | `true` when the module runs several versions of a service side by side, that is, takes a request with a `slot`. Omitted when `false`. A module that does not say it is never sent a `slot`, and a service with `keep_versions` is not released to a host through it. |

The schema is checked by [the schema validator of onedeploy](/getting-started#validate-the-documents);
the error it reports names the path of the param and the rule (`unknown key`,
`must be integer, got string`, `violates minimum`), never the value, because
a value may be a secret.

A module can advertise `guarded: true` in `describe`. For a guarded request
it must check ownership before changing or removing containers and refuse
an unknown container. Upgrade the Docker module together with the agent
before enabling deployments that require these checks. These fields are
optional additions to protocol 1.

### check

Is the artifact there? The request is the usual one; `params` and `secrets`
may be used to check the config as well.

```json
{
  "artifact": {
    "ref": "registry.example.internal/crafter/dev",
    "version": "14",
    "revision": "9f8e7d6c5b4a39281706f5e4d3c2b1a098765432",
    "digest": "sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec"
  },
  "missing": false,
  "release_timeout_ms": 345000,
  "warnings": ["no healthcheck in params: the image's own HEALTHCHECK is used; without one a container counts as healthy after rollout.settle"],
  "error": null
}
```

| Field | Meaning |
|---|---|
| `artifact` | What was found, with `revision` and `digest` filled in. `null` when there is an `error`. |
| `missing` | `true` when the artifact does not exist. `false` together with an `error` means the module could not find out (the network, a refusal): not the same as missing. |
| `downtime` | `true` when a release of this request stops the service while it runs (for docker: `rollout.strategy: recreate`). Omitted when `false`. |
| `release_timeout_ms` | The longest a `release` of this request may need, in milliseconds; the core uses at least this as its `timeout_ms`. Omitted (`0`) when the module does not say. |
| `warnings` | Remarks that do not stop anything. Omitted when empty. |
| `error` | `null`, or `{"message": "..."}`. |

A missing artifact, as the docker module says it:

```json
{"artifact":null,"missing":true,"error":{"message":"image registry.example.com/shop/web:99 does not exist"}}
```

### prepare, release and remove

All three answer the same way:

```json
{ "changed": true, "config_hash": "6c3f63277326e5c3", "error": null }
```

| Field | Meaning |
|---|---|
| `changed` | `true` when the module changed something on the host, also if it failed halfway. A repeated call that finds everything in place answers `false`. |
| `serves` | Only after a failed `release`: what serves now. `previous`: the version that completed last, with all its instances and nothing else. `target`: the version of the request, with all its instances and nothing else; the cleanup of the rest is pending and the next `release` does it. `none`: nothing serves. `mixed`: anything else, such as fewer instances than wanted or instances of several versions. Omitted on success, for the other commands, when the release failed before it changed anything, and when the module cannot tell. The two omissions after a failure are told apart by `changed`: with `changed: false` the host is as it was before the call; with `changed: true` and no `serves` what serves is unknown. |
| `config_hash` | Only after a successful `release`: the config hash `status` reports from now on. |
| `error` | `null`, or `{"message": "..."}`: one line, without a secret value. |

A failed release, as the docker module answers it:

```json
{"changed":true,"serves":"previous","error":{"message":"demo_local_web-app-3, demo_local_web-app-4 did not become healthy within 2m0s; the previous version keeps serving"}}
```

`prepare` does what can be done ahead of time and never touches what runs;
if it fails, nothing on the host has to be undone. `release` brings the
service to the request. `remove` takes it away.

### status

The request is the usual one. A request with an artifact asks "is the
service exactly this?", with its params as they are (none means the
defaults); a request without an artifact (only the names and `dir`) asks
only what is there. The answer for the
service of [Getting started](/getting-started#deploy-a-service-by-hand-with-the-docker-module)
after its first release, wrapped:

```json
{
  "present": true,
  "version": "1.37",
  "config_hash": "6c3f63277326e5c3",
  "in_progress": false,
  "wanted": 2,
  "serving": 2,
  "converged": true,
  "instances": [
    {
      "id": "f674599b51e088742299cd014550a62fb6f59828630d39911e27e1e832037836",
      "name": "demo_local_web-app-1",
      "version": "1.37",
      "config_hash": "6c3f63277326e5c3",
      "state": "running",
      "health": "healthy",
      "serving": true,
      "started_at": "2026-12-03T05:12:20.442660321Z",
      "restarts": 0
    },
    { "name": "demo_local_web-app-2", "...": "the same for the second one" }
  ],
  "error": null
}
```

| Field | Meaning |
|---|---|
| `present` | Whether the service exists on the host: it has at least one instance, or a release of it completed. |
| `version`, `revision`, `config_hash` | Those of the release the module completed last, whatever runs now. Omitted when none completed. |
| `digest` | The requested digest, returned only when the service has converged and the module verified that digest on every running instance. |
| `in_progress` | `true` when a release of another version began and did not finish (it failed or was killed). |
| `wanted` | How many instances should serve. For a request with an artifact: the replicas of the request's `params`; a request with an artifact describes a whole service, so absent, `null` or `{}` params mean the module's defaults (for docker `1`). For a request without an artifact: the replicas of the release that completed last, `0` when none completed. |
| `serving` | How many instances serve, by the module's own rule (for docker: running, not drained, healthy or without a healthcheck). |
| `target_serving` | Optional count of healthy instances matching the requested version, configuration and any pinned digest. This allows partial progress to be reported during recovery. |
| `converged` | `true` only when the service is exactly what the request describes: the request's artifact, params and secrets are the release that completed last, nothing is in progress, `serving` equals `wanted`, and every instance is of that release and serves. Always `false` for a request without an artifact. |
| `instances` | One entry per instance; `[]` when there are none, never `null`. |
| `instances[].id`, `name` | What the module calls the instance. |
| `instances[].version`, `config_hash` | What this instance runs. During a rollout they differ between instances. |
| `instances[].state` | `running`, `exited`, `created`, `restarting` or `dead`. |
| `instances[].health` | `healthy`, `unhealthy`, `starting` or `none` (no healthcheck). |
| `instances[].serving` | Whether this instance serves by the module's rule; the core does not have to interpret `state` and `health`. |
| `instances[].started_at` | When it started, RFC 3339. |
| `instances[].restarts` | How many times it was restarted. |
| `error` | `null`, or `{"message": "..."}`; then `instances` is `[]`. A module whose own records cannot be read (for docker an unreadable `state.json`) says so here rather than guessing. An answer with an `error` means "unknown": the core never reads it as "absent", whatever `present` says. |

## The rules a module keeps

These are what a module is, not tips:

- **A module decides nothing.** It does what the request says: no choosing
  of versions, no retries on its own account beyond what the request asks
  for, no policy.
- **It keeps no history and sends nothing.** No notifications, no calls to
  the master or to a secret store. It keeps only what it needs to continue
  its own work, in `dir`.
- **Every command is idempotent.** The same command with the same request,
  repeated, is safe and ends in the same state; when nothing had to be done
  it answers `changed: false`.
- **It converges after being killed.** `SIGKILL` can come at any moment. The
  module has no state in memory: the next call with the same request, or
  with the request of the previous version, finishes or undoes the work from
  what is on the host and in `dir`.
- **A `release` that fails leaves the previous version serving**, as far as
  the kind of service allows, and the error says what serves now.
- **Secrets never leave the files.** A secret value is never printed, logged,
  put into an error, a rendered document or `status`. An error names the
  secret, not its value.
- **stdout is the answer only.** Everything for people goes to stderr.
- **Errors are one line**, without line breaks and without secrets.
- **A slot is a service with another name.** A request with a `slot` is a
  request for one version of a service that runs several versions side by
  side. Everything the module names by the service on the host (a project, a
  container, a label, a network alias) it names by the service and the slot,
  so two slots never meet; without a slot it names things exactly as before.
  `dir` and `secrets_dir` are the slot's own: the core gives every slot a
  directory of its own, so the lock, the files and the state of one slot are
  not those of another. The SDK refuses a malformed `slot`, and any `slot`
  when the module's description does not say `slots`, with `invalid request`
  and exit code 2, before it takes the lock or runs the command.
- **The files of a service live in `dir`.** A module touches no file outside
  `dir` (it only reads the secret files) and nothing else on the host that it
  did not start itself (the docker module, for example,
  only touches containers of its own compose project).
- **A breaking change of the JSON needs a new protocol version.** Adding a
  field the other side may ignore does not. A new version of onedeploy keeps
  accepting the versions in its range, which is why the protocol has a range.

## Writing a module

A module is any executable. In Go, the package `pkg/module` of this
repository does the protocol for you: it reads the command, decodes the
request, checks the protocol version, calls your function with a context
that ends at `timeout_ms` or on `SIGTERM`, and writes the answer.

```go
// Command onedeploy-hello is a module that "deploys" a greeting into a file.
package main

import (
	"context"
	"io"
	"os"
	"path/filepath"

	"github.com/alekzonder/onedeploy/pkg/module"
)

type params struct {
	Greeting string `json:"greeting"`
}

const schema = `{
  "type": "object",
  "additionalProperties": false,
  "properties": { "greeting": { "type": "string" } }
}`

func file(req module.Request) string { return filepath.Join(req.Dir, "greeting.txt") }

func release(_ context.Context, req module.Request, log io.Writer) module.Response {
	p := params{Greeting: "hello"}
	if err := module.DecodeParams(req.Params, &p); err != nil { // unknown keys are errors
		return module.Response{Error: module.Errorf("%v", err)}
	}
	text := p.Greeting + " " + req.Artifact.Version + "\n"
	if old, err := os.ReadFile(file(req)); err == nil && string(old) == text {
		return module.Response{} // already there: nothing changed
	}
	if err := os.MkdirAll(req.Dir, 0o755); err != nil {
		return module.Response{Error: module.Errorf("%v", err)}
	}
	if err := os.WriteFile(file(req), []byte(text), 0o644); err != nil {
		return module.Response{Error: module.Errorf("%v", err)}
	}
	io.WriteString(log, "wrote "+file(req)+"\n")
	return module.Response{Changed: true}
}

func main() {
	module.Main(module.Module{
		Description: module.Description{
			Name:         "hello",
			Version:      "0.1.0",
			Description:  "Writes a greeting into a file",
			ParamsSchema: []byte(schema),
		},
		Release: release,
	})
}
```

Build it as `onedeploy-hello` and put it into the modules directory:

```console
$ go build -o /usr/lib/onedeploy/modules/onedeploy-hello .
$ onedeploy module list
NAME   VERSION  PROTOCOL  DESCRIPTION
hello  0.1.0    1         Writes a greeting into a file
$ echo '{"protocol":1,"artifact":{"version":"3"},"params":{},"dir":"/tmp/hello"}' | onedeploy-hello release
{"changed":true,"error":null}
$ echo '{"protocol":1,"artifact":{"version":"3"},"params":{},"dir":"/tmp/hello"}' | onedeploy-hello release
{"changed":false,"error":null}
$ echo '{"protocol":1,"artifact":{"version":"3"},"params":{}}' | onedeploy-hello release
invalid request: "dir" must be an absolute path, got ""
```

What `pkg/module` gives you:

| | |
|---|---|
| `module.Main(m)` | Runs the module with the process arguments and the standard streams and exits with the right code. Call it from `main`. |
| `module.Module` | The description and the commands: `Check`, `Prepare`, `Release`, `Remove`, `Status`, each `func(ctx, module.Request, log io.Writer) <response>`. A command left `nil` is not supported: calling it exits with 2. |
| `module.Run(m, args, stdin, stdout, stderr)` | The same without `os.Exit`, for tests. Both refuse a request without an absolute `dir` (and without an absolute `secrets_dir` when there are secrets) before your function is called, and hold the lock of `dir` around `Prepare`, `Release` and `Remove` (see [one process at a time](#one-process-at-a-time)). |
| `module.DecodeParams(raw, &v)` | Decodes `params` into a struct and makes unknown keys an error. An empty or `null` `params` leaves `v` as it is: set your defaults before. |
| `module.Errorf(...)` | Builds the `error` of a response. |
| `module.ServesPrevious`, `ServesTarget`, `ServesMixed`, `ServesNone` | The values of `serves` in the answer of a failed `release`. |
| `module.ProtocolVersion` | The version of the protocol the SDK implements; `describe` is answered with it. |

In `status` the SDK turns a `nil` list of instances into `[]`. Test a module
the way the repository tests its own: run the compiled executable with a JSON
request and look at the answer (the `internal/testmods` package builds the
fake module this way), or call `module.Run` with buffers.

A module in another language only needs to keep the protocol above: the
command in `argv[1]`, JSON in and out, exit codes, the rules.
