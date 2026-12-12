# Response caching

`menshen` stores a deterministic response cache in SQLite. Matching non-streaming JSON and streaming SSE requests are replayed locally in under a millisecond without consuming upstream tokens.

## 1. Provider-agnostic cache keys

The cache key never includes the provider name:

```text
CacheKey = "v1:" + SHA256( CanonicalJSON({ "path": stripped_path, "request": normalized_effective_body }) )
```

- Any `/provider/<name>` prefix is stripped before hashing, while distinct endpoints (such as `/v1/chat/completions` and `/v1/messages`) remain separate.
- Because the provider identifier is excluded, a response cached from one provider can be replayed for an identical request routed to another provider, including requests pinned via `/provider/<name>`, before capability checks or upstream calls run.
- `CacheKey` hashes the effective request body after target `model` rewriting. Two routes that resolve to the same effective model share cache entries, while distinct target models do not collide.

## 2. Canonical JSON normalization

Identical requests often differ in key order, whitespace, or non-semantic metadata. `menshen` normalizes payloads during serialization without deep-cloning the JSON tree:

1. Object keys are sorted alphabetically at every nesting depth, so `{"b": 2, "a": 1}` and `{"a": 1, "b": 2}` hash to the same key.
2. Non-semantic fields are excluded:
   - OpenAI: `user`, `stream_options` (such as `include_usage`), and `"stream": false` (so omitting `stream` matches `"stream": false`).
   - Anthropic: `metadata` and `"stream": false`.
3. Floating-point values like `temperature` and `top_p` are formatted with `strconv.FormatFloat(..., 'f', -1, 64)` for consistent output across platforms.
4. `sync.Pool` reuses `bytes.Buffer` instances on the hot path to reduce allocations.

## 3. Non-stream and SSE stream replay

Only `POST` requests to audited protocol routes returning HTTP `200 OK` within `cache.max_body_bytes` (default `5 MiB`) are cached.

For `stream: true` requests, responses are cached only when the SSE stream finishes cleanly with its official terminal signal (`data: [DONE]` for OpenAI, or `event: message_stop` for Anthropic) and was not truncated by `max_body_bytes` or client cancellation (`499`). Partial streams are never cached.

Replayed responses set `X-Cache: HIT` (with `Content-Type: text/event-stream` for streams or `application/json` for JSON) and are logged with `from_cache = 1` so the dashboard tracks your cache hit rate.

## 4. Configuration

```toml
[cache]
enable = true
# Skip caching responses larger than 5 MiB (0 = no limit)
max_body_bytes = 5242880
# Cache TTL in seconds (0 = never expire until storage.retention_days cleanup)
max_age = 0
```
