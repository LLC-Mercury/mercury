#!/usr/bin/env bash
# Runs the horizontal-scaling benchmark: configurations A (SQLite, one process),
# B, C, D (PostgreSQL, 1/2/3 API + 1 worker).
#
#   export MERCURY_BENCH_PG=postgres://postgres:PASSWORD@127.0.0.1:55434
#   bench/loadgen/run-scale.sh [out-dir] [configs...]
#
# PostgreSQL runs in a docker container (default name mercury-pg-bench), which
# the tool uses to create a database per configuration and to read pg_stat_database.
set -euo pipefail
cd "$(dirname "$0")/../.."
OUT=${1:-bench-out}; shift || true
CONFIGS=${*:-A B C D}
mkdir -p "$OUT"
go build -o "$OUT/mercury" ./cmd/mercury
go build -o "$OUT/loadgen" ./bench/loadgen
for c in $CONFIGS; do
  extra=()
  [ "$c" = D ] && extra+=(-kill)
  "$OUT/loadgen" bench -mercury "$OUT/mercury" -out "$OUT" -config "$c" "${extra[@]}" > "$OUT/$c.md" 2> "$OUT/$c.log"
  echo "configuration $c done: $OUT/$c.md"
done
