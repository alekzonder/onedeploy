---
title: Secrets
description: How services get secrets from OpenBao - the paths, the versions a plan takes, what the master's and the agent's tokens may do, where the files land on a host and when they are removed.
---

A service names the secrets it needs in the [product file](/product-file)
(`secrets: [db_password]`); the [state](/state) of an environment names
them with their versions (`secrets: { db_password: 3 }`). The values live in
[OpenBao](https://openbao.org) (or Vault), in a KV version 2 engine, and
never pass through the master:

- the **master** checks, when it builds a plan, that every version exists,
  reading only the metadata of a secret;
- the **agent** reads the value of exactly the version its task names and
  writes it to a file on the host, before the module's `prepare` and
  `release`; the module mounts that file into the service.

Without a `secrets` section in the master's configuration a service with
secrets cannot be planned (`service web: secrets need a secrets provider,
none is configured`).

## Configuration

On the master, in [server.yaml](/server#keys):

```yaml
secrets:
  provider: openbao
  interval: 60s
  params:
    addr: https://openbao.example.org:8200
    token_file: /etc/onedeploy/openbao.token   # metadata only
    mount: kv                                  # the KV version 2 engine
    path: "onedeploy/{product}/{environment}/{service}/{name}"
```

On every agent that runs services with secrets, in [agent.yaml](/agent#configuration):

```yaml
secrets:
  provider: openbao
  params:
    addr: https://openbao.example.org:8200
    token_file: /etc/onedeploy/openbao-agent.token
    mount: kv
```

`ca_file` (both) names a PEM CA for OpenBao's certificate. The token files
hold one line, should be `0600` (a file others can read is a warning of
`server validate`, `agent validate` and of the start), and are read when the
program starts; after OpenBao refuses a token (403) the file is read again,
so a rotated token is picked up without a restart.

Give `addr` as `https://`: over `http://` the token, and on an agent the
values, travel in clear, and an `http://` address of another host than this
one is a warning of the start and of `validate` (`secrets.params.addr
http://...: ... sent without TLS to <host>; use https://`). OpenBao is
reached through the environment's proxy settings (`HTTPS_PROXY`,
`HTTP_PROXY`, `NO_PROXY`) like any HTTP client of the process; a redirect
of OpenBao is never followed.

## Paths

The path of a secret in OpenBao is built from the template `path` of the
master's configuration: `{product}`, `{environment}`, `{service}` and
`{name}` are replaced by the names. The template must contain `{name}`. With
the default, `db_password` of the service `web` of `crafter/production` is
at:

```text
onedeploy/crafter/production/web/db_password
```

The master sends this path with every `prepare` and `release` task, so the
agents need no template.

The value is the field `value` of the entry; for a binary value, store it
base64-encoded in the field `b64` instead. The file gets the bytes, without
a line break added:

```sh
bao kv put -mount=kv onedeploy/crafter/production/web/db_password value='s3cr3t'
bao kv put -mount=kv onedeploy/crafter/production/web/tls_key b64="$(base64 -w0 key.der)"
```

An entry with neither field fails the task: `secret tls_key: ... the entry
has neither a "value" nor a "b64" field`.

## Versions

Every `bao kv put` makes a new version. Which version a plan takes:

| Source of the plan | Versions |
|---|---|
| the latest release, `--release N` | the latest of every secret (a release names no versions) |
| `-f state.yaml` | those the file names; a secret listed without a version, or with `0`, takes the latest |
| `--revision N`, `rollback`, `retry` | those the revision, or the failed plan, names |
| any of these with `--latest-secrets` | the latest of every secret |

The latest version is the newest one that is neither deleted nor destroyed.
The plan's target records the versions it took, and so does the revision a
deployment writes: a rollback gets back the secrets it was released with.
A new version of a secret makes the service an `update` with the changed
field `secrets` (`changed: secrets` in `onedeploy plan`).

Automation picks up a rotation by itself: every `secrets.interval` (`60s`
by default) the master asks OpenBao for the latest version of every secret
of each environment without hold: those its desired revision names, and
those of the target of automation's newest plan of the environment while
that plan is ready or failed (the target automation works on). It
remembers what it saw, and reconciles an environment when what it sees
**changed since it last looked**:

- a secret has another latest version: usually a newer one, but a version
  destroyed or deleted in OpenBao moves the latest back, and that is a
  change too;
- a secret that was missing exists now: a release that named a secret
  nobody had written yet failed its plan; once the secret is written, the
  plan is built again and, on `deploy: auto`, applied;
- OpenBao answers again after the check found it not answering, and the
  environment's last plan of automation failed its checks: the plan is
  built again;
- the newest plan of automation failed its `secrets` check and every
  secret it names exists now (OpenBao did not answer while that plan was
  built, between two looks): the plan is built again, once for that
  target.

The first look at an environment, after the master starts or after hold,
compares with the versions the documents name (the plan's target, else
the desired revision). A version that is seen and stays unapplied, such as
one whose plan waits for `onedeploy apply` on `approve`, makes one pass,
not a pass at every look. The pass that follows builds the plan with the
latest versions, by the [usual rules](/automation#what-starts-a-pass):
applied on `deploy: auto`, waiting for `onedeploy apply` on `approve`; a
plan built again for a target whose plan failed before is not notified
again, and a target whose deployment failed is never tried again.

The check itself sends no notification; every environment it reconciles
is an info line in the master's log (`secrets check: automation looks at
the environment again` with the reason). When OpenBao does not answer, the
check stops until the next interval, triggers nothing, keeps what it saw
last and is a warning in the master's log, once per distinct error, and
an info line when OpenBao answers again. A secret of the desired revision
that no longer exists is a warning once for its environment (`secrets
check: crafter/testing: secret db_password of service dev no longer exists
in the secrets provider`) and an info line when it is back; a secret the
desired revision no longer names is forgotten, so that it is a warning
again if it is named again and still missing. A secret that goes missing
triggers nothing (the services keep the files of the version they run,
and a plan would only fail its `secrets` check), and the check goes on
with the other secrets and environments.

While OpenBao does not answer, a plan keeps, for a secret whose latest
version it cannot read, the version the desired revision has. When the
target then looks like the desired revision, automation does nothing at
all there (no failed plan, no notification, no plan superseded, no
outcome written: a plan of a rotation that waits for `apply` stays ready)
until OpenBao answers again; see [what automation does not
do](/automation#what-automation-does-not-do).

The `secrets` check of a plan fails when a version is not there:

```text
service web: secret db_password does not exist
service web: secret db_password version 9 does not exist
service web: secret db_password version 3 is deleted or destroyed
service web: secret db_password cannot read: GET https://openbao.example.org:8200/v1/kv/metadata/onedeploy/crafter/production/web/db_password: 403 Forbidden: permission denied
```

Every call to OpenBao has a deadline of 10 seconds, so an OpenBao that hangs
fails the check instead of hanging the plan. The agents are not asked about a
service whose secrets failed the check.

## The master's token

The master reads the metadata of secrets only, `GET
/v1/<mount>/metadata/<path>`; no code of the master asks for a value. Give
its token a policy that allows exactly that:

```hcl
# onedeploy-master: which versions exist, never a value
path "kv/metadata/onedeploy/*" {
  capabilities = ["read"]
}
```

## The agent's token

The agent reads values, `GET /v1/<mount>/data/<path>?version=<n>`, and only
of the versions its tasks name. Give each host a token of the environments
it serves:

```hcl
# onedeploy-agent of the hosts of crafter/production
path "kv/data/onedeploy/crafter/production/*" {
  capabilities = ["read"]
}
```

The agent checks every reference the master sends: a name that breaks the
rule `^[a-z][a-z0-9_]*$`, a version below 1, or a version other than the one
of the task's spec is refused. A task whose spec has secrets but that
carries no reference for one fails with `secret db_password: the master
sent no reference for it`; an agent without a provider fails a task that
needs a file it does not have with `secret db_password: this agent has no
secrets provider`.

## On the host

The agent writes every version once, as the file

```text
<paths.state>/services/<product>/<environment>/<service>.secrets/<name>/<version>
```

for example
`/var/lib/onedeploy-agent/services/crafter/production/web.secrets/db_password/3`.
The directories are `0700`, so only the agent's user reaches them; the file
is `0444`, so that a process in a container that does not run as root can
read it when it is mounted (for the docker module: `/run/secrets/<name>`).
The file is written to a temporary file, synced to disk, renamed, and the
directory is synced too, so that a power loss cannot leave an empty file
behind; it is never rewritten: a file that is there is not read from
OpenBao again. This directory is the
module's `secrets_dir` (see [secret files](/module-protocol#secret-files));
every module call about the service gets it with the versions, and only
`prepare` and `release` read from OpenBao.

The agent's record of the service, `<service>.json`, keeps the versions of
the release that completed last and of the one before it
(`previous_secrets`). After a release succeeds, the agent removes every
version file that neither of these names; nothing is removed before a
release succeeds, so the version that runs keeps its file when a release
fails. Removing the service removes the whole `<service>.secrets`
directory.

## Values are never shown

A secret's value never appears in a log line, an error, a task's result,
the agent's journal, the master's database, a plan or a state. Errors name
the secret, its path and its version, never the content of the entry; the
tokens never appear either, and the agent does not follow a redirect of
OpenBao, so its token is not sent anywhere else.
