#!/usr/bin/env bash
# Capture a read-only retained-message snapshot from an MQTT broker for
# the Stage 4 exit check (never commit the output file; store under scratch/).
#
# Usage:
#   tools/golden/mqtt_snapshot.sh <out-file> [mosquitto_sub args...]
#
# Example:
#   tools/golden/mqtt_snapshot.sh scratch/mqtt-snapshot.tsv -h 127.0.0.1 -p 1883 -u user -P pass
set -euo pipefail

if [[ $# -lt 1 ]]; then
	echo "usage: $0 <out-file> [mosquitto_sub args...]" >&2
	exit 2
fi

out="$1"
shift
mkdir -p "$(dirname "$out")"

tmp="$(mktemp "${out}.XXXXXX")"
trap 'rm -f "$tmp"' EXIT

# %r = retain (0/1), %q = qos, %x = hex payload (safe for empty, binary,
# and multiline payloads), %t = topic (last field, may contain spaces).
# --retained-only exits 0 on the first non-retained message; if the broker is
# quiet, timeout stops mosquitto_sub after SNAPSHOT_TIMEOUT (default 5s) with
# exit code 124 after line-buffered output has flushed.
st=0
timeout --foreground -s KILL "${SNAPSHOT_TIMEOUT:-5}" stdbuf -oL \
	mosquitto_sub -t '#' --retained-only -q 1 -F '%r\t%q\t%x\t%t' "$@" >"$tmp" || st=$?
if [[ $st -ne 0 && $st -ne 124 && $st -ne 137 ]]; then
	exit "$st"
fi
mv "$tmp" "$out"
echo "wrote $(wc -l < "$out") retained message(s) to $out" >&2
