#!/bin/sh
# Builds the benchmark once per driver and runs the whole matrix.
# Usage: ./run.sh [WORKDIR] [DRIVERS...]
#   WORKDIR must be on a real disk (default: ../../scratch/tmp-sqlite).
# Results are appended as JSON lines to WORKDIR/results-<driver>.jsonl.
set -eu
cd "$(dirname "$0")"
WORK=${1:-../../scratch/tmp-sqlite}
[ $# -gt 0 ] && shift
DRIVERS=${*:-modernc mattn ncruces}
SIZE_MIB=${SIZE_MIB:-1024}
PACED=${PACED:-120s}
MAXED=${MAXED:-30s}
mkdir -p "$WORK" bin

for d in $DRIVERS; do
	cgo=0
	[ "$d" = mattn ] && cgo=1
	CGO_ENABLED=$cgo go build -trimpath -ldflags='-s -w' -tags "$d" -o "bin/bench-$d" .
	db="$WORK/bench-$d.db"
	out="$WORK/results-$d.jsonl"
	rm -f "$db" "$db-wal" "$db-shm" "$out"
	b="bin/bench-$d"
	{
		$b fill -db "$db" -size "$SIZE_MIB"
		for i in 1 2 3; do $b open -db "$db" -evict; done
		for i in 1 2 3; do $b open -db "$db"; done
		$b run -db "$db" -rate 500 -commit 5s -duration "$PACED"
		$b run -db "$db" -rate 500 -commit 1s -duration "$PACED"
		$b run -db "$db" -rate 0 -commit 5s -duration "$MAXED"
		$b run -db "$db" -rate 0 -commit 1s -duration "$MAXED"
		# Same again restricted to 4 cores, the core count of a Raspberry Pi 4/5.
		taskset -c 0-3 $b run -db "$db" -rate 0 -commit 1s -duration "$MAXED"
	} | tee -a "$out"
	# Cross-compatibility: the stock sqlite3 CLI must accept the file.
	sqlite3 "$db" 'PRAGMA wal_checkpoint(TRUNCATE)' >/dev/null
	printf '{"cmd":"cli","driver":"%s","cli_version":"%s","integrity_check":"%s","foreign_key_violations":%s,"size_mib":%s}\n' \
		"$d" "$(sqlite3 --version | cut -d' ' -f1)" "$(sqlite3 "$db" 'PRAGMA integrity_check')" \
		"$(sqlite3 "$db" 'PRAGMA foreign_key_check' | wc -l)" "$(($(stat -c %s "$db") >> 20))" | tee -a "$out"
	rm -f "$db" "$db-wal" "$db-shm"
done
