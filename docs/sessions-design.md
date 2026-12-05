# Sessions & Workflow Grouping in menshen

This document describes the design and usage of the **Sessions** feature in **menshen**, which automatically groups flat LLM audit logs into multi-turn conversations and agent workflows without requiring client-side changes or SQLite schema migrations.

## 1. Motivation

In a flat audit log view (`/logs`), an AI agent workflow (such as a coding agent running 20–100+ tool-call turns) floods the table with nearly identical rows because every stateless API request resends the full conversation history.

The **Sessions** view (`/sessions`) reconstructs those individual HTTP exchanges into coherent workflows so users can:

- Inspect an entire agent run in chronological order instead of scrolling through repeated history.
- Track per-workflow totals (turns, tool calls, duration, tokens, cached tokens, errors, and compactions).
- Archive and export any workflow as **Markdown (`.md`)** or **JSON (`.json`)**.

## 2. Zero-Schema, Transparent Grouping Algorithm

Because `menshen` acts as a transparent proxy and most third-party agents do not send custom session headers, session grouping is computed on read from the existing `request_bodies` and `response_bodies` tables (see [internal/sessions.go](../internal/sessions.go)).

Records within the selected time window are scanned in ascending `created_at` order and matched using three ordered rules:

### Rule 0: Explicit Protocol Metadata (When Present)
If the client already includes a known session identifier in the request payload, it is used directly:
- `prompt_cache_key` (OpenAI)
- `conversation` (OpenAI Responses API)
- `metadata.user_id` containing `session_` (e.g. Anthropic / Claude Code)

### Rule 1: First User Message Fingerprint + Length Continuity
For standard stateless requests without explicit metadata:
1. Extract the **first non-`system` / non-`developer` `user` message** (supporting both plain strings and content block arrays) and compute a short SHA-256 fingerprint.
2. When a new request shares the same fingerprint as an active session:
   - **Growing or steady message count** (`len(messages) >= prev_count`): appended to the same session—even across multi-hour or overnight pauses. (Exception: repeated single-turn prompts like `"hi"` separated by more than 5 minutes start a new session.)
   - **Dropped message count** (`len(messages) < prev_count`): checked for tail overlap (see Rule 2). If there is no overlap, a fresh session is started.

### Rule 2: Context Compaction Continuity
When an agent compacts its context window, older messages or even the first user message may be dropped or replaced with a summary. `menshen` links pre- and post-compaction turns into the same session when either condition holds within the active window (6 hours if the system prompt matches; 30 minutes otherwise):
- **Sliding-window / tail overlap**: Any message in the new request matches one of the previous turn's last 1–2 meaningful messages (or the previous turn's assistant response).
- **Summary-replacement compaction**: A distinctive slice of the previous turn's assistant response (the generated summary) appears inside the new request's first user message.

Compaction boundaries are counted on the session summary (`compacted_count`) and rendered with a `⚡ Context Compacted` divider in the workflow timeline.

## 3. Incremental Workflow Timeline

When opening a session detail view (`/__report/session-detail`), `menshen` reconstructs a deduplicated step-by-step timeline:

- **System Prompt**: Extracted once at the top in a collapsible block.
- **Per-Step Delta**: Each step shows only the newly added messages since the previous request and automatically skips the echoed `assistant` message already rendered in the previous step's response.
- **Dual-Protocol Support**: Parses both non-streaming JSON and SSE streaming responses for OpenAI (`choices`, `delta`, `reasoning_content`, `tool_calls`) and Anthropic (`text`, `thinking`, `tool_use`, `tool_result`).
- **Audit Log Traceability**: Every step links directly back to its raw single-request permalink (`/logs/<request_id>`).

## 4. Dashboard & Export

Access the Sessions view from the top-level navigation bar at `http://localhost:8081/sessions` (permalinks at `/sessions/<session_id>`).

- **Filtering**:
  - Period selector (`7 / 14 / 30 / 90` days, queried from SQLite).
  - Real-time search across prompt title, model, provider, and session ID.
  - `Multi-turn only (>1)` toggle (instant client-side filter to hide one-off utility calls).
- **Export Formats**:
  - **Copy Markdown / Export Markdown (`.md`)**: Generates a clean, readable workflow transcript with metadata header, step headings, compaction dividers, and `<details>` collapsible blocks for System Prompt, Thinking/Reasoning, Tool Calls, and Tool Outputs.
  - **Export JSON (`.json`)**: Exports the full structured `SessionDetail` object (summary metrics, system prompt, and ordered incremental steps) for archiving or downstream processing.

## 5. Report API Endpoints

Served on the Web UI port (`[web].listen`, default `:8081`):

| Endpoint | Query Parameters | Description |
| :--- | :--- | :--- |
| `GET /__report/sessions` | `days` (default `14`) | Returns `[]SessionSummary` ordered by `last_active_at DESC`. |
| `GET /__report/session-detail` | `id` (required), `days` (default `90`) | Returns `SessionDetail` with deduplicated steps and workflow messages. |

## 6. Limitations & Future Work

- **Subagents**: Subagents spawned with an independent initial user prompt do not share history with the parent agent and will appear as separate sessions unless the client supplies a shared explicit session identifier.
- **Scale**: Session grouping currently scans and aggregates records in memory per query to avoid schema migrations. If a local database grows to tens of thousands of exchanges within a single window, persisting `session_id` on `request_logs` at write time will allow direct SQL `GROUP BY` queries and server-side pagination.
