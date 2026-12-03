---
title: The master
description: The master's configuration file, server.yaml, onedeploy server validate and the tokens.
---

This page describes the master; its commands are added here as they arrive.

The master is configured by a YAML file. By default it is
`/etc/onedeploy/server.yaml` for root and
`$HOME/.config/onedeploy/server.yaml` for anybody else; `-c` / `--config`
names another. Unknown keys are errors that name the key and the line, and a
file with more than one YAML document is an error. Relative paths (`tls.cert`,
`tls.key`, `paths.data`, `log.dir`) are resolved against the directory of the
file.

## A complete example

This is `examples/server.yaml` of the repository:

```yaml
listen: 0.0.0.0:8443
tls:
  cert: /etc/onedeploy/tls/server.crt
  key: /etc/onedeploy/tls/server.key

paths:
  data: /var/lib/onedeploy

log:
  level: info
  dir: /var/log/onedeploy
  format: text

agent_timeout: 90s    # an agent that was silent this long is offline
step_timeout: 15m     # one task of a deployment
check_timeout: 2m     # the checks of one plan

products:
  crafter:
    environments:
      testing:
        deploy: auto
      production:
        deploy: approve
        after: testing
```

## Keys

| Key | Meaning | Default |
|---|---|---|
| `listen` | address the master listens on | `127.0.0.1:8443` |
| `tls` | required: `off`, or a mapping with both `cert` and `key` | none |
| `paths.data` | directory where the master keeps its data | `/var/lib/onedeploy` for root, else `$HOME/.local/state/onedeploy` |
| `log.level` | `debug`, `info`, `warn` or `error` | `info` |
| `log.dir` | directory for log files; empty: stderr only | empty |
| `log.format` | `text` or `json` | `text` |
| `agent_timeout` | an agent silent this long is offline | `90s` |
| `step_timeout` | one task of a deployment | `15m` |
| `check_timeout` | the checks of one plan | `2m` |
| `notify`, `secrets` | kept as written, not checked yet | none |
| `products` | the products, see below | none (may be empty) |

Durations are Go duration strings (`90s`, `15m`) and must be positive.

`tls` must be given as `off` or with `cert` and `key`; the files are not
opened when the file is validated.

### Products

A product name follows the same rule as in the [product file](/product-file):
`^[a-z0-9][a-z0-9-]*$`, at most 40 characters. A product has `environments`
(at least one) and optionally `release`, kept as written and not checked yet.
Each environment has:

- `deploy`: `auto` or `approve` (default `approve`);
- `after`: another environment of the same product, never itself, and the
  chain of `after` must not form a cycle.

## onedeploy server validate

```
onedeploy server validate [-c <file>]
```

Reads the file and prints `OK <file>` followed by the products and their
environments:

```
OK ./server.yaml
  product crafter: production, testing
```

On an invalid or unreadable file it prints the error on stderr and exits
with `2`.

## Tokens

Every caller of the master presents a token. There are three kinds:

| Kind | Name | Used by |
|---|---|---|
| `user` | the name of a person | the client commands of that person |
| `agent` | the name of an agent | one agent; it may serve only the pairs `<product>/<environment>` given when the token is created |
| `publisher` | a product of the configuration | the CI of that product, to publish releases |

A token is `od_` followed by 40 hexadecimal characters. It is shown once,
when it is created; the master stores only its SHA-256 hash, so a lost token
cannot be shown again and must be replaced. The plain text and the hash never
appear in listings, logs or the audit log.

The master keeps its data in a SQLite database, `onedeploy.db` in
`paths.data`. The file is created with mode `0600` in a directory with mode
`0700`; it holds the token hashes and, later, everything else the master
knows. The token commands open this file directly, so the master does not have
to be running; they read the configuration with `-c` / `--config`.

### onedeploy server token create

```
onedeploy server token create --kind user|agent|publisher --name <name> [--serve <product>/<environment>]... [-c <file>]
```

Prints the token alone on stdout, so a script can capture it, and a note on
stderr that it is shown only once.

- `--kind` and `--name` are required. A publisher's `--name` must be a
  product of the configuration; other names follow the usual name rule.
- `--serve` is required for an agent token and not allowed for the others. It
  may be repeated and must name an environment of the configuration.
- The name of a token is unique per kind among the tokens that are not
  revoked.

```
onedeploy server token create --kind agent --name web-1 --serve crafter/testing
```

Usage errors exit with `2`.

### onedeploy server token list

```
onedeploy server token list [--output text|json] [-c <file>]
```

Shows id, kind, name, the pairs of an agent token, the creation time and the
revocation time (UTC, RFC 3339), revoked tokens included. With `--output json`
it prints an array of objects with the keys `id`, `kind`, `name`, `pairs`
(each with `product` and `environment`), `created` and `revoked` (`null` for a
token in use).

### onedeploy server token revoke

```
onedeploy server token revoke <id> [-c <file>]
```

Revokes the token at once. Revoking an agent token also deletes the agent of
that name and the services it reported. An unknown or already revoked id is an
error and exits with `1`.
