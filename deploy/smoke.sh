#!/usr/bin/env bash
# Smoke test of the Docker Compose stack (Mercury + PostgreSQL), run by CI and usable by hand:
#   deploy/smoke.sh                       # uses deploy/.env, expects the stack up on 127.0.0.1:8080
# It needs curl, jq and docker. It checks health, sign-up, sign-in, token refresh (cookies and CSRF),
# an orbit, a restart that keeps the data, and a stop with an open event stream that must end cleanly.
set -euo pipefail

cd "$(dirname "$0")/.."
BASE="${MERCURY_SMOKE_URL:-http://127.0.0.1:8080}"
COMPOSE=(docker compose -f deploy/docker-compose.yml --env-file deploy/.env)
TMP="$(mktemp -d)"
JAR="$TMP/cookies.txt"
trap 'kill "${SSE_PID:-0}" 2>/dev/null || true; rm -rf "$TMP"' EXIT

EMAIL="smoke-$RANDOM$RANDOM@example.com"
PASSWORD="$(head -c 18 /dev/urandom | base64 | tr -d '/+=')Aa1"

step() { printf '\n== %s\n' "$*"; }
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }

# api METHOD PATH [JSON] [extra curl args...]: prints the body, sets $STATUS.
api() {
  local method="$1" path="$2" body="${3:-}"
  shift 3 || shift $#
  local args=(-sS -o "$TMP/body" -w '%{http_code}' -X "$method" -b "$JAR" -c "$JAR" "$@")
  if [ -n "$body" ]; then args+=(-H 'Content-Type: application/json' --data "$body"); fi
  STATUS="$(curl "${args[@]}" "$BASE$path")"
  cat "$TMP/body"
}

wait_healthy() {
  local id status
  for _ in $(seq 1 90); do
    id="$("${COMPOSE[@]}" ps -q mercury)"
    status="$(docker inspect --format '{{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}' "$id" 2>/dev/null || true)"
    [ "$status" = healthy ] && return 0
    sleep 2
  done
  fail "mercury container is not healthy (status: ${status:-unknown})"
}

step "container health (the image has no shell: 'mercury healthcheck')"
wait_healthy

step "healthz, readyz, meta"
[ "$(curl -fsS "$BASE/healthz")" = ok ] || fail "/healthz"
curl -fsS "$BASE/readyz" | jq -e '.status == "ready" and .database.backend == "postgres" and .database.status == "ok"' >/dev/null || fail "/readyz"
curl -fsS "$BASE/api/v1/meta" | jq -e '.name == "Mercury" and .allow_signup == true' >/dev/null || fail "/api/v1/meta"

step "register"
api POST /api/v1/auth/register "$(jq -n --arg e "$EMAIL" --arg p "$PASSWORD" '{email:$e,password:$p,name:"Smoke",orbit_name:"Smoke orbit"}')" >/dev/null
[ "$STATUS" = 201 ] || fail "register: HTTP $STATUS: $(cat "$TMP/body")"
jq -e '.access_token | length > 20' "$TMP/body" >/dev/null || fail "register: no access token"

step "login"
: >"$JAR"
api POST /api/v1/auth/login "$(jq -n --arg e "$EMAIL" --arg p "$PASSWORD" '{email:$e,password:$p}')" >/dev/null
[ "$STATUS" = 200 ] || fail "login: HTTP $STATUS: $(cat "$TMP/body")"
TOKEN="$(jq -r .access_token "$TMP/body")"
[ -n "$TOKEN" ] && [ "$TOKEN" != null ] || fail "login: no access token"
api POST /api/v1/auth/login "$(jq -n --arg e "$EMAIL" '{email:$e,password:"wrong-password-1"}')" >/dev/null
[ "$STATUS" = 401 ] || fail "a wrong password must be refused with 401, got $STATUS"

step "refresh with the cookie and the CSRF header"
CSRF="$(awk '$6 == "mercury_csrf" {print $7}' "$JAR")"
[ -n "$CSRF" ] || fail "no mercury_csrf cookie"
api POST /api/v1/auth/refresh "" -H "X-CSRF-Token: $CSRF" >/dev/null
[ "$STATUS" = 200 ] || fail "refresh: HTTP $STATUS: $(cat "$TMP/body")"
TOKEN="$(jq -r .access_token "$TMP/body")"

step "orbits"
api GET /api/v1/orbits "" -H "Authorization: Bearer $TOKEN" >/dev/null
[ "$STATUS" = 200 ] || fail "list orbits: HTTP $STATUS"
api POST /api/v1/orbits '{"name":"Second orbit"}' -H "Authorization: Bearer $TOKEN" >/dev/null
[ "$STATUS" = 201 ] || fail "create orbit: HTTP $STATUS: $(cat "$TMP/body")"
ORBIT="$(jq -r .id "$TMP/body")"
api GET "/api/v1/orbits/$ORBIT" "" -H "Authorization: Bearer $TOKEN" | jq -e --arg id "$ORBIT" '.id == $id' >/dev/null || fail "get orbit"

step "restart keeps the data"
"${COMPOSE[@]}" restart mercury
wait_healthy
: >"$JAR"
api POST /api/v1/auth/login "$(jq -n --arg e "$EMAIL" --arg p "$PASSWORD" '{email:$e,password:$p}')" >/dev/null
[ "$STATUS" = 200 ] || fail "login after restart: HTTP $STATUS"
TOKEN="$(jq -r .access_token "$TMP/body")"
api GET "/api/v1/orbits/$ORBIT" "" -H "Authorization: Bearer $TOKEN" >/dev/null
[ "$STATUS" = 200 ] || fail "orbit after restart: HTTP $STATUS"

step "stop with an event stream open exits 0, well under the 10 s Docker grace"
curl -sN -H "Authorization: Bearer $TOKEN" "$BASE/api/v1/orbits/$ORBIT/events" >"$TMP/sse" 2>/dev/null &
SSE_PID=$!
for _ in $(seq 1 20); do grep -q 'retry:' "$TMP/sse" 2>/dev/null && break; sleep 0.5; done
grep -q 'retry:' "$TMP/sse" || fail "the event stream did not open"
ID="$("${COMPOSE[@]}" ps -q mercury)"
START="$(date +%s)"
docker stop --time 10 "$ID" >/dev/null
ELAPSED=$(( $(date +%s) - START ))
CODE="$(docker inspect --format '{{.State.ExitCode}}' "$ID")"
echo "stopped in ${ELAPSED}s, exit code $CODE"
[ "$CODE" = 0 ] || fail "mercury exited with code $CODE on SIGTERM (137 means it was killed after the grace period)"
[ "$ELAPSED" -le 9 ] || fail "stopping took ${ELAPSED}s"

echo
echo "smoke test passed"
