# Antigravity Capture

`menshen` can record model invocations from [Antigravity](https://antigravity.google) (Google's agentic IDE/CLI) into the same SQLite store and dashboard used for proxied traffic. Antigravity does not expose a custom base URL, so instead of proxying its HTTP traffic, `menshen` reads the agent's own **hook output**.

The capture client ships inside the main binary: `menshen -agy-hook`. With no flag, `menshen` runs the gateway as usual.

## 1. Enable the hook

Register a `PostInvocation` hook in Antigravity's `hooks.json` (workspace `.agents/hooks.json`, or global `~/.gemini/config/hooks.json`):

```json
{
  "menshen-capture": {
    "PostInvocation": [
      { "type": "command", "command": "/abs/path/menshen -agy-hook -config /abs/path/menshen.toml" }
    ]
  }
}
```

The hook reuses the gateway's `-config`: it derives the ingest endpoint from `listen` and the auth token from `auth.token`, so no extra flags are needed. A normal `menshen` server must be running to receive the reports.

## 2. How it works

After each model invocation Antigravity fires `PostInvocation`, passing a JSON payload on stdin that includes `conversationId` and `transcriptPath` (the `transcript_full.jsonl` trajectory).

`menshen -agy-hook`:

1. Reads the payload and the transcript.
2. Selects only **new** `PLANNER_RESPONSE` steps (one per model invocation), tracking progress by the global `step_index`. `USER_INPUT` and tool-result (`GENERIC`) steps are not separate records; they fold into the next turn's reconstructed request.
3. Maps each step to an exchange and `POST`s it to `/__ingest/agy` on the main listener (behind gateway auth).
4. Is **fail-open**: it always prints `{}` and exits 0, so a capture failure never blocks the agent.

Ingestion is **idempotent** on the request id `agy-<conversationId>-<step_index>` (atomic `INSERT OR IGNORE`), and turns are grouped under an **explicit session id** equal to `conversationId`.

## 3. What gets recorded

Token usage comes from the transcript's reported counters (Anthropic-style), not from re-counting the reconstructed body:

| Antigravity | menshen `usage_logs` |
|-------------|----------------------|
| `input_tokens + cache_read_tokens` | `prompt_tokens` |
| `cache_read_tokens` | `cached_tokens` |
| `output_tokens` | `completion_tokens` |
| sum of the above | `total_tokens` |

Request/response bodies are reconstructed in OpenAI `chat.completion` shape (user/assistant/tool messages, `reasoning_content` from `thinking`, `tool_calls`) so the Logs and Sessions views render them. Records use `provider = "antigravity"` and `path = "/antigravity/transcript"`.

## 4. State and reliability

- Cursor and retry spool live under `~/.gemini/menshen-capture/` (override with `MENSHEN_CAPTURE_DIR`). The cursor is written atomically and advances only past successfully ingested steps; progress is saved even if a later step fails.
- Failed posts are spooled and retried on the next hook. Permanent failures (HTTP 4xx, corrupt spool files) are dropped; transport/5xx errors stop the retry round so an unreachable server cannot stall the hook.
- Ids used as file names are validated against path traversal.

## 5. Limitations

- Bodies are a **semantic reconstruction**, not the wire request: the hidden system prompt is not in the transcript. Token totals stay accurate because they come from the reported counters.
- The transcript carries no model latency, so `duration_ms` is 0.
- Large tool outputs are truncated in the transcript; the preview is stored.

See the [design doc](./internals/agy-ingest.md) for the full design (endpoint contract, mapping, code layout).
