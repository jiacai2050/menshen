# Dashboard

`menshen` embeds a Web dashboard on `localhost:8081` (configurable via `dashboard_listen`). The binary bundles Alpine.js and Chart.js directly, so the UI makes no external CDN requests and works in offline or air-gapped environments.

## 1. Overview and audit logs

The Overview page (`/` or `/overview`) shows summary KPIs (total requests, cache hits, prompt tokens split into fresh vs upstream-cached, completion tokens, and tokens saved by the response cache) over a selectable window (7, 14, 30, or 90 days), daily charts for requests, tokens, and cache savings, and per-provider and per-model breakdowns.

![Overview](./screenshot/overview.webp)

### Streaming usage extraction

Many clients set `stream: true` without asking the upstream for usage stats. `menshen` captures token counts automatically:

- For OpenAI Completions and Responses, `menshen` injects `"stream_options": {"include_usage": true}` when omitted by the client and reads token counts (including `cached_tokens`) from the final SSE summary event.
- For Anthropic Messages, a stateful SSE auditor aggregates `input_tokens`, `cache_creation_input_tokens`, and `cache_read_input_tokens` from `message_start` together with `output_tokens` from `message_delta`.

### Audit logs (`/logs` and `/logs/<id>`)

Search individual log entries server-side by request ID, model, provider, path, or prompt preview, and filter by status class (2xx/4xx/5xx/499). Results are paginated (100 per page, "Load more" appends). Opening `/logs/<request_id>` shows structured conversation messages with collapsible reasoning/thinking blocks, tool calls, tool results, and raw JSON. A log entry can be deleted from its detail view; child rows (response, usage, bodies, session turn) are removed by cascade.

![Audit logs](./screenshot/logs.webp)

## 2. Sessions and workflow aggregation (`/sessions`)

A single Coding Agent run (Claude Code, Cursor, Cline, or a custom agent) often generates 50 to 300 stateless HTTP requests, each resending the entire conversation history. Standard clients rarely send a custom `X-Session-ID` header.

`menshen` groups these flat requests into chronological multi-turn sessions automatically, surviving multi-day pauses, gateway restarts, mid-session model switches, and context compactions.

![Sessions workspace](./screenshot/sessions.webp)

### Architecture: classify on write, zero-BLOB list reads

```mermaid
flowchart LR
    classDef hot stroke:#0066cc,stroke-width:2px;
    classDef db stroke:#10b981,stroke-width:2px;
    classDef ui stroke:#f59e0b,stroke-width:2px;

    Client["Coding Agent"] --> Proxy["Proxy Hot Path<br/>(non-blocking enqueue)"]
    Proxy --> Worker["Storage.worker<br/>(async single-writer tx)"]

    subgraph SG_Write ["Write-Time Indexing"]
        direction TB
        Hash["Compute Message Chain Hashes<br/>(PI / PA / PL)"]
        Match["4-Tier Index Lookup"]
        Hash --> Match
    end
    style SG_Write stroke:#0066cc,stroke-width:1.5px;

    Worker --> Hash
    Match --> ST[("session_turns<br/>(lightweight index table)")]
    Worker --> Bodies[("request_logs & BLOB bodies")]

    ST -->|"GROUP BY session_id (0 BLOB reads)"| ListUI["GET /__report/sessions"]
    ST --> DetailUI["GET /__report/session-detail"]
    Bodies -.->|"On-demand read for 1 session"| DetailUI

    class Proxy,Worker hot;
    class ST,Bodies db;
    class ListUI,DetailUI ui;
```

### How the 4-tier prefix hash chain works

Because LLM APIs are stateless, each turn echoes earlier messages. Before hashing a turn, `menshen` strips volatile `system`/`developer` prompts (which often contain changing timestamps or git status) and `thinking`/`reasoning_content` blocks (which clients strip on replay). It then builds a cumulative SHA-256 prefix chain over `user`, `assistant` (text plus normalized `tool_calls`), and `tool` messages:

- `PI` (`input_hash`): cumulative hash of all non-system input messages sent in this turn.
- `PA` (`after_reply_hash`): cumulative hash after appending the model's `2xx` reply (`chain(input + reply)`).
- `PL` (`last_pair_hash`): local hash of only the final `(last_input, reply)` pair.

When a new request is persisted, `Storage.worker` matches it across four indexed tiers:

```mermaid
flowchart TD
    classDef start stroke:#0066cc,stroke-width:2px;
    classDef hit stroke:#10b981,stroke-width:2px;
    classDef compact stroke:#8b5cf6,stroke-width:2px;
    classDef newsess stroke:#f59e0b,stroke-width:2px;

    Start["New Turn Arrives"] --> T0{"Tier 0: Explicit ID?<br/>(previous_response_id / session metadata)"}
    T0 -->|"Hit"| Reuse["Join Existing Session"]
    T0 -->|"Miss"| T1a{"Tier 1a (Primary):<br/>Prefix up to last assistant == historical PA?"}
    T1a -->|"Hit (works across days & forks)"| Reuse
    T1a -->|"Miss"| T1b{"Tier 1b / 1c (Fault Tolerance & Retry):<br/>Matches historical PI (SSE drift / step-1 error retry)?"}
    T1b -->|"Hit"| Reuse
    T1b -->|"Miss"| T2{"Tier 2 (Sliding-Window Compact):<br/>Last (user/tool, assistant) pair == historical PL?"}
    T2 -->|"Hit within window"| Compact["Join Session + Mark Compacted"]
    T2 -->|"Miss"| T3{"Tier 3 (Summary Compact):<br/>Recent resp_anchor substring in summary prompt?"}
    T3 -->|"Hit within 6h"| Compact
    T3 -->|"Miss"| NewSess["Create New Session"]

    class Start start;
    class Reuse hit;
    class Compact compact;
    class NewSess newsess;
```

### Database schema

```mermaid
erDiagram
    request_logs ||--|| response_logs : "1:1 CASCADE"
    request_logs ||--o| usage_logs : "1:1 CASCADE"
    request_logs ||--o| request_bodies : "1:1 BLOB"
    request_logs ||--o| response_bodies : "1:1 BLOB"
    request_logs ||--|| session_turns : "1:1 index CASCADE"
```

Existing SQLite databases from older versions of `menshen` are backfilled automatically in batches of 200 turns on startup.

### Inspecting and exporting workflows

Opening `/sessions/<session_id>` deduplicates repeated history so each step displays only the new messages, tool calls, tool outputs, and assistant reply, with buttons to copy Markdown or export `.md` and `.json`. Deleting a session removes all of its turns and their underlying request logs.

The exported transcript is agent-agnostic: it captures the conversation, not the tool. Use it to review exactly what an agent did, or feed it to a different agent (for example, continue a Claude Code conversation in Cursor) instead of starting over.
