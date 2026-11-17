#!/usr/bin/env bash
# Stage-1 exit check: hago and the pinned Home Assistant read each other's
# .storage files without migration or error.
#
#   tools/golden/interop.sh
#
# 1. HA starts on an empty config dir; `hago check` loads what it wrote.
# 2. `hago demo` runs twice on a fresh dir (the second run restores state);
#    HA starts on it: no warning beyond the environment's, envelopes
#    unchanged, hago's records kept; `hago check` loads HA's rewrite.
# 3. `hago demo` runs again on that HA-written dir, HA starts once more:
#    nothing of hago's changes; `hago check` passes.
#
# Uses run.sh's venv (HA_CORE, VENV as there). Network: HA's always-on
# integrations may fetch catalogues at start, as in run.sh storage.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO="$(cd "$HERE/../.." && pwd)"
HA_CORE="${HA_CORE:-$REPO/scratch/github.com/home-assistant/core}"
VENV="${VENV:-$REPO/scratch/venv}"
TMP="$REPO/scratch/tmp-interop"
HAGO="$TMP/hago"

# Lines HA logs in this environment whatever the config dir holds.
ENV_NOISE='Skipping pip installation|zlib_ng and isal are not available|libturbojpeg'

export PYTHONPYCACHEPREFIX="$REPO/scratch/tmp-golden/pycache"
export PYTHONPATH="$HA_CORE"

# ha_run <dir>: start HA on <dir>, wait for its start-up state dump, stop it
# and fail on any unexpected warning or error.
ha_run() {
	local dir="$1" log="$1.ha.log" marker="$TMP/.marker"
	touch "$marker"
	rm -f "$log"
	"$VENV/bin/python" -m homeassistant -c "$dir" --skip-pip --log-file "$log" >"$log.out" 2>&1 &
	local pid=$! i
	for i in $(seq 1 120); do
		[[ "$dir/.storage/core.restore_state" -nt "$marker" ]] && break
		kill -0 "$pid" 2>/dev/null || break
		sleep 1
	done
	sleep 3
	kill -INT "$pid" 2>/dev/null || true
	wait "$pid" || true
	if [[ ! "$dir/.storage/core.restore_state" -nt "$marker" ]]; then
		echo "FAIL Home Assistant did not start on $dir; see $log" >&2
		exit 1
	fi
	local unexpected
	unexpected="$(sed -n '/ \(WARNING\|ERROR\|CRITICAL\) /p' "$log" | sed '/'"${ENV_NOISE//|/\\|}"'/d')"
	if [[ -n "$unexpected" ]]; then
		echo "FAIL Home Assistant logged on $dir:" >&2
		echo "$unexpected" >&2
		exit 1
	fi
	echo "ok   Home Assistant started and stopped on $(basename "$dir")"
}

# compare <before> <dir>: HA kept hago's records in <dir>/.storage.
compare() {
	local before="$1" after="$2/.storage" keys=() f
	for f in "$before"/*; do
		case "$(basename "$f")" in
		auth | http | marketplace.*) ;;
		*) keys+=("$(basename "$f")") ;;
		esac
	done
	python3 -I "$HERE/cmp_storage.py" "$before" "$after" "${keys[@]}"
}

rm -rf "$TMP"
mkdir -p "$TMP"
(cd "$REPO" && go build -o "$HAGO" ./cmd/hago)
cat >"$TMP/configuration.yaml" <<'EOF'
homeassistant:
  name: Interop
  latitude: 52.37
  longitude: 4.89
  elevation: 0
  unit_system: metric
  time_zone: Europe/Amsterdam
  currency: EUR
  country: NL
template:
  - sensor:
      - name: HA temp
        unique_id: ha_temp
        state: "21"
EOF

echo ">> 1. Home Assistant on an empty dir, read by hago"
mkdir -p "$TMP/ha"
cp "$TMP/configuration.yaml" "$TMP/ha/"
ha_run "$TMP/ha"
"$HAGO" check "$TMP/ha"

echo ">> 2. hago demo, read by Home Assistant"
"$HAGO" demo "$TMP/mixed" >/dev/null
"$HAGO" demo "$TMP/mixed" >/dev/null
"$HAGO" check "$TMP/mixed"
cp "$TMP/configuration.yaml" "$TMP/mixed/"
cp -a "$TMP/mixed/.storage" "$TMP/before2"
ha_run "$TMP/mixed"
compare "$TMP/before2" "$TMP/mixed"
"$HAGO" check "$TMP/mixed"

echo ">> 3. hago on the Home Assistant dir, then Home Assistant again"
"$HAGO" demo "$TMP/mixed" >/dev/null
"$HAGO" check "$TMP/mixed"
cp -a "$TMP/mixed/.storage" "$TMP/before3"
ha_run "$TMP/mixed"
compare "$TMP/before3" "$TMP/mixed"
"$HAGO" check "$TMP/mixed"

if [[ -n "$(git -C "$HA_CORE" status --porcelain)" ]]; then
	echo "FAIL the Home Assistant checkout is not clean" >&2
	exit 1
fi
echo ">> interop OK"
