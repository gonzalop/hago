# Podman Quadlets for hago

Rootless Podman Quadlet units for running `hago` (`FROM scratch` container image)
with optional companion containers for MariaDB, Mosquitto, and a Home Assistant
Core sidecar.

## Quick start (rootless)

1. Build the `hago` container image from the repo root:

   ```sh
   make image
   ```

2. Create the config directory (or edit `Volume=` in `hago.container` to point
   at an existing Home Assistant config directory):

   ```sh
   mkdir -p ~/.local/share/hago/config
   ```

3. Install the Quadlet unit (copy only the companion units you need):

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

`hago` listens on `http://<host>:8123` (via `Network=host`, which also enables
mDNS/zeroconf discovery for ESPHome and local devices).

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
mkdir -p ~/.local/share/hago/mariadb ~/.config/hago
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

In `configuration.yaml`:

```yaml
recorder:
  db_url: mysql+pymysql://homeassistant:change-me@127.0.0.1/homeassistant?charset=utf8mb4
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
# Restore:
# gunzip -c ~/.local/share/hago/backups/mariadb/homeassistant-*.sql.gz | \
#   podman exec -i hago-mariadb sh -c 'MYSQL_PWD="$MARIADB_PASSWORD" exec mariadb -u "$MARIADB_USER" "$MARIADB_DATABASE"'
```

### Mosquitto (`mosquitto.container`)

Create `~/.local/share/hago/mosquitto/config/mosquitto.conf` (and `data/`), copy
`mosquitto.container` into `~/.config/containers/systemd/`, reload, and start
`mosquitto`. Configure MQTT in `hago` using host `127.0.0.1`, port `1883`.

### Home Assistant Core sidecar (`ha-sidecar.container`)

For Python/cloud/shell integrations not implemented natively in `hago` (e.g.
`aws`, `shell_command`), copy `ha-sidecar.container`, create
`~/.local/share/hago/ha-sidecar`, start `ha-sidecar`, complete onboarding at
`http://127.0.0.1:8124`, generate a long-lived access token, and add the
`sidecar` integration in `hago` pointing to `http://127.0.0.1:8124`.

## Rootful (system-wide)

To run as system services instead of a user service, copy the `.container` files
to `/etc/containers/systemd/`, replace `%h/.local/share/hago/...` with
`/var/lib/hago/...` (and `%h/.config/hago/...` with `/etc/hago/...`), and use
`sudo systemctl daemon-reload && sudo systemctl start hago`.
