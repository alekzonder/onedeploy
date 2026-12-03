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
- The file must be a regular file with an executable bit. Files that do not
  start with `onedeploy-`, and names ending in `.tmp` (a half-copied file),
  are ignored. A missing directory is an empty list.
- onedeploy looks into the directory every time it runs, nothing is
  registered: copy a module there and the next run uses it.
- The module has to call itself by the name in its file name: a file
  `onedeploy-docker` whose `describe` says `"name": "other"` is rejected.
- The protocol of the module must be in the range this onedeploy supports
  (today `1..1`). Otherwise the module is listed as `incompatible` and not used:
  `incompatible protocol: module "x" speaks protocol 2, this onedeploy supports 1..1; update the module or onedeploy`.

`onedeploy module list` shows what is found.

## How a module is run

In stage 1 the command line itself only calls `describe` (`onedeploy module
list` and `onedeploy validate --modules`). Running `check`, `prepare`,
`release`, `remove` and `status` with timeouts is library code
(`internal/modules`) that the agent uses from stage 2; until then you run
them by hand, see [Getting started](/getting-started#deploy-a-service-by-hand-with-the-docker-module).
The rest of this section describes that library.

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
own. In these cases it explains itself on stderr.

The request carries `timeout_ms`, the time the module has. When it is not 0:

- the SDK cancels the context given to the command after `timeout_ms`, and
  also when the process gets `SIGTERM` or `SIGINT`; a module should stop
  what it does and answer;
- onedeploy waits `timeout_ms` plus half a second, and then kills the whole
  process group with `SIGKILL`, so nothing the module started survives or
  holds the pipe open;
- the call fails with `module "x" timed out after 2m0s`.

`describe` has a fixed time of 5 seconds. When onedeploy itself is told to
stop, it kills the module the same way. A module is therefore never sure to
finish: see [the rules](#the-rules-a-module-keeps).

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
  "dir": "/var/lib/onedeploy/crafter/production/dev",
  "secrets_dir": "/var/lib/onedeploy/crafter/production/dev/secrets",
  "secrets": { "db_password": 3 },
  "timeout_ms": 120000
}
```

| Field | Type | Meaning |
|---|---|---|
| `protocol` | integer | The protocol version of the call. A module that does not speak it exits with 2. onedeploy sends the version the module itself announced in `describe`. |
| `product`, `environment`, `service` | string | Which service. They follow the [name rules](/product-file#names). |
| `artifact.ref` | string | Where the artifact is: for docker the image name without a tag. |
| `artifact.version` | string | The version to run. |
| `artifact.revision` | string, may be missing | The commit the artifact was built from. |
| `artifact.digest` | string, may be missing | The digest of the artifact, as `check` returned it. |
| `params` | JSON | The params of the service for this environment, already merged. Their content is the module's business and is checked against its `params_schema`. |
| `dir` | string | The service's own directory. The module keeps its files here, and only here. It may not exist yet. |
| `secrets_dir` | string | A directory with one file per secret, written by the caller before the call. |
| `secrets` | mapping name to integer | The secrets of the service and their versions. The files in `secrets_dir` are named by the keys. |
| `timeout_ms` | integer | The time the call has, see above. `0` is no limit. |

The SDK ignores fields it does not know, so a newer onedeploy can talk to an
older module; adding a field is not a new protocol version.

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

The schema is checked by [the schema validator of onedeploy](/getting-started#validate-the-documents);
the error it reports names the path of the param and the rule (`unknown key`,
`must be integer, got string`, `violates minimum`), never the value, because
a value may be a secret.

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
  "warnings": ["no healthcheck in params: the image's own HEALTHCHECK is used; without one a container counts as healthy after rollout.settle"],
  "error": null
}
```

| Field | Meaning |
|---|---|
| `artifact` | What was found, with `revision` and `digest` filled in. `null` when there is an `error`. |
| `missing` | `true` when the artifact does not exist. `false` together with an `error` means the module could not find out (the network, a refusal): not the same as missing. |
| `warnings` | Remarks that do not stop anything. Omitted when empty. |
| `error` | `null`, or `{"message": "..."}`. |

A missing artifact, as the docker module says it:

```json
{"artifact":null,"missing":true,"error":{"message":"image registry.example.com/shop/web:99 does not exist"}}
```

### prepare, release and remove

All three answer the same way:

```json
{ "changed": true, "error": null }
```

| Field | Meaning |
|---|---|
| `changed` | `true` when the module changed something on the host, also if it failed halfway. A repeated call that finds everything in place answers `false`. |
| `error` | `null`, or `{"message": "..."}`: one line, without a secret value. |

`prepare` does what can be done ahead of time and never touches what runs;
if it fails, nothing on the host has to be undone. `release` brings the
service to the request. `remove` takes it away.

### status

```json
{
  "present": true,
  "version": "14",
  "revision": "9f8e7d6c5b4a39281706f5e4d3c2b1a098765432",
  "config_hash": "77e09e0d29578b62",
  "instances": [
    {
      "id": "f674599b51e088742299cd014550a62fb6f59828630d39911e27e1e832037836",
      "name": "crafter_production_dev-app-1",
      "version": "14",
      "config_hash": "77e09e0d29578b62",
      "state": "running",
      "health": "healthy",
      "started_at": "2026-12-03T05:12:20.442660321Z",
      "restarts": 0
    }
  ],
  "error": null
}
```

| Field | Meaning |
|---|---|
| `present` | Whether the service exists on the host at all. |
| `version`, `revision`, `config_hash` | Those of the newest instances. Omitted when there are none. |
| `instances` | One entry per running copy; `[]` when there are none, never `null`. |
| `instances[].id`, `name` | What the module calls the instance. |
| `instances[].version`, `config_hash` | What this instance runs. During a rollout they differ between instances. |
| `instances[].state` | `running`, `exited`, `created`, `restarting` or `dead`. |
| `instances[].health` | `healthy`, `unhealthy`, `starting` or `none` (no healthcheck). |
| `instances[].started_at` | When it started, RFC 3339. |
| `instances[].restarts` | How many times it was restarted. |
| `error` | `null`, or `{"message": "..."}`; then `instances` is `[]`. |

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
- **The files of a service live in `dir`.** A module touches nothing else on
  the host that it did not start itself (the docker module, for example,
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
```

What `pkg/module` gives you:

| | |
|---|---|
| `module.Main(m)` | Runs the module with the process arguments and the standard streams and exits with the right code. Call it from `main`. |
| `module.Module` | The description and the commands: `Check`, `Prepare`, `Release`, `Remove`, `Status`, each `func(ctx, module.Request, log io.Writer) <response>`. A command left `nil` is not supported: calling it exits with 2. |
| `module.Run(m, args, stdin, stdout, stderr)` | The same without `os.Exit`, for tests. |
| `module.DecodeParams(raw, &v)` | Decodes `params` into a struct and makes unknown keys an error. An empty or `null` `params` leaves `v` as it is: set your defaults before. |
| `module.Errorf(...)` | Builds the `error` of a response. |
| `module.ProtocolVersion` | The version of the protocol the SDK implements; `describe` is answered with it. |

In `status` the SDK turns a `nil` list of instances into `[]`. Test a module
the way the repository tests its own: run the compiled executable with a JSON
request and look at the answer (the `internal/testmods` package builds the
fake module this way), or call `module.Run` with buffers.

A module in another language only needs to keep the protocol above: the
command in `argv[1]`, JSON in and out, exit codes, the rules.
