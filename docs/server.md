---
title: The master
description: The master's configuration file, server.yaml, and onedeploy server validate.
---

The master's other commands are described on this page as they arrive.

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
