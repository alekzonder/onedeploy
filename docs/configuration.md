---
title: Configuration
description: Every key of server.yaml and agent.yaml with its type, its default and what it does, on one page.
---

This page lists every key of the two configuration files, the master's
`server.yaml` and the agent's `agent.yaml`. The pages of [the
master](/server#the-configuration-file) and [the agent](/agent#configuration)
explain them with examples; complete files are `examples/server.yaml` and
`examples/agent.yaml` of the repository.

Rules shared by both files:

- An unknown key is an error that names the key and its line; a file with
  more than one YAML document is an error.
- Relative paths are taken from the directory of the file.
- Durations are Go durations (`30s`, `15m`, `1h`) and must be positive;
  `log.max_age` also takes days (`90d`) and `0`.
- `<product>` and `<environment>` stand for names, which follow the [name
  rules](/product-file#names).
- Files that hold a token or a password are read when the program starts;
  keep them `0600`, else the start and `validate` warn.

A test of the repository walks the keys of both files and fails when one
is missing here.

## server.yaml

The master, `onedeploy server`. Default place: `/etc/onedeploy/server.yaml`
for root, `$HOME/.config/onedeploy/server.yaml` for anybody else; `-c`
names another. `onedeploy server validate` checks it.

| Key | Type | Default | Meaning |
|---|---|---|---|
| `listen` | `host:port` | `127.0.0.1:8443` | The address the master listens on; port `0` lets the system pick one (the log names it). |
| `tls` | `off`, or a mapping | required | `off` serves plain HTTP (loopback, tests, a network you trust); else `cert` and `key`, both required. |
| `tls.cert` | path | none | The PEM certificate of the master. |
| `tls.key` | path | none | Its PEM private key. |
| `paths.data` | path | `/var/lib/onedeploy` for root, else `$HOME/.local/state/onedeploy` | The directory of the database `onedeploy.db` and its lock. |
| `log.level` | `debug`, `info`, `warn`, `error` | `info` | What the master logs; `debug` adds a line per request. |
| `log.dir` | path | empty: stderr only | Also log to `<log.dir>/onedeploy-server.log`. |
| `log.format` | `text`, `json` | `text` | The format of the log lines. |
| `log.max_age` | duration or days, or `0` | `90d` | How long the logs of deployments and tasks are kept after they ended; `0` keeps them; see [retention](/server#retention). |
| `agent_timeout` | duration | `90s` | An agent silent this long is offline; the heartbeat is a third of it. |
| `step_timeout` | duration | `15m` | The longest one task of a deployment may take. |
| `check_timeout` | duration | `2m` | The longest the checks of one plan may take. |
| `retry.enabled` | boolean | `true` | Retry failed deployment attempts. |
| `retry.timeout` | duration | `12h` | Time available from the first failure. |
| `retry.intervals` | nonempty list of durations | `[30s, 1m, 2m, 5m, 10m, 15m]` | Waits after successive failed attempts. The last wait repeats. |
| `retry.notify_after` | duration | `5m` | Delay before the first warning. |
| `retry.remind_every` | duration | `1h` | Time between reminders while the problem stays the same. |
| `notify.enabled` | boolean | `false` | Send [notifications](/notifications) through onenotify. |
| `notify.command` | name or path | `onenotify` | onenotify: a name looked up in `PATH`, or a path; not found while enabled is a warning. |
| `notify.config` | path | onenotify's default | onenotify's configuration file (`--config`). |
| `notify.channels` | list of strings | every enabled channel | The channels to send to (`--channel`). |
| `notify.tags` | list of strings | none | Tags of every message (`--tag`). |
| `notify.on` | list of kinds | all nine | The kinds to send: `release-failed`, `plan-ready`, `plan-failed`, `apply-succeeded`, `apply-failed`, `apply-recovering`, `apply-superseded`, `agent-offline`, `agent-online`. |
| `secrets.provider` | `openbao` | none: no provider | The [secrets](/secrets) provider; without the section a service with secrets cannot be planned. |
| `secrets.interval` | duration | `60s` | How often the master looks at the latest versions of the secrets the desired revisions name, and reconciles an environment whose secret has a new version. |
| `secrets.params.addr` | URL | required | OpenBao, `https://` (`http://` to another host is a warning). |
| `secrets.params.token_file` | path | required | The master's OpenBao token, on one line; it may read metadata only. |
| `secrets.params.mount` | string | `kv` | The mount of the KV version 2 engine. |
| `secrets.params.ca_file` | path | the system's CAs | A PEM CA of OpenBao's certificate. |
| `secrets.params.path` | template | `onedeploy/{product}/{environment}/{service}/{name}` | The path of a secret in OpenBao; must contain `{name}`. |
| `products` | mapping | none | The products the master serves; only these can be planned, have agents and take releases. |
| `products.<product>.release` | `auto`, `approve` | `approve` | Whether the master makes the releases of the sets it reads in the registry by itself (`auto`) or a person makes them (`approve`), see [when a release is made](/release-document#when-a-release-is-made); with `auto` a set that cannot make a release is notified (`release-failed`). An empty or null value (`release:`, `release: ~`) is `approve`. Another value: `release "sometimes": must be auto or approve`; a mapping: `release must be auto or approve; the registry is described by the registry section`; `auto` without `registry`: `release: auto needs the registry section: without it releases come only by "onedeploy release push"`. |
| `products.<product>.registry.description` | `host[:port]/path` | none: only `release push` | The description image in a docker registry, without a scheme, a tag or a digest; the master reads the set of `<description>:latest`, see [what the master reads in the registry](/release-document#what-the-master-reads-in-the-registry). Required in the section (`registry.description is required`); a bad one: `registry.description ref "<ref>": ...`. |
| `products.<product>.registry.interval` | duration, at least `5s` | `30s` | How often the master reads the set (`registry.interval "1s": must be at least 5s`). |
| `products.<product>.registry.wait` | duration, at least `5s` | `10m` | How long the master waits for the report of a build of versions no report named, and how long a clean report is in force from its arrival (`registry.wait "0s": must be at least 5s`). Keep it longer than the longest run of the builder from its first push to its report (else automation releases a part of a run without the report) and shorter than the pause between the end of one run and the first push of the next (else the report of a run releases images of the next one); a product whose runs do not fit uses `release: approve`, see [choosing the wait](/release-document#choosing-the-wait). |
| `products.<product>.registry.username` | string | none | The user of the registry of the description; together with `password_file` (`registry.username and registry.password_file go together: give both or neither`). |
| `products.<product>.registry.password_file` | path | none | That registry's password, on one line; read at start and at `server validate`. |
| `products.<product>.registry.ca_file` | path | the system's CAs | A PEM CA of that registry's certificate, https only (`registry.ca_file is only for https; <ref> is on a loopback host, reached by http`). |
| `products.<product>.environments.<environment>.retry.enabled` | boolean | `retry.enabled` | Retry failed deployment attempts. |
| `products.<product>.environments.<environment>.retry.timeout` | duration | `retry.timeout` | Time available from the first failure. |
| `products.<product>.environments.<environment>.retry.intervals` | nonempty list of durations | `retry.intervals` | Waits after successive failed attempts. The last wait repeats. |
| `products.<product>.environments.<environment>.retry.notify_after` | duration | `retry.notify_after` | Delay before the first warning. |
| `products.<product>.environments.<environment>.retry.remind_every` | duration | `retry.remind_every` | Time between reminders while the problem stays the same. |
| `products.<product>.environments.<environment>.deploy` | `auto`, `approve` | `approve` | Whether [automation](/automation#auto-and-approve) applies its plans or leaves them for `onedeploy apply`. |
| `products.<product>.environments.<environment>.after` | environment | none | The environment gets only releases [verified](/automation#after-and-the-verified-release) on this one; no cycles. |
| `products.<product>.environments.<environment>.require_deploy_config` | boolean | false | Require a [complete deploy-config](/configuration#complete-deploy-config) before deploying. Requires `registry.description`. |

### Deployment retries

Each environment inherits the master settings field by field. An environment
that specifies `intervals` replaces the whole list. The master saves the
effective policy when the deployment starts. Changes to the file apply to
future deployments. For example, to shorten the window for testing and
disable retries for production, use the following settings.

```yaml
retry:
  timeout: 6h
products:
  crafter:
    environments:
      testing:
        retry: {timeout: 30m, intervals: [15s, 1m]}
      production:
        retry: {enabled: false}
```

See [deployment recovery](/plan-and-apply#deployment-recovery) for the
schedule and how to pause a deployment.

### Complete deploy-config

Set `require_deploy_config: true` for each environment that must receive only
a complete [versioned manifest](/release-document#complete-deploy-config).
Use onebuilder 0.4.0 or later with `release_manifest: true` on its final Docker
build. Upgrade the master, agents and Docker modules together before switching
on the option. Keep existing products on the default until their builder is ready.

```yaml
products:
  crafter:
    release: auto
    registry:
      description: registry.example.org/crafter/deploy-config
      wait: 20m
    environments:
      testing: {deploy: auto, require_deploy_config: true}
      production: {deploy: approve, after: testing, require_deploy_config: true}
```

With this configuration `registry.wait` controls the warning delay.
No timeout, report or manual approval can substitute for the manifest.
A previous release without proof stays in history. Existing containers
remain in place until an eligible plan is applied. Explicit approval in
production still applies.

## agent.yaml

The agent, `onedeploy agent`, one per host. Default place:
`/etc/onedeploy/agent.yaml` for root, `$HOME/.config/onedeploy/agent.yaml`
for anybody else; `-c` names another. `onedeploy agent validate` checks it.

| Key | Type | Default | Meaning |
|---|---|---|---|
| `name` | name | required | The name of the agent, the one its token was made with. |
| `master` | URL | required | The master, `http://` or `https://`. |
| `token_file` | path | required | The agent's token, on one line. |
| `ca_file` | path | the system's CAs | A PEM CA of the master's certificate. |
| `serves` | list | required | The environments of this host; at least one, none repeated; each must be allowed by the token. |
| `serves[].product` | name | required | The product of one entry. |
| `serves[].environment` | name | required | Its environment. |
| `labels` | mapping of strings | none | What services select hosts by (`where`). |
| `paths.modules` | path | `$ONEDEPLOY_MODULES`, else `/usr/lib/onedeploy/modules` | The modules directory. |
| `paths.state` | path | `/var/lib/onedeploy-agent` for root, else `$HOME/.local/state/onedeploy-agent` | The agent's own files: its records, the secret files, the journal. |
| `secrets.provider` | `openbao` | none: no provider | Where the agent reads the values of secrets; without it a task that needs a secret file the host does not have fails. |
| `secrets.params.addr` | URL | required | OpenBao, `https://` (`http://` to another host is a warning). |
| `secrets.params.token_file` | path | required | The agent's OpenBao token, on one line; it reads values. |
| `secrets.params.mount` | string | `kv` | The mount of the KV version 2 engine. |
| `secrets.params.ca_file` | path | the system's CAs | A PEM CA of OpenBao's certificate. |
| `log.level` | `debug`, `info`, `warn`, `error` | `info` | What the agent logs. |
| `log.dir` | path | empty: stderr only | Also log to `<log.dir>/onedeploy-agent.log`. |
| `log.format` | `text`, `json` | `text` | The format of the log lines. |
| `status_interval` | duration | `30s` | How often the agent reports its services. |
| `poll_wait` | duration | `30s` | The longest wait of one poll for tasks; the master's heartbeat caps it. |

The agent has no `secrets.interval` and no `secrets.params.path`: the master
sends the path of every secret with the task.
