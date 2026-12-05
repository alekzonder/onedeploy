---
title: Getting started
description: Install onedeploy, validate documents, drive the docker module by hand, run a master and an agent and deploy, update and roll back a service, then let automation release from a registry with notifications and a secret; the local demo.
---

This page installs onedeploy and validates the example documents. Then it
goes two ways:

- [by hand](#deploy-a-service-by-hand-with-the-docker-module): you drive the
  `docker` module yourself, the way the agent drives it, without a master or
  an agent;
- [with a master and an agent](#a-master-and-an-agent): the way onedeploy is
  meant to run, here on one machine: push a release, plan, apply, change it
  and roll it back; then [from zero to an automatic
  release](#from-zero-to-an-automatic-release): releases from a registry,
  automation, notifications and a secret.

[The local demo](#the-local-demo) does all of it in a single command, with
a registry of its own.

## Install

The installer installs the latest release:

```sh
curl -fsSL https://raw.githubusercontent.com/alekzonder/onedeploy/main/install.sh | sh
```

onedeploy can also be built from a clone of the repository (Go and `make`
are needed). The tour below uses `examples/`, which is in the clone:

```sh
git clone https://github.com/alekzonder/onedeploy
cd onedeploy
make build          # dist/onedeploy and dist/modules/onedeploy-docker
export ONEDEPLOY_MODULES=$PWD/dist/modules
export PATH=$PWD/dist:$PATH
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
    .onedeploy.yaml: service "web": artifact is required: the service is in an environment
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

## A master and an agent

This part runs a master and one agent on your machine and deploys a service
with them. It needs the same docker as the part by hand, and `onedeploy` and
the modules from [Install](#install). Everything goes into one directory:

```sh
export TOUR=$HOME/onedeploy-tour
mkdir -p $TOUR/master $TOUR/agent
cd $TOUR
```

The product is called `onedeploy-tour`, so its containers are named
`onedeploy-tour_testing_web-app-N` (the docker module names a project
`<product>_<environment>_<service>`).

### Start the master

The master's configuration names the products and environments it knows.
Without TLS (`tls: off`) it should only listen on loopback: the tokens
would cross the network in clear text. The master does not check this, so
the address is up to you:

```sh
cat > master/server.yaml <<'EOF'
listen: 127.0.0.1:8443
tls: off
paths:
  data: data
products:
  onedeploy-tour:
    environments:
      testing: { deploy: approve }
EOF
onedeploy server validate -c master/server.yaml
```

```text
OK master/server.yaml
  product onedeploy-tour: testing
```

Make a token for you and one for the agent. A token is printed once, on
stdout; only its hash is kept:

```sh
onedeploy server token create -c master/server.yaml --kind user --name alice > alice.token
onedeploy server token create -c master/server.yaml --kind agent --name web-1 --serve onedeploy-tour/testing > agent/agent.token
chmod 600 alice.token agent/agent.token
```

Start the master in a second terminal (or in the background, as here):

```sh
onedeploy server -c master/server.yaml 2> master/server.log &
```

```text
time=2026-12-03T10:10:48.605Z level=INFO msg="the master starts" version=dev config=master/server.yaml database=master/data/onedeploy.db listen=127.0.0.1:8443 tls=false products=1 environments=1
time=2026-12-03T10:10:48.610Z level=INFO msg=listening address=127.0.0.1:8443 tls=false
```

The configuration, the tokens and running the master for real are in [the
master](/server).

### Start an agent

The agent of this machine serves `onedeploy-tour/testing`, has the label
`role: web` and uses the modules of your installation:

```sh
cat > agent/agent.yaml <<EOF
name: web-1
master: http://127.0.0.1:8443
token_file: agent.token
serves:
  - { product: onedeploy-tour, environment: testing }
labels: { role: web }
paths:
  modules: ${ONEDEPLOY_MODULES:-/usr/lib/onedeploy/modules}
  state: state
EOF
onedeploy agent validate -c agent/agent.yaml
onedeploy agent -c agent/agent.yaml 2> agent/agent.log &
```

`agent validate` lists what it found, among it `module docker`. See [the
agent](/agent) for everything else.

### Tell the client commands where the master is

The client commands take the master and your token from the flags, the
environment or the file `~/.config/onedeploy/client.yaml`
([connecting to the master](/cli#connecting-to-the-master)). Here the
environment is enough:

```sh
export ONEDEPLOY_SERVER=http://127.0.0.1:8443 ONEDEPLOY_TOKEN=$(cat alice.token)
onedeploy agents
```

```text
NAME   STATUS  LAST SEEN            VERSION  SERVES                  LABELS    MODULES
web-1  online  2026-12-03 10:10:49  dev      onedeploy-tour/testing  role=web  docker dev
```

### Push a release

CI would push a [release](/release-document) for every commit; here you
write one. The service `web` runs the public image `busybox:1.37` as a small
web server in two containers, as in the part by hand:

```sh
cat > release-1.yaml <<'EOF'
format: 1
product: onedeploy-tour
revision: 1111111111111111111111111111111111111111
subject: "say hello"
created: 2026-12-03T10:00:00Z
spec:
  product: onedeploy-tour
  services:
    web:
      module: docker
      artifact: { ref: busybox, version: "1.37" }
      where: { role: web }
      params:
        port: 8080
        replicas: 2
        env: { GREETING: "hello" }
        healthcheck:
          test: ["CMD-SHELL", "wget -qO- http://127.0.0.1:8080/ >/dev/null"]
          interval: 2s
          retries: 1
          start_period: 5s
        rollout: { settle: 2s }
        extra:
          init: true
          command: ["sh", "-c", "echo \"$GREETING from $HOSTNAME\" > /tmp/index.html && exec httpd -f -p 8080 -h /tmp"]
      environments:
        testing: {}
EOF
onedeploy validate --kind release --modules ${ONEDEPLOY_MODULES:-/usr/lib/onedeploy/modules} release-1.yaml
onedeploy release push -f release-1.yaml
```

```text
OK  release-1.yaml  (release, params checked)
release 1 of onedeploy-tour accepted
```

### Plan and apply

The environment deploys on approval (`deploy: approve`): as soon as the
release is accepted, the master's [automation](/automation) builds a plan
for it and keeps it ready for you (`onedeploy plan onedeploy-tour testing`
would build the same plan anew). A moment after the push it is there:

```console
$ onedeploy plans show 1
plan 1  onedeploy-tour/testing  (release 1)  READY
  web-1
    + web  1.37
  checks: state ok, placement ok, artifact ok, secrets ok
apply with: onedeploy apply 1
```

The master asked the agent, and the agent asked the docker module, whether
the image exists and what runs now. Nothing has changed yet. With `deploy:
auto` the master would have applied the plan by itself. Apply the plan;
the command shows it again, asks (or not, with `--yes`) and follows the
deployment:

```console
$ onedeploy apply 1 --yes
...
deployment 1 started
10:10:51  web-1  web  step 1 prepare web on web-1: started
...
10:10:51  web-1  web  step 1 prepare web on web-1: done
10:10:51  web-1  web  step 2 release web on web-1: started
...
10:10:52  web-1  web  wait until onedeploy-tour_testing_web-app-1, onedeploy-tour_testing_web-app-2 are healthy
10:10:54  web-1  web  step 2 release web on web-1: done
10:10:54  deployment 1 applied
deployment 1 applied: onedeploy-tour/testing is at revision 1
$ onedeploy status onedeploy-tour testing
onedeploy-tour/testing  approve  revision 1 (release 1)  SYNCED
  web-1  online
    web  1.37  1.37  2/2
$ for c in $(docker ps --filter name=^onedeploy-tour_ --format '{{.Names}}'); do docker exec $c wget -qO- http://127.0.0.1:8080/; done
hello from 4887e6589894
hello from 480cb1366e22
```

(`...` stands for lines left out: the plan, and the output of docker pulling
the image and starting the containers.) The status is what the agent
reported last; right after an apply it may take a moment to say `SYNCED`.

### Change and roll back

The next release changes the greeting:

```sh
sed -e 's/GREETING: "hello"/GREETING: "hello again"/' \
    -e 's/1111111111111111111111111111111111111111/2222222222222222222222222222222222222222/' \
    -e 's/say hello/say hello again/' release-1.yaml > release-2.yaml
onedeploy release push -f release-2.yaml
onedeploy plans show 2     # the plan automation built for release 2
```

```text
release 2 of onedeploy-tour accepted
plan 2  onedeploy-tour/testing  (release 2, from revision 1)  READY
  web-1
    ~ web  1.37 -> 1.37
      changed: params
  checks: state ok, placement ok, artifact ok, secrets ok
apply with: onedeploy apply 2
```

`onedeploy apply 2 --yes` replaces the containers without downtime: two new
ones start next to the old ones, and the old ones stop only when the new
ones are healthy. The containers then answer `hello again from ...`. To go
back, roll back: the master picks the last revision that worked, plans it,
and applies it as a new revision:

```console
$ onedeploy rollback onedeploy-tour testing --yes
plan 3  onedeploy-tour/testing  (rollback to 1, from revision 2)  READY
  web-1
    ~ web  1.37 -> 1.37
      changed: params
  checks: state ok, placement ok, artifact ok, secrets ok
apply with: onedeploy apply 3
deployment 3 started
...
deployment 3 applied: onedeploy-tour/testing is at revision 3
$ onedeploy history onedeploy-tour testing
revision 3  2026-12-03 10:11:05  rollback to 1  by alice  deployment 3 applied
  ~ web  params.env
revision 2  2026-12-03 10:10:58  release 2  by alice  deployment 2 applied
  ~ web  params.env
revision 1  2026-12-03 10:10:51  release 1  by alice  deployment 1 applied
  + web  1.37
```

More on plans, deployments, failures, rollback, retry and changes made with
a state file is in [plan and apply](/plan-and-apply); on reading the past in
[history](/history).

### Clean up

An empty state removes every service of the environment, through the agent
and the module:

```console
$ printf 'format: 1\nproduct: onedeploy-tour\nenvironment: testing\nservices: {}\n' > empty.yaml
$ onedeploy plan onedeploy-tour testing -f empty.yaml
plan 4  onedeploy-tour/testing  (manual, from revision 3)  READY
  web-1
    - web  1.37
  checks: state ok, placement ok, artifact ok, secrets ok
  warning: the target has no services: every service of onedeploy-tour/testing is removed
apply with: onedeploy apply 4
$ onedeploy apply 4 --yes
...
deployment 4 applied: onedeploy-tour/testing is at revision 4
```

Then stop the agent and the master (`kill %1 %2`, or Ctrl-C in their
terminals): both stop gracefully on SIGTERM and SIGINT. Remove `$TOUR` when
you are done.

## From zero to an automatic release

The tour above plans and applies by hand. This part makes the master do it
by itself: releases come from a docker registry, `testing` deploys on its
own (`deploy: auto`), `production` waits for you (`deploy: approve`, `after:
testing`), the service reads a secret from [OpenBao](/secrets), and every
step is told through [onenotify](/notifications). It starts from nothing:
a directory, a master and an agent of its own (stop those of the tour
first; their ports are the same).

```sh
export AUTO=$HOME/onedeploy-auto
mkdir -p $AUTO/master $AUTO/agent $AUTO/release
cd $AUTO
```

You need a registry and OpenBao. For this machine only, the two containers
below are a registry and OpenBao's dev server, both on loopback; docker
pulls their images. The dev server keeps everything in memory, mounts a KV
version 2 engine at `secret/` and has one root token: these are the
image's dev-mode settings, and the command names the token
(`BAO_DEV_ROOT_TOKEN_ID`) and the listen address inside the container
(`BAO_DEV_LISTEN_ADDRESS`) instead of relying on their defaults. Use your
own registry and OpenBao when you have them. The service is the busybox
web server of the tour, so the first release makes docker pull
`busybox:1.37` too, unless it is already there.

```sh
docker run -d --name tour-registry -p 127.0.0.1:5000:5000 registry:2
docker run -d --name tour-openbao -p 127.0.0.1:8200:8200 \
  -e BAO_DEV_ROOT_TOKEN_ID=tour-root -e BAO_DEV_LISTEN_ADDRESS=0.0.0.0:8200 \
  openbao/openbao server -dev
echo tour-root > openbao.token && chmod 600 openbao.token
```

Write the first version of the secret the service will read, at the path
the master builds (`onedeploy/<product>/<environment>/<service>/<name>`),
for both environments:

```sh
for env in testing production; do
  curl -sf -H "X-Vault-Token: tour-root" -d '{"data":{"value":"s3cr3t-1"}}' \
    http://127.0.0.1:8200/v1/secret/data/onedeploy/onedeploy-tour/$env/web/db_password >/dev/null
done
```

The master gets the release image, the two environments, notifications and
the secrets provider. With [onenotify](https://github.com/alekzonder/onenotify)
installed and configured, notifications reach your channels; without it
leave the `notify` section out (the events are in the master's log either
way). The root token of a dev server serves the master and the agent
alike here; on a real OpenBao each gets a token of its own, the master's
reading metadata only (see [the master's token](/secrets#the-masters-token)).

```sh
cat > master/server.yaml <<'EOF'
listen: 127.0.0.1:8443
tls: off
paths:
  data: data
products:
  onedeploy-tour:
    release:
      ref: 127.0.0.1:5000/onedeploy-tour/release
      interval: 30s
    environments:
      testing: { deploy: auto }
      production: { deploy: approve, after: testing }
notify:
  enabled: true
  command: onenotify
secrets:
  provider: openbao
  interval: 60s
  params:
    addr: http://127.0.0.1:8200
    token_file: ../openbao.token
    mount: secret
EOF
onedeploy server validate -c master/server.yaml
onedeploy server token create -c master/server.yaml --kind user --name alice > alice.token
onedeploy server token create -c master/server.yaml --kind agent --name web-2 \
  --serve onedeploy-tour/testing --serve onedeploy-tour/production > agent/agent.token
chmod 600 alice.token agent/agent.token
onedeploy server -c master/server.yaml 2> master/server.log &
```

```text
OK master/server.yaml
  product onedeploy-tour: production, testing
    release: 127.0.0.1:5000/onedeploy-tour/release:latest every 30s
  secrets: openbao
  secrets path: onedeploy/{product}/{environment}/{service}/{name}
```

The agent serves both environments here (on real hosts each environment
has agents of its own) and reads the values of the secrets:

```sh
cat > agent/agent.yaml <<EOF
name: web-2
master: http://127.0.0.1:8443
token_file: agent.token
serves:
  - { product: onedeploy-tour, environment: testing }
  - { product: onedeploy-tour, environment: production }
labels: { role: web }
paths:
  modules: ${ONEDEPLOY_MODULES:-/usr/lib/onedeploy/modules}
  state: state
secrets:
  provider: openbao
  params:
    addr: http://127.0.0.1:8200
    token_file: ../openbao.token
    mount: secret
EOF
onedeploy agent -c agent/agent.yaml 2> agent/agent.log &
export ONEDEPLOY_SERVER=http://127.0.0.1:8443 ONEDEPLOY_TOKEN=$(cat alice.token)
```

Before any release, automation says what it waits for:

```console
$ onedeploy status onedeploy-tour production
onedeploy-tour/production  approve  no revision yet  EMPTY
  automation: waiting; no release has been verified on testing yet
  web-2  online
    no services
```

A release is published as a tiny image with the file `/release.yaml`. (This
step still shows the release image of earlier versions, which the master
no longer reads; see [what the master reads in the registry](/release-document#what-the-master-reads-in-the-registry)
for what replaced it.)
This one is the release of the tour with `production` beside `testing`,
and `web` reads the secret `db_password`:

```sh
cat > release/release.yaml <<'EOF'
format: 1
product: onedeploy-tour
revision: 1111111111111111111111111111111111111111
subject: "say hello"
created: 2026-12-03T10:00:00Z
spec:
  product: onedeploy-tour
  services:
    web:
      module: docker
      artifact: { ref: busybox, version: "1.37" }
      where: { role: web }
      secrets: [db_password]
      params:
        port: 8080
        replicas: 2
        env: { GREETING: "hello" }
        healthcheck:
          test: ["CMD-SHELL", "wget -qO- http://127.0.0.1:8080/ >/dev/null"]
          interval: 2s
          retries: 1
          start_period: 5s
        rollout: { settle: 2s }
        extra:
          init: true
          command: ["sh", "-c", "echo \"$GREETING from $HOSTNAME\" > /tmp/index.html && exec httpd -f -p 8080 -h /tmp"]
      environments:
        testing: {}
        production: {}
EOF
onedeploy validate --kind release release/release.yaml
printf 'FROM scratch\nCOPY release.yaml /release.yaml\n' > release/Dockerfile
docker build -q -t 127.0.0.1:5000/onedeploy-tour/release:latest release
docker push -q 127.0.0.1:5000/onedeploy-tour/release:latest
onedeploy release check onedeploy-tour      # the master looks now, not in 30s
```

```text
OK  release/release.yaml  (release)
sha256:4fa3693666217394f07af5bbf5cd86dbef046a6deeead479146e86bc9baf4d0c
127.0.0.1:5000/onedeploy-tour/release:latest
asked the master to check 127.0.0.1:5000/onedeploy-tour/release now
```

The master reads the image, accepts the release and, without a command of
yours, plans and applies it on `testing`. The plan took the latest version
of the secret, which the agent wrote to a file the containers get as
`/run/secrets/db_password`. A moment later:

```console
$ onedeploy status onedeploy-tour testing
onedeploy-tour/testing  auto  revision 1 (release 1), verified release 1  SYNCED
  automation: applied: release 1 is applied
  web-2  online
    web  1.37  1.37  2/2
$ onedeploy state get onedeploy-tour testing | grep -A1 secrets:
    secrets:
      db_password: 1
$ onedeploy plans onedeploy-tour production
ID  CREATED              PRODUCT         ENVIRONMENT  SOURCE     STATUS  BY
2   2026-12-03 17:22:05  onedeploy-tour  production   release 1  ready   automation
```

`production` got a plan of release 1 only because release 1 worked on
`testing`, and it waits for you. Meanwhile onenotify was handed `AGENT
ONLINE web-2`, `PLAN onedeploy-tour/testing` (ending `applying now`),
`APPLIED onedeploy-tour/testing` and `PLAN onedeploy-tour/production`,
whose last line is `apply: onedeploy apply 2`. Apply the plan of
`production`; a plan of automation applied by hand does not put the
environment on hold:

```console
$ onedeploy apply 2 --yes
plan 2  onedeploy-tour/production  (release 1)  READY
  web-2
    + web  1.37
  checks: state ok, placement ok, artifact ok, secrets ok
apply with: onedeploy apply 2
deployment 2 started
...
deployment 2 applied: onedeploy-tour/production is at revision 1
$ onedeploy status onedeploy-tour production
onedeploy-tour/production  approve  revision 1 (release 1), verified release 1  SYNCED
  automation: applied: release 1 is applied
  web-2  online
    web  1.37  1.37  2/2
```

A new version of the secret is a new target too: within `secrets.interval`
(60 seconds here) the master sees it and `testing` is deployed again by
itself, with `secrets: db_password 1 -> 2` in the notification; the secret
of `production` has a path of its own and keeps its version:

```sh
curl -sf -H "X-Vault-Token: tour-root" -d '{"data":{"value":"s3cr3t-2"}}' \
  http://127.0.0.1:8200/v1/secret/data/onedeploy/onedeploy-tour/testing/web/db_password >/dev/null
```

```console
$ onedeploy state get onedeploy-tour testing | grep -A1 secrets:
    secrets:
      db_password: 2
$ onedeploy state get onedeploy-tour production | grep -A1 secrets:
    secrets:
      db_password: 1
$ onedeploy deployments onedeploy-tour testing
ID  ENVIRONMENT             PLAN  STATUS   STAGE    REVISION  BY          STARTED              FINISHED
3   onedeploy-tour/testing  3     applied  release  2         automation  2026-12-03 17:22:58  2026-12-03 17:23:04
1   onedeploy-tour/testing  1     applied  release  1         automation  2026-12-03 17:22:01  2026-12-03 17:22:04
```

The notification of that deployment, as onenotify gets it (`APPLIED
onedeploy-tour/testing`):

```text
web: 1.37
  secrets: db_password 1 -> 2
source: release 1 (1111111 say hello)
revision: 2
took: 6s
by: automation
```

From here on, every image pushed as `latest` is a release: testing takes it,
production waits for an apply. `onedeploy hold` stops automation on an
environment and `onedeploy resume` gives it back; `onedeploy pin` keeps a
service at a version: see [automation](/automation).

To clean up, apply an empty state to both environments as at the end of
the tour (`deploy: auto` does not undo it: automation acts on a new release
or secret version only, and an apply with `-f` puts the environment on
hold), stop the agent and the master (`kill %1 %2`), then `docker rm -f
tour-registry tour-openbao`, `docker image rm
127.0.0.1:5000/onedeploy-tour/release:latest` and remove `$AUTO`.

## The local demo

`make demo` in a clone of the repository runs all of the above in one go,
with a check after every step, against the docker of your machine, in a
few minutes:

```sh
make demo
```

It builds onedeploy, the docker module, the test registry and the OpenBao
stand-in; starts the registry and the secrets provider (OpenBao's dev
server when the image `openbao/openbao` is present, else the stand-in; it
says which); builds three versions of a small busybox web service and
pushes them; writes a random secret for each environment (never shown);
starts a master with automation, notifications to a recording fake
onenotify and the secrets provider, and two agents, `demo-testing` and
`demo-production`, each with its own state directory. Then:

1. the status before any release: `automation: waiting; ...` says why
   nothing happens;
2. release 1 and release 2, each published as a release image and taken by
   the master's watcher: testing is planned and applied by automation alone,
   production gets a ready plan that the demo applies; both serve the
   version, with the secret's file in the container (compared by sha256);
3. a new version of the secret of testing: the secrets tick deploys it by
   itself; the agent keeps the files of this and the previous release;
4. a pin of production to version 1 (the plan says so), then unpin: the
   plan of the pin is superseded;
5. hold on production: release 3 reaches testing only, and the file of the
   oldest version of the secret is gone; `resume --yes`, and the plan of
   release 3 appears and is applied;
6. a release whose document is invalid: refused by the master and not
   stored, nothing planned; a release whose image does not exist: the plan fails
   its checks, notified once, both environments keep serving;
7. a rollback of testing: the previous version serves, testing is on hold
   and `status` says why;
8. `history`, `deployments` and `status` of both environments, the titles of
   every notification, and a search of every log, the notifications, the
   database and its own output for the values of the secret.

After each stage it prints the titles of the notifications sent and checks
that the expected ones arrived. It fails with `local-demo: FAILED: <what>`
when a step does not give what it should, and it cleans up after itself,
also when it fails or is interrupted.

What it needs: Docker with the `docker compose` plugin (as above), Go,
`curl`, and either a statically linked `busybox` in `PATH` (Debian and
Ubuntu: `busybox-static`) or the image `busybox:1.37` already present. No
image has to be present and nothing is pulled from outside: the service is
built on `busybox:1.37` when that image is there, else on a base image
`onedeploy-demo-base:local` that the demo builds `FROM scratch` from the
host's busybox. It says which base it uses, and stops before it creates
anything when it has neither.

What it touches: every docker object it makes is named `onedeploy-demo*`
(the containers `onedeploy-demo_testing_web-app-N` and
`onedeploy-demo_production_web-app-N` with their networks, the images
`127.0.0.1:<port>/onedeploy-demo/app:<n>` and
`127.0.0.1:<port>/onedeploy-demo/release:r<n>` and `:latest`, the base image
`onedeploy-demo-base:local` when it built one, and the container
`onedeploy-demo-openbao` when it runs OpenBao), and it removes only objects
named that way, by their exact names, never with `docker ... prune`;
`busybox:1.37` and `openbao/openbao` are never removed. It removes what an
earlier interrupted run left behind the same way, including the container
and the volume `onedeploy-demo-registry` of earlier versions of the demo.
Everything else, the registry's content included, lives in a temporary
directory that is deleted at the end, and the master, the agents, the
registry and the stand-in it started are stopped. See [the local
demo](/development#the-local-demo) for the rules the script keeps.
