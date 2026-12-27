# CLI Reference

```
hago <command> [flags] [args...]
```

---

## `hago run`

Start `hago` on a configuration directory and run until `SIGINT` or `SIGTERM`. On startup, `hago run` applies any pending `.HA_RESTORE` backup and creates a default `configuration.yaml` (with `default_config:`) if the directory is empty.

```sh
hago run [flags] <config-dir>
```

| Flag | Environment variable | Default | Description |
| --- | --- | --- | --- |
| `-demo` | — | `false` | Seed demo entities (`platform: hago_demo`) for testing the UI. |
| `-frontend-dir <dir>` | — | *(embedded)* | Serve a local `hass_frontend` directory instead of the embedded frontend. |
| `-listen <addr>` | `HAGO_LISTEN` | *(from `http:` config, default `:8123`)* | Override the HTTP listen address: `unix:///path`, `tcp://host:port`, or `host:port`. |
| `-listen-mode <octal>` | `HAGO_LISTEN_MODE` | `0660` | Octal file mode for a `unix://` listen socket. |
| `-mobile-app-push` | `HAGO_MOBILE_APP_PUSH` | `false` | Allow outbound `mobile_app` cloud push relay HTTP requests (`1` or `true`). |
| `-pprof <addr>` | `HAGO_PPROF` | *(disabled)* | Serve `net/http/pprof` and `expvar` on `host:port`, `tcp://host:port`, or `unix:///path`. |
| `-update-check` | `HAGO_UPDATE_CHECK` | `false` | Enable opt-in `update.hago` release checks against GitHub Releases every 6 hours (`1` or `true`). |
| `-update-apply` | `HAGO_UPDATE_APPLY` | `false` | Allow in-UI binary self-update when running as a writable binary under systemd (`1` or `true`). Stays notify-only in containers. |

---

## `hago check-config`

Validate `<config-dir>/configuration.yaml` and all included YAML files, matching Home Assistant's `check_config`. Exits `1` if errors are present (or if warnings are present with `-fail-on-warnings`).

```sh
hago check-config [-json] [-fail-on-warnings] <config-dir>
```

| Flag | Default | Description |
| --- | --- | --- |
| `-json` | `false` | Emit structured JSON output instead of plain text. |
| `-fail-on-warnings` | `false` | Exit non-zero if warnings are present. |

---

## `hago migrate-check`

Audit an existing Home Assistant configuration directory for migration readiness to `hago`: checks integrations, `custom_components`, `.storage/*` round-trip compatibility on a temporary copy, YAML / blueprints / automations / scripts, and Jinja2 templates.

```sh
hago migrate-check [-json] [-ha-python <venv>] <config-dir>
```

| Flag | Default | Description |
| --- | --- | --- |
| `-json` | `false` | Emit structured JSON report instead of plain text. |
| `-ha-python <path>` | *(none)* | Path to a Home Assistant Python interpreter or virtualenv to diff rendered templates directly against real Home Assistant. |

---

## `hago check`

Verify that `hago` reads and rewrites `<config-dir>/.storage/*` cleanly without unexpected changes.

```sh
hago check <config-dir>
```

---

## `hago demo`

Run a one-shot demo instance on `<config-dir>`, populate entities for every ported domain, invoke their services, persist state, and exit. (For an interactive demo server, use `hago run -demo <dir>`.)

```sh
hago demo <config-dir>
```

---

## `hago bridge`

Bridge a local UNIX domain socket to a TCP `host:port` target. Used by the air-gapped `zwave-bridge` Quadlet container to expose `zwave-js-ui` (`127.0.0.1:3000`) over a `0600` UNIX socket (`ws+unix://...`) with `Network=none`.

```sh
hago bridge [-mode 0600] unix:///path/to.sock host:port
```

| Flag | Default | Description |
| --- | --- | --- |
| `-mode <octal>` | `0600` | Octal file mode for the UNIX socket. |

---

## `hago zwave-seed`

Extract Z-Wave security keys (S0, S2, and Long Range) from Home Assistant's `<config-dir>/.storage/core.config_entries` and write an initial `settings.json` for `zwave-js-ui`.

```sh
hago zwave-seed [-port /dev/zwave] [-force] <config-dir> <zwave-store-dir>
```

| Flag | Default | Description |
| --- | --- | --- |
| `-port <device>` | `/dev/zwave` | Serial device path inside `zwave-js-ui`. |
| `-force` | `false` | Overwrite an existing `settings.json`. |

---

## `hago version`

Print the `hago` version, build timestamp, and target Home Assistant compatibility version.

```sh
hago version
```
