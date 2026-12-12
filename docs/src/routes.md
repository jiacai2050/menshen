# Routing

`menshen` separates **where to connect** from **how to route**:

- `[providers.<name>]` defines each upstream API (URL, credentials, timeout, protocol capabilities).
- `[model_routes]` maps incoming `"model"` names to one or more provider targets, with optional model rewriting and failover weights.

A multi-provider example:

```toml
[providers.openai]
base_url = "https://api.openai.com/v1"
api_key = "${OPENAI_API_KEY}"

[providers.anthropic]
base_url = "https://api.anthropic.com/v1"
api_key = "${ANTHROPIC_API_KEY}"
capabilities = ["anthropic-messages"]

[providers.deepseek]
base_url = "https://api.deepseek.com"
api_key = "${DEEPSEEK_API_KEY}"

[providers.openrouter]
base_url = "https://openrouter.ai/api/v1"
api_key = "${OPENROUTER_API_KEY}"
capabilities = ["openai-completions", "anthropic-messages"]

[model_routes]
"gpt-*" = [
  { provider = "openai" },
  { provider = "openrouter", model = "openai/$0", weight = 0 },
]
"claude-*" = [
  { provider = "anthropic",  weight = 8 },
  { provider = "openrouter", model = "anthropic/$0", weight = 2 },
]
"*" = [{ provider = "deepseek", model = "deepseek-flash" }]
```

With this config:

- `gpt-*` goes entirely to `openai`, failing over to `openrouter` (rewritten to `openai/<model>`) on errors, timeouts, or `429`.
- `claude-*` splits 80% to `anthropic` and 20% to `openrouter` (rewritten to `anthropic/<model>`), each failing over to the other.
- Everything else falls back to `deepseek` as `deepseek-flash`.

> Single-provider shortcut: with only one `[providers.<name>]`, you can omit `[model_routes]`; `menshen` routes `"*"` to that provider.
>
> To dry-run a model name against your live rules without upstream traffic, use the dashboard's Route Tester (`http://localhost:8081/routes`) or `GET /__report/route-test?model=<name>&path=/v1/chat/completions`. Both show the winning pattern, `*` captures, rewritten model, and primary/standby targets.

## 1. How a request is routed

```mermaid
flowchart TD
    classDef step stroke:#0066cc,stroke-width:2px;
    classDef ok stroke:#10b981,stroke-width:2px;
    classDef warn stroke:#d97706,stroke-width:2px;
    classDef err stroke:#c92a2a,stroke-width:2px;

    Req["Incoming Request<br/>(endpoint + model)"] --> PinCheck{"/provider/name<br/>prefix?"}

    PinCheck -->|"Yes"| Pin["Pin named provider<br/>(failover disabled)"]
    Pin --> Send

    PinCheck -->|"No"| Exact{"1. Exact key match?"}
    Exact -->|"Yes"| Cap
    Exact -->|"No"| Glob{"Wildcard '*' match?<br/>(most literal chars wins)"}
    Glob -->|"No"| Err400["400 Bad Request"]
    Glob -->|"Yes"| Cap

    Cap{"2. Filter targets by<br/>endpoint protocol"} -->|"None capable"| Err503["503 Service Unavailable"]
    Cap -->|"Eligible targets"| Pick["3. Pick primary by weight > 0<br/>& rewrite model"]
    Pick --> Send["Forward to Upstream"]

    Send --> Res{"Network err / 5xx / 429<br/>& backup left?"}
    Res -->|"No"| Done["Return Response"]
    Res -->|"Yes"| Failover["Next target: remaining weight > 0<br/>then weight = 0 standby"]
    Failover --> Send

    class Req,PinCheck,Exact,Glob,Cap,Pick,Send step;
    class Pin,Failover,Res warn;
    class Done ok;
    class Err400,Err503 err;
```

Exact keys beat wildcards, and wildcards rank by literal character count (ties: fewer `*`, then alphabetical). `"*"` is the catch-all; omitting it turns `[model_routes]` into an allowlist, so unmatched models get `400`. The primary is drawn among `weight > 0` targets, its `model` template is applied, and the remaining protocol-eligible targets stay as failover backups.

### Matching precedence example

Suppose `[model_routes]` defines `"gpt-4o-mini"`, `"claude-*haiku*"`, `"claude-*"`, and `"*"`:

| Client `"model"` | Matched Rule | Why |
| :--- | :--- | :--- |
| `"gpt-4o-mini"` | `"gpt-4o-mini"` | Exact match always beats wildcards |
| `"claude-haiku-4-5-20251001"` | `"claude-*haiku*"` | 12 literal chars vs. 7 in `"claude-*"` |
| `"claude-sonnet-4-6"` | `"claude-*"` | More specific than `"*"` |
| `"llama-3.3-70b"` | `"*"` | Catch-all fallback |

## 2. Target options: `provider`, `model`, and `weight`

Each rule in `[model_routes]` maps a pattern to an array of targets:

```toml
[model_routes]
"gpt-*" = [
  { provider = "openai",     weight = 8 },
  { provider = "openrouter", model = "openai/gpt-$1", weight = 2 },
  { provider = "backup_gw",  model = "openai/$0",     weight = 0 },
]
```

| Field | Required | Default | Behavior |
| :--- | :--- | :--- | :--- |
| `provider` | Yes | — | Must match a `[providers.<name>]` key |
| `model` | No | `""` (passthrough) | Rewrites `"model"` sent to this upstream |
| `weight` | No | `1` | Traffic share; `0` means cold standby (failover only) |

### Model rewriting (`$0`, `$1`, `$2`...)

- **Omitted / `""`**: forwards the client's `"model"` untouched.
- **Fixed string** (e.g. `model = "deepseek-chat"`): always sends that model ID.
- **`$0`**: expands to the full original model name sent by the client.
- **`$1`, `$2`, ...** (or `${1}`, `${2}`): expand to the 1st, 2nd, ... substring captured by `*` in the rule key.

| Rule Key | Client `"model"` | Target `model` | Upstream `"model"` |
| :--- | :--- | :--- | :--- |
| `"gpt-*"` | `"gpt-4.1-mini"` | `"openai/$0"` or `"openai/gpt-$1"` | `"openai/gpt-4.1-mini"` |
| `"qwen-*-*"` | `"qwen-coder-32b"` | `"qwen/${1}:${2}"` | `"qwen/coder:32b"` |
| `"coding"` | `"coding"` | `"deepseek-chat"` | `"deepseek-chat"` |

All templates are validated at startup (for example, using `$2` when the pattern has only one `*`, or putting `*` in a target `model`, fails immediately on load).

### Weights and cold standby (`weight = 0`)

Positive-weight targets split traffic proportionally (`weight / sum(positive_weights)`); zero-weight targets are tried only during [Failover](./failover.md), after all positive-weight targets fail. Every rule must have at least one target with `weight > 0`.

## 3. Protocol capabilities

One `menshen` port handles both OpenAI and Anthropic APIs. Each provider declares which protocol families it accepts via `capabilities`:

| Capability | Endpoints | Upstream Auth Handling |
| :--- | :--- | :--- |
| `"openai-completions"` *(default)* | `/chat/completions`, `/v1/chat/completions`, `/responses`, `/v1/responses` | Sets `Authorization: Bearer <api_key>` (or passes the client header through when `api_key` is empty). |
| `"anthropic-messages"` | `/messages`, `/v1/messages` | Strips `Authorization`, sets `x-api-key: <api_key>`, and defaults `anthropic-version: 2023-06-01`. |

- For OpenAI-compatible providers (OpenAI, DeepSeek, Ollama, vLLM), you can omit `capabilities`.
- For Anthropic endpoints, set `capabilities = ["anthropic-messages"]`.
- For dual-protocol aggregators (OpenRouter, Cloudflare AI Gateway), list both: `capabilities = ["openai-completions", "anthropic-messages"]`.
- Utility endpoints like `GET /v1/models`, `/v1/files`, and `/v1/messages/count_tokens` pass through without body buffering, still choosing a provider that supports that path's protocol.

## 4. Explicit provider pinning (`/provider/<name>`)

To bypass `[model_routes]` and force a request onto a specific provider (for debugging or temporary overrides), prefix the path with `/provider/<name>`:

```bash
curl http://localhost:8080/provider/deepseek/v1/chat/completions \
  -H "Content-Type: application/json" \
  -d '{"model": "deepseek-chat", "messages": [{"role": "user", "content": "Hello!"}]}'
```

- Works even if `<name>` is not listed in `[model_routes]`.
- Strips `/provider/<name>` before forwarding upstream and disables failover.
- Still applies any `model` rewrite defined for `<name>` in a matching `[model_routes]` rule; otherwise forwards `"model"` as-is.
- Returns `400 Bad Request` if `<name>` does not support the endpoint's protocol.

## 5. Common recipes

### Claude Code fast vs. reasoning split

Route Claude Code's background Haiku calls to a fast model and main coding turns to a reasoning model on an Anthropic-compatible endpoint:

```toml
[providers.deepseek_anthropic]
base_url = "https://api.deepseek.com/anthropic"
api_key = "${DEEPSEEK_API_KEY}"
capabilities = ["anthropic-messages"]

[model_routes]
"claude-*haiku*" = [{ provider = "deepseek_anthropic", model = "deepseek-chat" }]
"claude-*"       = [{ provider = "deepseek_anthropic", model = "deepseek-reasoner" }]
```

### Official API primary + OpenRouter cold standby

Send 100% of normal traffic to DeepSeek and only fall back to OpenRouter on `429` / `5xx` / network errors:

```toml
[model_routes]
"deepseek-*" = [
  { provider = "deepseek" },
  { provider = "openrouter", model = "deepseek/$0", weight = 0 },
]
```

### Cloud + local Ollama behind one `base_url`

Point your editor or CLI to `http://localhost:8080/v1` once and switch between cloud and local models by model name:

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
