---
title: The release document
description: A release - the product file and the version of every image the product follows. Every key and rule.
---

A release is a complete set: the parsed [product file](/product-file) and
one artifact per image the product [follows](/product-file#followed-images),
keyed by the image's `ref`, each with its own version and the commit it was
built from. onedeploy takes releases as they are and never changes them.
From a release and an environment it derives a [state](/state).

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
      artifact: { ref: registry.example.internal/crafter/dev }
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
      artifact: { ref: registry.example.internal/crafter/probe }
      environments:
        testing: {}
    redis:
      artifact: { ref: redis, version: "7.4" }
      params:
        rollout: { strategy: recreate }
      environments:
        testing: {}
description: { ref: registry.example.internal/crafter/deploy-config, version: "4", revision: 77aa0015c0ffee0077aa0015c0ffee0077aa0015 }
artifacts:                                           # by image, one per image the services follow
  registry.example.internal/crafter/dev:   { version: "14", revision: 9f8e7d6c5b4a39281706f5e4d3c2b1a098765432 }
  registry.example.internal/crafter/probe: { version: "5",  revision: a1b2c3d4e5f60718293a4b5c6d7e8f9012345678, modified: true }
```

Note the kinds of commit: `revision`, when present, is the commit the
release was made at; the `revision` of an artifact is the commit that image
was built from, and it can be older: `dev` was last built at `9f8e7d6`,
`probe` at the commit of the release, from a working tree with uncommitted
changes (`modified: true`). An image that did not change keeps its
artifact. `description` names the image the product file was read from.

## Keys

| Key | Type | Required | Meaning |
|---|---|---|---|
| `format` | integer | yes | The version of the document. Only `1` is accepted: `unsupported release format 2`. |
| `product` | string | yes | The product, following the [name rules](/product-file#names). Must be the same as `spec.product`. |
| `revision` | string | no | The full commit the release was made at. |
| `subject` | string | no | The subject line of that commit, for people. |
| `created` | timestamp | yes | When the release was made, an RFC 3339 time such as `2026-12-03T10:00:00Z`. A missing key is an error (`release: created is required`) and so is a value that is not a time. The digest uses the time in UTC. |
| `spec` | mapping | yes | The content of `.onedeploy.yaml` of that commit, read as strictly as the file itself: see [the product file](/product-file). All of its rules and errors apply, and its errors are prefixed `spec:`. |
| `description` | mapping | no | The image the product file was read from: `ref`, `version` (both required, the version quoted), `revision` and `modified` as in an [artifact](#artifacts). Absent in a document written by hand. |
| `artifacts` | mapping image ref to artifact | no | One artifact per followed image. May be missing or empty when no service follows an image; but a file without it is not guessed to be a release. |

### Artifacts

The key is the `ref` of the image, as `artifact.ref` of the services that
follow it says (for the docker module the image name without a tag). It
follows the rules of `artifact.ref`. The module of a service comes from
the product file only.

| Key | Type | Required | Meaning |
|---|---|---|---|
| `version` | string, quoted | yes | The version of the image. |
| `revision` | string | no | The commit the image was built from. |
| `modified` | boolean | no | `true` when the image was built from a working tree with uncommitted changes; left out means not. |

## Rules and errors

| Rule | Error |
|---|---|
| The file is empty | `release is empty` |
| A key is unknown, at the top level or in an artifact | `release: line 3: unknown key "colour"`, `release: line 47: artifact: unknown key "module"` |
| A value of the wrong kind (a list where a mapping goes, a word where a number goes) | `release: line 1: wrong kind of value: a mapping is expected` |
| `format` is not 1 | `unsupported release format 2` |
| `product` breaks the name rules | `release: product name "Shop": must match ...` |
| `created` is missing | `release: created is required` |
| The file holds more than one YAML document | `release holds more than one YAML document` |
| `spec` is missing | `release: spec is required` |
| `spec` is wrong | `spec: service "web": artifact needs ref` |
| `spec.product` differs from `product` | `release: spec.product "other" differs from product "crafter"` |
| An artifact lacks `version` | `release: artifact "registry.example.internal/crafter/dev" needs version` |
| An artifact `version` is not a quoted string | `release: line 47: artifact version must be a quoted string, got "14"` |
| An artifact `modified` is not `true` or `false` | `release: line 48: artifact modified must be true or false, got "yes"` |
| The key of an artifact, or its `version`, is empty, has whitespace or begins with `-` | `release: artifact --help: artifact.ref "--help" must not begin with "-"` |
| `description` lacks `ref` or `version` | `release: description needs ref and version` |
| `description.ref` or `description.version` is empty, has whitespace or begins with `-` | `release: description: artifact.ref "--help" must not begin with "-"` |
| A service that follows its image (in an environment, `artifact` without `version`) has no artifact of that image | `release: service probe: the release has no artifact of registry.example.internal/crafter/probe` |
| `created` is not a time | `release: parsing time "yesterday" as "2006-01-02T15:04:05Z07:00": ...` |

Versions are quoted for the same reason as in the product file: `14` is
fine, but `7.4` would be a number, and `7.10` would become `7.1`.

## The digest

A release has a digest: the sha256, in hex, of its content written as JSON
with the keys sorted. It does not depend on the order of keys, on
whitespace, or on the time zone of `created`, so two files with the same
content have the same digest. Every key counts, `description` and
`modified` too. A number in params counts by its text: `3` and
`3.0` give different digests. The digest is a function of the
code (`Release.Digest`); the master stores it with every release
(`onedeploy release show` prints it) and uses it to recognize a release it
has seen already: pushing the same content again answers `already known as
release <n>`.

## How a release reaches the master

The main path is the registry. The build system publishes a release as a
tiny image built `FROM scratch` with the single file `/release.yaml`,
tagged with the commit and `latest`, in the repository named by
`release.ref` of the product in the [master's configuration](/server#products).
The master reads `<ref>:latest`:

- every `release.interval` (30 s by default) it asks the registry for the
  digest of `latest` (a `HEAD` of the manifest). When the digest is the one
  it took last, nothing more happens; when it changed, the master reads
  `/release.yaml` from the layers of the image of that digest (read by the
  digest, so that a registry whose tag lags behind cannot make it skip a
  release) and takes it as a push would be taken: accepted once per content, or rejected with the reason once per
  document (see [releases](/history#releases));
- when it is [pinged](#the-ping), at once.

The master remembers the last digest in memory only: after a restart it
reads the file once more, and stores nothing it already has. A release it
took is in the audit log under the name `registry`, with the detail
`release 7 added, revision ..., from <ref>@<digest>`. Errors of the
registry are logged at warn once per distinct error and the master goes on
looking; `the registry answers again` is logged when it does. `latest` not
published yet is logged once, at info. An image that cannot give the file
(no `release.yaml`, a layer or the file too large, more than 16 layers, a
layer that is not a gzip or plain tar) is read once per digest: it is not
downloaded again until `latest` moves. Any other error (the network, a
5xx, a blob that does not match its digest, the store) is tried again at
the next look.

onebuilder's support for publishing such an image is not part of this
repository: the master only needs the image to exist. By hand it is two
lines of a Dockerfile:

```dockerfile
FROM scratch
COPY release.yaml /release.yaml
```

```sh
docker build -t registry.example.org/crafter/onedeploy-release:a1b2c3d \
  -t registry.example.org/crafter/onedeploy-release:latest .
docker push --all-tags registry.example.org/crafter/onedeploy-release
onedeploy release check crafter    # optional: the master looks now
```

What the master reads: OCI and Docker v2 image manifests and indexes (for a
multi-platform index, the first manifest that is not an attestation),
layers that are gzip or plain tar, at most 16 of them (a release image has
one); the last layer that has `release.yaml` as a regular file wins (an
entry of that name that is a link, a directory or a device is passed over,
a name with a `..` element never matches, a whiteout removes the file of
the layers below). A layer is at most 10 MiB, compressed and decompressed,
`release.yaml` at most 1 MiB; every blob is checked
against its digest, and nothing of the image is written to disk.

A registry on a loopback host (`localhost`, `127.0.0.1`, `[::1]`) is reached
by `http`, any other by `https`. The credentials (`username` and
`password_file`) are sent as Basic auth to the registry, or, when the
registry asks for a token (`WWW-Authenticate: Bearer realm=...`), to its
token service, which must be `https` (or on a loopback host): the master
refuses to send the password in clear anywhere else. They are never sent
along a redirect to another host: a blob redirected to object storage is
downloaded without them.

### The ping

`onedeploy release check <product>` (`POST
/api/v1/products/<product>/releases/check`, a user token or the publisher
token of the product) makes the master look at once. The build system calls
it after it pushed the image. The ping carries no data: the master reads
the image itself, and a lost ping is picked up by the next interval.
Pings that come while the master looks make one more look; a ping within
2 s of the end of the last look is served by one look 2 s after it.

### onedeploy release push

`onedeploy release push -f release.yaml` gives the master a document
directly, without a registry: for a product without `release.ref`, for
tests, or to take a document the registry does not have. Both ways end the
same: the same checks, the same deduplication, the same rejected releases.

## Who can deploy

A release the master accepts is what automation brings to the environments
with `deploy: auto` (after the environments their `after` names verified
it), with the params, the hosts (`where`) and the secret names its
[product file](/product-file) gives. So whoever can publish a release of a
product decides what its `auto` environments run and how:

- whoever can push to the repository `release.ref` names in the registry
  (the master takes `latest` from there);
- whoever holds a publisher token of the product (`onedeploy release
  push`).

That is the trust boundary of intake. Where it is too wide, use `deploy:
approve` for the environments that matter (a person applies every plan),
and give the registry repository of releases its own credentials, separate
from those of the images. Who can then run what on a host is described for
the docker module in [who is trusted](/modules/docker#who-is-trusted).

## From a release to a state

Which service runs which version is decided by [deriving a
state](/state#deriving-a-state-from-a-release): the services of the product
file that are in an environment, merged with the defaults, and for each
that follows its image the version, `revision` and `modified` of the
artifact of that image taken from `artifacts` (a service with a `version`
of its own runs that version). A release is only accepted when this works
for every environment: every followed image has its artifact. A release
from which a state cannot be derived is refused when it is read, by
`validate` too.
