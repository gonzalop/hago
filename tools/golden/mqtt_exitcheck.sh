#!/usr/bin/env bash
# Stage 4 exit check on any config dir and retained-message snapshot:
#
#   tools/golden/mqtt_exitcheck.sh <config dir> <snapshot> [--broker host:port]
#
# The pinned Home Assistant runs on a copy against a local mosquitto
# that replays <snapshot>, then TestMQTTExitCheck boots hago on the
# upgraded copy against a fresh replay and reports every difference in
# states, entity/device registries, names and logs. Nothing is written
# to <config dir> or to the repo: results stay in
# scratch/tmp-golden/mqtt-exitcheck.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO="$(cd "$HERE/../.." && pwd)"

if [[ $# -lt 2 || ! -d "$1" || ! -f "$2" ]]; then
	echo "usage: $0 <config dir> <snapshot> [--broker host:port]" >&2
	exit 2
fi

cfg_dir="$(cd "$1" && pwd)"
snap_file="$(cd "$(dirname "$2")" && pwd)/$(basename "$2")"
shift 2

broker=""
while [[ $# -gt 0 ]]; do
	case "$1" in
	--broker)
		broker="${2:-}"
		shift 2
		;;
	*)
		echo "unknown option: $1" >&2
		exit 2
		;;
	esac
done

out="$REPO/scratch/tmp-golden/mqtt-exitcheck"
mkdir -p "$out"

cid=""
conf_dir=""
cleanup() {
	if [[ -n "$cid" ]]; then
		podman rm -f "$cid" >/dev/null 2>&1 || true
	fi
	if [[ -n "$conf_dir" ]]; then
		rm -rf "$conf_dir"
	fi
}
trap cleanup EXIT

start_throwaway_broker() {
	if [[ -n "$cid" ]]; then
		podman rm -f "$cid" >/dev/null 2>&1 || true
		cid=""
	fi
	local img="${MOSQUITTO_IMAGE:-}"
	if [[ -z "$img" ]]; then
		img="$(podman images --format '{{.Repository}}:{{.Tag}}' 2>/dev/null | grep -m1 mosquitto || true)"
	fi
	img="${img:-docker.io/library/eclipse-mosquitto:2.1.4}"
	local port
	port="$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()')"
	conf_dir="$(mktemp -d)"
	printf 'listener 1883\nallow_anonymous true\n' >"$conf_dir/mosquitto.conf"
	cid="$(podman run -d --rm -p "127.0.0.1:${port}:1883" -v "$conf_dir/mosquitto.conf:/mosquitto/config/mosquitto.conf:ro,Z" "$img")"
	python3 -c "
import socket, time, sys
for _ in range(50):
    try:
        with socket.create_connection(('127.0.0.1', $port), timeout=0.2):
            sys.exit(0)
    except OSError:
        time.sleep(0.1)
sys.exit(1)
" || {
		echo "mosquitto container failed to start on 127.0.0.1:$port" >&2
		exit 1
	}
	broker="127.0.0.1:$port"
}

own_broker=0
if [[ -z "$broker" ]]; then
	own_broker=1
	start_throwaway_broker
fi

"$HERE/run.sh" mqtt-exitcheck "$cfg_dir" "$snap_file" "$broker"

if [[ "$own_broker" -eq 1 ]]; then
	# Fresh broker for hago so HA left nothing behind.
	start_throwaway_broker
fi

cd "$REPO"
HAGO_MQTT_EXITCHECK="$out/result.config:$out/result.json:$snap_file:$broker" \
	go test ./internal/bootstrap/ -run '^TestMQTTExitCheck$' -count=1 -v |
	grep -v '^=== RUN'
