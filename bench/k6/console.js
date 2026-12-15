// k6 load scenario for the Stage 0 API: sign in once per virtual user, then
// read orbits and members in a loop while some users hold an SSE stream open.
//
//   k6 run -e BASE=http://localhost:8080 bench/k6/console.js
//
// Watch memory while it runs: the budget is <= 250 MB at 50 concurrent streams.
// Login is rate limited per IP (10/min), so the setup registers users slowly and
// every VU reuses one of them; run against a server started with a fresh data dir.
import http from "k6/http";
import { check, sleep } from "k6";

const BASE = __ENV.BASE || "http://localhost:8080";
const USERS = Number(__ENV.USERS || 5);
const json = { headers: { "Content-Type": "application/json" } };

export const options = {
  scenarios: {
    readers: { executor: "constant-vus", vus: 50, duration: "1m", exec: "readers" },
    streams: { executor: "constant-vus", vus: 50, duration: "1m", exec: "streams" },
  },
  thresholds: {
    "http_req_failed{scenario:readers}": ["rate<0.01"],
    "http_req_duration{scenario:readers}": ["p(95)<50"],
  },
};

export function setup() {
  const tokens = [];
  for (let i = 0; i < USERS; i++) {
    const res = http.post(
      `${BASE}/api/v1/auth/register`,
      JSON.stringify({ email: `k6-${Date.now()}-${i}@mercury.test`, password: "k6-load-test-pass", name: `K6 ${i}` }),
      json,
    );
    check(res, { registered: (r) => r.status === 201 });
    tokens.push(res.json("access_token"));
    sleep(7); // stay under the per-IP auth rate limit
  }
  return { tokens };
}

function auth(data) {
  const token = data.tokens[__VU % data.tokens.length];
  return { headers: { Authorization: `Bearer ${token}` } };
}

export function readers(data) {
  const h = auth(data);
  const orbits = http.get(`${BASE}/api/v1/orbits`, h);
  check(orbits, { "orbits 200": (r) => r.status === 200 });
  const id = orbits.json("data.0.id");
  check(http.get(`${BASE}/api/v1/orbits/${id}/members`, h), { "members 200": (r) => r.status === 200 });
  sleep(0.2);
}

export function streams(data) {
  const h = auth(data);
  const id = http.get(`${BASE}/api/v1/orbits`, h).json("data.0.id");
  // Holds the stream for ~25 s (heartbeat every 20 s), then reconnects.
  http.get(`${BASE}/api/v1/orbits/${id}/events`, Object.assign({ timeout: "25s" }, h));
}
