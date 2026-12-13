---
title: Command line
description: Every onedeploy command with its flags, exit codes and output, and where the client commands find the master and the token.
---

`onedeploy` is one program with three kinds of commands:

- **The master and the agent** run as services: [`onedeploy server`](#onedeploy-server)
  on one machine, [`onedeploy agent`](#onedeploy-agent) on every host. Their
  configuration and behaviour are described in [the master](/server) and
  [the agent](/agent).
- **The client commands** talk to the master over its [HTTP API](/api): they
  push releases, plan, apply, roll back and look at what happened. They need
  the address of the master and a `user` token (a `publisher` token may
  only send the builder's [report](/release-document#the-builders-report),
  which no command does).
- **Local commands** need nothing but the files they read:
  [`validate`](#onedeploy-validate), [`module list`](#onedeploy-module-list),
  [`version`](#onedeploy-version).

`onedeploy <command> --help` prints the same description as this page, with
every flag and examples. `onedeploy completion bash|zsh|fish|powershell`
prints a completion script for the shell (cobra's standard command).

## Exit codes

Every command ends with one of three codes:

| Code | Meaning |
|---|---|
| `0` | done |
| `1` | the operation failed: the master refused or could not be reached, a plan failed its checks, a deployment failed, a document is invalid |
| `2` | bad usage or configuration: a wrong argument or flag, a bad name, no master or token configured, a configuration file that cannot be read or is invalid |

Errors are printed on stderr as `onedeploy: <message>`. A usage error found
while the command line is parsed also prints the help of the command. The
exceptions to "1 means failed" are listed with each command, for example
`plans show` exits `0` whatever the status of the plan.

## Connecting to the master

The master (server), the token and the CA file are each taken from the first
place that has them:

1. the flags `--server`, `--token` and `--ca-file`;
2. else the environment `ONEDEPLOY_SERVER`, `ONEDEPLOY_TOKEN` and
   `ONEDEPLOY_CA_FILE`;
3. else the client file `~/.config/onedeploy/client.yaml`
   (`$XDG_CONFIG_HOME/onedeploy/client.yaml` when `XDG_CONFIG_HOME` is set).

```yaml
# ~/.config/onedeploy/client.yaml
server: https://deploy.example.org:8443
token_file: alice.token      # or: token: od_...
ca_file: ca.pem              # only when the master's certificate has its own CA
```

The keys are `server`, `token` or `token_file` (not both: `give token or
token_file, not both`) and `ca_file`; unknown keys are errors. Relative paths
in it are taken from its directory. A token file holds the token on one line.

- The client file is read only when one of the three is still missing after
  the flags and the environment; a file that does not exist is fine.
- A client file that cannot be read or parsed is an error (exit `2`) when the
  server or the token must come from it. When only the CA file is missing, it
  is a warning, `onedeploy: warning: <error>; ca_file is not read from it`,
  and the command goes on without a CA file.
- `token_file` is read only when the token comes from the file.
- Without a server: `no master is configured: give --server and --token, set
  ONEDEPLOY_SERVER and ONEDEPLOY_TOKEN, or write server and token (or
  token_file) in <path>`; without a token: `no token for the master <server>:
  give --token, set ONEDEPLOY_TOKEN, or write token (or token_file) in
  <path>`. Both exit `2`.

Prefer the environment or the file for the token: a command line is visible
to other users of the host. Two warnings guard the token; they are printed on
stderr and the command goes on:

- `onedeploy: warning: the token is sent without TLS to <host>` when the
  server is an `http://` URL of a host that is not this one (`localhost` and
  loopback addresses do not warn);
- `onedeploy: warning: <file> holds the token and can be read by others than
  its owner: chmod 600 <file>` when the client file or the `token_file` the
  token was taken from can be read by its group or by anybody.

The master and the agent do not use these: they read their own
configuration files ([`server.yaml`](/server#keys),
[`agent.yaml`](/agent#configuration)).

## Output

- **Text** is the default: tables with a header line, or the layout of a
  plan, a status, a log. Times are UTC, `2006-01-02 15:04:05` in tables
  (`agent history` and `server token list` print RFC 3339). An empty list
  prints one line such as `no audit entries`.
- **JSON**: every listing and show command has `-o json` / `--output json`
  (`agent history` and `server token list` only the long form). It prints the
  JSON the [API](/api) answered, indented, as it is: the field names are those
  of [the OpenAPI document](/api#the-reference). `state get` prints YAML, a
  [state document](/state).
- **Escaping.** Text output never passes control or invisible characters
  that came from the master to the terminal: a name, a commit subject or a
  module's log line holding `ESC` is printed as `\x1b`, a right-to-left
  override (U+202E) as `\u202e`, a line break inside a table cell as `\n`.
  JSON output is not escaped beyond JSON's own rules.
- **Names** of products, environments and agents are checked before the
  request is sent: a bad name is exit `2` and no call is made.
- **`--limit`** of a client listing (`releases`, `plans`, `deployments`,
  `history`, `audit`) is 1 to 1000, default 50; anything else is exit `2`.
  `agent history --limit 0` shows the whole journal.

## Scripts and CI

- Use `--yes` with `apply`, `rollback` and `retry`. Without it the command
  asks `Apply plan <id> to <product>/<env>? [y/N]` on stderr and reads the
  answer from stdin; when stdin is not a terminal it exits `2` before it
  calls the master. Note that `/dev/null` counts as a terminal: with
  `< /dev/null` the command asks, reads nothing and exits `1` with `not
  applied`.
- An interrupt (Ctrl-C) of `apply`, `rollback`, `retry` or `logs -f` stops
  only the following: the deployment goes on on the master. `onedeploy logs
  <id> -f` follows it again.
- `release push` exits `0` both for a new release and for one the master
  already has (`already known as release <n>`).

## Commands

The commands below are grouped by what they are for. The list is the
command tree of `onedeploy` itself; a test fails when a command is missing
here.

## Run the master

### onedeploy server

```
onedeploy server [-c file]
```

The master keeps the state of every environment, decides what is deployed
and tells the agents what to do. "onedeploy server" runs it: it reads the
configuration, opens the database `<paths.data>/onedeploy.db`, fails the
tasks a previous run left without an answer, listens on the listen address
(with TLS unless tls is off), continues the deployments a previous run
left running, and serves the API until it gets SIGINT or SIGTERM. Then it
stops gracefully: it waits for the calls in flight and leaves a deployment
that runs as running, to be continued by the next start.

Its configuration is a YAML file, by default /etc/onedeploy/server.yaml for
root and $HOME/.config/onedeploy/server.yaml for anybody else. It logs to
stderr and, when log.dir is set, also to `<log.dir>/onedeploy-server.log`
(text or json, as log.format says). Tokens and Authorization headers are
never logged.

One master per database: while it runs, it holds a lock on
`<paths.data>/onedeploy.db.lock`, and a second "onedeploy server" on the same
database does not start. "server validate" and "server token ..." do not
take the lock: tokens can be made while the master runs.

| Flag | Meaning |
|---|---|
| `-c, --config string` | path of the master's configuration file (default /etc/onedeploy/server.yaml for root, else $HOME/.config/onedeploy/server.yaml) |

Exit codes: 0 stopped by a signal, 1 the master cannot start (the log directory, the lock, the database, the listen address or the TLS files) or failed, 2 a usage error or a configuration file that is missing, cannot be read or is invalid.

```sh
onedeploy server
onedeploy server -c ./server.yaml
onedeploy server validate -c ./server.yaml
onedeploy server token create --kind user --name alice
```

### onedeploy server validate

```
onedeploy server validate
```

Reads the configuration file (-c, default: the standard place for the
current user) as a strict document and prints OK, the file, the products
with their environments and the secrets provider. Unknown keys, a missing
tls, a bad duration, a bad name, a wrong "after", an unknown secrets
provider, a token file of the provider or a password or CA file of a
product's registry section that is missing or cannot be read, a bad
`registry.description`, a `release` other than `auto` or `approve`,
`release: auto` without a registry section, and an unknown kind in
`notify.on` are errors; a token file of the provider or a password file
that its group or anybody can read, and an enabled notify whose command is
not found, are warnings. Every product gets a line `release: auto|approve`;
a product with a registry section gets a line `registry:
<description>:latest every <interval>, wait <wait>`:

```text
OK ./server.yaml
  product crafter: production, testing
    release: auto
    registry: registry.example.internal/crafter/deploy-config:latest every 30s, wait 10m0s
  secrets: none
```

The files named by tls are not opened, and neither the provider, the
registry nor any agent is contacted.

Exit codes: 0 the configuration is valid, 2 it is not or cannot be read.

```sh
onedeploy server validate
onedeploy server validate -c ./server.yaml
```

### onedeploy server token

```
onedeploy server token
```

Tokens authenticate people (user), agents (agent) and the builder of a
product, which may only send its reports of builds (publisher). The commands open the database of the master,
`<paths.data>/onedeploy.db` of its configuration, directly: the master does not
have to be running. A token is shown once, when it is created; only its
SHA-256 hash is stored.

```sh
onedeploy server token create --kind user --name alice
onedeploy server token list
onedeploy server token revoke 3
```

### onedeploy server token create

```
onedeploy server token create
```

Creates a token and prints its plain text alone on stdout, so that a script
can capture it; a note on stderr says it is shown only once. Only the hash is
stored.

A `publisher` token may only send the builder's reports of its product
(`POST /api/v1/products/<product>/builds/report`, see [the builder's
report](/release-document#the-builders-report)); pushing a release and
`release check` take a `user` token.

| Flag | Meaning |
|---|---|
| `--kind string` | kind of the token: user, agent or publisher |
| `--name string` | user name, agent name, or product of a publisher |
| `--serve stringArray` | `<product>/<environment>` the agent may serve (agent only, repeatable) |

Exit codes: 0 ok, 1 the database failed, 2 a usage or configuration error.

```sh
onedeploy server token create --kind user --name alice
onedeploy server token create --kind agent --name web-1 --serve crafter/testing --serve crafter/production
onedeploy server token create --kind publisher --name crafter
```

### onedeploy server token list

```
onedeploy server token list
```

Lists every token, revoked ones included: id, kind, name, the pairs an agent
may serve, when it was created and when it was revoked. Neither the plain text
of a token nor its hash is ever shown.

| Flag | Meaning |
|---|---|
| `--output string` | output format: text or json (default "text") |

```sh
onedeploy server token list
onedeploy server token list --output json
```

### onedeploy server token revoke

```
onedeploy server token revoke <id>
```

Revokes the token with the id that "token list" shows. The token stops
working at once. Revoking an agent token also deletes the agent of that name
and the services it reported. An unknown or already revoked id is an error.

Exit codes: 0 ok, 1 the id is unknown or already revoked, 2 a usage error.

```sh
onedeploy server token revoke 3
```

## Run an agent

### onedeploy agent

```
onedeploy agent
```

The agent runs on every host that services are deployed to. It registers
with the master, waits for tasks by long poll, runs them one at a time with
the deploy modules of the host, keeps its own state on disk and reports the
state of its services. It runs until it gets SIGINT or SIGTERM; a task that
runs then is stopped and reported as failed.

Its configuration is a YAML file, by default /etc/onedeploy/agent.yaml for
root and $HOME/.config/onedeploy/agent.yaml for anybody else. It logs to
stderr and, when log.dir is set, also to `<log.dir>/onedeploy-agent.log`.

| Flag | Meaning |
|---|---|
| `-c, --config string` | path of the agent's configuration file (default /etc/onedeploy/agent.yaml for root, else $HOME/.config/onedeploy/agent.yaml) |

Exit codes: 0 stopped by a signal, 1 the agent failed, 2 the configuration is invalid.

```sh
onedeploy agent
onedeploy agent -c ./agent.yaml
onedeploy agent validate
onedeploy agent history --limit 20
```

### onedeploy agent validate

```
onedeploy agent validate
```

Reads the agent's configuration file (-c, default: the standard place for
the current user) as a strict document and the token file it names, then
prints OK, the file, the name of the agent, the products and environments
it serves, its secrets provider, and every module found in the modules
directory with its version. A token file of the secrets provider that is
missing or cannot be read is an error. A file in the modules directory that
is not a usable module is listed as a warning, and so are a token file (the
agent's or the secrets provider's) that its group or anybody can read and
the number of task results the master refused for good (kept as
`<paths.state>/tasks/<id>.refused` for a person to look at). Neither the
master nor the secrets provider is contacted and no token is ever printed.

Exit codes: 0 the configuration is valid, 2 it is not or cannot be read.

```sh
onedeploy agent validate
onedeploy agent validate -c ./agent.yaml
```

### onedeploy agent history

```
onedeploy agent history
```

Prints the agent's journal, `<paths.state>/journal.log`, newest first: one line
for every release and remove the agent carried out, successful or not, with
the version and commit before and after and the deployment it belonged to.
A slot of a `keep_versions` service is shown as `<service>@<slot>` in the
SERVICE column (in the JSON output it is the separate field `slot`).
The journal is read from disk; the agent does not have to be running. When
the journal exceeds 10 MB it is renamed to journal.log.1 (one generation is
kept); both files are read.

| Flag | Meaning |
|---|---|
| `--limit int` | show at most this many entries; 0 shows all (default 50) |
| `--output string` | table or json (default "table") |

Exit codes: 0 ok, 1 the journal cannot be read, 2 a usage or configuration error.

```sh
onedeploy agent history
onedeploy agent history --limit 10
onedeploy agent history --output json
```

## Releases

### onedeploy release

```
onedeploy release
```

A release is a document: the product file and the versions of the images
the services follow. The master keeps every release, numbered per
product, and says how each was made.

A product with a registry section in the master's configuration has its
set read from the registry: the description image
`<registry.description>:latest` and the images its services follow. The
master looks at it every `registry.interval` and when asked by `release
check`. `release next` shows what the registry holds against the last
release and `release create` makes a release of it. `release push` gives the
master a document written by hand; one that cannot be a release is refused
and not stored. See [what the
master reads in the registry](/release-document#what-the-master-reads-in-the-registry).

A client command: the master and the token come from [the usual places](#connecting-to-the-master).

```sh
onedeploy release push -f release.yaml
onedeploy release check crafter
onedeploy release next crafter
onedeploy release create crafter
onedeploy release show crafter latest
```

### onedeploy release push

```
onedeploy release push -f <file> [product]
```

Sends a release document to the master, which checks it and stores it as
the next release of the product. The product is the argument, else the
product key of the document. A document the master already has (the same
content) is not stored again.

Prints `release <n> of <product> accepted`, or `already known as release
<n>`. A document that cannot be a release (it does not parse, or it is of
another product) is refused and not stored, and takes no number: the
command prints `release of <product> refused: <reason>` and exits 1.

In a product with `release: auto` a document pushed by hand is followed,
at the next look, by a release of what the registry holds: the set is
compared with the last release, whoever made it, unless a build is
recorded as not done (see [when a release is
made](/release-document#when-a-release-is-made)).

It takes a user token: a publisher token may only send the builder's
report (the master answers 403).

A client command: the master and the token come from [the usual places](#connecting-to-the-master).

| Flag | Meaning |
|---|---|
| `-f, --file string` | the release document; - reads stdin |

Exit codes: 0 accepted or already known, 1 refused or the call failed, 2 a usage or configuration error.

```sh
onedeploy release push -f release.yaml
cat release.yaml | onedeploy release push -f - crafter
```

### onedeploy release check

```
onedeploy release check <product>
```

Asks the master to read the [set of the
product](/release-document#what-the-master-reads-in-the-registry) in the
registry now (the description image `<registry.description>:latest` and
the images its services follow), instead of at its next
`registry.interval` (the "ping"). The master answers at once and looks in the background. Nothing
is lost if the ping is: the master looks every `registry.interval` anyway.

A product without a registry section takes releases only by `release
push`: the master answers 409 (`product flat683 has no registry section:
releases come only by "onedeploy release push"`). It takes a user token: a
publisher token may only send the builder's
[report](/release-document#the-builders-report), which makes the master
look anyway.

Prints `asked the master to check <ref> now`.

A client command: the master and the token come from [the usual places](#connecting-to-the-master).

| Flag | Meaning |
|---|---|
| `-o, --output string` | output format: text or json (the API's JSON, indented) (default "text") |

Exit codes: 0 asked, 1 the call failed (also: an unknown product, one without a registry section), 2 a usage or configuration error.

```sh
onedeploy release check crafter
onedeploy release check crafter --output json
```

### onedeploy release next

```
onedeploy release next <product>
```

Looks at the registry through the master and shows the set of the product
(the images its services follow and the description image) beside the last
release: for every image its version and commit in the release and in the
registry, `new` where they differ or the release lacks the image (not for
an image the registry holds no version of yet). A row is
named by the last element of the image's path; rows that would share a name
show the whole ref. `NO RELEASE` stands for a product without a release.
The description is the last row.

```text
               RELEASE 8      IN REGISTRY
api            14  9f8e7d6    15  a1b2c3d, modified tree   new
web            31  9f8e7d6    32  a1b2c3d                  new
deploy-config  4   77aa001    4   77aa001

ready: every build of a1b2c3d is done
create it:  onedeploy release create crafter
```

After an empty line comes why the set cannot be read now, when the look
failed (`registry: <error>; this is the look of <time> UTC`: the set shown
is the one read before), and the [state of the
set](/release-document#the-set) in one line: `ready: ...` (a release can be
made), `nothing new`, `waiting: ...` (an image or a build is not there yet)
or `cannot be made: ...` (the set is unusable). A ready set ends with the
command that makes the release, `onedeploy release create`; `create it
anyway` when automation would not make it now (a build is recorded as not
done, or its report may still come).

A client command: the master and the token come from [the usual places](#connecting-to-the-master).

| Flag | Meaning |
|---|---|
| `-o, --output string` | output format: text or json (the API's JSON, indented) (default "text") |

Exit codes: 0 the master answered (whatever the state of the set), 1 the call failed (also: an unknown product, one without a registry section), 2 a usage or configuration error.

```sh
onedeploy release next crafter
onedeploy release next crafter --output json
```

### onedeploy release create

```
onedeploy release create <product> [--yes]
```

Asks the master to look at the registry, shows what `release next` shows
(without the line that says how to create it) and, after a confirmation,
makes the release of exactly the set shown: when the registry changed in the
meantime the master refuses and says so. It works in either release mode.

A set that is not ready (`nothing new`, `waiting: ...`, `cannot be made:
...`) makes no release and takes no number: the command prints `no release
made: <reason>` and exits 1. A ready set that automation would not make now
(a build is recorded as not done, or its report may still come) is made
after `automation would not make this release: <reason>` and the question:
the person decides.

Without `--yes` the input must be a terminal and the command asks on stderr
`Make a release of <product> from these versions? [y/N]`; anything but `y` or
`yes` is exit 1 and nothing is made. With `--yes`, when the newest look at
the registry failed (the `registry: ...` line under the table), nothing is
made and the command exits 1 with `no release made: the newest look at the
registry failed: <error>; run without --yes to decide from the set of the
last look that worked`: a script cannot weigh that line, a person asked
without `--yes` can. It prints `release <n> of <product>
made`. The release is recorded as made by `create` with the name of the
token (see [making a release by
hand](/release-document#making-a-release-by-hand)).

The release is made of the set the master remembers, under the product's
lock, which a look at the registry also holds: when the registry accepts
the connection and does not answer, the command can wait up to 2 minutes
(the bound of one look) behind that look before the release is made or
refused.

A client command: the master and the token come from [the usual places](#connecting-to-the-master).

| Flag | Meaning |
|---|---|
| `--yes` | do not ask for a confirmation |

Exit codes: 0 the release was made, 1 no release was made (the set is not ready, the answer was not yes, the registry changed, the newest look failed with `--yes`, the call failed), 2 a usage or configuration error (also: no `--yes` and the input is not a terminal).

```sh
onedeploy release create crafter
onedeploy release create crafter --yes
```

### onedeploy release show

```
onedeploy release show <product> <number|latest>
```

Shows one release of a product: how it was made (by automation from a
report or from the versions in the registry, or by a person with `release
create` or `release push`), the commit, its subject, when it was made and
received, the digest of its content, the description image and the
artifacts with their versions. latest is the newest release.

```text
release 9 of crafter  made by automation from the report of a1b2c3d
  commit       a1b2c3d4e5f60718293a4b5c6d7e8f9012345678
  subject      fix login redirect
  created      2026-12-05 10:22:07
  received     2026-12-05 10:22:07
  digest       5b0c…
  description  registry.example.internal/crafter/deploy-config  4 (77aa001)
  artifact     registry.example.internal/crafter/api            15 (a1b2c3d, modified tree)
  artifact     registry.example.internal/crafter/web            32 (a1b2c3d)
```

A client command: the master and the token come from [the usual places](#connecting-to-the-master).

| Flag | Meaning |
|---|---|
| `--document` | print the stored document after the summary |
| `-o, --output string` | output format: text or json (the API's JSON, indented) (default "text") |

Exit codes: 0 ok, 1 the call failed, 2 a usage or configuration error.

```sh
onedeploy release show crafter latest
onedeploy release show crafter 118 --document
onedeploy release show crafter 118 --output json
```

### onedeploy releases

```
onedeploy releases <product>
```

Lists the releases of a product the master keeps, newest first: the number,
how it was made (`report`, `registry`, `create` or `push`), the commit
(first 7 characters), when the release was made and the subject of the
commit. The columns are `NUMBER  MADE  COMMIT  CREATED  SUBJECT`.

A client command: the master and the token come from [the usual places](#connecting-to-the-master).

| Flag | Meaning |
|---|---|
| `--limit int` | show at most this many releases (default 50) |
| `-o, --output string` | output format: text or json (the API's JSON, indented) (default "text") |

Exit codes: 0 ok, 1 the call failed, 2 a usage or configuration error.

```sh
onedeploy releases crafter
onedeploy releases crafter --limit 5 --output json
```

## Plan and apply

### onedeploy plan

```
onedeploy plan <product> <environment> [-f file | --release N|latest | --revision N]
```

Asks the master for a plan of an environment: the target state, what every
agent would do to every service (+ create, ~ update, - remove, = nothing;
"(stops the service)" when the module says the release stops it) and the
checks the plan went through (state, placement, artifact, secrets). The
master asks the agents to check the artifacts and the state of the hosts,
so a plan may take up to check_timeout plus 30 seconds. An agent runs one
task at a time: a plan waits behind a long release the agent runs for
another environment, and when an agent does not answer in time the error
names it and what it runs. A service with `keep_versions` has a line for
each of its slots, `<service>@<slot>`: the slot of the current version, those
of the kept versions, then the slots that drop out.

Without a flag the target is the one [automation](/automation) would bring:
the eligible release (the latest accepted release of the product, or, for
an environment with `after`, the last release verified on that
environment) with the pins of the environment and the latest versions of
the secrets. Applying such a plan does not put the environment on hold.
Such a plan is automation's: while it waits, automation's next plan of the
environment (a new release, a pin, a new secret version) supersedes it, and
so does a pass of automation that finds the environment at its target (a
pin removed again) when the plan's target is not the desired revision; a
plan that repairs drift (its target is the desired revision) is kept.
The target may also come from a release (`--release N`, or `--release
latest` for the latest accepted release, pins applied), from a past
revision (`--revision`) or from a state file (`-f`, for example one written
by "onedeploy state get"; - reads stdin); applying one of those puts the
environment on [hold](#onedeploy-hold).

A plan that passed its checks is ready and is applied with `onedeploy apply
<id>`; one that failed is kept, with what failed. When the target is what
the environment has, no plan is made: "nothing to change". For an
environment with `after`, a service whose version is not the one in the
desired revision of the `after` environment (what it runs now) is warned
about:

```
  warning: service web: version 14 is not what testing runs now (testing runs 12)
```

After the text output, also after "nothing to change", `plan` says on stderr
when the registry holds versions newer than the last release of the product,
as `status` does: `crafter: the registry holds versions newer than release
8: onedeploy release next crafter`. The plan is not made of them; the line
only says that a new release can be made. Nothing is printed with `--output
json`, for a product without a registry section or when the call fails.

A client command: the master and the token come from [the usual places](#connecting-to-the-master).

| Flag | Meaning |
|---|---|
| `-f, --file string` | the target is this state file; - reads stdin |
| `--latest-secrets` | take the latest versions of the secrets |
| `-o, --output string` | output format: text or json (the API's JSON, indented) (default "text") |
| `--release string` | the target is this release (a number, or latest) |
| `--revision int` | the target is this revision of the environment |

Exit codes: 0 the plan is ready or there is nothing to change, 1 the plan failed its checks or the call failed, 2 a usage or configuration error.

```sh
onedeploy plan crafter testing
onedeploy plan crafter production --release 118
onedeploy plan crafter testing --release latest
onedeploy plan crafter testing --revision 40
onedeploy plan crafter testing -f state.yaml
```

### onedeploy plans

```
onedeploy plans [product [environment]]
```

Lists the plans the master keeps, newest first, of every environment, of
one product or of one environment: the id, when it was made, the product
and environment, its source, its status (ready, failed, applying, applied,
stale, superseded or cancelled) and who asked for it ("automation" for a
plan automation built).

A client command: the master and the token come from [the usual places](#connecting-to-the-master).

| Flag | Meaning |
|---|---|
| `--limit int` | show at most this many plans (default 50) |
| `-o, --output string` | output format: text or json (the API's JSON, indented) (default "text") |

Exit codes: 0 ok, 1 the call failed, 2 a usage or configuration error.

```sh
onedeploy plans
onedeploy plans crafter testing
onedeploy plans show 57
onedeploy plans cancel 57
```

### onedeploy plans show

```
onedeploy plans show <id>
```

Shows a plan as "onedeploy plan" printed it, with its current status: the
actions by agent, the checks and the warnings.

A client command: the master and the token come from [the usual places](#connecting-to-the-master).

| Flag | Meaning |
|---|---|
| `-o, --output string` | output format: text or json (the API's JSON, indented) (default "text") |

Exit codes: 0 ok (whatever the status of the plan), 1 the call failed, 2 a usage or configuration error.

```sh
onedeploy plans show 57
onedeploy plans show 57 --output json
```

### onedeploy plans cancel

```
onedeploy plans cancel <id>
```

Cancels a plan that is ready, so that it can no longer be applied. A plan
in any other status cannot be cancelled.

A client command: the master and the token come from [the usual places](#connecting-to-the-master).

Exit codes: 0 cancelled, 1 the plan is not ready or the call failed, 2 a usage or configuration error.

```sh
onedeploy plans cancel 57
```

### onedeploy apply

```
onedeploy apply <plan> [--replace ID] [--yes] [--detach]
```

Applies a plan made by "onedeploy plan": the master starts a deployment that
carries out exactly the stored plan. First every agent prepares its
services at once (nothing running is touched; a failure here changes
nothing and the desired revision stays); then the target becomes the new
desired revision; then the services are released one agent and one service
at a time, removed services last. A failure starts [recovery](/plan-and-apply#deployment-recovery)
when retries are enabled. Replacing a running deployment requires
confirmation of the ID shown in the plan. With `--yes` pass `--replace ID`
as well. The command exits 1 if another deployment supersedes this one.

The command shows the plan and asks `Apply plan <id> to <product>/<env>?
[y/N]` (on stderr; the answer is read from stdin) unless --yes is given.
Without --yes the input must be a terminal. A plan that is not ready (it
failed its checks, was applied, cancelled or became stale) is refused.

Then it prints the id of the deployment and follows its log until the end,
with a summary line: the deployment applied, or where it failed and, for a
failed release, what the module says serves. Stopping the command (Ctrl-C)
stops only the following: the deployment goes on, and `onedeploy logs <id>
-f` follows it again. With --detach the command does not follow.

Applying by hand a plan that is not automation's (made from a file,
`--release`, `--revision`) puts the environment on
[hold](/plan-and-apply#pins-and-hold), so that automation does not take it
back to its release; when this apply did (the environment was not on
hold), the command says:

```
the environment is now on hold (manual apply of plan 57): run "onedeploy resume crafter testing" to give it back to automation
```

The same holds for `rollback` and `retry`, which apply too. A plan of
automation, or one made by `onedeploy plan` without a source, sets no hold.

A client command: the master and the token come from [the usual places](#connecting-to-the-master).

| Flag | Meaning |
|---|---|
| `--replace ID` | confirm which deployment this plan replaces, required with `--yes` for replacement |
| `--detach` | print the id of the deployment and do not follow its log |
| `--yes` | do not ask for a confirmation |

Exit codes: 0 the deployment applied (or started, with --detach), 1 it failed, the plan is not ready, the answer was not yes or the following stopped, 2 a usage or configuration error (also: no --yes and the input is not a terminal).

```sh
onedeploy apply 57
onedeploy apply 57 --yes
onedeploy apply 57 --yes --detach
```

### onedeploy rollback

```
onedeploy rollback <product> <environment> [--to N] [--replace ID] [--yes] [--detach]
```

Asks the master for a plan whose target is the content of a past revision of
the environment, shows it, asks for a confirmation, applies it and follows
the deployment, as "onedeploy apply" does. The result is a new revision
with the source "rollback to N": the history stays linear. The versions of
the secrets are those of revision N.

Without --to the master picks N: the newest revision that a deployment
applied with success, whose content differs from the desired one, and that
is older than the desired revision, or, when the desired revision is itself
a "rollback to M", older than M. A revision whose deployment failed or still
runs, or that no deployment recorded, is skipped. So after a failed apply
the rollback goes to the last state that worked, and each further rollback
goes one applied state further back, until there is none: then the command
fails with "nothing to roll back to". Any other new revision (a release, a
manual change) starts the walk again from itself. With --to N any revision
of the environment can be named, also a newer one.

When the target is what the environment already has, no plan is made and
the command prints "nothing to change". A plan that failed its checks is
shown and not applied.

The command asks `Apply plan <id> to <product>/<env>? [y/N]` (on stderr;
the answer is read from stdin) unless --yes is given; without --yes the
input must be a terminal. Stopping the command (Ctrl-C) while it follows
stops only the following: the deployment goes on, and `onedeploy logs <id>
-f` follows it again.

A client command: the master and the token come from [the usual places](#connecting-to-the-master).

| Flag | Meaning |
|---|---|
| `--replace ID` | confirm which deployment this plan replaces, required with `--yes` for replacement |
| `--detach` | print the id of the deployment and do not follow its log |
| `--to int` | roll back to this revision (default: the master picks the last one that worked) |
| `--yes` | do not ask for a confirmation |

Exit codes: 0 the deployment applied (or started, with --detach) or there is nothing to change, 1 it failed, there is nothing to roll back to, the plan failed its checks, the answer was not yes or the following stopped, 2 a usage or configuration error (also: no --yes and the input is not a terminal).

```sh
onedeploy rollback crafter production
onedeploy rollback crafter production --to 40
onedeploy rollback crafter testing --yes --detach
```

### onedeploy retry

```
onedeploy retry <product> <environment> [--deployment ID] [--yes] [--detach]
```

Asks the master for a new plan with the target of the last plan of the
environment, which must have failed (its checks, or its deployment), shows
it, asks for a confirmation, applies it and follows the deployment, as
"onedeploy apply" does. The plan is checked anew against the agents, so a
target that failed because of a host can be retried once the host is
fixed. When the last plan did not fail, the command fails with "nothing to
retry".

Use `--deployment ID` to select a failed deployment even after a later
plan. The master refuses a retry during an active deployment or after
a later successful deployment. A confirmed retry starts a new deployment
with its own window and a link to the original. It can verify a restored
target without restarting healthy services.

The command asks `Apply plan <id> to <product>/<env>? [y/N]` (on stderr;
the answer is read from stdin) unless --yes is given; without --yes the
input must be a terminal. Stopping the command (Ctrl-C) while it follows
stops only the following: the deployment goes on, and `onedeploy logs <id>
-f` follows it again.

A client command: the master and the token come from [the usual places](#connecting-to-the-master).

| Flag | Meaning |
|---|---|
| `--deployment ID` | retry this failed deployment of the environment |
| `--detach` | print the id of the deployment and do not follow its log |
| `--yes` | do not ask for a confirmation |

Exit codes: 0 the deployment applied (or started, with --detach) or there is nothing to change, 1 it failed, there is nothing to retry, the plan failed its checks, the answer was not yes or the following stopped, 2 a usage or configuration error (also: no --yes and the input is not a terminal).

```sh
onedeploy retry crafter production
onedeploy retry crafter testing --deployment 44
onedeploy retry crafter testing --yes --detach
```

## Pins and hold

What the operator keeps from automation; see
[pins and hold](/plan-and-apply#pins-and-hold).

### onedeploy pin

```
onedeploy pin <product> <environment> <service> <version>
```

Pins a service of an environment to an artifact version: a rule the master
keeps for the environment, not part of any state. Whenever the target of
the environment is derived from a release (a plan from the latest release
or from --release, and automation), the service gets the pinned version
instead of the release's; the plan says so with a warning `service <name>:
pinned to version <v>`. A pin of a service the release does not have is
ignored, with a warning. Plans from a state file, a revision, a retry or a
rollback name exact versions and are not affected.

A pin replaces the service's earlier pin. The service need not be in any
release yet. Setting a pin makes automation reconcile the environment, so
a pin is also a short way to set a version without a file. `onedeploy
unpin` removes it.

The version is checked as an artifact version: not empty, no whitespace or
control characters, at most 128 characters; one that begins with "-"
(refused by the master) must follow `--` to be taken as an argument.

A client command: the master and the token come from [the usual places](#connecting-to-the-master).

| Flag | Meaning |
|---|---|
| `-o, --output string` | output format: text or json (the API's JSON, indented) (default "text") |

Exit codes: 0 ok, 1 the call failed (also: a bad version, an environment the master does not know), 2 a usage or configuration error.

```sh
onedeploy pin crafter production web 12
onedeploy pin crafter testing web 1.4.2 --output json
```

### onedeploy unpin

```
onedeploy unpin <product> <environment> <service>
```

Removes the pin of a service of an environment: targets derived from a
release take the release's version of the service again, and automation
reconciles the environment. A service that was not pinned is not an error:
the command says so and exits 0.

A client command: the master and the token come from [the usual places](#connecting-to-the-master).

| Flag | Meaning |
|---|---|
| `-o, --output string` | output format: text or json (the API's JSON, indented) (default "text") |

Exit codes: 0 ok, 1 the call failed, 2 a usage or configuration error.

```sh
onedeploy unpin crafter production web
```

### onedeploy pins

```
onedeploy pins <product> <environment>
```

Lists the pins of an environment by service: the version, the name of the
token that set the pin and when (UTC).

```
SERVICE  VERSION  BY     PINNED
web      12       alice  2026-12-03 10:14:02
```

A client command: the master and the token come from [the usual places](#connecting-to-the-master).

| Flag | Meaning |
|---|---|
| `-o, --output string` | output format: text or json (the API's JSON, indented) (default "text") |

Exit codes: 0 ok, 1 the call failed, 2 a usage or configuration error.

```sh
onedeploy pins crafter production
onedeploy pins crafter production --output json
```

### onedeploy hold

```
onedeploy hold <product> <environment> [--reason text]
```

When retries are enabled, pauses the active deployment at the next step boundary. Its deadline,
retry wait and reminders freeze when the master accepts the hold.
This also works if a manual deployment already holds automation.

Puts an environment on hold: automation builds and applies no plans for it.
Releases are still accepted and shown, and manual plans and applies work
as always. The holder is the name of your token. An environment on hold
already stays as it is, with its first holder and reason: the command says
so and exits 0.

Applying by hand a plan that is not automation's (`plan -f`, `--release`
or `--revision`, `rollback`, `retry`) puts the environment on hold by
itself, with the reason `manual apply of plan <id>`: otherwise automation
would take the environment back to its release at once. A plan made
without a source (`onedeploy plan <product> <environment>`) has
automation's target and sets no hold when applied.
`onedeploy resume` gives the environment back to automation; `onedeploy
status` shows the hold.

```
crafter/production is on hold (by alice: db migration)
```

A client command: the master and the token come from [the usual places](#connecting-to-the-master).

| Flag | Meaning |
|---|---|
| `-o, --output string` | output format: text or json (the API's JSON, indented) (default "text") |
| `--reason string` | why the environment is on hold (shown by status); at most 256 characters |

Exit codes: 0 ok (also: on hold already), 1 the call failed, 2 a usage or configuration error.

```sh
onedeploy hold crafter production --reason "db migration"
onedeploy hold crafter testing
```

### onedeploy resume

```
onedeploy resume <product> <environment> [--yes]
```

Resumes a paused deployment. A separate automation hold stays in place
until you run `resume` again after the manual deployment.

Otherwise takes an environment off hold, so that automation plans and applies for it
again. First the command shows what automation will do once resumed, by
the rules of its passes (see [hold and pins](/automation#hold-and-pins)),
with the plan it would act on (rendered as `onedeploy plan` does), in one
line after `automation: `:

```text
automation: automation will apply this plan of release 5 (deploy: auto)
automation: automation will leave this plan of release 5 ready for a person (deploy: approve)
automation: plan 12 of release 5 already waits for a person: onedeploy apply 12
automation: automation would change nothing
automation: the environment is at automation's target (release 5); automation acts on a new release or pin only: to repair the hosts, onedeploy plan crafter testing
automation: release 5 failed to deploy here; automation will not apply it again: onedeploy retry crafter testing, or wait for a new release
automation: the plan of release 5 fails its checks (artifact): automation applies nothing
automation: automation waits: no release has been verified on testing yet
automation: automation waits: the secrets provider cannot be read
```

The plan is shown for the first three and for a plan that fails its
checks, never for a target automation will not apply. Then the command
asks `resume automation of <product>/<environment>? [y/N]` (on stderr; the
answer is read from stdin); it asks also when the environment deploys on
its own (`deploy: auto`). Only after a yes is hold cleared, and automation
then reconciles the environment at once; the last line says what it will
do, as the master says once hold is cleared (also with `--yes`):

```text
automation of crafter/testing resumed: release 5 failed to deploy here; automation will not apply it again: onedeploy retry crafter testing, or wait for a new release
```

Without --yes the input must be a terminal:

```
onedeploy: resume asks for confirmation: run it in a terminal or pass --yes
```

With --yes the command neither shows the plan nor asks; its one line is
the last line above. An environment
that is not on hold has nothing to resume: the command says so and exits
0. With `--output json` it prints the API's answers: the answer of the
question, with its plan, then the answer of the confirmation.

A client command: the master and the token come from [the usual places](#connecting-to-the-master).

| Flag | Meaning |
|---|---|
| `-o, --output string` | output format: text or json (the API's JSON, indented) (default "text") |
| `--yes` | do not show the plan and do not ask for a confirmation |

Exit codes: 0 resumed (or nothing to resume), 1 the call failed or the answer was not yes, 2 a usage or configuration error (also: no --yes and the input is not a terminal).

```sh
onedeploy resume crafter production
onedeploy resume crafter testing --yes
```

## Look at environments and deployments

### onedeploy status

```
onedeploy status [product [environment]]
```

A running deployment shows its attempt, wait or pause. The detail
includes the last error, time left, next retry and progress by unit.
An explicit pause and a separate automation hold each show their reason.

Without arguments, lists every environment the master knows; with a product,
the environments of that product: the deploy mode, the desired revision and
its source, the sync ("on hold" added when the environment is on hold) and
how many agents of the environment are online.

The sync is "synced" when every agent the desired revision places a service
on has released that service and reports it converged, and no agent of the
environment has a service the desired revision does not place on it;
"applying" while a deployment runs; "empty" before the first revision; "out
of sync" otherwise.

With a product and an environment, shows the detail: the head line with
the last verified release, when there is one, and `HOLD (by <name>:
<reason>)` when the environment is on hold; the line `automation:
<outcome>: ...` with what [automation](/automation#what-status-shows) did
last (applied, waiting for an apply, plan-failed, deploy-failed), so that
you can see why it does nothing, or `automation: at release <n>; the hosts
differ from revision <r> ...` when the environment is at automation's target
but out of sync ([automation acts on a new release
only](/automation#what-automation-does-not-do)), `automation: waiting;
<reason>` when automation can build no plan (no release verified yet on the
environment its `after` names, a target the planner refuses), or
`automation: off (hold)` when the environment is on hold; per agent, its services with
the desired and the actual version, how many instances serve of how many
wanted, `pinned <version>` for a pinned service and, when the service is
not in sync, why (not released; released 14, desired 12; not converged: 1
of 2 serving; status unknown: ...; agent offline, last report ...). Then
the services no agent matches and the services still reported by agents
that no longer serve the environment or are disabled (left). A service
with `keep_versions` has a row for each of its slots, `<service>@<slot>`, and
`pinned <version>` only on the row of the pinned version.

After the text output, for every product shown, `status` says on stderr when
the registry holds versions newer than the last release: `crafter: the
registry holds versions newer than release 8: onedeploy release next
crafter` (`crafter: the registry holds versions and no release is made yet:
onedeploy release next crafter` before the first release). The line is built
of the last look the master remembers: the registry is not asked, and a
product without a registry section, a registry not read yet or a failed call
gives no line. `--output json` prints none.

```
crafter/testing  auto  revision 7 (release 12)  SYNCED  HOLD (by alice: db migration)
  automation: off (hold)
  web-1  online
    web  12 (4c1a0b2)  12 (4c1a0b2)  2/2  pinned 12
```

A client command: the master and the token come from [the usual places](#connecting-to-the-master).

| Flag | Meaning |
|---|---|
| `-o, --output string` | output format: text or json (the API's JSON, indented) (default "text") |

Exit codes: 0 ok, 1 the call failed, 2 a usage or configuration error.

```sh
onedeploy status
onedeploy status crafter
onedeploy status crafter testing
onedeploy status crafter testing --output json
```

### onedeploy state

```
onedeploy state
```

A state is the full desired state of one environment of a product: every
service with its module, artifact, placement, secrets and params. Every
apply records one as the next revision of the environment.

A client command: the master and the token come from [the usual places](#connecting-to-the-master).

```sh
onedeploy state get crafter testing
onedeploy state get crafter testing --release 118 > state.yaml
```

### onedeploy state get

```
onedeploy state get <product> <environment>
```

Prints a state document as YAML: by default the desired revision of the
environment, with --revision a past one, with --release the state the
release would give the environment, without a revision: a draft to edit and
plan with "onedeploy plan -f". A service with `keep_versions` has its
`keep_versions` and its [kept](/state#kept) versions in it.

The state of a release takes the [pins](/plan-and-apply#pins-and-hold) of
the environment, as a plan from the release does. Each pin it took is said
on stderr, never in the document on stdout (so `> state.yaml` stays a clean
state):

```text
service web: pinned to version 12 (release 118 has 14)
the state holds the pinned versions; run "onedeploy unpin crafter testing <service>" first to get the release's own
```

A file planned with `plan -f` keeps the pinned versions as exact ones: a
later unpin does not change them.

A client command: the master and the token come from [the usual places](#connecting-to-the-master).

| Flag | Meaning |
|---|---|
| `--release int` | print the state this release would give (a draft without a revision) |
| `--revision int` | print the state of this revision |

Exit codes: 0 ok, 1 the call failed (also: nothing applied yet), 2 a usage or configuration error.

```sh
onedeploy state get crafter testing
onedeploy state get crafter testing --revision 40
onedeploy state get crafter testing --release 118 > state.yaml
```

### onedeploy history

```
onedeploy history <product> <environment>
```

Shows the revisions of an environment, newest first: the number, when it was
recorded, its source, who applied it, the deployment that recorded it and
how it ended, then one line per service that changed from the previous
revision (+ created, ~ updated, - removed; a version with the first 7
characters of its commit; for a service with `keep_versions`, the kept
versions when they changed: `kept 7, 6 (was 6, 5)`).

With --service only the revisions that changed that service are shown, with
only its line: which versions and commits of the service were here, and
when.

A client command: the master and the token come from [the usual places](#connecting-to-the-master).

| Flag | Meaning |
|---|---|
| `--limit int` | show at most this many revisions (default 50) |
| `-o, --output string` | output format: text or json (the API's JSON, indented) (default "text") |
| `--service string` | only the revisions that changed this service |

Exit codes: 0 ok, 1 the call failed, 2 a usage or configuration error.

```sh
onedeploy history crafter testing
onedeploy history crafter testing --service dev
onedeploy history crafter testing --output json
```

### onedeploy deployments

```
onedeploy deployments [product [environment]]
```

Lists the deployments the master keeps, newest first, of every environment,
of one product or of one environment: the id, the product/environment, the
plan it applied, its status (running, applied, failed or superseded), the stage it is
in or failed in (prepare or release), the revision it recorded ("-" when
none: it failed while preparing), who applied it, when it started and when
it finished.

`onedeploy deployments show <id>` shows one deployment with its steps.

A client command: the master and the token come from [the usual places](#connecting-to-the-master).

| Flag | Meaning |
|---|---|
| `--limit int` | show at most this many deployments (default 50) |
| `-o, --output string` | output format: text or json (the API's JSON, indented) (default "text") |

Exit codes: 0 ok, 1 the call failed, 2 a usage or configuration error.

```sh
onedeploy deployments
onedeploy deployments crafter testing --limit 10
onedeploy deployments show 12
```

### onedeploy deployments show

```
onedeploy deployments show <id>
```

Shows a deployment: the environment, the plan, the status and the stage, the
revision it recorded, who applied it and when, the error when it failed;
then each attempt with its task IDs, steps and results. Links show which
deployment this one retries, replaces or was replaced by. Each step shows the stage, the kind (prepare, release or
remove), the agent and the service (`<service>@<slot>` for a slot of a
service with `keep_versions`), the status (pending, running, done,
failed or skipped), what serves after a failed release (previous, target,
mixed or none, as the module said) and the error.

A client command: the master and the token come from [the usual places](#connecting-to-the-master).

| Flag | Meaning |
|---|---|
| `-o, --output string` | output format: text or json (the API's JSON, indented) (default "text") |

Exit codes: 0 ok (whatever the status of the deployment), 1 the call failed, 2 a usage or configuration error.

```sh
onedeploy deployments show 12
onedeploy deployments show 12 --output json
```

### onedeploy logs

```
onedeploy logs <deployment> [-f]
```

Shows the log of a deployment as the master stored it: the lines of the
deployer (each step started, done or failed, and how the deployment ended)
and the output of the modules the agents ran. Each line is

  <time, UTC>  `<agent>`  `<service>`  `<text>`

with the agent and the service only on the lines that have them; a slot
of a service with `keep_versions` is `<service>@<slot>`. The
master keeps the logs for `log.max_age` (90 days by default, see [the
master](/server#keys)) after the deployment ended; an older log is answered
with

```text
the log of deployment 12 was removed after 90d
```

With -f the command follows the same deployment through retries and pauses
until it ends, as
"onedeploy apply" does. Stopping it (Ctrl-C) stops only the following: the
deployment goes on. A lost connection to the master is retried for a while
from where the log stood.

A client command: the master and the token come from [the usual places](#connecting-to-the-master).

| Flag | Meaning |
|---|---|
| `-f, --follow` | follow the log until the deployment finished |

Exit codes: 0 ok, 1 the call failed (or following stopped before the end), 2 a usage or configuration error.

```sh
onedeploy logs 12
onedeploy logs 12 -f
```

### onedeploy agents

```
onedeploy agents
```

Lists the agents registered with the master, by name: online or offline
(and disabled), when each was last seen, the version of its onedeploy, the
environments it serves, its labels and its modules.

A client command: the master and the token come from [the usual places](#connecting-to-the-master).

| Flag | Meaning |
|---|---|
| `-o, --output string` | output format: text or json (the API's JSON, indented) (default "text") |

Exit codes: 0 ok, 1 the call failed, 2 a usage or configuration error.

```sh
onedeploy agents
onedeploy agents --output json
onedeploy agents disable web-1
onedeploy agents enable web-1
```

### onedeploy agents disable

```
onedeploy agents disable <name>
```

Disables an agent: it is left out of plans and gets no tasks, as if it
served no environment; what it still reports is shown as left by
"onedeploy status". The agent keeps running and can be enabled again.

A client command: the master and the token come from [the usual places](#connecting-to-the-master).

Exit codes: 0 ok, 1 the call failed (also: no such agent), 2 a usage or configuration error.

```sh
onedeploy agents disable web-1
```

### onedeploy agents enable

```
onedeploy agents enable <name>
```

Enables a disabled agent: it is again part of the environments it serves,
gets tasks and counts in plans.

A client command: the master and the token come from [the usual places](#connecting-to-the-master).

Exit codes: 0 ok, 1 the call failed (also: no such agent), 2 a usage or configuration error.

```sh
onedeploy agents enable web-1
```

### onedeploy audit

```
onedeploy audit [product [environment]]
```

Lists the audit log of the master, newest first, of every environment, of
one product or of one environment. Every call that changes something is in
it: a release push, a plan made or cancelled, a plan applied, an agent
registered, disabled or enabled, also the calls the master refused. The
columns are the time (UTC), who made the call (the name of the token and
its kind: user, agent or publisher), the action (such as plan.apply), the
product/environment ("-" when the call concerned none), the result (ok or
refused) and a detail. Reading the audit log is not itself recorded.

A client command: the master and the token come from [the usual places](#connecting-to-the-master).

| Flag | Meaning |
|---|---|
| `--limit int` | show at most this many entries (default 50) |
| `-o, --output string` | output format: text or json (the API's JSON, indented) (default "text") |

Exit codes: 0 ok, 1 the call failed, 2 a usage or configuration error.

```sh
onedeploy audit
onedeploy audit crafter production --limit 20
onedeploy audit crafter -o json
```

## Documents and modules

### onedeploy validate

```
onedeploy validate <file>...
```

Reads each file as the strict document it is and reports OK or FAIL for it.
The kind is taken from --kind, else guessed from the top-level keys only:
format and artifacts make a release, format and environment make a state,
anything else is a product file (.onedeploy.yaml). A file that is not YAML
fails without a kind.

Without --modules only the document itself is checked. With --modules every
service's params are also checked against the params schema of its module in
that directory: for a product file in every environment (a service in no
environment: with its defaults and own params), for a release in its
embedded product file, for a state in each service.

| Flag | Meaning |
|---|---|
| `--kind string` | kind of the documents: spec, release or state (default: guessed per file) |
| `--modules string` | directory with the modules; when given, params are checked against their schemas (default: $ONEDEPLOY_MODULES, else the platform default) (default "/usr/lib/onedeploy/modules") |

Exit codes: 0 every file is valid, 1 some file is not, 2 bad arguments.

```sh
onedeploy validate .onedeploy.yaml
onedeploy validate release.yaml state.yaml --modules /usr/lib/onedeploy/modules
```

### onedeploy module

```

```

A module is an executable named `onedeploy-<name>` in the modules directory.
It knows one kind of target and does the actual deployment. onedeploy looks
into the directory on every run: copy a module there and the next run can
use it.

```sh
onedeploy module list
```

### onedeploy module list

```
onedeploy module list
```

Lists the modules of the modules directory: the name, the version, the
module protocol version and the description each module gives. A module of
another protocol version is listed as incompatible; a file that does not
answer as a module is reported on stderr.

The directory is --modules, else $ONEDEPLOY_MODULES, else the platform default.

| Flag | Meaning |
|---|---|
| `--modules string` | directory with the modules (default: $ONEDEPLOY_MODULES, else the platform default) (default "/usr/lib/onedeploy/modules") |

Exit codes: 0 ok, 1 a module could not be described or the directory cannot be read.

```sh
onedeploy module list
onedeploy module list --modules ./modules
```

### onedeploy version

```
onedeploy version
```

Prints the version of this onedeploy program on the first line and the
version of the module protocol it speaks on the second. A module must speak
the same protocol version to be used.

Exit codes: 0 always.

```sh
onedeploy version
```
