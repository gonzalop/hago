# hago

`hago` is a reimplementation of [Home Assistant Core](https://www.home-assistant.io/) in Go. It ships as a single static binary or a small Alpine container image, embeds the unmodified upstream Home Assistant Frontend, reads existing Home Assistant configuration directories (`configuration.yaml`, `.storage/*`, Jinja2 templates, SQLite/MariaDB recorder databases), and speaks Home Assistant's WebSocket, REST, and Auth APIs.

`hago` tracks the latest Home Assistant release (currently **2026.12.3**, pinned in [`compat/HA_VERSION`](compat/HA_VERSION)) and is kept in parity as new releases come out. Behavior is verified against real Home Assistant Core via differential golden tests.

Because it is compiled Go with no Python runtime, `hago` starts quickly and uses a fraction of the resources—in real-world use, restarts take a couple of seconds with integrations back up within a few more, CPU usage drops dramatically (for example, from ~20% down to under 2%, often below 1%), and memory stays under ~150 MB.

## Screenshots

| Energy Dashboard | Integrations |
| --- | --- |
| ![Energy Dashboard](docs/images/energy.png) | ![Integrations](docs/images/integrations.png) |

<details>
<summary>More screenshots (System Information, Overview, Climate, Z-Wave, Backups, Storage, Mobile App)</summary>

### System Information
<img src="docs/images/system-info.png" alt="System Information" width="420">

### Overview
![Overview](docs/images/overview.png)

### Climate Control
![Climate Control](docs/images/climate.png)

### Z-Wave
![Z-Wave](docs/images/zwave.png)

### Backups
![Backups](docs/images/backups.png)

### Storage
![Storage](docs/images/storage.png)

### Home Assistant Companion App (iOS)
<img src="docs/images/pool-pump-phone-app.png" alt="Companion App" width="320">

</details>

## What's Supported

To check whether `hago` can take over an existing Home Assistant `/config` directory without changes, run `hago check-config <config-dir>` (and `hago migrate-check <config-dir>` for a full audit of integrations, `.storage/*`, and templates).

### Core & Automations
- Event bus, state machine, Jinja2 template engine (with HA extensions and Python-compatible regexes), and `custom_templates`
- Automations, scripts, scenes, blueprints, execution traces, and live YAML reload
- Auth (login flows, MFA/trusted networks, long-lived access tokens), onboarding, and permissions
- Entity, device, area, floor, label, and config-entry registries
- Lovelace dashboards (storage and YAML modes), Energy dashboard, Repairs, System Health, and encrypted v3 backups fully compatible with Home Assistant (same encryption format and encryption key—create, download, upload, and restore across Home Assistant and `hago`)
- Zones, persons, tags, webhooks, persistent notifications, and logger

### Recorder & History
- **MariaDB / MySQL** (primary daily-driven backend) and **SQLite** (pure Go via `modernc.org/sqlite`; covered by differential golden and interop tests, though less battle-tested in long-running production)
- Automatic database schema migrations from **Home Assistant 2025.1 (schema 48)** through the current schema (53)
- History, Logbook, Statistics, and Long-Term Statistics

### Entity Platforms (31)
`alarm_control_panel`, `binary_sensor`, `button`, `calendar`, `camera`, `climate`, `cover`, `date`, `datetime`, `device_tracker`, `event`, `fan`, `humidifier`, `image`, `lawn_mower`, `light`, `lock`, `notify`, `number`, `scene`, `select`, `sensor`, `siren`, `switch`, `text`, `time`, `update`, `vacuum`, `valve`, `water_heater`, `weather`

### Native Integrations
- **Protocols & Local Devices:**
  - **MQTT** (29 entity platforms, MQTT discovery, YAML and config-entry setup)
  - **ESPHome** (21 entity platforms, Noise encryption and plaintext API, sub-devices, user services, events, camera)
  - **Z-Wave JS** (15 entity platforms, config flows, plus `hago zwave-seed` for seeding `zwave-js-ui`)
  - **HomeKit Controller** (`light`, `switch`, `lock`, `cover`, `fan`, `sensor`, `binary_sensor`, `climate`, etc.)
  - **Thread**, **Tasmota**, **Tuya Local** (v3.3/v3.4/auto), **Zeroconf / mDNS**, **SSDP**
- **Cloud & Companion:**
  - **Mobile App** (registration, NaCl-encrypted webhooks, sensors, location, push notifications)
  - **NWS** (National Weather Service), **Wyze** (`wyzeapi`), **AWS** (SNS, Lambda, S3), **Prometheus** metrics
- **Helpers & Local Utilities:**
  - `template`, `rest`, `rest_command`, `command_line`, `shell_command`, `group`, `switch_as_x`, `utility_meter`, `integration` (Riemann sum), `derivative`, `min_max`, `statistics`, `threshold`, `trend`, `filter`, `tod`, `generic_thermostat`, `generic_hygrostat`, `local_calendar`, `sun`, `webhook`
  - Input & scheduling helpers: `input_boolean`, `input_button`, `input_datetime`, `input_number`, `input_select`, `input_text`, `counter`, `timer`, `schedule`
- **Home Assistant Sidecar (`sidecar`):**
  - Run a companion Home Assistant Core container for any Python-only or custom/HACS integration not yet built into `hago`, bridged into `hago`'s state machine, services, and UI. If there's an existing integration you'd like to see supported natively in `hago`, please open an issue.

## Limitations

### By Design
- **No embedded Python runtime or HACS custom components:** Python-only integrations are not executed inside `hago`. Use the [`sidecar`](deploy/quadlet/ha-sidecar.container) integration to bridge them from a companion Home Assistant Core instance.
- **No Home Assistant Supervisor or Add-ons:** Companion services (Mosquitto, MariaDB, Z-Wave JS UI, HA sidecar) are run as standard containers (see the included [Podman Quadlets](deploy/quadlet/README.md)).

### Current
- **Recorder databases:** SQLite and MariaDB/MySQL are supported; PostgreSQL is not yet supported. Automatic schema migrations cover Home Assistant 2025.1+ (schema 48+); older databases or unfinished legacy background data migrations must be upgraded once by Home Assistant first.
- **Integrations:** Only the native integrations listed above are built in. Unsupported YAML integrations/platforms log warnings and can be bridged via `sidecar`.
- **Templates:** `state_translated` and `state_attr_translated` are not yet implemented, and a few obscure Python regex constructs (backreferences combining `ASCII` + `IGNORECASE`, repeat counts above `2^31-1`, and `\N{...}` Unicode aliases) return an unsupported error. Run `hago migrate-check` to catch any template or config issues before switching over.

## Running hago

### Container (Podman / Docker)

Multi-architecture container images are published to `ghcr.io/gonzalop/hago`:

```sh
mkdir -p config
podman run -d --name hago \
  -v ./config:/config \
  --network host \
  ghcr.io/gonzalop/hago:latest
```

(Replace `podman` with `docker` if using Docker. Host networking is recommended for mDNS/Zeroconf, SSDP, ESPHome, HomeKit, and Thread discovery.)

Open `http://<host>:8123` to complete onboarding or log in with an existing Home Assistant config directory.

To enable opt-in release notifications in the UI (`update.hago`, polling GitHub Releases every 6 hours), pass `-e HAGO_UPDATE_CHECK=1` (or `-update-check` for the standalone binary; standalone systemd installs can also pass `-update-apply` / `HAGO_UPDATE_APPLY=1` for in-UI self-updates).

### Production Deployment (Rootless Podman Quadlets)

See [deploy/quadlet/README.md](deploy/quadlet/README.md) for systemd Quadlet units covering `hago` alongside optional MariaDB (with automated backups), Mosquitto, Z-Wave JS UI, and a Home Assistant Core sidecar.

### Migrating from Home Assistant

Before pointing `hago` at an existing Home Assistant config directory, audit it with `migrate-check` (and optionally compare rendered templates directly against your existing HA Python virtualenv):

```sh
hago migrate-check /path/to/config
hago migrate-check -ha-python /path/to/ha-venv /path/to/config
```

Other useful CLI subcommands (see [docs/cli.md](docs/cli.md) for the full flag and environment variable reference):

```sh
hago run /path/to/config            # run hago on a config directory
hago run -demo /tmp/hago-demo       # run a seeded demo instance
hago check-config /path/to/config   # validate configuration.yaml
hago version                        # print hago and target HA versions
```

## Building from Source

### Prerequisites
- Go (see `go.mod` for the required version)
- Network access on the first build to fetch the pinned Home Assistant Frontend bundle
- Optional linters: `make install-tools` (`revive`, `staticcheck`, `govulncheck`)

### Common Targets

```sh
make frontend   # download the pinned Home Assistant Frontend into internal/frontend/dist
make build      # build ./hago with the embedded frontend
make test       # run unit and golden tests with -race
make lint       # run go vet, revive, and staticcheck
make image      # build the container image locally (podman or docker)
make dist       # package image + Quadlets + install.sh into dist/ for deploying to another host (see deploy/quadlet/README.md)
```

## License

`hago` is licensed under the [Apache License, Version 2.0](LICENSE).

See [NOTICE](NOTICE) for third-party attributions (including Home Assistant Core & Frontend, `aioesphomeapi`, and `text-unidecode`).
