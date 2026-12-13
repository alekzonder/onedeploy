---
title: The release document
description: A release - the product file and the version of every image the product follows. Every key and rule.
---

A release is a complete set: the parsed [product file](/product-file) and
one artifact per image the product [follows](/product-file#followed-images),
keyed by the image's `ref`, each with its own version and the commit it was
built from. onedeploy takes releases as they are and never changes them.
From a release and an environment it derives a [state](/state).

A release reaches the master by `onedeploy release push` (a document, as
on this page), or is made by the master of what it reads in a docker
registry, for a product with a `registry` section in the [master's
configuration](/server#products): see [what the master reads in the
registry](#what-the-master-reads-in-the-registry).

`onedeploy release push` sends a document written by hand. The master
parses it and stores it as the next release of the product, recording the
token that pushed it (`release show` says `made by <token> with
"onedeploy release push"`). A document that cannot be a release (it does
not parse, or it is of another product) is refused with the reason (422),
stored nowhere and given no number; the audit log keeps the refusal. The
same content again is not a new release.

Check a release with `onedeploy validate release.yaml`. The kind is guessed
when the file has the top-level keys `format` and `artifacts`; a release
without `artifacts` must be named with `--kind release`, otherwise it is read
as a product file and the error is about unknown keys.

## Complete deploy-config

For [strict environments](/configuration#complete-deploy-config), the
description image published last by onebuilder carries both
`/.onedeploy.yaml` and the JSON label `io.onebuilder.release.v1`.
The label names the clean source revision (`revision`, a full Git ID)
and an `images` array sorted by `ref`. Each entry has the registry
repository `ref`, a string `version` and the registry manifest `digest`
(`sha256:` and 64 lowercase hex digits). Include each active image
exactly once, including fixed versions. Shared images may serve
several services. An unchanged image can come from an older commit.

The master checks the description, version tags, labels and digests.
It uses the versions declared in this image even while service
`latest` tags are moving. It records the proof with the release in
SQLite (schema 6). A repeated description version is idempotent.
A changed digest under the same version is rejected. The master verifies
the recorded tags again before deployment. An earlier approved release
can proceed while the following build is incomplete.

When every environment is strict, the registry is the only source.
For a mix of ordinary and strict environments, ordinary environments
can still use legacy releases until the first verified manifest.
After that, removing the label cannot restore legacy intake.
Unverified history never becomes eligible for a strict environment.
The standard report and timeout rules below apply to legacy intake only.

`release next` and `status` show the reason and start time for a pending
manifest. The next-release API includes this text in `manifest_wait`.
A report can explain a failed build, but neither an absent report
nor a late report overrides a valid manifest.

## A complete example

This is `examples/release.yaml`:

```yaml
# A release: the product file and the image versions; the master makes it from the registry, "release push" takes one by hand.
format: 1
product: crafter
revision: a1b2c3d4e5f60718293a4b5c6d7e8f9012345678   # the commit of the report the release was made by
subject: "fix login redirect"                        # the subject of that commit
created: 2026-12-03T10:00:00Z
spec:                                                # the parsed .onedeploy.yaml of the description image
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
    dev-static:
      artifact: { ref: registry.example.internal/crafter/dev }
      keep_versions: 2
      params:
        port: 8080
      environments:
        testing: {}
        production: { keep_versions: 3 }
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

Note the kinds of commit: `revision`, when present, is the commit of the
builder's run whose report the release was made by; the `revision` of an artifact is the commit that image
was built from, and it can be older: `dev` was last built at `9f8e7d6`,
`probe` at the commit of the release, from a working tree with uncommitted
changes (`modified: true`). An image that did not change keeps its
artifact. `description` names the image the product file was read from,
with its own commit.

## Keys

| Key | Type | Required | Meaning |
|---|---|---|---|
| `format` | integer | yes | The version of the document. Only `1` is accepted: `unsupported release format 2`. |
| `product` | string | yes | The product, following the [name rules](/product-file#names). Must be the same as `spec.product`. |
| `revision` | string | no | The full commit of the builder's run whose clean report was in force when the master made the release (by automation or for `release create`); absent when none was, as in a release made from the versions in the registry. A document pushed by hand gives what its author wants. |
| `subject` | string | no | The subject line of that commit, for people. |
| `created` | timestamp | yes | When the release was made, an RFC 3339 time such as `2026-12-03T10:00:00Z`. A missing key is an error (`release: created is required`) and so is a value that is not a time. The digest uses the time in UTC. |
| `spec` | mapping | yes | The product file `.onedeploy.yaml`: in a release the master makes, the file of the description image (whose commit is `description.revision`, not `revision`). Read as strictly as the file itself: see [the product file](/product-file). All of its rules and errors apply, and its errors are prefixed `spec:`. |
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

## What the master reads in the registry

For a product with a `registry` section the master reads the product's
*set* in the registry every `registry.interval` (30 s by default) and when
it is pinged (`onedeploy release check <product>`, see
[`release check`](/cli#onedeploy-release-check)). A ping that comes while
the master looks makes one more look; a ping within 2 s of the end of the
last look is served by one look 2 s after it. A lost ping is picked up by
the next interval. Without the section the product takes releases only by
`onedeploy release push`.

### Two kinds of image

- The **description image**, `<registry.description>:latest`: an image
  that holds the [product file](/product-file) of the product as
  `/.onedeploy.yaml`.
- The **images the product follows**: `<ref>:latest` of every
  [followed image](/product-file#followed-images) of that product file
  (`artifact.ref` of every service that is in an environment and has no
  `version`). An image followed by several services is read once; a
  service with a `version` of its own or in no environment is not asked
  for.

Every image, the description image included, carries its version in its
labels:

| Label | | Meaning |
|---|---|---|
| `org.opencontainers.image.version` | required | the version of the image; it must be a valid tag |
| `org.opencontainers.image.revision` | optional | the commit the image was built from; left out (the image stays usable, without a commit) when it is empty, longer than 200 bytes or holds a space or a control or format character |
| `io.onebuilder.modified` | optional | `true`: built from a tree with changes that were not committed; any other value is false |

The version rule: the tag `<ref>:<version>` must exist and name the same
image (the same manifest) as `<ref>:latest`. So `latest` is never read
alone: what the master reads is always also reachable by the tag of its
version, and a release made of it can name that tag.

### The set

The set of a look is the description image and every followed image, each
with its version, revision and mark. Two sets are equal when they have the
same versions: the version of the description and the version of every
followed image, by `ref`. Revisions and marks do not count, and neither do
digests: the same versions pushed again are the same set.

A set is in one of these states:

- **ready**: every image was read and follows the version rule; a release
  can be made of it;
- **nothing new**: a ready set equal to the set the last release of the
  product was made of; there is nothing to make;
- **waiting**: a tag is missing, which may still come (images are pushed
  one after the other);
- **unusable**: what is published cannot make a release until something is
  pushed again.

The master reads everything it can, so that the versions can be shown, and
collects the problems:

| Problem | State | Text |
|---|---|---|
| no tag `latest` | waiting | `<ref>:latest does not exist` |
| no tag of the version | waiting | `<ref>:<version> does not exist (latest is version <version>)` |
| no version label | unusable | `<ref>:latest has no label org.opencontainers.image.version` |
| the version is not a valid tag | unusable | `<ref>:latest: version "<v>" is not a valid tag` |
| the tag of the version names another image | unusable | `<ref>:<version> is not the image of <ref>:latest` |
| the labels cannot be read (the image config is too large or broken) | unusable | `<ref>:latest: <the error>` |
| the description has no `/.onedeploy.yaml`, it is too large, or the product file is invalid | unusable | `description: <the error>` |
| the product file is of another product | unusable | `description: the file is of product shop, not of crafter` |
| a followed `ref` is not `host[:port]/path` | unusable | `description: artifact.ref "api": <the error>` |

A set with an unusable problem is unusable, else one with a waiting
problem is waiting. Its reason is the problems of that kind, the
description's first, then by `ref`, joined by `; `: the first three, then
` (and N more)`.

The master remembers the last look in memory (the set, when it was read,
and since when the sets read are equal); after a restart it reads again.
It logs `the registry was read` (with the state and the reason) at info
when the set, its state or its reason changed. When the registry does not
answer (the network, a 5xx, a 401, the password file) the master keeps the
set it read last, logs `reading the registry failed` at warn once per
distinct error, and goes on looking; `the registry answers again` is
logged when it does.

What the master makes of a set (`release: auto` or `approve`) is the
product's `release` key in the [master's configuration](/server#products):
see [when a release is made](#when-a-release-is-made).

### Bounds of reading

The master asks for the digest of every `latest` and of every version tag
at every look (a `HEAD` of the manifest); it reads the labels, and the
file of the description, only when the digest of `latest` changed, by
that digest, so that a registry whose tag lags behind cannot make it read
something else. What it read of an image that cannot give its labels or
its file is kept until `latest` moves.

It reads OCI and Docker v2 image manifests and indexes (for a
multi-platform index, the first manifest that is not an attestation),
layers that are gzip or plain tar, at most 16 of them (a description image
has one); the last layer that has `.onedeploy.yaml` as a regular file wins
(an entry of that name that is a link, a directory or a device is passed
over, a name with a `..` element never matches, a whiteout removes the file
of the layers below). A layer is at most 10 MiB, compressed and
decompressed, the file at most 1 MiB, an image config at most 1 MiB; every
blob is checked against its digest, and nothing of an image is written to
disk.

A registry on a loopback host (`localhost`, `127.0.0.1`, `[::1]`) is reached
by `http`, any other by `https`. The credentials (`username` and
`password_file`) and `ca_file` go only to the host of
`registry.description`; images on other hosts are read without
credentials and with the system's CAs. The credentials are sent as Basic
auth to the registry, or, when the registry asks for a token
(`WWW-Authenticate: Bearer realm=...`), to its token service, which must
be `https` (or on a loopback host): the master refuses to send the
password in clear anywhere else. They are never sent along a redirect to
another host: a blob redirected to object storage is downloaded without
them.

## The builder's report

The builder sends the master one report per run: how every build of a
commit ended. It is a JSON body sent with the product's `publisher` token
(a `user` token may send it too):

```sh
curl -s -X POST -H "Authorization: Bearer $PUBLISHER_TOKEN" \
  -H 'Content-Type: application/json' --data-binary @report.json \
  https://master.example.internal:8443/api/v1/products/crafter/builds/report
```

```json
{
  "format": 1,
  "revision": "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678",
  "subject": "fix login redirect",
  "complete": true,
  "builds": [
    { "build": "api", "status": "built", "version": "15", "modified": false },
    { "build": "web", "status": "failed", "stage": "test", "error": "exit code 1" },
    { "build": "deploy-config", "status": "skipped" }
  ]
}
```

The master reads these keys and ignores every other, at every level (the
builder sends more):

| Key | Meaning |
|---|---|
| `format` | `1`; any other value, or none, is refused: `unsupported report format 2` |
| `revision` | the commit of the run; at most 200 bytes, no control or format characters (U+2028 and U+2029 count as control characters here and below) |
| `subject` | the subject of the commit; cut to 300 characters, control and format characters become spaces |
| `complete` | `true` when the run looked at every build of the product |
| `builds_error` | any value but `null`, `false` or `""`: the builder could not read its list of builds (a string says why; its control and format characters become spaces, and it is cut to 300 characters) |
| `builds[].build` | the name of the build: 1 to 200 bytes, no control or format characters (`build 3: the name is missing`) |
| `builds[].status` | how the build ended: at most 40 bytes of printable characters, no spaces (`build 3: the status is longer than 40 bytes`) |

A build is **done** when its status is `built` or `skipped`. `failed`,
`gave_up`, `blocked`, no status and every status the master does not know
are **not done**. A report is **clean** when its builds could be read and
every build it names is done; a report naming no build is clean. A build
named twice counts by its last entry; a report has at most 500 builds.

The master keeps the last outcome of every build of the product (its
status, the commit and when it was reported) and the last report. A report
updates the outcomes of the builds it names; a `complete` report without
`builds_error` replaces them all, so a build removed from the repository
is forgotten with the next complete report. Outcomes change only by
reports, and stay until a report changes them: neither a release nor a new
description resets them. The same bytes sent again change nothing.

Versions never come from a report: the master takes them from the
registry, and the report only says how a run on a commit ended. A report
that changed something makes the master look at the registry at once (as a
[ping](/cli#onedeploy-release-check)); what it then does with the set is
in [when a release is made](#when-a-release-is-made) and [the next
release](/api#the-next-release): a clean report lets automation release
the set, a build not done holds it. A product without a
`registry` section takes reports too.

The answer is 202 with whether the report is clean and what is not done:

```json
{"clean":false,"not_done":["web failed"]}
```

A report that cannot be read is 400 with the reason, and stores nothing.
A product keeps at most 2000 build outcomes: a report that would make it
keep more is 422 (`the report would make crafter keep 2002 build outcomes,
at most 2000: a complete report replaces them`), and stores nothing.
The call is audited as `build.report`: `report of a1b2c3d: 3 builds, not
done: web failed`, `report of a1b2c3d: 3 builds, clean`, or `the same
report again`. A `publisher` token may send only this, and only for its own
product.

## When a release is made

The following timing rules apply to the default mode. With a
[complete deploy-config](#complete-deploy-config), verification of the
manifest determines readiness and the wait controls warnings only.

With `release: auto` the master makes a release by itself after a look
that read the set, when the set is ready (not equal to the last release,
whoever made that one) and:

1. a **clean report** is in force: a report whose every named build is
   done. What is recorded of builds it does not name does not matter: a
   run that built only `api` (`onebuilder --build api`) releases even when
   `web` failed in an earlier run. This is the way out of a failed build.
   The release carries the report's commit and subject (`release show`
   says `made by automation from the report of a1b2c3d`). A clean report is in force for
   `registry.wait` from when it arrived, and makes one release: it stops
   being in force when a release was made by it, when the next report
   arrives (then that one decides), and when `wait` runs out. A report
   that is not clean cancels a clean one in force;
2. or no build is recorded as not done, and the set has not changed for
   `registry.wait`: versions nobody reported (the report was lost, an image
   was pushed by hand) are released by the master itself, without a
   commit (`made by automation from the versions in the registry`).

While a build is recorded as not done and no clean report is in force,
the master never makes a release by itself, however long it waits; also
after a release made around the failed build (by a clean report that did
not name it, or by `release create`). The way on is a new report or
[`onedeploy release create`](#making-a-release-by-hand).

Whatever becomes ready while a clean report is in force is released by
it: a look that fails, or a registry that shows a new tag late, is
covered, and so is a version pushed within `wait` after a report that
found nothing new.

### Choosing the wait

The report comes at the end of a run of the builder, and the master ties
a report to a set only by time. So `registry.wait` (at least `5s`, `10m`
when not given) has two bounds:

- **longer than the longest run of the builder**, from its first push to
  its report. An image pushed more than `wait` before the run ends is,
  when no build is recorded as not done, released by the second rule
  alone, without the report: a new `api` with the old `web` while the
  build of `web` is still running, and without a commit;
- **shorter than the pause between the end of one run and the first push
  of the next**. A clean report stays in force for `wait`, so an image of
  the next run pushed within `wait` of it is released by it, under the
  commit of the run before, and possibly before the rest of that run is
  built.

A product whose runs do not fit between both bounds (long runs, or runs
that follow each other closely) should use `release: approve`: the master
then shows the same decision in `release next` and a person makes the
release.

A release made by the master is audited under the name `registry` as
`release.create` (`release 9 made from the report of a1b2c3d`, `release 9
made from the versions in the registry`), logged as `release made`, and
automation of the environments takes it like a pushed one. A store that
fails is logged and the next look tries again.

With `release: approve` the master makes no release by itself: `release
next` shows the same decision and a person makes the release.

In both modes a set equal to the last release makes no release, and a set
that cannot make a release (unusable) gets no number. With `release:
auto` such a set is logged at warn (`a release cannot be made`) and told
as the [notification](/notifications#release-failed) `RELEASE FAILED
crafter` when it is read for the first time; the master remembers only
the last such set and reason it told of, in memory, so the same set read
again is not told again, while a set that comes back after another one
was told of is told again, and after a restart it may be told once more. With `release: approve`
`release next` and `release create` show the reason. A set that is waiting
for a tag is neither: it waits.

In a product with `release: auto` a document pushed by hand
(`onedeploy release push`) is followed, at the next look, by a release of
what the registry holds: the set is compared with the last release,
whoever made it, and differs from a pushed document unless it has the
same versions. The rules above apply to it as to any set: it is released
after `wait` without a change, or by a clean report, and not while a build
is recorded as not done.

## Making a release by hand

In either `release` mode a person (or a pipeline with a user token) can make
a release of the set the master remembers, without waiting for automation:

```console
$ onedeploy release next crafter
$ onedeploy release create crafter
```

`release next` shows the set against the last release and says its [state](#the-set);
`release create` asks the master to look at the registry, shows the same
and, after a confirmation (`--yes` skips it), makes the release of the set
shown. When the registry changed in between, the master refuses and says
to look again. A set that is waiting, unusable or equal to the last release
makes no release and takes no number. A ready set that automation would
not make (a build is recorded as not done, or its report may still come) is
made, and the command says what it goes around. `release show` and
`releases` say that the release was made by `create`, with the name of the
token. `onedeploy status` and `onedeploy plan` hint on stderr when the
registry holds versions newer than the last release. See [`release
next`](/cli#onedeploy-release-next) and [`release
create`](/cli#onedeploy-release-create); the calls are in the
[API](/api).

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
