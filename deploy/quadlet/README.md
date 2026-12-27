# Podman Quadlets for hago

Rootless Podman Quadlet units for running `hago` (`alpine:3.25` container image)
with optional companion containers for Z-Wave JS UI, MariaDB, Mosquitto, and a
Home Assistant Core sidecar.

## Quick start (rootless)

1. Build the `hago` container image from the repo root:

   ```sh
   make image
   ```

2. Create the config and runtime socket directories (or edit `Volume=` in
   `hago.container` to point at an existing Home Assistant config directory):

   ```sh
   mkdir -p ~/.local/share/hago/config ~/.local/share/hago/run ~/.local/share/hago/zwave-run
   chmod 0750 ~/.local/share/hago/run
   chmod 0700 ~/.local/share/hago/zwave-run
   ```

3. Install the container Quadlet units (copy only the companion units you need):

   ```sh
   mkdir -p ~/.config/containers/systemd
   cp deploy/quadlet/hago.container ~/.config/containers/systemd/
   ```

4. Reload systemd and start `hago`:

   ```sh
   systemctl --user daemon-reload
   systemctl --user start hago
   journalctl --user -u hago -f
   ```

   To keep rootless user services running after logout and across reboots:

   ```sh
   loginctl enable-linger "$USER"
   ```

By default `hago` listens on a UNIX domain socket (`~/.local/share/hago/run/hago.sock`,
mode `0660`) with zero TCP ports exposed on the host. Point Caddy at it:

```caddyfile
ha.example.com {
    reverse_proxy unix//home/ha/.local/share/hago/run/hago.sock
}
```

Ensure `caddy` is in the `ha` group (`sudo usermod -aG ha caddy`) and can traverse
the parent directories (or use `/run/hago` created via `systemd-tmpfiles` with
`d /run/hago 0750 ha ha -` if `$HOME` is `0700`). Enable `use_x_forwarded_for: true`
under `http:` in `configuration.yaml` so `hago` reads `X-Forwarded-For` from Caddy
over the UNIX socket.

## Deploying to another host (`make dist`)

Build a self-contained release tarball (container image, Quadlets, and
`install.sh`) on your dev machine:

```sh
make dist
scp dist/hago-*.tar.gz ha@server:
```

On the server (as the rootless `ha` user, not root):

```sh
tar -xzf hago-*.tar.gz
cd hago-*/
./install.sh --diff        # review image + Quadlet diffs; changes nothing
./install.sh               # load image + install missing Quadlets (keeps edited ones)
systemctl --user restart hago.service
```

Useful `install.sh` flags:
- `--with mariadb,mosquitto,sidecar` (or `--with all`): include optional companion Quadlets
- `--force`: overwrite edited Quadlets (saves a `.bak` copy first)
- `--image-only` / `--quadlets-only`: update only one side

## Updating hago

```sh
make image
systemctl --user restart hago
```

Note: triggering **Restart** from the Home Assistant UI runs `hago` in-place
(`exec`) inside the running container; `systemctl --user restart hago` is only
needed when switching to a newly built image or changing unit settings.

## Companion units (optional)

Copy only the services you do not already run on the host or LAN, and uncomment
the corresponding `Wants=`/`After=` lines in `hago.container`.

### MariaDB (`mariadb.container`)

```sh
mkdir -p ~/.local/share/hago/mariadb ~/.local/share/hago/mariadb-run ~/.config/hago
cat <<'EOF' > ~/.config/hago/mariadb.env
MARIADB_RANDOM_ROOT_PASSWORD=1
MARIADB_DATABASE=homeassistant
MARIADB_USER=homeassistant
MARIADB_PASSWORD=change-me
EOF
chmod 600 ~/.config/hago/mariadb.env
cp deploy/quadlet/mariadb.container ~/.config/containers/systemd/
systemctl --user daemon-reload
systemctl --user start mariadb
```

MariaDB runs with `Network=none` as an unprivileged UID and is reached only
through its UNIX socket. Uncomment the `mariadb-run` `Volume=` line in
`hago.container`, then in `configuration.yaml`:

```yaml
recorder:
  db_url: mysql+pymysql://homeassistant:change-me@localhost/homeassistant?unix_socket=/run/mysqld/mysqld.sock&charset=utf8mb4
```

#### Scheduled MariaDB backups (`mariadb-backup.service` + `mariadb-backup.timer`)

`hago`'s built-in backup snapshots `/config` (and SQLite if used), not an external
MariaDB instance. To dump MariaDB daily at 03:30 into
`~/.local/share/hago/backups/mariadb/` (keeping the newest 7 `.sql.gz` files):

```sh
mkdir -p ~/.config/systemd/user
cp deploy/quadlet/mariadb-backup.service deploy/quadlet/mariadb-backup.timer ~/.config/systemd/user/
systemctl --user daemon-reload
systemctl --user enable --now mariadb-backup.timer
```

Run a dump immediately or restore one:

```sh
systemctl --user start mariadb-backup.service
# Restore (a separate client container over the shared socket, avoiding rootless
# `podman exec` RLIMIT_NOFILE mismatches):
# source ~/.config/hago/mariadb.env
# gunzip -c ~/.local/share/hago/backups/mariadb/homeassistant-*.sql.gz | \
#   podman run --rm -i --network=none -e MYSQL_PWD="$MARIADB_PASSWORD" \
#   -v ~/.local/share/hago/mariadb-run:/run/mysqld:z \
#   docker.io/library/mariadb:11 \
#   mariadb -u "$MARIADB_USER" "$MARIADB_DATABASE"
```

### Mosquitto (`mosquitto.container`)

Create `~/.local/share/hago/mosquitto/config/mosquitto.conf` (and `data/`), copy
`mosquitto.container` into `~/.config/containers/systemd/`, reload, and start
`mosquitto`. Configure MQTT in `hago` using host `127.0.0.1`, port `1883`.

Port 1883 is published on all interfaces for LAN devices, so set
`allow_anonymous false` and a `password_file` in `mosquitto.conf`. The container
runs as UID 1883 and the first start chowns both directories to it (`:U`); edit
files afterwards through `podman unshare` (e.g. `podman unshare vi
~/.local/share/hago/mosquitto/config/mosquitto.conf`).

### Z-Wave JS UI (`zwave-js-ui.container` + `zwave-bridge.container`)

Runs `zwave-js-server` completely air-gapped (`Network=none`, zero interfaces
other than loopback) as `User=1000:1000` (mapped to an unprivileged host subuid,
isolated from `ha`), with `zwave-bridge.container` (using `localhost/hago:latest`)
sharing its network namespace to expose `127.0.0.1:3000` over a `0600` UNIX
socket in `~/.local/share/hago/zwave-run`:

```sh
mkdir -p ~/.local/share/hago/zwave-js-ui ~/.local/share/hago/zwave-run
chmod 0700 ~/.local/share/hago/zwave-run
ls -l /dev/serial/by-id/
cp deploy/quadlet/zwave-js-ui.container deploy/quadlet/zwave-bridge.container \
   ~/.config/containers/systemd/
# Edit AddDevice= in ~/.config/containers/systemd/zwave-js-ui.container to match your stick.
systemctl --user daemon-reload
systemctl --user start zwave-js-ui zwave-bridge
```

If you are migrating an existing Home Assistant config (or backup), you can seed
`zwave-js-ui/settings.json` directly from `.storage/core.config_entries` before
first start — enabling `/dev/zwave`, WS Server on `:3000`, and importing all
S0/S2 security keys without ever disabling `Network=none`:

```sh
podman run --rm \
  -v ~/.local/share/hago/config:/config:ro \
  -v ~/.local/share/hago/zwave-js-ui:/store \
  localhost/hago:latest zwave-seed /config /store
```

(`deploy/install.sh` runs this automatically when `~/.local/share/hago/config/.storage/core.config_entries`
exists and `settings.json` does not.)

To configure or inspect Z-Wave JS UI via its web console instead, temporarily
comment out `Network=none` and uncomment `PublishPort=127.0.0.1:8091:8091`,
reload/restart `zwave-js-ui`, configure at `http://127.0.0.1:8091` (Serial Port
`/dev/zwave`, **Settings → Home Assistant → WS Server** on port `3000`, and
S0/S2 keys), then restore `Network=none`. Configure `zwave_js` in `hago` with
`ws+unix:///run/zwave/zwave.sock`. For rootless Podman, ensure `crun`
is installed (`GroupAdd=keep-groups` is a `crun`-only feature; `runc` silently
ignores it) and that the `ha` user is in the stick's device group (typically
`dialout`). If you add `ha` to `dialout` after enabling lingering, restart its
user session (`sudo systemctl restart user@$(id -u ha).service`) so `systemd --user`
picks up the new group.

### Home Assistant Core sidecar (`ha-sidecar.container`)

For Python/cloud/shell integrations not implemented natively in `hago` (e.g.
`aws`, `shell_command`), copy `ha-sidecar.container`, create
`~/.local/share/hago/ha-sidecar`, start `ha-sidecar`, complete onboarding at
`http://127.0.0.1:8124`, generate a long-lived access token, and add the
`sidecar` integration in `hago` pointing to `http://127.0.0.1:8124`. The unit
uses `UserNS=auto`, so the `ha` user needs `/etc/subuid` and `/etc/subgid`
ranges (check with `podman unshare cat /proc/self/uid_map`).

## Rootful (system-wide)

To run as system services instead of a user service, copy the `.container` files
to `/etc/containers/systemd/`, replace `%h/.local/share/hago/...` with
`/var/lib/hago/...` (and `%h/.config/hago/...` with `/etc/hago/...`), and use
`sudo systemctl daemon-reload && sudo systemctl start hago`.
