---
title: docker module
sidebar:
  label: docker
---

`onedeploy-docker` runs a service as a docker compose project and replaces
its containers with those of a new version without downtime: it starts the
new containers next to the old ones, waits until they are healthy, drains the
old ones and only then stops them. A failed release never removes a
container that serves unless the previous version serves in full.

```yaml
services:
  api:
    module: docker
    environments:
      production:
        params:
          port: 3000
          replicas: 2
          healthcheck:
            test: ["CMD", "wget", "-qO-", "http://127.0.0.1:3000/health"]
```

The host needs Docker Engine 25 or newer (the module uses
`start_interval` of the healthcheck) with the `docker compose` plugin, a
user that may use docker, and a `docker login` to the registry of the
images, if they are private. The module was written and tried against
Docker 29. It talks to docker through the `docker` command line only.

How to call the module by hand is in [Getting started](/getting-started#deploy-a-service-by-hand-with-the-docker-module);
the protocol it speaks is in [the module protocol](/module-protocol).

## Params

Unknown params are errors. `onedeploy validate --modules <dir>` checks the
params of a product file against the schema the module publishes (`describe`).
The module itself checks a little more: durations must parse, and the rules
in the "Error" column hold.

| Param | Type | Default | Meaning |
|---|---|---|---|
| `port` | integer 0..65535 | `0` | The port the service listens on inside the container. It is not published; it becomes the label `io.onedeploy.port` for a proxy. `0`: no label. |
| `replicas` | integer, at least 1 | `1` | How many containers run. |
| `env` | mapping name to string, number or boolean | none | Environment variables, see [environment](#environment-variables). |
| `volumes` | list of strings | none | Compose `volumes` of the service, as they are: `"/host:/container:ro"`. |
| `networks` | list of strings | none | Existing docker networks to connect the containers to, see [networks](#networks-and-the-alias). |
| `labels` | mapping string to string | none | Labels added to every container. The `io.onedeploy.*` labels of the module win over yours. |
| `healthcheck` | mapping | the image's `HEALTHCHECK` | Replaces the healthcheck of the image, see below. |
| `drain` | mapping `command`, `wait` | no command, `wait: 10s` | What to do in old containers before they are stopped, see [drain and health](#drain-and-health). |
| `stop_grace` | duration | `10s` | How long `docker stop` waits for a container to exit before it is killed. |
| `rollout` | mapping `strategy`, `timeout`, `settle` | `rolling`, `120s`, `5s` | How a new version is brought in, see below. |
| `keep_images` | integer, at least 0 | `3` | How many local images of the artifact to keep, see [keep_images](#keep_images). |
| `extra` | mapping | none | Keys added to the compose service, see [extra](#extra). |

A duration is a string in Go's notation: `"500ms"`, `"10s"`, `"2m"`, `"1h30m"`.
It must not be negative.

### healthcheck

| Key | Type | Default | Meaning |
|---|---|---|---|
| `test` | list of strings, not empty | required | The compose form: `["CMD", "wget", ...]`, `["CMD-SHELL", "command"]` or `["NONE"]`. |
| `interval` | duration | `5s` | The time between checks. |
| `timeout` | duration | `3s` | How long one check may take. |
| `retries` | integer, at least 0 | `3` | How many failed checks in a row make the container `unhealthy`. `0` means the default. |
| `start_period` | duration | none | Failures in this time after the start do not count. When it is set, the module also sets compose's `start_interval: 1s`, so the container becomes healthy a second after it is ready instead of after a full `interval`. |

Without `healthcheck` the image's own `HEALTHCHECK` is used. If there is none
either, a container counts as healthy after it has run for `rollout.settle`;
`check` warns about it.

### drain

| Key | Type | Default | Meaning |
|---|---|---|---|
| `command` | string | none | Run in every old container that still serves, with `sh -c`, before the old containers are stopped. It must be idempotent: a release that was interrupted may run it again in the same container. |
| `wait` | duration | `10s` | How long to wait after the commands, once for all of them. Waited only when there is a `command` and at least one container was drained. A call that resumes an interrupted drain waits only what is left of it, never more than `wait`. |

### rollout

| Key | Type | Default | Meaning |
|---|---|---|---|
| `strategy` | `rolling` or `recreate` | `rolling` | `rolling`: new next to old, no downtime. `recreate`: stop the old ones first, **with downtime**, for a service that must not run in two copies. |
| `timeout` | duration | `120s` | How long to wait for new containers to become healthy. |
| `settle` | duration | `5s` | After the new containers are healthy, wait this long before the old ones are drained, and for a container without a healthcheck, how long it must have run to count as healthy. |

### Errors in params

| Rule | Error |
|---|---|
| Unknown key | `invalid params: json: unknown field "bogus"` |
| `port` outside 0..65535 | `invalid params: port must be between 0 and 65535` |
| `replicas` below 1 | `invalid params: replicas must be at least 1` |
| `keep_images` negative | `invalid params: keep_images must not be negative` |
| `rollout.strategy` other than `rolling` and `recreate` | `invalid params: rollout.strategy must be rolling or recreate` |
| `healthcheck.test` empty or missing | `invalid params: healthcheck.test must not be empty` |
| `healthcheck.retries` negative | `invalid params: healthcheck.retries must not be negative` |
| A duration is not a string, does not parse or is negative | `invalid params: stop_grace: invalid duration "soon"` |
| A forbidden key in `extra` | `invalid params: extra.image, extra.ports: the module sets this key itself` |
| An `env` name is not a variable name, or a value is not a string, number or boolean, or has a newline | `env.1BAD: invalid variable name`, `env.X: must be a string, number or boolean`, `env.X: value must not contain a newline` |

## What the module builds

For every service the module writes a compose file with **one compose
service, `app`**, in the **project `<product>_<environment>_<service>`**, for
example `crafter_production_api`. Names of products, environments and
services may not contain an underscore, so the project name is unambiguous.
The containers are named by compose: `crafter_production_api-app-1`,
`crafter_production_api-app-2`, and a new container always gets a number
above the highest of the project. The module sets no `container_name` and
publishes no ports: old and new containers must run side by side.

The image is `<artifact.ref>:<artifact.version>`. The module sets
`restart: unless-stopped` and `stop_grace_period` from `stop_grace`. This is
the compose file for the request of [Getting started](/getting-started#deploy-a-service-by-hand-with-the-docker-module):

```yaml
services:
    app:
        command:
            - sh
            - -c
            - echo "$$GREETING from $$HOSTNAME" > /tmp/index.html && exec httpd -f -p 8080 -h /tmp
        env_file:
            - format: raw
              path: ./app.7e719321eb96.env
        healthcheck:
            interval: 2s
            retries: 3
            start_interval: 1s
            start_period: 5s
            test:
                - CMD-SHELL
                - test ! -e /tmp/drain && wget -qO- http://127.0.0.1:8080/ >/dev/null
            timeout: 3s
        image: busybox:1.37
        init: true
        labels:
            io.onedeploy.config-hash: 77e09e0d29578b62
            io.onedeploy.environment: local
            io.onedeploy.port: "8080"
            io.onedeploy.product: demo
            io.onedeploy.revision: ""
            io.onedeploy.service: web
            io.onedeploy.version: "1.37"
        restart: unless-stopped
        stop_grace_period: 10s
```

Every `$` in a value of the file is written as `$$`, so compose does not
interpolate anything: what you wrote is what the container gets.

### Labels

Every container has, besides your `labels`:

| Label | Value |
|---|---|
| `io.onedeploy.product` | the product |
| `io.onedeploy.environment` | the environment |
| `io.onedeploy.service` | the service |
| `io.onedeploy.version` | the version of the artifact |
| `io.onedeploy.revision` | the commit of the artifact (`artifact.revision` of the request), empty when unknown |
| `io.onedeploy.config-hash` | the [config hash](#config-hash) |
| `io.onedeploy.port` | the `port` param, only when it is not 0 |

Compose adds its own `com.docker.compose.project` and the others. The module
finds the containers of a service by `com.docker.compose.project`, so it
never touches a container it did not start.

### Networks and the alias

Each name in `networks` must be an existing docker network: the module
declares it `external` and never creates it. The container joins each of
them with an **alias equal to the name of the service**, so the services of
one host reach each other by name (`http://api:3000`). Without `networks`
compose creates a network of its own for the project, `<project>_default`,
and `remove` deletes it.

Docker's DNS does not look at health: while old and new containers run side
by side, both answer to the alias. Traffic that must not fail during a
rollout goes through a proxy that follows health, see
[how a proxy follows health](#how-a-proxy-follows-health).

### Secrets

For every secret in the request's `secrets` (name to version) the module
expects a regular file `<secrets_dir>/<name>` and:

- declares a compose file secret, so the container sees the value in the file
  `/run/secrets/<name>`;
- adds the variable `<NAME>_FILE=/run/secrets/<name>` to the environment,
  with the name in upper case: `db_password` gives `DB_PASSWORD_FILE`.

A missing file is an error that names the secret and not its value:
`secret db_password: file is missing`. A variable in `env` with the name
`<NAME>_FILE` clashes with it and is an error. The version of a secret is a
part of the [config hash](#config-hash), the content is not read: a new
version of a secret is a new release of the service. Secret values are
never printed, logged or put into a rendered file.

### Environment variables

`env` is written into the file `app.<hash>.env`, one `NAME=value` per line
sorted by name, and compose reads it with `format: raw`, so the line is the
value **verbatim**: no interpolation, no quoting, no comment stripping.
`a $HOME b #not-a-comment` arrives in the container as it was written.

- Names must match `^[A-Za-z_][A-Za-z0-9_]*$`.
- A value is a string, a number or a boolean. A boolean is `true` or `false`.
  A number keeps its text as it came in the request: the module does not
  parse it, so `4` is `4`, and `VERSION: 1.10` in the product file arrives as
  `1.10`. Numbers and booleans arrive as they were written; a spelling YAML
  would change (`0x10`, `True`) is refused when the file is read, and you write
  it in quotes (see [how values in params are read](/product-file#how-values-in-params-are-read)).
- A value may not contain a newline. `null`, a list or a mapping is an error.
- An empty string is allowed: `KEY=`.

### extra

`extra` is a mapping of compose service keys that is added to the `app` service as it is,
for what the module has no param for: `init`, `cap_drop`, `read_only`,
`command`, `user`, `ulimits`, `deploy.resources`, and so on.

```yaml
params:
  extra:
    init: true
    read_only: true
    cap_drop: [ALL]
```

Five keys belong to the module, and setting them is an error that names
them: `container_name`, `env_file`, `image`, `labels`, `ports`. For any other
key `extra` wins, also over the keys the module sets for itself (`restart`,
`healthcheck`, `networks`, `volumes`, `secrets`, `stop_grace_period`): you can
replace them, and you are responsible for the result. Do not set `scale` or
`deploy.replicas`: the module scales with `--scale` and `replicas`.

Numbers in `extra` reach the compose file as they were written:
`mem_limit: 1073741824` stays `1073741824`, `cpus: 0.50` stays `0.50`.

## Drain and health

A rollout is without downtime only if something in front of the service
knows which containers may get traffic. The module and a proxy agree on a
simple convention:

1. A container serves when it is `running` and `healthy` (or has no
   healthcheck).
2. Before an old container is stopped, `drain.command` runs in it and makes
   its healthcheck fail, so every proxy that follows health stops sending it
   requests; then the module waits `drain.wait`.

The usual drain is a file and a healthcheck that looks for it:

```yaml
params:
  healthcheck:
    test: ["CMD-SHELL", "test ! -e /tmp/drain && wget -qO- http://127.0.0.1:3000/health >/dev/null"]
    interval: 2s
    retries: 1
  drain:
    command: touch /tmp/drain
    wait: 6s
```

The healthcheck needs `interval * retries` to turn `unhealthy`, and the
proxy needs a moment to notice. `drain.wait` must be longer than both, or
requests still reach a container that is already being stopped. With the
defaults (`interval: 5s`, `retries: 3`) a container takes up to 15 s to
become unhealthy, longer than the default `wait` of 10 s: set them
together.

A failing `drain.command` is logged and does not stop the rollout.

The drain command must be **idempotent**: `state.json` records a container
before its drain command runs and again, with the time, after it returned.
If the module is killed in between, the next call cannot know whether the
command ran, so it runs it again and waits the full `drain.wait`. When the
time is recorded, the next call does not run the command again and waits
only what is left of `drain.wait`. `touch /tmp/drain` is idempotent.

## How a proxy follows health

The module knows nothing about proxies. A proxy (or its config generator)
keeps the list of upstreams itself, from docker:

- The containers of a service: the label `io.onedeploy.product`,
  `io.onedeploy.environment` and `io.onedeploy.service`.
- Whether to send traffic to one: `State.Status` is `running` and
  `State.Health.Status` is `healthy`, or there is no healthcheck.
- Where: the address of the container in one of its networks, and the port
  from the label `io.onedeploy.port` (or from your own labels, such as the
  route labels of the example).

Changes are seen as docker events (`start`, `die`, `health_status`) or by
polling `docker ps`. A new container is added when it becomes `healthy`; an
old one disappears from the list when its drain makes it `unhealthy`, a few
seconds before it is stopped. `onedeploy-docker status` shows the same
information as JSON: the instances with `state` and `health`.

## The rolling rollout

`rolling` is the default. A release is asked to bring the service to the
request: `replicas` containers of the image and the config of the request.
Step by step, for a new version when containers of the old one run:

1. **Check.** Every secret has its file in `secrets_dir`, the params are
   valid and the compose and env files can be rendered. A failure here
   changes nothing.
2. **Clean up leftovers.** Containers that do not run (`exited`, `dead`,
   `created`) are removed: they are left by an earlier failed or interrupted
   attempt, serve nothing and would be started again by `compose up`.
3. **Write the files.** `app.<hash>.env` and `compose.<hash>.yaml` of the
   new version go to the service directory. If the new version differs from
   the one that completed last, `state.json` records it as the `target`
   before the first container starts.
4. **Start the new containers next to the old ones.**
   `docker compose -p <project> -f compose.<hash>.yaml up -d --no-recreate
   --no-deps --scale app=<old + new>`: `replicas` new containers, the old
   ones untouched.
5. **Wait until the new containers are healthy**, polling every second, at
   most `rollout.timeout`. A container without a healthcheck counts after it
   has run for `rollout.settle`. A new container that exits, or restarts,
   fails the wait at once.
6. **Settle.** Wait `rollout.settle` once more (only when there are old
   containers), then look at the containers again: if a new container
   stopped, restarted or is no longer healthy, the release fails here
   (case 2 of [When something fails](#when-something-fails): the previous
   version keeps serving). The old containers to drain are taken from this
   fresh look, so one that began to serve during the call (it was still
   `starting` when the call began) is drained and waited for like the others.
7. **Drain.** The old containers are recorded in `state.json` as `drained`
   (from now on they do not count as serving, whatever docker says of their
   health). `drain.command` runs in each old container that serves, the
   time it returned is recorded, then the module waits `drain.wait` once for
   all of them.
8. **Stop and remove.** All old containers are stopped at the same time,
   each with `docker stop -t <stop_grace>`, then removed with `docker rm -f`.
9. **Complete.** `state.json` records the new version as `completed` and
   clears `target` and `drained`. Compose and env files that neither the
   completed version nor a remaining container needs are deleted, and old
   images are removed ([keep_images](#keep_images)).

At no moment are the old containers touched before all the new ones are
healthy, and at no moment do fewer than `replicas` healthy containers serve.
The first release of a service has no old containers: steps 4 and 5, then 9.
The cost is capacity: during a rollout twice the `replicas` run, and the
service must be able to run in two versions at once.

A release whose config hash is the one that completed last and whose
containers are all healthy changes nothing: the answer is `changed: false`.

### Config hash

The config hash is the first 16 hex digits of the sha256 of the compose file
(without the revision and hash labels), the env file and the names and
versions of the secrets. A different hash is a different version of the
service and is rolled out; the files are named by the beginning of the hash.
It changes with: the artifact `ref` and `version`, `env`, `volumes`,
`networks`, `labels`, `port`, `healthcheck`, `stop_grace`, `extra`, the
names and versions of secrets (and, for a service with secrets, the path of `secrets_dir`). It does **not**
change with `replicas`, `drain`, `rollout`, `keep_images` or the commit
(`artifact.revision`); to the module they are not a new version.

### Recreate

`rollout.strategy: recreate` is for a service that must never run twice (a
database, a queue, something with a writable volume). With old containers
present the module does steps 7 and 8 **first**: drain and stop the old
ones. Then it starts `replicas` new containers and waits until they are
healthy. The service is down between the two. If the new containers do not
become healthy, the previous version is started again (see below). When there
are no old containers, `recreate` is the same as `rolling`.

### Scaling

A request with the same config hash as the completed version and another
`replicas` is a rescale, not a rollout:

- **Up:** `compose up --scale` starts the missing containers; the module waits
  until all `replicas` are healthy.
- **Down:** the module keeps `replicas` containers (those that serve first,
  then the oldest) and drains, stops and removes the others, as in steps 7
  and 8.

The same request again also repairs a service: a container that is
`unhealthy` or `exited`, or that was drained by an earlier call, is not
counted; it is replaced by a new one and removed.

### When something fails

The rule behind every case: **a failed release removes a container that
serves only when the completed version serves with all its `replicas`.**
Otherwise the containers that serve stay, whatever version they are, and
the error says what serves. "Serves" means: running, not drained, and
`healthy` (or without a healthcheck). The completed version is the one in
`completed` of `state.json`.

A failure before anything started (a secret file is missing, the params or
`env` are invalid, docker cannot be reached) changes nothing. After that,
what the module does depends on what serves when the release fails:

1. **The request is for the version that completed** (a re-release, a
   rescale or a repair). Only the containers this call started that do not
   serve are removed; nothing else is touched, and another version is never
   started in its place. The error ends with what serves, for example
   `; the service is degraded: 1 instance of version 14 serves`, or with
   nothing when all `replicas` serve.
2. **The completed version serves with all its replicas.** Every other
   container of the project goes: the new ones and those of an earlier
   interrupted release, serving or not. The error ends with
   `; the previous version keeps serving`. The next `release` call starts
   the rollout again.
3. **The completed version serves, but with fewer than its replicas.**
   Containers of the new version and of earlier interrupted releases that
   do not serve go; those that serve stay. The error says the service is
   degraded and counts what serves per version: `; the service is degraded:
   1 instance of version 14 and 1 of version 15 serve`.
4. **Nothing of the completed version serves, but other containers do**,
   for example because an earlier call had already drained the old
   containers when it was killed:
   - when **all `replicas` of the new version serve** (the release failed
     only while cleaning up, such as a `docker stop` of an old container),
     nothing is rolled back: the new version stays, the error ends with
     `; the new version serves with all <n> instances, the next release call
     removes the rest`, and the next call with the same request completes the
     release;
   - with `rolling`, the module rolls back the way it rolls forward: it
     starts the completed version with its replicas **next to** what serves,
     waits until it is healthy (at most `rollout.timeout`), then drains and
     removes everything else. The error ends with
     `; the previous version was started again`. If compose creates fewer
     than its replicas or the completed version does not become healthy, the containers it started that do not serve
     are removed, the serving ones stay, and the error says
     `; starting the previous version failed: ...; the service is degraded:
     ...` with the counts;
   - with `recreate`, every container is removed and the completed version
     is started, as two versions may never run side by side there.
5. **Nothing serves.** Every container of the project is removed and the
   completed version is started again with its replicas and waited until
   healthy: `; the previous version was started again`, or
   `; starting the previous version failed: ...`. If removing a container
   fails, the module stops there with that error and starts nothing. For
   the first release of a service (no completed version) the new
   containers are removed: `; the service is degraded: no instance serves`.
6. **The call is cancelled** (`timeout_ms` is over, or the module gets
   `SIGTERM` or `SIGINT`): no cleanup, there is no time for it. The error
   says what was interrupted (`stopped while waiting for ... to become
   healthy`, `stopped while settling`, `stopped while draining`, or
   `docker compose up: stopped: context canceled` for a cancelled
   command) and what serves; the next call continues from
   what `state.json` and the containers say.

After cases 2, 3 and 4 (except when the new version serves in full) and 5,
`target` is dropped from `state.json`, except when a container cannot be
removed before the completed version is started again (cases 4 with
`recreate` and 5): the module then stops with that error and `target` stays,
so the next call goes on from there. The module takes no action on its own
after it returned: it is a command, not a daemon. Docker restarts crashed
containers by `restart: unless-stopped`.

### A release that was interrupted

If the module is killed in the middle of a release (the core killed its
process group when the time was up, the host rebooted, `kill -9`), nothing is
cleaned up; the docker commands it ran die with it. The service may have
containers of two versions, and `state.json` has the `target` and the
`drained` containers. Call `release` again:

- With the **same request**, the release continues: target containers that
  are healthy and not drained are used as they are, missing ones are
  created, and everything else (old containers, drained or unhealthy ones)
  is drained and removed. A drain that was interrupted is not repeated where
  its command returned: the call waits only what is left of `drain.wait`;
  where the command may not have run, it runs again.
- With the **request of the previous version**, the service converges to
  that version: the containers of the interrupted version go.

If that call fails, the rules above apply. Either way the answer is a
normal release, and calling it again changes nothing. The module relies on
no memory of the process, only on `state.json` and on what docker shows.

## Files in the service directory

The module keeps its files in `dir` of the request (the service's own
directory). It writes them atomically (a temporary file, then a rename).

| File | What it is |
|---|---|
| `compose.<12 hex>.yaml` | The compose file of one version; the digits are the beginning of the [config hash](#config-hash). Its name is its content, so it is never rewritten under the same name. |
| `app.<12 hex>.env` | The env file; the digits are the beginning of the sha256 of its text. Several versions with the same env share one file. |
| `state.json` | The module's record of the service. |

The compose and env files of earlier versions stay while a container of
that version exists or the version is the completed one, and are deleted
when a release completes. `state.json`:

```json
{
  "format": 1,
  "completed": {
    "hash": "44c9743f0338014c",
    "compose": "compose.44c9743f0338.yaml",
    "replicas": 2,
    "version": "1.36"
  },
  "target": {
    "hash": "5a1d0b7e92c34f10",
    "compose": "compose.5a1d0b7e92c3.yaml"
  },
  "drained": [
    {"id": "4edd3ad088dfecc986ef0210ef66ac081ec5bf7787495c2678fff02ddeb10e6a", "at": "2026-12-03T10:15:04Z"},
    {"id": "9b2c41f0d7a3e6b85c1f2a9d4e7b0c3f6a8d1e4b7c0f3a6d9e2b5c8f1a4d7e0b"}
  ]
}
```

| Field | Meaning |
|---|---|
| `format` | `1`. A file with another format, or with an unknown key, is refused. |
| `completed` | The last release that finished: the config `hash`, its `compose` file, the number of `replicas` and the `version`. Missing before the first release. This is what is started again after a failed release. |
| `target` | The release in progress when it brings a version other than the completed one; missing otherwise. It is set before the first container starts and dropped when the release completes or has been rolled back. |
| `drained` | The containers that were drained or whose stop began: `id` is the full container id, `at` the time the drain command returned. An entry without `at` was written before the command ran; the next call runs the command in that container again. They do not count as serving, whatever docker says. Entries of containers that no longer exist are dropped. A plain id (an entry without `at`) is read as well. |

`state.json` has no secrets and is not a source of truth for anyone but the
module: what runs is what docker says.

## keep_images

After a release completes, the module lists the local images of the
artifact's `ref` (newest first by creation time, untagged ones left out),
keeps the first `keep_images` and the one just released, and runs `docker
image rm` on the rest. An image that a container still uses is refused by
docker; that is logged and does not fail the release. `keep_images: 0` keeps
only the released image. The list counts all local tags of the `ref`,
whichever service uses them.

## The other commands

`check`, `prepare`, `status` and `remove` of the module; their JSON is in
[the module protocol](/module-protocol).

| Command | What it does |
|---|---|
| `check` | Validates the params and renders the files, then asks the registry about `<ref>:<version>` without pulling it (`docker buildx imagetools inspect`; without buildx: `docker manifest inspect`, then a pull and `docker image inspect`). Answers with the digest and the commit from the image label `org.opencontainers.image.revision`. A missing tag is `missing: true` (together with an error message); a refusal of the registry (`denied`, `unauthorized`) is an error, never "missing". Warns when `params` has no `healthcheck`. |
| `prepare` | Checks the secret files and the params, then `docker pull <ref>:<version>`. Touches nothing that runs. |
| `status` | Lists every container of the project, also stopped ones: id, name, version, config hash, state, health, start time, restarts. `present` is true when there is any. `version`, `revision` and `config_hash` are those of the container that started last. |
| `remove` | `docker compose down --remove-orphans` with any compose file of the service (a failure is logged, the next steps run anyway), then stops (`stop_grace`) and removes any container of the project that is left, then deletes the compose files, the env files and `state.json`, in that order. It does not drain, and keeps the service directory, the secrets and the images. Without anything to remove it answers `changed: false`. |

## Known limits

- **A process that ignores `SIGTERM` as PID 1** makes every stop wait the
  whole `stop_grace` before docker kills it (a shell script or a program
  that does not handle the signal). Every old container is stopped in
  parallel, so a rollout takes one `stop_grace` longer, not N. Give the
  container an init process that forwards signals: `extra: {init: true}`.
- **One compose service per onedeploy service.** The module runs a single
  `app` service; a web server and a worker are two services of the product.
- **No published ports and no `container_name`**, because old and new
  containers run together. Reach a service through a network and a proxy.
- **Both versions run at once.** A service that cannot (a single writer) uses
  `recreate` and accepts the downtime.
- **Docker's DNS ignores health.** Direct calls between services by alias can
  fail for a moment during a rollout; only traffic through a proxy that
  follows health is protected.
- **Capacity.** A rolling release needs room for `replicas` extra containers
  for a while.
- **The time of a call is the sum of its waits.** The wait for health is up to
  `rollout.timeout`, then `settle`, `drain.wait` and `stop_grace`. The core
  gives the call a `timeout_ms`; a call that runs out of it is cancelled
  without cleanup (see [when something fails](#when-something-fails)).
- The registry login is the one of the host's docker. The module has no
  registry credentials of its own.
