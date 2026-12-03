---
title: The product file
description: .onedeploy.yaml, the file a product keeps in its repository - every key, its rules and how environments are merged.
---

A product describes itself in `.onedeploy.yaml` in the root of its
repository: which services it has, which module deploys each, with which
params, and in which environments each service exists. onebuilder reads the
file when it builds a commit and puts its parsed content into the
[release document](/release-document); from there it reaches the
[state](/state) of an environment.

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
    build: dev            # the onebuilder build whose artifact is run; defaults to the service name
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

  probe:
    environments:
      testing: {}                     # present in testing, absent in production

  redis:
    artifact: { ref: redis, version: "7.4" }   # a third-party image: the version is set here, there is no build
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
| `build` | string | The name of the onebuilder build whose artifact the service runs. Defaults to the name of the service. Cannot be used together with `artifact`. |
| `artifact` | mapping `ref`, `version` | A third-party artifact whose version is written here and which no build produces. Both keys are required, and `version` must be a quoted string. Cannot be used together with `build`. |
| `params` | mapping | Params of the module, common to all environments. Their content is the business of the module, see [docker](/modules/docker). |
| `secrets` | list of strings | The names of the secrets the service needs. See [names](#names). |
| `where` | mapping string to string | Labels a host must have to run the service. Stage 1 only reads, validates and carries `where` into the state; choosing agents by it belongs to the master (stage 2). The values are strings. |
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

## How environments are merged

For one environment, the params of a service are the `defaults.params`, then
the `params` of the service on top, then the `params` of the environment on
top of that. Mappings are merged key by key, to any depth; any other value
(a string, a number, a boolean, a list) is replaced as a whole. The inputs
are not changed.

For the example above, in `testing` the service `dev` gets:

```yaml
module: docker
build: dev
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
build: dev
params:
  port: 3000
  networks: [crafter]
  replicas: 2
  env: { BASE_URL: "https://crafter.example" }
secrets: [db_password]         # `where` is not set at all
```

`probe` and `redis` exist only in `testing`. `probe` has no `build` and no
`artifact`, so its build is `probe`, the name of the service. `redis` has an
`artifact`, so it has no build.

A list does not merge. If `defaults.params.networks` is `[crafter]` and an
environment sets `networks: [edge]`, the result is `[edge]`, not both.

The same rule applies to the secrets and `where` of an environment: what
the environment sets replaces what the service sets, it is not added to it.
The secrets of a resolved service are sorted.

## Rules and errors

Reading the file fails, and the error says why, when:

| Rule | Error (the beginning) |
|---|---|
| The file is empty | `.onedeploy.yaml is empty` |
| A key is unknown, at any level | `yaml: unmarshal errors: line 5: unknown key "colour"` |
| A key appears twice in a mapping | `mapping key "params" already defined at line 5` |
| `artifact` has a key other than `ref` and `version` | `line 5: artifact: unknown key "digest"` |
| `artifact.version` is not a quoted string | `line 5: artifact version must be a quoted string, got "7.4"` |
| `artifact` lacks `ref` or `version` | `service "web": artifact needs both ref and version` |
| `build` and `artifact` are both set | `service "web": build and artifact are mutually exclusive` |
| A service has no module | `service "web": module is not set and there is no defaults.module` |
| There are no services | `no services` |
| A name breaks the [name rules](#names) | `product name "Shop": must match ^[a-z0-9][a-z0-9-]*$ and be at most 40 characters` |
| A secret name breaks the rules | `service "web": secret name "Db_Pass": must match ^[a-z][a-z0-9_]*$` |
| `.inf` or `.nan` appears anywhere in params | `service "web": params.timeout: .inf and .nan are not allowed` |

Every error starts with `.onedeploy.yaml:` (the empty-file error is `.onedeploy.yaml is empty`) and a service error names the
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

### `.inf` and `.nan`

YAML can write infinity and not-a-number (`.inf`, `-.inf`, `.nan`); JSON,
which is how params travel to a module, cannot. They are refused in every
`params` (of `defaults`, of a service, of an environment) and the error
gives the path.

### Names

| What | Rule |
|---|---|
| product, environment, service | `^[a-z0-9][a-z0-9-]*$`, at most 40 characters: lower case letters, digits and hyphens, not starting with a hyphen. **No underscore**: the compose project of the docker module is `<product>_<environment>_<service>`, and the underscore is its separator. |
| secret | `^[a-z][a-z0-9_]*$`: starts with a letter, then letters, digits and underscores. |

`where` and the keys inside `params` are not names in this sense; their
content is not checked by the product file.
