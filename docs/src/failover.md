# Failover and resilience

When a matched `[model_routes]` rule has multiple targets, `menshen` automatically retries failed upstream attempts across the remaining capability-compatible targets.

## 1. Failover triggers

`menshen` moves to the next candidate on:

- Network or transport errors: DNS failure, TCP connection refused, TLS handshake failure, or provider timeout (`providers.<name>.timeout`).
- Any HTTP `5xx` status code (`500`, `502`, `503`, `504`, etc.).
- Recoverable `4xx` responses:
  - `401 Unauthorized` and `403 Forbidden` (expired key or exhausted quota on the primary)
  - `404 Not Found` and `410 Gone` (model unavailable on the primary)
  - `408 Request Timeout`
  - `413 Content Too Large`
  - `422 Unprocessable Entity`
  - `429 Too Many Requests` (rate limit)

Client syntax errors such as `400 Bad Request` return immediately without retrying other providers.

## 2. Candidate ordering and per-hop model rewriting

```mermaid
flowchart LR
    classDef pick stroke:#0066cc,stroke-width:2px;
    classDef retry stroke:#f59e0b,stroke-width:2px;
    classDef standby stroke:#8b5cf6,stroke-width:2px;

    Start["1. Picked Primary<br/>(weighted random among weight > 0)"] -->|"429 / 5xx / net err"| Rem["2. Remaining Primaries<br/>(weight DESC, name ASC)"]
    Rem -->|"429 / 5xx / net err"| Zero["3. Cold Standby Targets<br/>(weight = 0, name ASC)"]

    class Start pick;
    class Rem retry;
    class Zero standby;
```

1. Initial pick: drawn randomly by `weight` among targets with `weight > 0` that support the endpoint's protocol capability.
2. Remaining positive-weight targets: tried from heaviest `weight` to lightest, with ties broken alphabetically by provider name.
3. Zero-weight standby targets (`weight = 0`): tried last, ordered alphabetically by provider name.
4. Per-hop payload patching: before each retry, `menshen` evaluates the next target's `model` template against the already-decoded request fields (without re-parsing the JSON body). Both the forwarded request and the stored SQLite audit log record the provider and effective model that served the response.

## 3. Streaming, client cancellation, and error handling

For `stream: true` requests, failover only runs before response headers and SSE chunks are written to the client. Once HTTP `200 OK` chunks start flowing, mid-stream drops are not retried so the client does not receive corrupted or duplicated output.

If the client disconnects or cancels mid-flight, `menshen` aborts remaining failover attempts and logs status code `499` (Client Closed Request). Requests pinned via `/provider/<name>/...` skip failover completely so responses from that provider are returned directly.

If every target in the rule fails, `menshen` passes through the last upstream HTTP response (preserving its status code and error body). It returns `502 Bad Gateway` with the recorded transport error only when every attempt failed at the network layer.
