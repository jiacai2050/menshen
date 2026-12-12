# Configuration reference

`menshen` reads a single TOML file (`config.toml` by default).

## CLI flags

```bash
menshen [flags]
```

| Flag | Description | Default |
| :--- | :--- | :--- |
| `-config <path>` | Path to the TOML configuration file | `config.toml` |
| `-gen-config` | Print the embedded default `config.toml` template to stdout and exit | `false` |
| `-version` | Print version, VCS revision, and build timestamp | `false` |

## Environment variable expansion

To keep secrets out of plain-text config files, `menshen` expands `${VAR}` and `$VAR` at startup on these fields:

- `[auth]`: `password`, `token`
- `[providers.<name>]`: `api_key`, `proxy`, and values inside `headers`
- `[storage]`: `path`

> Note: `[model_routes]` patterns and target `model` templates do not run environment variable expansion, so `$0`, `$1`, and `$2` placeholders never collide with shell variables.

## Complete example

```toml
listen = ":8080"
dashboard_listen = "localhost:8081"
verbose = false

[auth]
enable = true
user = "admin"
password = "${MENSHEN_WEB_PASSWORD}"
token = "${MENSHEN_API_TOKEN}"

[providers.openai]
base_url = "https://api.openai.com/v1"
api_key = "${OPENAI_API_KEY}"
capabilities = ["openai-completions"]

[providers.deepseek]
base_url = "https://api.deepseek.com"
api_key = "${DEEPSEEK_API_KEY}"

[providers.claude]
base_url = "https://api.anthropic.com/v1"
api_key = "${ANTHROPIC_API_KEY}"
capabilities = ["anthropic-messages"]

[providers.openrouter]
base_url = "https://openrouter.ai/api/v1"
api_key = "${OPENROUTER_API_KEY}"
capabilities = ["openai-completions", "anthropic-messages"]
proxy = "http://127.0.0.1:7890"
timeout = 120

[model_routes]
"coding" = [
  { provider = "deepseek",   model = "deepseek-chat" },
  { provider = "openrouter", model = "deepseek/deepseek-chat", weight = 0 },
]
"gpt-*" = [
  { provider = "openai",     weight = 8 },
  { provider = "openrouter", model = "openai/gpt-$1", weight = 2 },
]
"*" = [
  { provider = "openai" },
  { provider = "claude" },
]

[storage]
path = "./data/menshen.db"
retention_days = 90

[cache]
enable = true
max_body_bytes = 5242880
max_age = 0
```

## Field reference

### Top-level

| Field | Type | Description | Default |
| :--- | :--- | :--- | :--- |
| `listen` | `string` | Bind address for the LLM API proxy server | `":8080"` |
| `dashboard_listen` | `string` | Bind address for the Dashboard UI and `/__report/*` JSON endpoints | `"localhost:8081"` |
| `verbose` | `bool` | Log full request and response payloads to stdout/stderr | `false` |

### `[auth]`

When `auth.enable = true`, `user`, `password`, and `token` are all required at startup:

| Field | Type | Description | Default |
| :--- | :--- | :--- | :--- |
| `enable` | `bool` | Require authentication on both API proxy and Web dashboard | `false` |
| `user` | `string` | HTTP Basic Auth username for the Web dashboard (`localhost:8081`) | `""` |
| `password` | `string` | HTTP Basic Auth password for the Web dashboard (supports `${ENV}`) | `""` |
| `token` | `string` | Gateway API token accepted via `Authorization: Bearer <token>` or `x-api-key: <token>` (supports `${ENV}`). Automatically stripped before forwarding upstream so the gateway token never leaks | `""` |

### `[providers.<name>]`

Each provider defines an upstream connection and its credentials. `<name>` must match `[A-Za-z0-9_-]+` and appears in logs, SQLite audit tables, and dashboard charts.

| Field | Type | Description | Default |
| :--- | :--- | :--- | :--- |
| `base_url` | `string` | Upstream base URL, e.g. `"https://api.openai.com/v1"` (Required) | - |
| `api_key` | `string` | Upstream API key (supports `${ENV}`). If empty, client-supplied auth headers are preserved transparently (BYOK) | `""` |
| `headers` | `map[string]string` | Custom headers injected into upstream requests (values support `${ENV}`) | `{}` |
| `proxy` | `string` | Optional HTTP/HTTPS/SOCKS5 proxy URL for this provider (supports `${ENV}`); empty uses standard `HTTP_PROXY`/`HTTPS_PROXY` env vars | `""` |
| `timeout` | `int` | Request timeout in seconds for this provider (`0` = no timeout) | `300` |
| `capabilities` | `[]string` | Supported API protocol capabilities: `"openai-completions"`, `"anthropic-messages"` | `["openai-completions"]` |

### `[model_routes]`

Defines model routing, load balancing, cold standby, and upstream model renaming. Optional when only 1 provider is configured (defaults to `"*" = [{ provider = "<only>", weight = 1 }]`); required when multiple providers are configured.

Both inline array tables (`[model_routes]` with `"pattern" = [{ ... }]`) and expanded array-of-tables (`[[model_routes.pattern]]`) are valid TOML and parse identically.

| Target Field | Type | Description | Default |
| :--- | :--- | :--- | :--- |
| `provider` | `string` | Target provider name defined under `[providers.<name>]` (Required) | - |
| `model` | `string` | Optional upstream `model` rewrite. Supports `$0` (full original model) and `$1`, `$2`, ... (`*` wildcard captures). Empty preserves the client's `model` | `""` |
| `weight` | `int` | Positive integer share for weighted random routing. Set `weight = 0` for failover-only cold standby (`0%` normal traffic). Every rule must have at least one target with `weight > 0` | `1` |

### `[storage]` and `[cache]`

| Field | Type | Description | Default |
| :--- | :--- | :--- | :--- |
| `storage.path` | `string` | File path for the SQLite WAL database (supports `${ENV}`) | `"./data/menshen.db"` |
| `storage.retention_days` | `int` | Background worker purges logs older than N days every 24h (`0` disables cleanup) | `90` |
| `cache.enable` | `bool` | Enable deterministic SHA-256 response caching (JSON and SSE streams) | `true` |
| `cache.max_body_bytes` | `int64` | Skip caching responses exceeding this byte size (`0` = unlimited) | `5242880` (5 MiB) |
| `cache.max_age` | `int64` | Cache TTL in seconds (`0` = never expire until log retention purges it) | `0` |
