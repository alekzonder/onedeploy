---
title: The state document
description: The complete description of what should run in one environment of one product - keys, rules, deriving it from a release and comparing two states.
---

A state is the full, self-contained description of what should run in one
environment of one product: for every service the module, the exact
artifact, the secrets with their versions, the labels of hosts and the
params. It holds no reference to a release, so it can be read, kept,
compared and applied on its own.

Check a state with `onedeploy validate state.yaml`. The kind is guessed when
the file has the top-level keys `format` and `environment`.

## A complete example

This is `examples/state.yaml`:

```yaml
# The desired state of one environment of one product.
format: 1
product: crafter
environment: testing
revision: 41                  # on export: the revision number; on submit: the revision it was exported from
source: release 118           # release N | manual | rollback to N
services:
  dev:
    module: docker
    artifact:
      ref: registry.example.internal/crafter/dev
      version: "14"
      revision: 9f8e7d6c5b4a39281706f5e4d3c2b1a098765432   # may be omitted on submit
    where: { role: web }
    secrets: { db_password: 3 }                             # name: version in the secret store
    params:
      port: 3000
      networks: [crafter]
      replicas: 1
      env: { BASE_URL: "https://test.crafter.example" }
      volumes: ["/srv/crafter/data/dev:/data:ro"]
      labels:
        crafter.route.hosts: "test.crafter.example"
        crafter.route.path: /dev
  dev-static:
    module: docker
    artifact:
      ref: registry.example.internal/crafter/dev
      version: "14"
      revision: 9f8e7d6c5b4a39281706f5e4d3c2b1a098765432
    keep_versions: 2              # the current version and up to two earlier ones run side by side
    kept:                         # the earlier versions that run, newest first; the master computes it
      - { version: "13", revision: 1a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d }
      - { version: "12" }
    params:
      port: 8080
      networks: [crafter]
  probe:
    module: docker
    artifact:
      ref: registry.example.internal/crafter/probe
      version: "5"
    params:
      port: 3000
      networks: [crafter]
  redis:
    module: docker
    artifact:
      ref: redis
      version: "7.4"
    params:
      port: 3000
      networks: [crafter]
      rollout: { strategy: recreate }
```

## Keys

### Top level

| Key | Type | Required | Meaning |
|---|---|---|---|
| `format` | integer | yes | Only `1` is accepted: `unsupported state format 2`. |
| `product` | string | yes | The product, see the [name rules](/product-file#names). |
| `environment` | string | yes | The environment, following the same rules. |
| `revision` | integer | no | The number of the revision of the state in the store that the document was exported from (`onedeploy state get` writes it). A plan made from the file (`plan -f`) warns when it names an older revision than the desired one, or one the master does not have; it is not part of the target. |
| `source` | string | no | Where the state came from: `release N`, `manual` or `rollback to N`. Free text for people. |
| `services` | mapping name to service | no | May be empty: an environment in which nothing runs. |

### Services

| Key | Type | Required | Meaning |
|---|---|---|---|
| `module` | string | yes | The module that deploys the service, a [name](/product-file#names). |
| `artifact` | mapping | yes | What runs: `ref` and `version` are required. |
| `artifact.ref` | string | yes | Where the artifact is (for docker the image name without a tag). Not empty, no whitespace or control characters, not starting with `-`. |
| `artifact.version` | string, quoted | yes | Its version. An unquoted `14` or `7.4` is an error; the rules of `ref` apply. |
| `artifact.digest` | string | no | Immutable image identity, `sha256:` followed by 64 lower-case hex digits. It counts in the state hash. A digest written in a file cannot prove that the master verified a release. |
| `artifact.revision` | string | no | The commit the artifact was built from. Informational: it does not count when states are compared. |
| `artifact.modified` | boolean | no | `true` when the artifact was built from a working tree with uncommitted changes; left out means not. Informational: it does not count when states are compared, and a module never sees it. Anything but `true` or `false` is an error. |
| `keep_versions` | integer, 0 to 20 | no | How many earlier versions run beside the current one, see [keep_versions](#keep_versions). Absent or `0`: only the current version. |
| `kept` | list | no | The earlier versions that run beside the current one, newest first, see [kept](#kept). Only with `keep_versions`; an empty list is ignored without it. |
| `where` | mapping string to string | no | Labels a host must have. |
| `secrets` | list or mapping | no | The secrets the service needs, see below. |
| `params` | mapping | no | Params of the module, already merged for this environment. |

`secrets` is written either as a list of names (every version is then `0`)
or as a mapping name to version (`null` also means `0`):

```yaml
secrets: [db_password, api_key]            # the same as { db_password: 0, api_key: 0 }
secrets: { db_password: 3, api_key: ~ }    # api_key: 0
```

A name may appear only once: `{db_password: 1, db_password: 2}` is an
error. The version is a non-negative integer, the version of the secret in the
secret store; `0` means "the latest one when the plan is made". (No secrets
provider exists yet, so a plan of a service with secrets fails, see [the
checks](/plan-and-apply#the-checks).)
A state never contains a secret **value**, only names and versions. When
onedeploy writes a state (`State.YAML`) it prints secrets as a mapping and
sorts the keys.

### keep_versions

`keep_versions: N` comes from the [product file](/product-file#services)
(the environment's value when it sets one): the service runs its current
version, `artifact.version`, and up to N earlier ones at the same time. Each
version runs in its own containers, a *slot* of the service, shown as
`service@slot`, for example `dev-static@14`. The slot is named after the
version: the version itself when it is a valid [name](/product-file#names),
otherwise the version lower-cased with every other character replaced by
`-`, leading `-` dropped and cut to 31 characters, followed by `-` and the
first 8 hex characters of the sha256 of the version (`1.2.3` becomes
`1-2-3-c47f5b18`). The hash keeps apart versions that differ only in such
characters, but a version can still get the slot of another one: `1.2` gets
`1-2-77ac319b`, which is a valid name and so also the slot of the version
`1-2-77ac319b`. Two versions of a service that share a slot fail the check
of the state (see [rules and errors](#rules-and-errors)) and the `state`
check of a plan.

A service without `keep_versions` (or with `0`) has no slots: it runs one
version, as always.

### kept

`kept` lists the earlier versions that run beside the current one, newest
first, at most `keep_versions` of them. Each entry is a mapping:

| Key | Type | Required | Meaning |
|---|---|---|---|
| `version` | string, quoted | yes | The version of the artifact (the `ref` is that of `artifact`). The rules of `artifact.version` apply. |
| `digest` | string | no | The digest of this earlier version, with the same format as `artifact.digest`. Each slot has its own identity. |
| `revision` | string | no | The commit it was built from. Informational, like `artifact.revision`. |
| `modified` | boolean | no | Built from a tree with uncommitted changes. Informational, like `artifact.modified`. |

```yaml
    keep_versions: 2
    kept:
      - { version: "13", revision: 1a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d }
      - { version: "12" }
```

`kept` is written by the master: when it makes a plan, it computes the list
from what ran just before, by the rule in [versions side by
side](/plan-and-apply#versions-side-by-side). A person writes it only in a
state file given to a plan (`plan -f`), to drop a kept version or bring one
back, see [versions side by side](/plan-and-apply#versions-side-by-side).
`kept: []` there means "keep none", and so does `kept:` with no value (what
is left when its last entry is deleted); only without the key the master
computes the list.

## How values in params are read

`params` (in `defaults`, a service or an environment, and in a state) are
free-form and go to the module as JSON. A scalar is delivered **exactly as
written, or refused** with an error that asks for quotes; it is never
silently changed. The rules, by what YAML takes the text for:

| You write | What the module gets |
|---|---|
| A plain decimal number: `3`, `-0`, `0.50`, `1.10`, `1e3`, `1147161170000000001` | The same text: `VERSION: 1.10` arrives as `1.10`, `0.50` as `0.50`, `1e3` as `1e3`. A number is never rounded or reformatted, and `3` and `3.0` are different values. |
| Any other number spelling: `0x10`, `0o17`, `010`, `1_000`, `+5`, `.5`, `5.` | An error: `line 14: params.env.PORT: write "0x10" in quotes (only plain decimal numbers are delivered as written)`. Write `"0x10"` to get the text `0x10`. |
| `.inf`, `-.inf`, `.nan` | An error: `.inf and .nan are not allowed` (JSON cannot carry them). |
| `true` or `false` | A boolean. |
| `True`, `TRUE`, `False`, `FALSE` | An error: `write "True" in quotes (only true and false are booleans)`. |
| `yes`, `no`, `on`, `off` | The strings `yes`, `no`, `on`, `off`. |
| `~`, `null` or nothing after the colon | `null`. |
| A date such as `2026-01-01` | The string `2026-01-01`. |
| A quoted string, `"0.50"` | The string `0.50` (in the docker `env` it is written as `0.50`, the same as the number). |
| `!!binary`, or any other tag (`!foo`) | An error naming the tag. |
| A key that is not a string (`1: x`), a key repeated in one mapping, or a merge key (`<<: *base`) | An error; the message names the path. |

Anchors and aliases (`&name`, `*name`) are allowed in params and are
followed. Errors name the line and the path in `params`
(`params.env.PORT`, `params.volumes[2]`).

The same rules apply when onedeploy writes a state back to YAML: a number is
written as it came (`0.50`), and a string that would read as a number, a
boolean or `null` is quoted (`"0.50"`), so a state that is exported and read
again is the same state with the same content hash.

## Rules and errors

| Rule | Error |
|---|---|
| The file is empty | `state is empty` |
| A key is unknown | `state: line 5: unknown key "colour"` |
| `format` is not 1 | `unsupported state format 2` |
| `revision` is not an integer | `state: line 5: wrong kind of value: an integer is expected` |
| A name breaks the [name rules](/product-file#names) | `state: environment name "Testing": must match ...` |
| A service lacks module, artifact ref or version | `state: service "probe" needs module, artifact.ref and artifact.version` |
| `artifact.modified` is not `true` or `false` | `state: line 9: artifact modified must be true or false, got "yes-please"` |
| `artifact` has a key other than `ref`, `version`, `digest`, `revision`, `modified` | `state: line 9: artifact: unknown key "colour"` |
| `artifact.version` is not a quoted string | `state: line 12: artifact version must be a quoted string, got "14"` |
| A secret name breaks the rules | `state: service "dev": secret name "Db": must match ^[a-z][a-z0-9_]*$` |
| `keep_versions` is below 0 or above 20 | `state: service "dev-static": keep_versions must be between 0 and 20, got 21` |
| `kept` lists versions, but there is no `keep_versions` | `state: service "dev-static": kept needs keep_versions` |
| `kept` lists more versions than `keep_versions` | `state: service "dev-static": kept lists 3 versions, keep_versions is 2` |
| A version appears twice in `kept` | `state: service "dev-static": kept version "7" is repeated` |
| A version of `kept` is `artifact.version` | `state: service "dev-static": kept version "8" is the version of the artifact` |
| A version of `kept` is empty, has whitespace or a control character, or begins with `-` | `state: service "dev-static": kept.version must not be empty` |
| Two versions of the service have the same [slot](#keep_versions) | `state: service "dev-static": versions "1.2" and "1-2-77ac319b" share the slot "1-2-77ac319b"` |
| A `kept` version is not a quoted string | `state: line 14: kept version must be a quoted string, got "7"` |
| `modified` of an entry of `kept` is not `true` or `false` | `state: line 14: kept modified must be true or false, got "yes"` |
| An entry of `kept` is not a mapping | `state: line 14: an entry of kept must be a mapping` |
| An entry of `kept` has a key other than `version`, `digest`, `revision`, `modified` | `state: line 14: kept: unknown key "colour"` |
| A secret version is not a non-negative integer | `state: line 15: version of secret "db_password" must be a non-negative integer` |
| `.inf` or `.nan` in params | `state: line 14: params.port: .inf and .nan are not allowed` |
| A scalar in params would be changed by YAML (`0x10`, `True`, ...) | `state: line 14: params.port: write "0x10" in quotes (only plain decimal numbers are delivered as written)` |
| `revision` is negative | `state: revision must not be negative, got -1` |
| The file holds more than one YAML document | `state holds more than one YAML document` |

## Deriving a state from a release

The state of an environment E is derived from a release (`state.Derive`):

1. Take the services of the release's `spec` that are in E and not disabled
   there, and merge their `defaults`, `params`, `secrets` and `where` as
   described in [the product file](/product-file#how-environments-are-merged).
2. A service that follows its image (its `artifact` has no `version`)
   gets its `ref` and the `version`, `revision` and `modified` of the
   artifact of that image in the release's `artifacts`. A service whose
   `artifact` has a `version` gets `ref` and `version`, without a revision.
   The module of a service comes from the product file only.
3. Apply the pins: a pin is a version for one service, and it replaces the
   `version` of the artifact (the `ref` stays) and clears its `revision`,
   because the pinned version was not built from that commit (the `modified`
   mark goes with it). A pin for a
   service that is not in E does nothing.
4. Every secret of the service becomes `name: 0`: the versions are filled in
   when a plan is made.
5. `keep_versions` is that of the merged service; `kept` is left out: the
   master computes it when it makes a plan.
6. `source` is `release N`, where N is the number the release has in the
   store; `revision` is left unset.

Deriving fails, naming the service, when the release has no artifact of the
image the service follows (`service probe: the release has no artifact of
registry.example.internal/crafter/probe`).

The master derives a state this way for every plan from a release
(`onedeploy plan`, see [plan and apply](/plan-and-apply#where-the-target-comes-from)),
and `onedeploy state get <product> <environment> --release N` prints the
result; both take the [pins](/plan-and-apply#pins-and-hold) of the
environment. `state get --release N` says on stderr which pins the state
took and the release's own versions; the document itself keeps `source:
release N`.

For `examples/release.yaml`, environment `production`, with the pin
`dev: "12"`:

```yaml
format: 1
product: crafter
environment: production
source: release 118
services:
  dev:
    module: docker
    artifact:
      ref: registry.example.internal/crafter/dev
      version: "12"
    secrets:
      db_password: 0
    params:
      env:
        BASE_URL: https://crafter.example
      networks:
        - crafter
      port: 3000
      replicas: 2
  dev-static:
    module: docker
    artifact:
      ref: registry.example.internal/crafter/dev
      version: "14"
      revision: 9f8e7d6c5b4a39281706f5e4d3c2b1a098765432
    keep_versions: 3
    params:
      networks:
        - crafter
      port: 8080
```

`probe` and `redis` are not there: they are only in `testing`. The pin is
for `dev` only: `dev-static`, which follows the same image, keeps the
release's version, and `keep_versions` is the `3` of `production`.

## Comparing two states

`state.Diff(from, to)` compares the services of two states. It returns one
change per service, sorted by name, with an action:

| Action | When | One-line summary |
|---|---|---|
| `create` | the service is only in `to` | `+ probe  5` |
| `remove` | the service is only in `from` | `- probe  5` |
| `update` | the service is in both and differs | `~ dev  14 (9f8e7d6) -> 12, params.env, params.replicas` |
| `update` | another version, and other versions in `kept` | `~ dev-static  7 (1a2b3c4) -> 8 (9f8e7d6), kept 7, 6 (was 6, 5)` |
| `none` | the service is in both and is the same | `= dev  14 (9f8e7d6)` |

An `update` lists changed fields in sorted order, including `digest`,
`keep_versions`, `kept` (versions, digests or order), `module`, `version` (the `ref` or the
`version` of the artifact), `secrets` (a name added, removed or with another
version), `where`, and `params.<key>` for every top-level key of `params` that
differs. In the summary, a version is shown with the first seven characters
of its commit when the artifact has one, followed by `modified tree` when
the artifact was built from a tree with uncommitted changes (`16 (a1b2c3d,
modified tree)`), and a changed secret is spelled out (`secrets: db_password
3 -> 4`, `secrets: +api_key`). A changed `keep_versions` is shown as
`keep_versions 1 (was 2)` and a changed `kept` as `kept 7, 6 (was 6, 5)`,
with `none` for an empty list (`kept none (was 7)`). The mark comes only
from the release: a pinned or fixed version, whose commit the plan takes
from what its module reports in the check, shows that commit without the
mark, also when the image was built from a modified tree.

Equality compares the module, artifact `ref`, `version` and `digest`,
`keep_versions`, the versions and digests of `kept` in their order, `where`, secrets with
their versions and params. It does not count: the `revision` and the
`modified` mark of the artifact and of the entries of `kept`, the `revision`
and `source` of the state, the order of keys or of the services, and nothing
else: numbers in params are compared by their text, so `3` and `3.0` are
different.
`State.ContentHash` is the sha256 of the services under the same rule, so two
states with equal content have equal hashes.
