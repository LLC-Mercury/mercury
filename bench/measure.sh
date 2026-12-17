#!/usr/bin/env bash
# Measures Mercury's resource budget on Linux: time to first /healthz and idle RSS.
# Usage: bench/measure.sh path/to/mercury [max_start_ms=1000] [max_idle_rss_mb=40]
set -euo pipefail

BIN=${1:?path to mercury binary}
MAX_START_MS=${2:-1000}
MAX_RSS_MB=${3:-40}
PORT=18080
DATA=$(mktemp -d)
trap 'kill $PID 2>/dev/null || true; rm -rf "$DATA"' EXIT

start=$(date +%s%N)
"$BIN" -data "$DATA" -addr "127.0.0.1:$PORT" -log-level warn &
PID=$!
until curl -fs "http://127.0.0.1:$PORT/healthz" >/dev/null; do
  sleep 0.01
  if (( ($(date +%s%N) - start) / 1000000 > 10000 )); then echo "server did not start"; exit 1; fi
done
start_ms=$(( ($(date +%s%N) - start) / 1000000 ))

sleep 5 # let it settle into idle
rss_kb=$(awk '/VmRSS/ {print $2}' "/proc/$PID/status")
rss_mb=$(( rss_kb / 1024 ))

echo "cold start: ${start_ms} ms (budget ${MAX_START_MS} ms)"
echo "idle RSS:   ${rss_mb} MB (budget ${MAX_RSS_MB} MB)"
echo "binary:     $(du -h "$BIN" | cut -f1)"

fail=0
(( start_ms <= MAX_START_MS )) || { echo "FAIL: cold start over budget"; fail=1; }
(( rss_mb <= MAX_RSS_MB )) || { echo "FAIL: idle RSS over budget"; fail=1; }
exit $fail
