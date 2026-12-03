---
title: Getting started
description: Install onedeploy, validate documents and deploy a service by hand with the docker module.
---

This page installs onedeploy, validates the example documents and then
drives the `docker` module by hand, the way the agent will drive it in a
later stage. Nothing here needs a master or an agent: they do not exist yet
(see [Status](/#status)).

## Install

There is no release yet, so today onedeploy is built from a clone of the
repository (Go and `make` are needed). `examples/` is in the clone as well:

```sh
git clone https://github.com/alekzonder/onedeploy
cd onedeploy
make build          # dist/onedeploy and dist/modules/onedeploy-docker
export ONEDEPLOY_MODULES=$PWD/dist/modules
export PATH=$PWD/dist:$PATH
```

Once a release has been published, the installer is the way. Until then it
stops with `GitHub did not name a latest release`:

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
defaults. `GITHUB_TOKEN`, when set, is sent with the one call to the GitHub
API that finds the latest release (it raises the rate limit), never with a
download. The script does nothing until its last line is read, so a download
cut short installs nothing.

```console
$ onedeploy version
onedeploy 0.1.0
module protocol 1
```

`version` prints the version of onedeploy and the module protocol version it
speaks (see [the module protocol](/module-protocol)). A build from a clone
says `dev`.

### Where onedeploy looks for modules

`onedeploy module list` and `onedeploy validate --modules` look into one
directory. The order is: the flag `--modules <dir>`, then the environment
variable `ONEDEPLOY_MODULES`, then the default: `/usr/lib/onedeploy/modules`
on Linux (for every user, where the installer puts the modules) and
`~/.local/lib/onedeploy/modules` on macOS.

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
| `--kind spec\|release\|state` | do not guess the kind. The guess looks at the top-level keys only: `format` and `artifacts` make a release, `format` and `environment` make a state, anything else a product file. A file that is not YAML at all fails as `the kind of the document is unknown: yaml: ...` |
| `--modules <dir>` | also check params against the schemas of the modules in `<dir>`. A product file is checked in every environment after merging (a service that is in no environment is checked with what it gets from `defaults` and its own `params`); a release in its embedded product file; a state in each service. An error names the environment, the service, the module and the path of the param |
| exit code | `0` every file is valid, `1` a file is not (or cannot be read), `2` wrong usage (no file, an unknown `--kind`) |

Without `--modules` the params are not looked at, and the `OK` line says
only the kind. With `--modules` it says `params checked`: the params match the
schema the module publishes. A module may check a little more when it runs
(the docker module lists what its schema cannot express in
[errors in params](/modules/docker#errors-in-params)).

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
plugin 2.30.0 or newer, and permission to use docker. The example below uses the public
image `busybox`; the first release pulls it.

Make a directory for the request files and for what the module keeps:

```sh
export DEMO=$HOME/onedeploy-demo
mkdir -p $DEMO/secrets
cd $DEMO
```

The service gets one secret, `api_token`, in version 1. The core will write
each version of a secret once, as the file `<secrets_dir>/<name>/<version>`
(see [secret files](/module-protocol#secret-files)); here you write it
yourself, the same way:

```sh
mkdir -m 0700 $DEMO/secrets/api_token
printf 's3cr3t' > $DEMO/secrets/api_token/1
chmod 0444 $DEMO/secrets/api_token/1
```

### The request

The request names the product, the environment and the service (they make
the compose project `demo_local_web`), the artifact (the image
`busybox:1.37`), the params of the module, two directories (`dir`, the
service's own directory where the module keeps its files, and `secrets_dir`,
the directory of the secret files; both absolute paths), the secrets with
their versions, and the time the call may take.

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
      "retries": 1,
      "start_period": "5s"
    },
    "drain": { "command": "touch /tmp/drain", "wait": "5s" },
    "rollout": { "settle": "2s" },
    "extra": {
      "init": true,
      "command": ["sh", "-c", "echo \"\$GREETING from \$HOSTNAME\" > /tmp/index.html && exec httpd -f -p 8080 -h /tmp"]
    }
  },
  "dir": "$DEMO/service",
  "secrets_dir": "$DEMO/secrets",
  "secrets": { "api_token": 1 },
  "timeout_ms": 400000
}
EOF
```

`busybox` is not a service, so the example gives it a command (through
`extra`, which is merged into the compose service as it is) and a
healthcheck of its own. A real image has both; then `params` is only `port`,
`replicas` and what else you need to set. The healthcheck of the example
fails as soon as `/tmp/drain` exists: that is the
[drain convention](/modules/docker#drain-and-health). With `interval: 2s` and
`retries: 1` a drained container is `unhealthy` within about 2 seconds, so a
`drain.wait` of 5 seconds is enough; the rule is explained there. Every field of the
request is described in [the module protocol](/module-protocol#the-request).
`timeout_ms` is above what `check` answers as `release_timeout_ms` for these
params (332000: twice `rollout.timeout`, `settle`, twice `drain.wait` and
`stop_grace`, and a minute), so that a version that never becomes healthy
ends in a clean roll back and not in a cancelled call. The container sees the
secret in `/run/secrets/api_token`, and its path in `API_TOKEN_FILE`.

### Look at the module and at the service

```sh
M=$ONEDEPLOY_MODULES/onedeploy-docker   # or /usr/lib/onedeploy/modules/onedeploy-docker
$M describe                    # name, version, protocol and the JSON Schema of the params
$M status < release-1.json
```

```json
{"present":false,"in_progress":false,"wanted":2,"serving":0,"converged":false,"instances":[],"error":null}
```

Nothing runs yet; the request wants 2 instances. (`check` asks the registry whether the image exists;
`prepare` pulls it ahead of the release. Both are described in
[the module protocol](/module-protocol#check).)

### Release

```sh
$M release < release-1.json 2> release-1.log
```

```json
{"changed":true,"config_hash":"6c3f63277326e5c3","error":null}
```

`changed: true` means the module did something. `release-1.log` is the log of
the call; it contains lines like these:

```text
compose up demo_local_web with 2 containers of compose.6c3f63277326.yaml
 Container demo_local_web-app-1 Started
 Container demo_local_web-app-2 Started
wait until demo_local_web-app-1, demo_local_web-app-2 are healthy
```

A second call with the same request changes nothing and answers
`{"changed":false,"config_hash":"6c3f63277326e5c3","error":null}`: every
command is idempotent.

```sh
$M status < release-1.json
```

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
      "id": "f674599b51e0...",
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

(The module prints the answer on one line; it is wrapped here, and the
second instance is shortened.) `version` and `config_hash` are those of the
release that completed last; `converged` says that what runs is exactly the
request: its version and config, with all its instances serving. Ids and times differ on your machine; the
hashes depend only on the request, but yours may differ from these if you
change it.

What the module wrote into the service directory:

```console
$ ls $DEMO/service
app.8344f1dd5d2a.env  compose.6c3f63277326.yaml  state.json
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
from `busybox:1.37` to `busybox:latest`; both are public images, and the
example assumes you have both locally (`docker pull busybox:latest`):

```sh
sed 's/"version": "1.37"/"version": "latest"/' release-1.json > release-2.json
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
demo_local_web-app-1 1.37 Up 4 seconds (healthy)
demo_local_web-app-2 1.37 Up 4 seconds (healthy)

demo_local_web-app-3 latest Up Less than a second (health: starting)
demo_local_web-app-4 latest Up Less than a second (health: starting)
demo_local_web-app-1 1.37 Up 4 seconds (healthy)
demo_local_web-app-2 1.37 Up 4 seconds (healthy)

demo_local_web-app-3 latest Up 1 second (healthy)
demo_local_web-app-4 latest Up 1 second (healthy)
demo_local_web-app-1 1.37 Up 5 seconds (healthy)
demo_local_web-app-2 1.37 Up 5 seconds (healthy)
  ... a few seconds later: the old ones are drained ...
demo_local_web-app-3 latest Up 6 seconds (healthy)
demo_local_web-app-4 latest Up 6 seconds (healthy)
demo_local_web-app-1 1.37 Up 10 seconds (unhealthy)
demo_local_web-app-2 1.37 Up 10 seconds (unhealthy)
  ... and then stopped and removed ...
demo_local_web-app-3 latest Up 12 seconds (healthy)
demo_local_web-app-4 latest Up 12 seconds (healthy)
```

The new containers start next to the old ones; the old ones are touched only
when all the new ones are healthy. The log of the call (`release-2.log`) says
the same in words:

```text
compose up demo_local_web with 4 containers of compose.40b8e1d9a937.yaml
wait until demo_local_web-app-3, demo_local_web-app-4 are healthy
settle 2s
drain demo_local_web-app-2
drain demo_local_web-app-1
wait 5s for the drain
stop demo_local_web-app-2
stop demo_local_web-app-1
remove demo_local_web-app-2
remove demo_local_web-app-1
delete compose.6c3f63277326.yaml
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
