#!/usr/bin/env bash
# Stage 3 exit check on any config dir (a copy of a real house):
#
#   tools/golden/exitcheck.sh <config dir>
#
# The pinned Home Assistant runs on a copy (run.sh exitcheck <dir>: only
# the stage 3 integrations, time frozen, no pip, no network), then
# TestExitCheck boots hago on the upgraded copy and reports every
# difference. Nothing is written to <config dir> or to the repo: the
# results stay in scratch/tmp-golden/exitcheck.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO="$(cd "$HERE/../.." && pwd)"
[[ $# -eq 1 && -d "$1" ]] || { echo "usage: $0 <config dir>" >&2; exit 2; }
"$HERE/run.sh" exitcheck "$1"
out="$REPO/scratch/tmp-golden/exitcheck"
cd "$REPO"
HAGO_EXITCHECK="$out/result.config:$out/result.json" go test ./internal/bootstrap/ -run '^TestExitCheck$' -count=1 -v |
	grep -v '^=== RUN'
