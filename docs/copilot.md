# GitHub Copilot CLI Capture

`menshen` can record model invocations from [GitHub Copilot CLI](https://docs.github.com/en/copilot/reference/hooks-reference) into the same SQLite store and dashboard used for proxied traffic. Copilot CLI does not expose a custom base URL, so instead of proxying its HTTP traffic, `menshen` reads the agent's own **hook output** and `events.jsonl` trajectory.

The capture client ships inside the main binary: `menshen -copilot-hook`. With no flag, `menshen` runs the gateway as usual.

## 1. Enable the hook

Create `~/.copilot/hooks/menshen.json` (or `$COPILOT_HOME/hooks/menshen.json`; repo-level hooks live in `.github/hooks/*.json`):

```json
{
  "version": 1,
  "hooks": {
    "agentStop": [
      {
        "type": "command",
        "exec": "/abs/path/menshen",
        "args": ["-copilot-hook", "-config", "/abs/path/menshen.toml"],
        "timeoutSec": 10
      }
    ],
    "subagentStop": [
      {
        "type": "command",
        "exec": "/abs/path/menshen",
        "args": ["-copilot-hook", "-config", "/abs/path/menshen.toml"],
        "timeoutSec": 10
      }
    ],
    "preCompact": [
      {
        "type": "command",
        "exec": "/abs/path/menshen",
        "args": ["-copilot-hook", "-config", "/abs/path/menshen.toml"],
        "timeoutSec": 10
      }
    ]
  }
}
```

The hook reuses the gateway's `-config`: it derives the ingest endpoint from `listen` and the auth token from `auth.token`, so no extra flags are needed. A normal `menshen` server must be running to receive the reports.

> `exec` + `args` runs the binary directly without a shell. Copilot CLI also accepts VS Code compatible snake_case hook payloads (`session_id`, `transcript_path`).

## 2. How it works

When a turn finishes (`agentStop` / `subagentStop`) or before context compaction (`preCompact`), Copilot CLI invokes the hook with JSON on stdin containing `sessionId` and `transcriptPath` (pointing to `events.jsonl`).

`menshen -copilot-hook`:

1. Reads the payload and `events.jsonl`.
2. Selects only **new** `session.usage_record` events after the saved `last_event_id` cursor.
3. Pairs each usage record with its `assistant.message` chunks via `usage.accounting.usageId === assistant.message.data.apiCallId` (indexing across the whole file since `session.usage_record` may be written slightly before `assistant.message`).
4. Reconstructs OpenAI-shaped request/response bodies using the real `toolCallId`s and `POST`s each call to `/__ingest` on the main listener (behind gateway auth).
5. Is **fail-open**: it always prints `{}` and exits 0, so a capture failure never blocks Copilot.

Ingestion is **idempotent** on the request id `copilot-<usage_record.id>` (atomic `INSERT OR IGNORE`), avoiding collisions when subagent `accounting.sequence` resets to 1. Turns are grouped under an explicit `session_id` equal to `sessionId`.

## 3. What gets recorded

Token usage and latency come directly from `session.usage_record` (OpenAI-style counters, where `inputTokens` already includes cached tokens):

| Copilot `usage_record` | menshen |
|------------------------|---------|
| `inputTokens` | `prompt_tokens` |
| `cacheReadTokens` | `cached_tokens` |
| `outputTokens` | `completion_tokens` |
| `inputTokens + outputTokens` | `total_tokens` |
| `duration` (ms) | `duration_ms` (feeds P50/P95 latency) |

> Contrast with [Antigravity](./antigravity.md): Antigravity reports Anthropic-style fresh-only `input_tokens` (so `cache_read_tokens` is added), while Copilot's `inputTokens` already includes cache read/write tokens.

Records use `provider = "copilot"` and `path = "/copilot/events"`.

## 4. State and reliability

- Cursor and retry spool live under `~/.copilot/menshen-capture/` (override with `MENSHEN_CAPTURE_DIR`). Both are written atomically; progress is saved even if a later event fails mid-run.
- Failed posts are spooled and retried on the next hook. Corrupt files and permanently rejected client errors (`400`/`404`/`405`/`413`/`422`) are dropped; `401`/`403`, `5xx`, and transport errors stop the retry round so an unreachable or misconfigured server never stalls Copilot.
- Ids used as file names are validated against path traversal.

## 5. Limitations

- Request bodies are a **semantic reconstruction**, not the wire request. Token counts and latency stay accurate because they come from the reported `session.usage_record`.
- Subagent usage records written to the main `events.jsonl` are grouped under the main `sessionId` by default.
- Built-in `general-purpose` subagents do not fire `subagentStop`, but their records are still captured on the next main `agentStop`.

See the [design doc](./internals/copilot-ingest.md) for the full design (event schema, mapping rules, shared `hookutil` layout).
