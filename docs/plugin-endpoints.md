# Plugin endpoints

A plugin can declare HTTP endpoints so that outside services (for example a
webhook of a third-party system) can call it. Endpoints are for plugins built
with the Extism PDK (the plugins of Mercury's own ABI have none).

## Declare an endpoint

Add `endpoints` to the plugin's manifest (the JSON that `describe` returns or
that you upload with the module):

```json
{
  "name": "Orders hook",
  "tools": [ ... ],
  "endpoints": [
    {"name": "orders", "method": "POST", "description": "Receives order events."}
  ]
}
```

- `name`: a lowercase letter, then lowercase letters, digits and `_` (up to 40).
  Unique within the plugin.
- `method`: `GET`, `POST`, `PUT`, `PATCH` or `DELETE` (default `POST`). A call
  with another method is answered `405` with an `Allow` header.
- `description`: up to 500 characters, shown to admins.
- At most 16 endpoints per plugin.

The endpoint is handled by the exported function **`endpoint_<name>`** (here
`endpoint_orders`): it takes no arguments and returns an `i32` like a tool
function. Mercury refuses a manifest that names an endpoint whose function the
module does not export. A plugin that no longer declares an endpoint after an
update stops serving it, and the endpoint is forgotten.

## The contract

The function reads its input (`pdk.Input`) as JSON:

```json
{
  "endpoint": "orders",
  "method": "POST",
  "path": "/anything/after/the/token",
  "query": {"a": ["1", "2"]},
  "headers": {"content-type": "application/json", "x-signature": "..."},
  "body_base64": "eyJpZCI6IDF9",
  "remote_ip": "203.0.113.9"
}
```

- `path` is what follows `/x/{token}` and always starts with `/`.
- `headers` has lower-case names. `Cookie` is never passed on.
- `body_base64` is the request body (at most 1 MB) in base64, empty for none.
- The plugin's settings (the values an admin entered) come through
  `config_get`, as for tools.

It writes its output (`pdk.Output`) as JSON:

```json
{
  "status": 200,
  "headers": {"content-type": "application/json"},
  "body": "{\"ok\":true}"
}
```

- `status`: 200 to 599, default 200. For 204 and 304 the body is dropped.
- `body` is text; use `body_base64` instead for binary data. Up to 2 MB.
- `headers`: the plugin may not set `Set-Cookie`, `Content-Length`,
  `Transfer-Encoding`, `Connection`, `Content-Security-Policy`,
  `X-Frame-Options`, `Strict-Transport-Security` or CORS headers; they are
  dropped. At most 32 headers.

What the caller gets besides the plugin's own answer:

| Situation                                        | Answer                                        |
| ------------------------------------------------ | --------------------------------------------- |
| unknown, disabled or rotated token               | `404`                                         |
| wrong method                                     | `405` with `Allow`                            |
| body larger than 1 MB                            | `413`                                         |
| more than about one call a second (burst of 20)  | `429` with `Retry-After`                      |
| the function reported an error (`pdk.SetError`)  | `500 {"error":"plugin_error"}` (the plugin's message is only in the call log) |
| the answer is not the JSON above                 | `502 {"error":"bad_plugin_response"}`         |
| the plugin crashed or ran out of memory          | `502`                                         |
| the plugin ran longer than its timeout           | `504`                                         |
| an IP policy refuses the caller                  | `403 ip_not_allowed`                          |

Answers are sent with `Content-Security-Policy: default-src 'none'; sandbox`,
`X-Content-Type-Options: nosniff` and `Cache-Control: no-store`: a plugin's page
cannot run scripts on Mercury's address.

## Enable it

In the console (Plugins > Endpoints) an admin enables an endpoint of an
installed plugin. Mercury issues an unguessable address
`https://your-mercury/x/{token}`; add any path and query after the token. The
token is kept as a hash for lookup and sealed with the orbit's key, so admins
can copy the address again later.

- **Disable** turns the address off (`404`). Enabling again brings back the
  same address.
- **Rotate** issues a new address; the old one stops working at once. Rotating
  keeps the endpoint's IP policies.
- Enabling, disabling and rotating are in the audit log
  (`plugin.endpoint_enable`, `plugin.endpoint_disable`,
  `plugin.endpoint_rotate`).
- A **debug plugin** (see below) cannot expose endpoints.

API (admins only): `GET /api/v1/orbits/{orbit}/plugins/endpoints`,
`POST .../plugins/endpoints/{connector}/{name}/enable|disable|rotate`,
`GET .../plugins/endpoints/calls?endpoint={id}`.

## Limits

| Limit        | Value                                                                          |
| ------------ | ------------------------------------------------------------------------------ |
| request body | 1 MB                                                                           |
| time         | the plugin manifest's `permissions.timeout_ms` (default 10 s, at most 60 s)    |
| memory       | the manifest's `permissions.max_memory_pages` (default 16 MiB, at most 64 MiB)  |
| HTTP out     | only the hosts in the manifest, at most 10 requests, as for tools              |
| rate         | per endpoint, like webhooks: about 60 calls a minute, bursts of 20             |
| concurrency  | shared with tool calls (8 plugin runs at a time by default)                    |

## IP policies

An endpoint is a guardable access point of its own: **`endpoint`**. In the
console an admin attaches IP policies to an endpoint (IP policies page, or
`PUT /api/v1/orbits/{orbit}/apps/{endpointID}/ip-policies/endpoint` with the
endpoint's `id`). With no policy the endpoint is open; with one or more, a
caller's address (see `-trust-proxy`) must be in any of them, otherwise the call
is refused `403 ip_not_allowed` before the token is even checked. The policy
belongs to the endpoint, not to the token, so it survives rotation. The access
point `endpoint` exists only for plugin endpoints; assistants and flows keep
`web`, `api`, `mcp` and (flows) `webhook`.

## Calls are logged

Every call that reaches an enabled endpoint is logged with its method, status,
duration, response size and (for failures) the reason: the last 100 per endpoint
are shown in the console, and a line goes to the server log (the token is
hidden there).

## Example

`plugins/examples/extismtest` declares six test endpoints (`echo`, `info`,
`fail`, `spin`, `headers`, `bad`); `endpoint_echo` is a small complete example
in Go with the Extism PDK.

# Permissions and debugging, in short

Who may install, update and remove plugins is an orbit setting (owners only;
owners and admins, the default; everyone who can edit). It is enforced for every
way a plugin gets in: file upload, a marketplace entry and bundles. The setting
and who may use debugging (owners and admins, or nobody, the default) are changed
by owners only.

A **debug key** (`mdk-…`) is made by an admin when debugging is on: it belongs
to one orbit, is shown once, kept as a hash, can be revoked, and expires after
at most 7 days; an orbit has at most 3 active keys.

```
mercuryctl plugin debug -url https://mercury.example -key mdk-... [-watch] path/to/plugin.wasm
```

uploads the build to a debug slot (same-named build replaces the slot; at most
5 plugins per key). The build passes the file scan and the same validation as a
normal upload. It appears in the tool list marked "Debug" and is deleted when
its key is revoked or expires. **Debug plugins run only for the console**: tools
of a debug plugin are bound only for requests of a signed-in person (console
chat, "try a tool"); public pages, the Service API, MCP, webhooks and triggers
never run them, so an app that uses one behaves without those tools there
(nothing is refused at publish time). Plugin logs (what the plugin prints to
stdout/stderr or with the log host function) are captured per call, so the
console shows each call's input, output, error, duration and log.
