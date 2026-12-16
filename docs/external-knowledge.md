# External knowledge

Mercury can search a knowledge base that lives outside it: a corporate wiki, a
search service, an existing vector store behind a small adapter. The base is
searched over HTTP, and its results are used like those of any other knowledge
base, in assistants, agents, flows and the retrieval test.

## Set up

1. **Add an external knowledge API** (Settings, Knowledge, External knowledge
   APIs; admins only): a name, the endpoint URL and, if the service needs one,
   an API key. The key is sealed with the orbit data key like provider keys and
   is never shown again. *Check connection* sends a test query and reports the
   status and the time.
2. **Create a knowledge base of the kind "external"**: choose the API, the id
   of the knowledge base on the remote side (`knowledge_id`), the number of
   results (`top_k`, 1 to 20) and the score threshold (0 to 1).

An external base has no documents, sources, pipeline or reindexing. Its
settings in Mercury are only the binding above.

## Protocol

Mercury's own, deliberately small.

Request:

```
POST {endpoint}
Authorization: Bearer <key>        (only if a key is set)
Content-Type: application/json

{
  "knowledge_id": "kb-7",
  "query": "how long does delivery take",
  "top_k": 5,
  "score_threshold": 0.3,
  "metadata_filter": { "all": [ { "key": "section", "op": "eq", "value": "shipping" } ] }
}
```

`metadata_filter` is present only when the caller filtered by metadata (the
same shape as the filters of Mercury's own knowledge bases: `all` or `any`,
each a list of `{key, op, value}`). A service may ignore it.

Response, status 200:

```
{
  "records": [
    { "content": "Delivery takes two days.", "score": 0.91, "title": "Delivery", "metadata": { "section": "shipping" } }
  ]
}
```

| Field | Meaning |
| --- | --- |
| `content` | The passage text given to the model. Records with empty content are dropped. |
| `score` | Relevance from 0 to 1, higher is better. Mercury drops records below the threshold again on its side and sorts all results, from all bases, by score. |
| `title` | Shown as the source name in citations. Optional. |
| `metadata` | Any JSON object, shown with the result. Optional. |

At most 50 records are read, and an answer over 4 MB is refused. `records`
must be present (an empty list is a valid answer).

## Errors

A base that cannot answer never breaks the search over the other bases: the
result carries the hits of the others and an `errors` list, and `partial` is
set. When a single external base is tested on its own the error is the answer.

| Code | When |
| --- | --- |
| `external_unauthorized` | The service answered 401 or 403. |
| `external_error` | Any other status outside 2xx. |
| `external_bad_response` | The answer is not `{"records": [...]}`, or is too large. |
| `external_timeout` | No answer within 15 seconds. |
| `external_unreachable` | The connection failed. |
| `egress_blocked` | The address is private or reserved. |

## Network rules

Calls go through the same egress client as model providers, web sources and
tools: the address is checked after DNS resolution, when connecting. Private
and local addresses (10.x, 192.168.x, localhost, and so on) are blocked unless
the operator turned on allowing private egress; link-local and cloud metadata
addresses are always blocked. A redirect to another host is followed only on
public addresses.

## HTTP API

Orbit routes under `/api/v1/orbits/{orbitID}`:

- `GET /external-knowledge-apis` (any member), `POST` (admin): `{name, endpoint, api_key}`.
- `PATCH /external-knowledge-apis/{apiID}`, `DELETE ...` (admin; an API that
  bases use cannot be deleted: 422, reason `in_use`). An empty `api_key` removes the key.
- `POST /external-knowledge-apis/check` (admin): `{id?, endpoint?, api_key?, knowledge_id?}`.
  Answers 200 `{ok, status, latency_ms, records, code?, message?}`; fields left
  out come from the saved API `id`.
- `POST /libraries` with `{"name", "kind": "external", "external": {"api_id", "knowledge_id", "top_k", "score_threshold"}}`.
