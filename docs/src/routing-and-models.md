# Providers, protocols, and model routing

`menshen` splits configuration into two parts: `[providers.<name>]` defines upstream connections and credentials, while `[model_routes]` defines routing, weights, and model name rewrites.

## 1. Protocol capabilities

One `menshen` instance proxies both OpenAI and Anthropic protocols on the same port:

| Capability Name | Audited Endpoints | Upstream Auth Header Behavior |
| :--- | :--- | :--- |
| `"openai-completions"` *(default)* | `/chat/completions`<br/>`/v1/chat/completions`<br/>`/responses`<br/>`/v1/responses` | Injects `Authorization: Bearer <api_key>` when `api_key` is set; preserves client's `Authorization` when `api_key` is empty (BYOK). |
| `"anthropic-messages"` | `/messages`<br/>`/v1/messages` | Strips `Authorization` (rejected by Anthropic), injects `x-api-key: <api_key>`, and defaults `anthropic-version: 2023-06-01` if absent. |

Aggregators that speak both protocols (OpenRouter, Cloudflare AI Gateway) can list both:

```toml
[providers.openrouter]
base_url = "https://openrouter.ai/api/v1"
api_key = "${OPENROUTER_API_KEY}"
capabilities = ["openai-completions", "anthropic-messages"]
```

Non-completion endpoints such as `GET /v1/models`, `/v1/files`, and `/v1/messages/count_tokens` run in passthrough mode without body buffering or SQLite auditing. Unpinned passthrough requests are still matched to a provider supporting that path's protocol family.

## 2. Model matching precedence

When an unpinned request arrives (for example, `POST /v1/chat/completions` with `"model": "gpt-4.1-mini"`), `menshen` reads the top-level `"model"` field once and matches it against `[model_routes]` in deterministic order:

```mermaid
flowchart TD
    classDef step stroke:#0066cc,stroke-width:2px;
    classDef hit stroke:#10b981,stroke-width:2px;
    classDef err stroke:#c92a2a,stroke-width:2px;

    Req["Incoming Request<br/>(protocol capability + requested model)"] --> Exact{"1. Exact Key Match?<br/>(O(1) lookup, no '*' in key)"}
    Exact -->|"Yes"| CapFilter["Filter Rule Targets<br/>by Protocol Capability"]
    Exact -->|"No"| Glob{"2. Wildcard '*' Match?<br/>(Sorted: longest literal -> fewest '*' -> lexical)"}
    Glob -->|"Yes"| CapFilter
    Glob -->|"No"| Err400["HTTP 400 Bad Request<br/>(no route configured for model)"]

    CapFilter --> HasCap{"Any Target Supports<br/>Endpoint Capability?"}
    HasCap -->|"No"| Err503["HTTP 503 Service Unavailable"]
    HasCap -->|"Yes"| Pick["Weighted Random Pick (weight > 0)<br/>+ Rewrite Target Model ($0, $1, ...)"]

    class Req,Exact,Glob,CapFilter,HasCap step;
    class Pick hit;
    class Err400,Err503 err;
```

### Specificity examples

Given these rules in `[model_routes]`:

1. `"gpt-4o-mini"` (exact match, always wins over any wildcard)
2. `"claude-*haiku*"` (wildcard with 12 literal characters)
3. `"claude-*"` (wildcard with 7 literal characters)
4. `"*"` (catch-all wildcard with 0 literal characters)

`"claude-haiku-4-5-20251001"` matches `"claude-*haiku*"` rather than `"claude-*"` or `"*"`. `"claude-sonnet-4-6"` matches `"claude-*"`. If you omit `"*"`, `[model_routes]` acts as an allowlist and any unconfigured model returns `400 Bad Request`.

## 3. Per-target model rewriting (`$0`, `$1`, `$2`...)

Providers often use different IDs for the same model, or you may want to pass a short alias like `"coding"` from your scripts. Each target in `[model_routes]` takes an optional `model` template:

- Leaving `model` empty forwards the client's `"model"` field untouched (zero JSON re-encoding unless OpenAI `stream_options` is injected).
- Setting a fixed string (such as `model = "deepseek-chat"`) replaces `"model"` with that value.
- `$0` expands to the full original model name sent by the client.
- `$1`, `$2`, ... (or `${1}`, `${2}`) expand to the 1st, 2nd, ... substring captured by `*` wildcards in the rule key.

| Rule Key | Client Sent `"model"` | Target `model` Template | Effective Upstream `"model"` |
| :--- | :--- | :--- | :--- |
| `"gpt-*"` | `"gpt-4.1-mini"` | `"openai/gpt-$1"` | `"openai/gpt-4.1-mini"` |
| `"gpt-*"` | `"gpt-4.1-mini"` | `"openai/$0"` | `"openai/gpt-4.1-mini"` |
| `"qwen-*-*"` | `"qwen-coder-32b"` | `"qwen/${1}:${2}"` | `"qwen/coder:32b"` |
| `"claude-*haiku*"` | `"claude-haiku-4-5-20251001"` | `"deepseek-chat"` | `"deepseek-chat"` |

> Startup validation: `menshen` compiles all target templates at startup. Out-of-range capture indices (like `$2` on a pattern with one `*`), invalid `$foo` placeholders, `*` inside a target `model`, or leading/trailing whitespace in a pattern cause config loading to fail immediately.

## 4. Weights and cold standby (`weight = 0`)

Each target has a `weight` that defaults to `1` when omitted:

- A target with `weight > 0` receives `weight / sum(positive_weights)` of normal traffic.
- A target with `weight = 0` acts as cold standby: it receives `0%` of normal traffic and is only tried during [Failover](./failover.md) after all positive-weight targets in that rule fail.

Every `[model_routes]` rule must contain at least one target with `weight > 0`.

## 5. Explicit provider pinning (`/provider/<name>`)

Prefix the request path (or SDK `base_url`) with `/provider/<name>` to bypass `[model_routes]` selection and hit a specific provider directly:

```bash
# Pin directly to deepseek
curl http://localhost:8080/provider/deepseek/v1/chat/completions \
  -H "Content-Type: application/json" \
  -d '{"model": "deepseek-chat", "messages": [{"role": "user", "content": "Hello!"}]}'
```

When `/provider/<name>` is used:

1. Routing goes straight to `<name>`, even if `<name>` is not referenced anywhere in `[model_routes]`.
2. `/provider/<name>` is stripped from the URL before forwarding upstream.
3. Failover is disabled, so upstream errors return to the client verbatim.
4. If the client's `"model"` matches a `[model_routes]` rule that defines a `model` rewrite for `<name>`, that rewrite still runs; otherwise the model name is forwarded as-is.
5. Capability is checked on cache miss, returning `400 Bad Request` if `<name>` does not support the endpoint's protocol.

## 6. Configuration recipes

### Claude Code fast vs. reasoning split

Claude Code sends background tasks (titles, summaries, pre-flight checks) to `claude-*haiku*` and main coding turns to Sonnet or Opus. You can split them across fast and reasoning models on an Anthropic-compatible endpoint without changing Claude Code settings:

```toml
[providers.deepseek_anthropic]
base_url = "https://api.deepseek.com/anthropic"
api_key = "${DEEPSEEK_API_KEY}"
capabilities = ["anthropic-messages"]

[model_routes]
"claude-*haiku*" = [{ provider = "deepseek_anthropic", model = "deepseek-chat" }]
"claude-*"       = [{ provider = "deepseek_anthropic", model = "deepseek-reasoner" }]
```

### Official API primary with aggregator cold standby

Send 100% of normal traffic to the official API and fall back to OpenRouter (with vendor prefixing) only when the official API rate-limits or errors:

```toml
[model_routes]
"deepseek-*" = [
  { provider = "deepseek" },
  { provider = "openrouter", model = "deepseek/$0", weight = 0 },
]
```

### Single `base_url` for cloud and local Ollama

Point your editor or CLI to `http://localhost:8080/v1` once, then switch between OpenAI, DeepSeek, and local Ollama models by model name:

```toml
[providers.openai]
base_url = "https://api.openai.com/v1"
api_key = "${OPENAI_API_KEY}"

[providers.deepseek]
base_url = "https://api.deepseek.com"
api_key = "${DEEPSEEK_API_KEY}"

[providers.ollama]
base_url = "http://127.0.0.1:11434/v1"

[model_routes]
"gpt-*"      = [{ provider = "openai" }]
"o3*"        = [{ provider = "openai" }]
"deepseek-*" = [{ provider = "deepseek" }]
"qwen*"      = [{ provider = "ollama" }]
"llama*"     = [{ provider = "ollama" }]
```
