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
`start_interval` of the healthcheck) with the `docker compose` plugin 2.30.0
or newer (the module uses `env_file` with `format: raw`; `check` warns about
an older one), a
user that may use docker, and a `docker login` to the registry of the
images, if they are private. The module was written and tried against
Docker 29. It talks to docker through the `docker` command line only.

How to call the module by hand is in [Getting started](/getting-started#deploy-a-service-by-hand-with-the-docker-module);
the protocol it speaks is in [the module protocol](/module-protocol).

## Images selected by digest

When the request includes `artifact.digest`, the Docker module checks and
pulls `ref@sha256:…` and writes that exact reference into Compose. The
version remains in the labels and config hash. The digest is checked
separately so an existing healthy release can stay in place.

The module resolves the local image ID with `docker image inspect` on
the digest reference. It compares that ID with the `Image` field of each
container during rollout and when reporting convergence. A matching tag
or config label alone cannot establish identity. If Docker cannot resolve
the image ID, verification fails.

After a successful release by digest, the module saves the verified
`image_id` in the completed entry of `state.json`. During a failed rollout
by digest, the module can restart a previous release recorded this way.
It refuses to restart an older release from a mutable tag.

## Params

Unknown params are errors. `onedeploy validate --modules <dir>` checks the
params of a product file against the schema the module publishes (`describe`):
types, ranges, the form of durations, `env` names and values, the forbidden
keys of `extra`, what `ports` needs. The module checks the same and the
little the schema cannot express, see [errors in params](#errors-in-params).

| Param | Type | Default | Meaning |
|---|---|---|---|
| `port` | integer 0..65535 | `0` | The port the service listens on inside the container. It is not published (that is `ports`); it becomes the label `io.onedeploy.port` for a proxy. `0`: no label. |
| `replicas` | integer, at least 1 | `1` | How many containers run. |
| `ports` | list of strings, none empty | none | Ports published on the host, compose's short syntax, as they are: `"0.0.0.0:443:443"`, `"127.0.0.1:8080:80"`. Only for a service that is never run in two copies: `rollout.strategy: recreate`, `replicas: 1`, no `keep_versions`. See [published ports](#published-ports). |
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
| `timeout` | duration, above 0 | `120s` | How long to wait for new containers to become healthy. |
| `settle` | duration | `5s` | After the new containers are healthy, wait this long before the old ones are drained, and for a container without a healthcheck, how long it must have run to count as healthy. |

### Errors in params

Each row is a rule with an example of params that break it and the error the
module gives. `onedeploy validate --modules` refuses every example too, by
the schema, except where the last column says it cannot: the schema of the
module does not tell `2` from `2.0`, and knows nothing of the secrets and
the slot of a request. What `ports` needs, the schema words by the param to
change: `/: missing rollout` or `/rollout: missing strategy` (there is no
`rollout.strategy`), `/rollout/strategy: violates const` (it is not
`recreate`), `/replicas: violates const` (it is not `1`).

| Rule | Example | Error | `validate` |
|---|---|---|---|
| Unknown key | `{bogus: 1}` | `invalid params: json: unknown field "bogus"` | refuses |
| A value of the wrong type | `{labels: {a: 1}}` | `invalid params: labels must be a string` | refuses |
| An integer with a fraction | `{replicas: 2.5}` | `invalid params: replicas must be an integer` | refuses |
| An integer written as a decimal or with an exponent | `{replicas: 2.0}` | `invalid params: replicas must be an integer` | cannot see it |
| `port` outside 0..65535 | `{port: 70000}` | `invalid params: port must be between 0 and 65535` | refuses |
| `replicas` below 1 | `{replicas: 0}` | `invalid params: replicas must be at least 1` | refuses |
| `keep_images` negative | `{keep_images: -1}` | `invalid params: keep_images must not be negative` | refuses |
| `rollout.strategy` other than `rolling` and `recreate` | `{rollout: {strategy: blue}}` | `invalid params: rollout.strategy must be rolling or recreate` | refuses |
| `rollout.timeout` zero | `{rollout: {timeout: 0s}}` | `invalid params: rollout.timeout must be positive` | refuses |
| `healthcheck.test` empty or missing | `{healthcheck: {interval: 1s}}` | `invalid params: healthcheck.test must not be empty` | refuses |
| `healthcheck.retries` negative | `{healthcheck: {test: [CMD, "true"], retries: -1}}` | `invalid params: healthcheck.retries must not be negative` | refuses |
| A duration does not parse | `{stop_grace: 10 seconds}` | `invalid params: stop_grace: invalid duration "10 seconds"` | refuses |
| A duration is not a string | `{drain: {wait: 5}}` | `invalid params: drain.wait: must be a duration string such as "10s"` | refuses |
| A duration is negative | `{stop_grace: -1s}` | `invalid params: stop_grace: duration "-1s" must not be negative` | refuses |
| `ports` without `rollout.strategy: recreate` | `{ports: ["8080:80"]}` | `invalid params: ports needs rollout.strategy recreate` | refuses |
| `ports` with more than one replica | `{ports: ["8080:80"], rollout: {strategy: recreate}, replicas: 2}` | `invalid params: ports needs replicas 1` | refuses |
| `ports` in a request with a slot (a service with `keep_versions`) | `{ports: ["8080:80"], rollout: {strategy: recreate}}` in the slot `14` | `invalid params: ports needs a request without a slot: the versions of a keep_versions service run side by side` | cannot see it |
| An empty string in `ports` | `{ports: [""], rollout: {strategy: recreate}}` | `invalid params: ports must not contain an empty string` | refuses |
| An entry of `ports` is not a string | `{ports: [8080], rollout: {strategy: recreate}}` | `invalid params: ports must be a string` | refuses |
| A forbidden key in `extra` | `{extra: {image: x}}` | `invalid params: extra.image: the module sets this key itself` | refuses |
| `ports` in `extra` | `{extra: {ports: ["8080:80"]}}` | `invalid params: extra.ports: the module sets this key itself; for ports use the ports param` | refuses |
| `extra` is not a mapping | `{extra: [1]}` | `invalid params: extra must be a mapping` | refuses |
| An `env` name is not a variable name | `{env: {A-B: x}}` | `env.A-B: invalid variable name` | refuses |
| An `env` value is not a string, number or boolean | `{env: {X: [1]}}` | `env.X: must be a string, number or boolean` | refuses |
| An `env` value has a newline | `{env: {X: "a\nb"}}` | `env.X: value must not contain a newline` | refuses |
| An `env` name is the variable of a secret | `{env: {API_KEY_FILE: x}}` with the secret `api_key` | `env.API_KEY_FILE: conflicts with the variable of secret api_key` | cannot see it |

## What the module builds

For every service the module writes a compose file with **one compose
service, `app`**, in the **project `<product>_<environment>_<service>`**, for
example `crafter_production_api`. Names of products, environments and
services may not contain an underscore, so the project name is unambiguous.
The containers are named by compose: `crafter_production_api-app-1`,
`crafter_production_api-app-2`, and a new container always gets a number
above the highest of the project. The module sets no `container_name`, and
it publishes ports only for a service it never runs in two copies
([published ports](#published-ports)): old and new containers must run side
by side.

A request with a `slot` (a version of a service that runs several versions
side by side) is a project of its own,
**`<product>_<environment>_<service>_<slot>`**, for example
`crafter_production_api_14`; the slot follows the same name rules, so the
name stays unambiguous, and a request without a slot has the project above,
unchanged.

The image is `<artifact.ref>:<artifact.version>`. `ref` must be an image
name that docker accepts: an optional registry host (letters, digits, `-`
and `.`) with an optional `:port` and `/`, then one or more lower-case path
components separated by `/`, each made of letters and digits joined by `.`,
`_`, `__` or one or more `-`, such as `registry.example.com:5000/shop/api`. `version`
must be a docker tag: letters, digits, `_`, `.` and `-`, at most 128
characters, not starting with `.` or `-`. A digest (`@sha256:...`) is not a
`ref`, and neither is an upper-case path or an IPv6 host. Any other `ref`
or `version` is an error of `check`, `prepare` and `release` (`artifact.ref
"..." is not a valid image name`, `artifact.version "..." is not a valid
image tag`). The module sets
`restart: unless-stopped` and `stop_grace_period` from `stop_grace`. This is
the compose file for the request of [Getting started](/getting-started#deploy-a-service-by-hand-with-the-docker-module),
with `$DEMO` being `/home/me/onedeploy-demo`:

```yaml
secrets:
    api_token:
        file: /home/me/onedeploy-demo/secrets/api_token/1
services:
    app:
        command:
            - sh
            - -c
            - echo "$$GREETING from $$HOSTNAME" > /tmp/index.html && exec httpd -f -p 8080 -h /tmp
        env_file:
            - format: raw
              path: ./app.8344f1dd5d2a.env
        healthcheck:
            interval: 2s
            retries: 1
            start_interval: 1s
            start_period: 5s
            test:
                - CMD-SHELL
                - test ! -e /tmp/drain && wget -qO- http://127.0.0.1:8080/ >/dev/null
            timeout: 3s
        image: busybox:1.37
        init: true
        labels:
            io.onedeploy.config-hash: 6c3f63277326e5c3
            io.onedeploy.environment: local
            io.onedeploy.port: "8080"
            io.onedeploy.product: demo
            io.onedeploy.revision: ""
            io.onedeploy.service: web
            io.onedeploy.version: "1.37"
        restart: unless-stopped
        secrets:
            - api_token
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
| `io.onedeploy.slot` | the slot of the request, only when it has one |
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
them with an **alias equal to the name of the service** (`<service>-<slot>`
for a request with a slot, so that every version answers to a name of its
own; see the [known limits](#known-limits) of that name), so the services of
one host reach each other by name (`http://api:3000`). Without `networks`
compose creates a network of its own for the project, `<project>_default`,
and `remove` deletes it.

Docker's DNS does not look at health: while old and new containers run side
by side, both answer to the alias. Traffic that must not fail during a
rollout goes through a proxy that follows health, see
[how a proxy follows health](#how-a-proxy-follows-health).

### Published ports

`ports` publishes ports of the container on the host. Each entry is a string
in compose's short syntax,
`[<host address>:][<host port>:]<container port>[/<protocol>]`, and becomes
an entry of `ports` of the `app` service as it is written:

```yaml
params:
  ports: ["0.0.0.0:443:443", "127.0.0.1:8080:80"]
  rollout: { strategy: recreate }
```

A port of the host belongs to one container at a time: a second container
that publishes it does not start. So only a service that the module never
runs in two copies may have `ports`:

- `rollout.strategy` is `recreate`: the old container is gone before the new
  one starts, and the service is down in between ([recreate](#recreate));
- `replicas` is `1` (or absent);
- the service has no `keep_versions`: its versions run side by side, each in
  a slot, with the same params.

Anything else is an [error in params](#errors-in-params), and a plan with
such a service is refused before anything runs: by the schema of the module
and by its `check`, which is the one that knows of a slot. `prepare`,
`release` and `status` refuse the same params. An empty list is no ports and
needs nothing.

What happens to the port, case by case:

| Case | What the module does |
|---|---|
| The first release | The container starts on the port. |
| A new version, a changed port or any other change of the [config hash](#config-hash) | The old container is drained, stopped and removed; then the new one starts. |
| The new version does not start or does not become healthy | Its container is removed, and only then is the previous version started again, on its port. If the container cannot be removed, nothing is started and the error says so ([when something fails](#when-something-fails), case 5). |
| The same request again when the container is `unhealthy` (a repair) | The container is removed, then a new one starts. |
| A request with `replicas: 2` | Refused in params; the container that runs is not touched. |
| `remove` | The container is stopped and removed, the port is free. |

The module does not read the entries, and nobody knows before the container
starts whether the port of the host is free. A malformed entry, or a port
that something else on the host holds, fails `docker compose up` of the
release, after the old container was stopped (`... Bind for 0.0.0.0:443
failed: port is already allocated`); the previous version is then started
again as after any failed release.

An entry without a host address (`"443:443"`) is published on every address
of the host, and docker's own firewall rules let traffic to it in even where
the firewall of the host (`ufw`, for example) would not: name the address
(`"127.0.0.1:8080:80"`) for what must not be reachable from outside. An
entry with only the container port (`"8080"`) gets a port of the host that
docker picks, another one after every release. In a product file write such
an entry in quotes: a bare `8080` is a number, not a string.

### Secrets

For every secret in the request's `secrets` (name to version) the module
expects the regular file `<secrets_dir>/<name>/<version>`, which the core
writes once and never rewrites (see
[secret files](/module-protocol#secret-files)), and:

- declares a compose file secret with that path, so the container sees the
  value of exactly that version in the file `/run/secrets/<name>`:
  `secrets: {db_password: {file: <secrets_dir>/db_password/3}}`;
- adds the variable `<NAME>_FILE=/run/secrets/<name>` to the environment,
  with the name in upper case: `db_password` gives `DB_PASSWORD_FILE`.

A missing file is an error that names the secret and its version and not its
value: `secret db_password version 3: file is missing`. A variable in `env`
with the name `<NAME>_FILE` clashes with it and is an error. The version of a
secret is a part of the [config hash](#config-hash), the content is not read:
a new version of a secret is a new release of the service. Because the
compose file of each version names the file of the secret version it was
released with, a container started again from the completed version after a
failed release gets the secret it had, not the new one. The file is mounted
as the core wrote it: with mode `0444` a process that does not run as root
can read it. Secret values are never printed, logged or put into a rendered
file.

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
them: `container_name`, `env_file`, `image`, `labels`, `ports`. Ports are
published with the param [`ports`](#published-ports), which the error of
`extra.ports` points to. For any other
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
information as JSON: the instances with `state`, `health` and `serving`.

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
   all of them. While they drain the new containers get all the traffic, so
   after the wait the module looks at them again, as after settle: if a new
   container stopped, restarted or is no longer healthy, the release fails
   here, and the error says it happened `while the old ones drained`. The
   old containers are drained and serve no more, so when no new container
   serves either this is case 5 of
   [When something fails](#when-something-fails): everything goes and the
   previous version is started again. When some new containers still serve
   it is case 4: the previous version is started next to them (with
   `rolling`), then the rest goes.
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
`networks`, `labels`, `port`, `ports`, `healthcheck`, `stop_grace`, `extra`, the
names and versions of secrets (and, for a service with secrets, the path of `secrets_dir`). It does **not**
change with `replicas`, `drain`, `rollout`, `keep_images` or the commit
(`artifact.revision`); to the module they are not a new version.

### Recreate

`rollout.strategy: recreate` is for a service that must never run twice (a
database, a queue, something with a writable volume) and the only strategy
of a service with [published ports](#published-ports). With old containers
present the module does steps 7 and 8 **first** (there are no new containers yet to look at): drain and stop the old
ones. Then it starts `replicas` new containers and waits until they are
healthy. The service is down between the two. If the new containers do not
become healthy, the previous version is started again (see below), and only
after every container of the failed version is removed: when one cannot be
removed, nothing is started.

A container never starts beside the one it replaces. That also holds for a
container of the wanted version that is replaced because it is `unhealthy`
or was drained by an earlier call: with `recreate` it is drained, stopped
and removed first, then its replacement starts, while `rolling` starts the
replacement first. The first release of a service has nothing to remove:
steps 4 and 5, then 9.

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
counted; it is replaced by a new one and removed (with `recreate`: removed,
then replaced).

### When something fails

The rule behind every case: **a failed release removes a container that
serves only when the completed version serves with all its `replicas`.**
Otherwise the containers that serve stay, whatever version they are, and
the error says what serves. "Serves" means: running, not drained, and
`healthy` (or without a healthcheck). A container that the call saw stop or
restart while it waited for it does not serve for the rest of the call,
whatever docker says a moment later: docker starts it again
(`restart: unless-stopped`), and a container that exits at once runs between
two restarts, which without a healthcheck would look like serving. The
completed version is the one in `completed` of `state.json`.

A failure before anything started (a secret file is missing, the params or
`env` are invalid, docker cannot be reached) changes nothing. After that,
what the module does depends on what serves when the release fails:

1. **The request is for the version that completed** (a re-release, a
   rescale or a repair). Only the containers this call started that do not
   serve are removed; nothing else is touched (with `recreate` the
   containers the call was replacing are already gone), and another version
   is never started in its place. The error ends with what serves, for example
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
     is started, as two versions may never run side by side there;
   - with no completed version at all (no `state.json`, for example the
     service directory was lost while its containers kept running), the
     containers of the new version that do not serve are removed and the
     others stay. Nothing was lost by the call, so the error only says what
     serves: `; 2 instances of version 14 serve`.
5. **Nothing serves.** Every container of the project is removed and the
   completed version is started again with its replicas and waited until
   healthy: `; the previous version was started again`, or
   `; starting the previous version failed: ...`. If removing a container
   fails, the module stops there with that error and starts nothing. For
   the first release of a service (no completed version) the new
   containers are removed: `; the service is degraded: no instance serves`.
   A container that crashes at once and is restarted by docker over and
   over is such a container, also at the moment it runs:
   `container crafter_production_api-app-1 restarted: its state is running;
   the service is degraded: no instance serves`.
6. **The call is cancelled** (`timeout_ms` is over, or the module gets
   `SIGTERM` or `SIGINT`): no cleanup, there is no time for it. The error
   says what was interrupted (`stopped while waiting for ... to become
   healthy`, `stopped while settling`, `stopped while draining`, or
   `docker compose up: stopped: context canceled` for a cancelled
   command) and what serves; the next call continues from
   what `state.json` and the containers say.

The answer says the same in `serves` (see
[the module protocol](/module-protocol#prepare-release-and-remove)), so the
core does not have to read the English. It is computed from one look at the
containers at the end of the failed call, the same look the end of the error
comes from wherever the error ends with what serves:

| `serves` | Meaning | When |
|---|---|---|
| `target` | The version of the request serves with at least the request's `replicas`, and nothing else serves. | Case 4 when the new version serves in full; case 1 when all replicas serve. |
| `previous` | The completed version serves with at least its `replicas`, and nothing else serves. | Case 2; case 1 when a rescale failed and the completed release still serves in full; a successful start of the completed version in cases 4 and 5; case 6 when the completed version still serves in full. |
| `none` | No instance serves. | A failed first release (case 5), a failed start of the completed version. |
| `mixed` | Anything else: fewer instances than wanted, or instances of several versions. | Cases 1 and 3, and every partial outcome, such as a start of the completed version that created or brought up fewer than its replicas. |

A failure before anything started (case "changes nothing" above) has no
`serves`, and `changed` is `false` then. On success the answer carries the
`config_hash` that `status` reports from then on.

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
directory, which must be an absolute path) and touches no other file: it
only reads the secret files. It creates the directory with mode `0700` when
it does not exist and writes its files with mode `0600`, because the env
file often holds a password. It writes them atomically (a temporary file,
then a rename); `state.json` is also synced to disk before and after the
rename, so a power loss never leaves a half-written one. `remove` deletes
only files with the names below. The directory also holds `.lock`, the lock
that `pkg/module` takes for `prepare`, `release`, `remove` and guarded `status` (see
[the module protocol](/module-protocol#one-process-at-a-time)); it is not one
of the module's files and `remove` leaves it.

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
    "version": "1.36",
    "revision": "9f8e7d6c5b4a39281706f5e4d3c2b1a098765432"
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
| `completed` | The last release that finished: the config `hash`, its `compose` file, the number of `replicas` (at least 1), the `version`, the `revision` (omitted when unknown) and the verified `image_id` for a release by digest. Missing before the first release. This is what is started again after a failed release, and what `status` reports. |
| `target` | The release in progress when it brings a version other than the completed one; missing otherwise. It is set before the first container starts and dropped when the release completes or has been rolled back. |
| `superseded` | Optional records for surviving containers of a replaced, unfinished rollout, keyed by container ID. The module checks their identities on the next guarded operation and clears these records after a successful release. |
| `drained` | The containers that were drained or whose stop began: `id` is the full container id, `at` the time the drain command returned. An entry without `at` was written before the command ran; the next call runs the command in that container again. They do not count as serving, whatever docker says. Entries of containers that no longer exist are dropped. |

`state.json` has no secrets and is not a source of truth for anyone but the
module: what runs is what docker says.

## keep_images

After a release completes, the module lists the local images of the
artifact's `ref` (newest first by creation time, including digest-only references),
keeps the first `keep_images`, the one just released and every image a
container of the host still uses, and runs `docker image rm` on the rest.
`keep_images: 0` keeps only the released image and the ones in use.

The list counts all local tags and digest-only references of the `ref`, whichever service uses them and
whatever the tag is: a tag such as `latest` that something else pulled takes
one of the `keep_images` places. Services and slots of one `ref` share its
local images. That is why an image in use is never touched: the kept versions
of a `keep_versions` service and another service of the same `ref` keep
theirs, however low `keep_images` is, and nothing about them is logged. An
image is in use while any container references its immutable image ID, even
when stopped. Once the last such container is gone, the next release of
a service of the `ref` removes the image if it is beyond the first
`keep_images`.

When the containers of the host cannot be listed, the module removes nothing
and says `old images are kept: <error>`. A `docker image rm` that fails is
logged. Neither fails the release.

## The other commands

`check`, `prepare`, `status` and `remove` of the module; their JSON is in
[the module protocol](/module-protocol).

| Command | What it does |
|---|---|
| `check` | Validates the params and renders the files, then asks the registry about `<ref>:<version>` or the requested `<ref>@<digest>` without pulling it (`docker buildx imagetools inspect`; without buildx: `docker manifest inspect`, then a pull and `docker image inspect`). Answers with the digest and the commit from the image label `org.opencontainers.image.revision`. A missing tag is `missing: true` (together with an error message); a refusal of the registry (`denied`, `unauthorized`) is an error, never "missing". `downtime` is `true` for `rollout.strategy: recreate`. `release_timeout_ms` is `2 × rollout.timeout + rollout.settle + 2 × (drain.wait + stop_grace) + 60s`: a rollout and a roll back may each wait for health, drain and stop, and docker needs time of its own. Warnings, which stop nothing: `params` has no `healthcheck`; a network of `networks` does not exist on this host; `drain.command` is set and `drain.wait` is not above the healthcheck's `interval × retries`; the compose plugin is older than 2.30.0. |
| `prepare` | Checks the secret files and the params, then `docker pull <ref>:<version>` or `docker pull <ref>@<digest>` when a digest is required. Touches nothing that runs. |
| `status` | Reads `state.json` and lists every container of the project, also stopped ones: id, name, version, config hash, state, health, whether it serves (running, not drained, healthy or without a healthcheck), start time, restarts. `version`, `revision` and `config_hash` are those of `completed`; `in_progress` is `true` when `state.json` has a `target`; `wanted` is `replicas` of the request's params when the request names an artifact (no params, `null` or `{}` mean the default, `1`), and `replicas` of `completed` when it does not; `converged` is `true` when the request renders to the config hash of `completed`, there is no `target`, every container is of that hash and serves, and as many serve as wanted. With a digest, every container must also pass the live image check. `present` is true when there is a container or a completed release. An unreadable `state.json` is an error. |
| `remove` | `docker compose down --remove-orphans` with any compose file of the service (a failure is logged, the next steps run anyway), then stops (`stop_grace`) and removes any container of the project that is left, then deletes the compose files, the env files and `state.json`, in that order. It does not drain, and keeps the service directory with its `.lock`, the secrets and the images. Without anything to remove it answers `changed: false`. |

## Who is trusted

Whoever writes the product file controls the host, just as they choose the
image. `volumes` mounts any host path into the container, and `extra` sets any
compose key the module does not own: `privileged: true`, `pid: host`,
`network_mode: host`, `cap_add`, `devices`, a `user` of `0`; `ports` opens
any port of the host. The module does
not limit them; it only keeps the keys it needs for itself (`container_name`,
`env_file`, `image`, `labels`, `ports`). Review a product file as you review
code that runs as the agent's user, and give that user only the docker access
it needs.

## Known limits

- **A process that ignores `SIGTERM` as PID 1** makes every stop wait the
  whole `stop_grace` before docker kills it (a shell script or a program
  that does not handle the signal). Every old container is stopped in
  parallel, so a rollout takes one `stop_grace` longer, not N. Give the
  container an init process that forwards signals: `extra: {init: true}`.
- **One compose service per onedeploy service.** The module runs a single
  `app` service; a web server and a worker are two services of the product.
- **No `container_name`, and published ports only for a single copy.** Old
  and new containers of a rolling rollout run together, and so do replicas
  and the versions of a `keep_versions` service, and a port of the host
  belongs to one container. `ports` therefore needs `rollout.strategy:
  recreate`, `replicas: 1` and no `keep_versions`, and every new version of
  such a service is a downtime ([published ports](#published-ports)). Reach
  any other service through a network and a proxy.
- **A published port is not checked ahead.** `check` does not know whether
  the port of the host is free or whether compose can read the entry; the
  release finds out when it starts the container, after the old one was
  stopped, and then starts the previous version again.
- **Both versions run at once.** A service that cannot (a single writer) uses
  `recreate` and accepts the downtime.
- **Docker's DNS ignores health.** Direct calls between services by alias can
  fail for a moment during a rollout; only traffic through a proxy that
  follows health is protected.
- **A new version that dies after the old containers were stopped** is not
  noticed by the release: the module looks at the new containers after
  settle and again after the drain wait, then stops the old ones and records
  the release as completed. A crash after that is not a failure of the
  release; the next `status` shows it (`serving` below `wanted`,
  `converged: false`), and docker restarts the container by
  `restart: unless-stopped`.
- **A crash loop without a healthcheck can look like serving to `status`.**
  A release notices a container that restarts while it waits for it, by its
  restart count. `status` has one look: a container without a healthcheck
  that docker restarts over and over is `running` at some of them and is
  then reported as serving; its `restarts` grow from call to call. Give the
  service a healthcheck.
- **Capacity.** A rolling release needs room for `replicas` extra containers
  for a while.
- **The time of a call is the sum of its waits.** The wait for health is up to
  `rollout.timeout`, then `settle`, `drain.wait` and `stop_grace`, and a
  failed release may roll back with the same waits. `check` returns the sum
  as `release_timeout_ms`; the core gives the call at least that as
  `timeout_ms`. A call that runs out of it is cancelled without cleanup (see
  [when something fails](#when-something-fails)).
- **A new version of the module may render differently.** The config hash is
  the hash of the rendered files, so a module that writes them differently
  changes the hash of every service, and the next release of each replaces
  its containers.
- **A proxy finds the version of a slot by its label.** The containers of all
  slots of a service carry the same `io.onedeploy.service`; the version of a
  slot is `io.onedeploy.version` (and the slot `io.onedeploy.slot`). A
  version that is not a valid name (with a dot or an upper-case letter, or
  longer than 40 characters) gets a slot with a hash (`1.2.3` gets
  `1-2-3-c47f5b18`, see [keep_versions](/state#keep_versions)), so neither
  the alias nor the project can be derived from the version: read the
  labels.
- **The alias of a slot can be the name of another service.** The alias
  `<service>-<slot>` of slot `2` of `web` is `web-2`, the alias of a service
  called `web-2`; on a network they share, both answer to it.
- **The alias of a slot can be longer than a DNS label.** A service name and
  a slot can be up to 40 characters each, so `<service>-<slot>` can exceed
  the 63 characters of a DNS label (a commit of 40 characters as the version
  of a service whose name is longer than 22 characters); keep such names
  short where the alias is used.
- **`volumes` and the published names in `params` are the same for every
  slot.** The slots of a service share them, so a volume or a name that two
  versions must not share is not for a service that runs several versions.
- The registry login is the one of the host's docker. The module has no
  registry credentials of its own.
