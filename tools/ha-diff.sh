#!/usr/bin/env bash
# Summarize Home Assistant Core changes relevant to hago between two revisions.
#
# Usage:
#   tools/ha-diff.sh [to-rev] [from-rev]
#
# Defaults:
#   from-rev: commit pinned in compat/HA_VERSION
#   to-rev:   HEAD of scratch/github.com/home-assistant/core
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
CORE_DIR="${HA_CORE_DIR:-$REPO_ROOT/scratch/github.com/home-assistant/core}"
DOMAINS_FILE="$REPO_ROOT/internal/metadata/domains.txt"

if [ ! -d "$CORE_DIR/.git" ]; then
	echo "error: HA core checkout not found at $CORE_DIR" >&2
	exit 1
fi

TO_REV="${1:-HEAD}"
if [ $# -ge 2 ]; then
	FROM_REV="$2"
else
	FROM_REV="$(awk '$1 == "core" { print $3; exit }' "$REPO_ROOT/compat/HA_VERSION")"
fi

if [ -z "$FROM_REV" ]; then
	echo "error: could not read pinned core commit from compat/HA_VERSION" >&2
	exit 1
fi

# Verify both revisions exist.
git -C "$CORE_DIR" rev-parse --verify "$FROM_REV^{commit}" >/dev/null
git -C "$CORE_DIR" rev-parse --verify "$TO_REV^{commit}" >/dev/null

FROM_SHORT="$(git -C "$CORE_DIR" rev-parse --short "$FROM_REV")"
TO_SHORT="$(git -C "$CORE_DIR" rev-parse --short "$TO_REV")"

# Build pathspec from core/helpers + every domain in internal/metadata/domains.txt.
PATHS=(
	"homeassistant/core.py"
	"homeassistant/const.py"
	"homeassistant/config.py"
	"homeassistant/config_entries.py"
	"homeassistant/loader.py"
	"homeassistant/setup.py"
	"homeassistant/helpers/"
	"homeassistant/util/"
)
while IFS= read -r line || [ -n "$line" ]; do
	d="${line%%#*}"
	d="${d//[[:space:]]/}"
	[ -n "$d" ] && PATHS+=("homeassistant/components/$d/")
done < "$DOMAINS_FILE"

RANGE="$FROM_REV..$TO_REV"
TOTAL_COMMITS="$(git -C "$CORE_DIR" rev-list --count "$RANGE")"
RELEVANT_COMMITS="$(git -C "$CORE_DIR" rev-list --count "$RANGE" -- "${PATHS[@]}")"

echo "=== HA Core Triage: $FROM_REV ($FROM_SHORT) -> $TO_REV ($TO_SHORT) ==="
echo "Commits: $RELEVANT_COMMITS relevant / $TOTAL_COMMITS total"
echo

echo "--- Core version (homeassistant/const.py) ---"
git -C "$CORE_DIR" diff "$RANGE" -- homeassistant/const.py | grep -E '^[+-](MAJOR|MINOR|PATCH)_VERSION' || echo "(unchanged)"
echo

echo "--- Frontend requirement (components/frontend/manifest.json) ---"
git -C "$CORE_DIR" diff "$RANGE" -- homeassistant/components/frontend/manifest.json | grep -E '^[+-].*home-assistant-frontend' || echo "(unchanged)"
echo

echo "--- Storage version changes ---"
git -C "$CORE_DIR" diff "$RANGE" -- "${PATHS[@]}" | grep -E '^(diff --git|[+-].*STORAGE_VERSION)' | awk '
	/^diff --git/ { hdr = $0; next }
	{ if (hdr != "") { print hdr; hdr = "" } print }
' || true
echo

echo "--- Relevant commits (filtered to core, helpers, and domains.txt) ---"
git -C "$CORE_DIR" log --oneline "$RANGE" -- "${PATHS[@]}"
echo

echo "--- Files changed per area ---"
git -C "$CORE_DIR" diff --stat "$RANGE" -- "${PATHS[@]}" | tail -n 1
