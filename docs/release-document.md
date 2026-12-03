---
title: The release document
description: What onebuilder publishes for a commit - the product file and the artifact of every build. Every key and rule.
---

A release is the document onebuilder publishes after it built a commit: the
commit itself, the parsed `.onedeploy.yaml` of that commit and the complete
set of artifacts, one per build, each with its own version and its own
commit. onedeploy takes releases as they are and never changes them. From a
release and an environment it derives a [state](/state).

Check a release with `onedeploy validate release.yaml`. The kind is guessed
when the file has the top-level keys `format` and `artifacts`; a release
without `artifacts` must be named with `--kind release`, otherwise it is read
as a product file and the error is about unknown keys.

## A complete example

This is `examples/release.yaml`:

```yaml
# A release: what onebuilder publishes after a run with a new commit.
format: 1
product: crafter
revision: a1b2c3d4e5f60718293a4b5c6d7e8f9012345678   # the full commit the spec was read from
subject: "fix login redirect"                        # the subject of the commit
created: 2026-12-03T10:00:00Z
spec:                                                # the parsed .onedeploy.yaml of that commit
  product: crafter
  defaults:
    module: docker
    params:
      port: 3000
      networks: [crafter]
  services:
    dev:
      module: docker
      build: dev
      params:
        port: 3000
      secrets: [db_password]
      environments:
        testing:
          where: { role: web }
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
        testing: {}
    redis:
      artifact: { ref: redis, version: "7.4" }
      params:
        rollout: { strategy: recreate }
      environments:
        testing: {}
artifacts:                                           # the current version of every build
  dev:   { module: docker, ref: registry.example.internal/crafter/dev,   version: "14", revision: 9f8e7d6c5b4a39281706f5e4d3c2b1a098765432 }
  probe: { module: docker, ref: registry.example.internal/crafter/probe, version: "5",  revision: a1b2c3d4e5f60718293a4b5c6d7e8f9012345678 }
```

Note the two kinds of commit: `revision` is the commit the whole release was
made at; the `revision` of an artifact is the commit that artifact was
built from, and it can be older: `dev` was last built at `9f8e7d6`, `probe`
at the commit of the release. A service that did not change keeps its
artifact.

## Keys

| Key | Type | Required | Meaning |
|---|---|---|---|
| `format` | integer | yes | The version of the document. Only `1` is accepted: `unsupported release format 2`. |
| `product` | string | yes | The product, following the [name rules](/product-file#names). Must be the same as `spec.product`. |
| `revision` | string | yes | The full commit the release was made at. |
| `subject` | string | no | The subject line of that commit, for people. |
| `created` | timestamp | yes | When the release was made, an RFC 3339 time such as `2026-12-03T10:00:00Z`. A missing key is an error (`release: created is required`) and so is a value that is not a time. The digest uses the time in UTC. |
| `spec` | mapping | yes | The content of `.onedeploy.yaml` of that commit, read as strictly as the file itself: see [the product file](/product-file). All of its rules and errors apply, and its errors are prefixed `spec:`. |
| `artifacts` | mapping build name to artifact | no | One artifact per onebuilder build. May be missing or empty when every service has its own `artifact`; but a file without it is not guessed to be a release. |

### Artifacts

The key is the name of the build, which is what `build` of a service refers
to (the name of the service when `build` is not set).

| Key | Type | Required | Meaning |
|---|---|---|---|
| `module` | string | yes | The module that runs this artifact, a [name](/product-file#names). Must be the module of every service that uses the build. |
| `ref` | string | yes | Where the artifact is, for the docker module the image name without a tag. |
| `version` | string, quoted | yes | The version onebuilder gave it. |
| `revision` | string | no | The commit the artifact was built from. |

## Rules and errors

| Rule | Error |
|---|---|
| The file is empty | `release is empty` |
| A key is unknown, at the top level or in an artifact | `release: line 3: unknown key "colour"`, `release: line 46: artifact: unknown key "digest"` |
| A value of the wrong kind (a list where a mapping goes, a word where a number goes) | `release: line 1: wrong kind of value: a mapping is expected` |
| `format` is not 1 | `unsupported release format 2` |
| `product` breaks the name rules | `release: product name "Shop": must match ...` |
| `revision` is missing | `release: revision is required` |
| `created` is missing | `release: created is required` |
| The file holds more than one YAML document | `release holds more than one YAML document` |
| `spec` is missing | `release: spec is required` |
| `spec` is wrong | `spec: service "web": build and artifact are mutually exclusive` |
| `spec.product` differs from `product` | `release: spec.product "other" differs from product "crafter"` |
| An artifact lacks `module`, `ref` or `version` | `release: artifact "dev" needs module, ref and version` |
| An artifact `version` is not a quoted string | `release: line 45: artifact version must be a quoted string, got "14"` |
| An artifact's `module` breaks the name rules, or its `ref` or `version` is empty, has whitespace or begins with `-` | `release: artifact dev: module name "../tool": must match ...`, `release: artifact dev: artifact.ref "--help" must not begin with "-"` |
| A service that is in an environment and has no `artifact` of its own has no artifact of its build | `release: service probe: the release has no artifact of build "probe"` |
| ... or the artifact of its build is of another module | `release: service dev: module command, but the artifact of build "dev" is of module docker` |
| `created` is not a time | `release: parsing time "yesterday" as "2006-01-02T15:04:05Z07:00": ...` |

Versions are quoted for the same reason as in the product file: `14` is
fine, but `7.4` would be a number, and `7.10` would become `7.1`.

## The digest

A release has a digest: the sha256, in hex, of its content written as JSON
with the keys sorted. It does not depend on the order of keys, on
whitespace, or on the time zone of `created`, so two files with the same
content have the same digest. A number in params counts by its text: `3` and
`3.0` give different digests. The digest is a function of the
code (`Release.Digest`); the master stores it with every release
(`onedeploy release show` prints it) and uses it to recognize a release it
has seen already: pushing the same content again answers `already known as
release <n>`.

## From a release to a state

Which service runs which artifact is decided by [deriving a
state](/state#deriving-a-state-from-a-release): the services of the product
file that are in an environment, merged with the defaults, and for each the
artifact of its build taken from `artifacts` (or the service's own
`artifact`). A release is only accepted when this works for every
environment: every service that is in an environment and has no `artifact`
of its own has the artifact of its build, of its module. A release from which
a state cannot be derived is refused when it is read, by `validate` too.
