---
title: Getting started
description: Install onedeploy, validate documents and deploy a service by hand with the docker module.
---

This page installs onedeploy, validates the example documents and then
drives the `docker` module by hand, the way the agent will drive it in a
later stage. Nothing here needs a master or an agent: they do not exist yet
(see [Status](/#status)).

## Install

```sh
curl -fsSL https://raw.githubusercontent.com/alekzonder/onedeploy/main/install.sh | sh
```

The installer downloads the latest release from GitHub, verifies the
checksums, keeps every version in its own directory and points a symlink at
the chosen one. On Linux it puts:

| What | Where |
|---|---|
| the versions | `/usr/local/lib/onedeploy/versions/<version>/` |
| the `onedeploy` symlink | `/usr/local/bin/onedeploy` |
| the bundled modules (`onedeploy-docker`) | `/usr/lib/onedeploy/modules/` |

It uses `sudo` when it has to write there. On macOS everything goes below
`~/.local`. Options: `--version 0.1.0`, `--root`, `--bin-dir`,
`--modules-dir`, `--no-modules`; `install.sh --help` lists them with their
defaults.

```console
$ onedeploy version
onedeploy 0.1.0
module protocol 1
```

`version` prints the version of onedeploy and the module protocol version it
speaks (see [the module protocol](/module-protocol)).

### Where onedeploy looks for modules

`onedeploy module list` and `onedeploy validate --modules` look into one
directory, `--modules <dir>`. Without the flag it is
`/usr/lib/onedeploy/modules` for root and `~/.local/lib/onedeploy/modules`
for every other user. The installer puts the modules into
`/usr/lib/onedeploy/modules` on Linux, so as a normal Linux user pass the
directory yourself:

```sh
onedeploy module list --modules /usr/lib/onedeploy/modules
```

## Validate the documents

The repository has an `examples/` directory with one document of each kind.
`validate` guesses the kind of every file and reports each on a line of its
own:

```console
$ onedeploy validate examples/onedeploy.yaml examples/release.yaml examples/state.yaml
OK  examples/onedeploy.yaml  (spec)
OK  examples/release.yaml  (release)
OK  examples/state.yaml  (state)
```

A broken file is reported with its error, and the exit code is 1:

```console
$ onedeploy validate .onedeploy.yaml
FAIL  .onedeploy.yaml
    .onedeploy.yaml: service "web": build and artifact are mutually exclusive
onedeploy: 1 of 1 files failed
```

Give `--modules <dir>` to check the params of every service against the
params schema of its module too:

```console
$ onedeploy validate examples/onedeploy.yaml --modules /usr/lib/onedeploy/modules
OK  examples/onedeploy.yaml  (spec, params checked)
```

The options of the command (`onedeploy validate --help` prints them too):

| | |
|---|---|
| `onedeploy validate <file>...` | one or more files |
| `--kind spec\|release\|state` | do not guess the kind. The guess: `format` and `artifacts` make a release, `format` and `environment` make a state, anything else a product file |
| `--modules <dir>` | also check params against the schemas of the modules in `<dir>`. A product file is checked in every environment after merging; a release in its embedded product file; a state in each service. An error names the environment, the service, the module and the path of the param |
| exit code | `0` every file is valid, `1` a file is not (or cannot be read), `2` wrong usage (no file, an unknown `--kind`) |

Without `--modules` the params are not looked at, and the `OK` line says
only the kind. With `--modules` it says `params checked`.

## List the modules

```console
$ onedeploy module list --modules /usr/lib/onedeploy/modules
NAME    VERSION  PROTOCOL  DESCRIPTION
docker  0.1.0    1         Runs a service as a docker compose project with a rolling update
```

A module that cannot be run, or calls itself something else than its file
name says, is reported on stderr and the exit code is 1.

## Deploy a service by hand with the docker module

The docker module is a program that reads one JSON request on stdin, does
one thing and writes one JSON answer on stdout. Its log goes to stderr. You
can run it yourself. You need Docker 25 or newer with the `docker compose`
plugin, and permission to use docker. The example below uses the public
image `busybox`; the first release pulls it.

Make a directory for the request files and for what the module keeps:

```sh
export DEMO=$HOME/onedeploy-demo
mkdir -p $DEMO/secrets
cd $DEMO
```

### The request

The request names the product, the environment and the service (they make
the compose project `demo_local_web`), the artifact (the image
`busybox:1.37`), the params of the module, and two directories: `dir`, the
service's own directory where the module keeps its files, and `secrets_dir`,
with one file per secret. This service has no secrets.

```sh
cat > release-1.json <<EOF
{
  "protocol": 1,
  "product": "demo",
  "environment": "local",
  "service": "web",
  "artifact": { "ref": "busybox", "version": "1.37" },
  "params": {
    "port": 8080,
    "replicas": 2,
    "env": { "GREETING": "hello" },
    "healthcheck": {
      "test": ["CMD-SHELL", "test ! -e /tmp/drain && wget -qO- http://127.0.0.1:8080/ >/dev/null"],
      "interval": "2s",
      "start_period": "5s"
    },
    "drain": { "command": "touch /tmp/drain", "wait": "3s" },
    "rollout": { "settle": "2s" },
    "extra": {
      "init": true,
      "command": ["sh", "-c", "echo \"\$GREETING from \$HOSTNAME\" > /tmp/index.html && exec httpd -f -p 8080 -h /tmp"]
    }
  },
  "dir": "$DEMO/service",
  "secrets_dir": "$DEMO/secrets",
  "secrets": {},
  "timeout_ms": 120000
}
EOF
```

`busybox` is not a service, so the example gives it a command (through
`extra`, which is merged into the compose service as it is) and a
healthcheck of its own. A real image has both; then `params` is only `port`,
`replicas` and what else you need to set. The healthcheck of the example
fails as soon as `/tmp/drain` exists: that is the
[drain convention](/modules/docker#drain-and-health). Every field of the
request is described in [the module protocol](/module-protocol#the-request).

### Look at the module and at the service

```sh
M=/usr/lib/onedeploy/modules/onedeploy-docker
$M describe                    # name, version, protocol and the JSON Schema of the params
$M status < release-1.json
```

```json
{"present":false,"instances":[],"error":null}
```

Nothing runs yet. (`check` asks the registry whether the image exists;
`prepare` pulls it ahead of the release. Both are described in
[the module protocol](/module-protocol#check).)

### Release

```sh
$M release < release-1.json 2> release-1.log
```

```json
{"changed":true,"error":null}
```

`changed: true` means the module did something. `release-1.log` is the log of
the call; it contains lines like these:

```text
compose up demo_local_web with 2 containers of compose.77e09e0d2957.yaml
 Container demo_local_web-app-1 Started
 Container demo_local_web-app-2 Started
wait until demo_local_web-app-1, demo_local_web-app-2 are healthy
```

A second call with the same request changes nothing and answers
`{"changed":false,"error":null}`: every command is idempotent.

```sh
$M status < release-1.json
```

```json
{
  "present": true,
  "version": "1.37",
  "config_hash": "77e09e0d29578b62",
  "instances": [
    {
      "id": "f674599b51e0...",
      "name": "demo_local_web-app-1",
      "version": "1.37",
      "config_hash": "77e09e0d29578b62",
      "state": "running",
      "health": "healthy",
      "started_at": "2026-12-03T05:12:20.442660321Z",
      "restarts": 0
    },
    { "name": "demo_local_web-app-2", "...": "the same for the second one" }
  ],
  "error": null
}
```

(The module prints the answer on one line; it is wrapped here, and the
second instance is shortened.) The ids and the hash differ on your machine.

What the module wrote into the service directory:

```console
$ ls $DEMO/service
app.7e719321eb96.env  compose.77e09e0d2957.yaml  state.json
```

- `compose.<hash>.yaml` is the compose file the module built from the
  request; the 12 characters are the beginning of the config hash.
- `app.<hash>.env` holds the `env` params, one `NAME=value` per line, and for
  a service with secrets one `<NAME>_FILE=/run/secrets/<name>` line per
  secret (see [secrets](/modules/docker#secrets)).
- `state.json` is the module's record of the service: which version completed
  and which one a release is bringing, see
  [the files](/modules/docker#files-in-the-service-directory).

### Roll out a new version

Change the version in the request and release again. Here the image moves
from `busybox:1.37` to `busybox:1.36`:

```sh
sed 's/"version": "1.37"/"version": "1.36"/' release-1.json > release-2.json
$M release < release-2.json 2> release-2.log
```

### Watch the rollout

Run this in a second terminal before the release. Every second it shows the
containers of the compose project with their version and health:

```sh
watch -n1 "docker ps -a --filter label=com.docker.compose.project=demo_local_web \
  --format '{{.Names}} {{.Label \"io.onedeploy.version\"}} {{.Status}}'"
```

What you see, abridged:

```text
demo_local_web-app-1 1.37 Up 9 seconds (healthy)
demo_local_web-app-2 1.37 Up 9 seconds (healthy)

demo_local_web-app-4 1.36 Up Less than a second (health: starting)
demo_local_web-app-3 1.36 Up Less than a second (health: starting)
demo_local_web-app-1 1.37 Up 10 seconds (healthy)
demo_local_web-app-2 1.37 Up 10 seconds (healthy)

demo_local_web-app-4 1.36 Up 1 second (healthy)
demo_local_web-app-3 1.36 Up 1 second (healthy)
demo_local_web-app-1 1.37 Up 10 seconds (healthy)
demo_local_web-app-2 1.37 Up 10 seconds (healthy)
  ... the old ones are drained, stopped and removed ...
demo_local_web-app-4 1.36 Up 8 seconds (healthy)
demo_local_web-app-3 1.36 Up 8 seconds (healthy)
```

The new containers start next to the old ones; the old ones are touched only
when all the new ones are healthy. The log of the call (`release-2.log`) says
the same in words:

```text
compose up demo_local_web with 4 containers of compose.44c9743f0338.yaml
wait until demo_local_web-app-3, demo_local_web-app-4 are healthy
settle 2s
drain demo_local_web-app-1
drain demo_local_web-app-2
wait 3s for the drain
stop demo_local_web-app-2
stop demo_local_web-app-1
remove demo_local_web-app-2
remove demo_local_web-app-1
delete compose.77e09e0d2957.yaml
```

A proxy in front of the service is what keeps the traffic going without a
gap: it sends requests to the containers that are running and healthy, found
by their labels. See
[how a proxy follows health](/modules/docker#how-a-proxy-follows-health). The
whole procedure and its failure rules are in
[docker](/modules/docker#the-rolling-rollout).

### Remove

```sh
$M remove < release-2.json 2> remove.log
```

```json
{"changed":true,"error":null}
```

`remove` runs `docker compose down` for the project and deletes the files of
the module in the service directory. It leaves the directory itself, the
secrets and the pulled images alone. Calling it again answers
`{"changed":false,"error":null}`.

### If something is wrong

A module answers a failure inside its JSON and exits with 0; look at
`error`:

```json
{"changed":false,"error":{"message":"invalid params: json: unknown field \"bogus\""}}
```

A request the module cannot read at all (empty, not JSON, a protocol other
than 1) makes it print the reason on stderr and exit with 2. See
[the module protocol](/module-protocol#exit-codes-and-timeouts).
