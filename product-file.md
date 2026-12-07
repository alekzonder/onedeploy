---
title: The product file
description: .onedeploy.yaml, the file a product keeps in its repository - every key, its rules and how environments are merged.
---

A product describes itself in `.onedeploy.yaml` in the root of its
repository: which services it has, which image each runs, which module
deploys each, with which params, and in which environments each service
exists. The builder publishes the file as an ordinary image that holds it
as `/.onedeploy.yaml` (the description image); the master reads it there
and puts its parsed content into the [release
document](/release-document#what-the-master-reads-in-the-registry); from
there it reaches the [state](/state) of an environment.

Check a file with `onedeploy validate .onedeploy.yaml`; add
`--modules <dir>` to check the params of every service against the schema of
its module as well (see [Getting started](/getting-started#validate-the-documents)).

## A complete example

This is `examples/onedeploy.yaml` of the repository:

```yaml
product: crafter

defaults:                 # for every service, unless it sets its own
  module: docker
  params:
    port: 3000
    networks: [crafter]

services:
  dev:
    module: docker        # defaults to the one from defaults
    artifact: { ref: registry.example.internal/crafter/dev }   # no version: follows the newest one in the registry
    params:               # common to all environments
      port: 3000
    secrets: [db_password]
    environments:
      testing:
        where: { role: web }          # optional: only agents with these labels
        params:
          replicas: 1
          env: { BASE_URL: "https://test.crafter.example" }
          volumes: ["/srv/crafter/data/dev:/data:ro"]
          labels:
            crafter.route.hosts: "test.crafter.example"
            crafter.route.path: /dev
      production:
        params:
          replicas: 2
          env: { BASE_URL: "https://crafter.example" }

  dev-static:
    artifact: { ref: registry.example.internal/crafter/dev }   # the same image as dev
    keep_versions: 2      # runs the current version and the two before it side by side
    params:
      port: 8080
    environments:
      testing: {}
      production: { keep_versions: 3 }   # replaces the service's keep_versions

  probe:
    artifact: { ref: registry.example.internal/crafter/probe }
    environments:
      testing: {}                     # present in testing, absent in production

  redis:
    artifact: { ref: redis, version: "7.4" }   # a third-party image: the version is set here and never follows the registry
    params:
      rollout: { strategy: recreate }          # a single copy: roll out with a stop
    environments:
      testing: {}
```

## Keys

### Top level

| Key | Type | Required | Meaning |
|---|---|---|---|
| `product` | string | yes | The name of the product. See [names](#names). |
| `defaults` | mapping | no | What every service gets unless it sets its own: `module` and `params`. |
| `services` | mapping name to [service](#services) | yes | At least one service. |

### defaults

| Key | Type | Meaning |
|---|---|---|
| `module` | string | The module of every service that has no `module` of its own. |
| `params` | mapping | The base of the params of every service, see [merging](#how-environments-are-merged). |

### Services

The key is the name of the service (see [names](#names)).

| Key | Type | Meaning |
|---|---|---|
| `module` | string | The module that deploys the service, for example `docker`. Required unless `defaults.module` is set. |
| `artifact` | mapping `ref`, `version` | The image the service runs. `ref` is required: where the image is, for the docker module the image name without a tag. Without `version` the service [follows the image](#followed-images): its version comes from the release. With `version` (a quoted string) the version is fixed here, for example for a third-party image. Required for a service that is in an environment. |
| `keep_versions` | integer, 0 to 20 | How many earlier versions of the service run beside its current one, each in its own containers (a *slot*): `2` runs the current version and the two before it. Absent or `0`: only the current version, as for any service. Which earlier versions run is not written here: the master keeps them in the [state](/state#kept). |
| `params` | mapping | Params of the module, common to all environments. Their content is the business of the module, see [docker](/modules/docker). |
| `secrets` | list of strings | The names of the secrets the service needs. See [names](#names). |
| `where` | mapping string to string | Labels a host must have to run the service: the master places the service on the agents whose `labels` contain every entry (see [what an agent serves](/agent#what-an-agent-serves)). The values are strings. |
| `environments` | mapping name to [environment](#environments) | The environments the service is in. A service that is in none is deployed nowhere. |

### Environments

The key is the name of the environment (see [names](#names)). A service is
in an environment only if the environment is listed, even if it is empty
(`testing: {}`).

| Key | Type | Meaning |
|---|---|---|
| `enabled` | boolean | `false` takes the service out of this environment although it is listed, for example for a time. The default is `true`. |
| `params` | mapping | Params that are merged over those of the service. |
| `secrets` | list of strings | **Replaces** the `secrets` of the service, also when it is an empty list. |
| `where` | mapping string to string | **Replaces** the `where` of the service, also when it is empty. |
| `keep_versions` | integer, 0 to 20 | **Replaces** the `keep_versions` of the service, also when it is `0`. |

## How environments are merged

For one environment, the params of a service are the `defaults.params`, then
the `params` of the service on top, then the `params` of the environment on
top of that. Mappings are merged key by key, to any depth; any other value
(a string, a number, a boolean, a list) is replaced as a whole. The inputs
are not changed.

For the example above, in `testing` the service `dev` gets:

```yaml
module: docker
artifact: { ref: registry.example.internal/crafter/dev }
params:
  port: 3000
  networks: [crafter]          # from defaults
  replicas: 1                  # from the environment
  env: { BASE_URL: "https://test.crafter.example" }
  volumes: ["/srv/crafter/data/dev:/data:ro"]
  labels:
    crafter.route.hosts: "test.crafter.example"
    crafter.route.path: /dev
secrets: [db_password]
where: { role: web }
```

and in `production`:

```yaml
module: docker
artifact: { ref: registry.example.internal/crafter/dev }
params:
  port: 3000
  networks: [crafter]
  replicas: 2
  env: { BASE_URL: "https://crafter.example" }
secrets: [db_password]         # `where` is not set at all
```

`probe` and `redis` exist only in `testing`. `dev`, `dev-static` and `probe`
follow their images; `redis` runs `7.4` of `redis` wherever it is.

A list does not merge. If `defaults.params.networks` is `[crafter]` and an
environment sets `networks: [edge]`, the result is `[edge]`, not both.

The same rule applies to the secrets, `where` and `keep_versions` of an
environment: what the environment sets replaces what the service sets, it is
not added to it. The secrets of a resolved service are sorted. In the
example `dev-static` keeps 2 earlier versions in `testing` and 3 in
`production`; an environment that sets `keep_versions: 0` runs only the
current version of the service.

## Versions side by side

A service with `keep_versions: N` runs its current version and up to `N`
earlier ones at the same time: the first case is the static files of a web
application, where a page opened before a release still asks for the files
of its own version. The service is an ordinary one (in the example,
`dev-static` is the image of `dev` with another command); only the key
differs. The whole story, in the order it happens:

1. You write `keep_versions` in the product file (here, or per environment).
2. The master turns it into the [state](/state#keep_versions) and, when it
   makes a plan, computes [`kept`](/state#kept): the versions that ran just
   before and are still wanted. You do not write the list.
3. Each version runs on a host in its own containers, a *slot* shown as
   `service@slot` (`dev-static@14`); the module sees a slot as a service with
   another name. See [docker](/modules/docker) for the project and the
   files of a slot.
4. A release of the new version creates its slot on every agent of the
   environment before anything else is updated, and does not touch the
   slots of the kept versions. A slot of a version that leaves `kept` is
   removed. What a plan shows, the order of the deployment, a version that
   is gone from the registry and what this does not do:
   [versions side by side](/plan-and-apply#versions-side-by-side).

The module must run several versions of a service (the docker module does);
a master, agents and modules of 0.3.0 or newer are needed. With the docker
module such a service cannot publish ports of the host: its versions would
need the same port ([published ports](/modules/docker#published-ports)).

## Followed images

A service whose `artifact` has no `version` follows its image: which
version it runs is not written in the product file but taken from the
[release](/release-document#artifacts), which holds one artifact per
followed image, keyed by its `ref`. The product follows the `ref` of every
such service that is in an environment (enabled in at least one); several
services may follow the same image, and they then run the same version. In
the example the product follows `registry.example.internal/crafter/dev`
(`dev` and `dev-static` both run it) and
`registry.example.internal/crafter/probe`; `redis` is not followed, its
version is fixed.

A service that is in no environment (or only with `enabled: false`) needs
no `artifact` and is not followed.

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
(`params.env.PORT`, `params.volumes[2]`); the error of a service in the
product file does not repeat the service name.

The same rules apply when onedeploy writes a state back to YAML: a number is
written as it came (`0.50`), and a string that would read as a number, a
boolean or `null` is quoted (`"0.50"`), so a state that is exported and read
again is the same state with the same content hash.

## Rules and errors

Reading the file fails, and the error says why, when:

| Rule | Error (the beginning) |
|---|---|
| The file is empty | `.onedeploy.yaml is empty` |
| A key is unknown, at any level | `.onedeploy.yaml: line 5: unknown key "colour"` |
| A key appears twice in a mapping | `mapping key "params" already defined at line 5` |
| `artifact` has a key other than `ref` and `version` | `line 5: artifact: unknown key "digest"` |
| `artifact.version` is not a quoted string | `line 5: artifact version must be a quoted string, got "7.4"` |
| `artifact.version` is given but empty | `line 5: artifact.version must not be empty` |
| A service enabled in an environment has no `artifact` | `service "web": artifact is required: the service is in an environment` |
| `artifact` lacks `ref` | `service "web": artifact needs ref` |
| `build` is set (there is no such key: a service names its image in `artifact`) | `.onedeploy.yaml: line 9: unknown key "build"` |
| A service has no module | `service "web": module is not set and there is no defaults.module` |
| A module name breaks the [name rules](#names) | `service "web": module name "x/../tool": must match ^[a-z0-9][a-z0-9-]*$ and be at most 40 characters` (in `defaults`: `defaults: module name ...`) |
| `artifact.ref` or `artifact.version` has whitespace or a control character, or begins with `-` | `service "web": artifact.ref "--help" must not begin with "-"` |
| `keep_versions` is below 0 or above 20 | `service "web": keep_versions must be between 0 and 20, got 21` (of an environment: `service "web": environment "testing": keep_versions must be between 0 and 20, got -1`) |
| `keep_versions` is not an integer | `line 6: wrong kind of value: an integer is expected` |
| There are no services | `no services` |
| A name breaks the [name rules](#names) | `product name "Shop": must match ^[a-z0-9][a-z0-9-]*$ and be at most 40 characters` |
| A secret name breaks the rules | `service "web": secret name "Db_Pass": must match ^[a-z][a-z0-9_]*$` |
| `.inf` or `.nan` appears anywhere in params | `line 14: params.timeout: .inf and .nan are not allowed` |
| A scalar in params would be changed by YAML (`0x10`, `True`, ...) | `line 14: params.env.PORT: write "0x10" in quotes (only plain decimal numbers are delivered as written)`, see [how values in params are read](#how-values-in-params-are-read) |
| The file holds more than one YAML document | `.onedeploy.yaml holds more than one YAML document` |

Every error starts with `.onedeploy.yaml:` (the empty-file error is `.onedeploy.yaml is empty`) and an error of the service (other than in params) names the
service (and the environment when it is the environment's own). The same
checks run when the file is embedded in a [release](/release-document).

### Versions are quoted

`artifact.version` must be a **quoted** string. In YAML, `7.4` is a number
and `7.10` would silently become `7.1`; so an unquoted version is an error
instead of a surprise:

```yaml
artifact: { ref: redis, version: 7.4 }     # error: must be a quoted string
artifact: { ref: redis, version: "7.4" }   # right
```

The same holds for the version of an artifact in a release and in a state.

### Names

| What | Rule |
|---|---|
| product, environment, service | `^[a-z0-9][a-z0-9-]*$`, at most 40 characters: lower case letters, digits and hyphens, not starting with a hyphen. **No underscore**: the compose project of the docker module is `<product>_<environment>_<service>`, and the underscore is its separator. |
| module | The same rule. A module name becomes the file name `onedeploy-<name>` in the modules directory, so a name with `/` or `..`, which could point to another file, is an error. |
| artifact `ref` and `version` | Not empty, no whitespace or control characters, not starting with `-` (a command would read it as a flag). A module may require more: the docker module requires an image name and a tag that docker accepts. |
| secret | `^[a-z][a-z0-9_]*$`: starts with a letter, then letters, digits and underscores. |

`where` and the keys inside `params` are not names in this sense; their
content is not checked by the product file.
