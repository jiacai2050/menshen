# menshen (门神)

**menshen** is a lightweight, local-first AI Gateway written in Go. It proxies **OpenAI-compatible** and **Anthropic-compatible** APIs through a single standalone binary backed by SQLite—giving you unified credential management, model routing, automatic failover, deterministic response caching, and full local observability without sending your traffic or keys to any third-party cloud proxy.

**[Website](https://jiacai2050.github.io/menshen/)** · **[Documentation](https://jiacai2050.github.io/menshen/docs/)**

```mermaid
flowchart LR
    classDef gateway stroke:#c92a2a,stroke-width:2px;
    classDef local stroke:#0066cc,stroke-width:2px;

    Clients["Clients & Agents<br/>(SDKs · Cursor · Claude Code)"]
    Upstreams["Upstream Providers<br/>(OpenAI · Anthropic · DeepSeek · OpenRouter · Ollama)"]

    subgraph SG_Local ["Local Control Plane"]
        direction TB
        GW["menshen<br/>(:8080 Proxy · :8081 Web UI)"]
        CFG["config.toml"] --- GW
        GW --- DB[("SQLite WAL")]
    end
    style SG_Local stroke:#0066cc,stroke-width:1.5px;

    Clients -->|"OpenAI / Anthropic API"| GW
    GW -->|"Auth & Model Rewrite"| Upstreams

    class GW gateway;
    class CFG,DB local;
```

## Highlights

- **Multi-Protocol Proxy**: Speaks OpenAI (`/v1/chat/completions`, `/v1/responses`) and Anthropic (`/v1/messages`) natively on one port.
- **Auth Injection & BYOK**: Keep real upstream API keys in `config.toml` (with `${ENV}` expansion) and expose only a local gateway token to clients.
- **Model Routing & Mapping**: Route by exact name or `*` wildcards, split traffic by `weight` (`weight = 0` for cold standby), and rewrite upstream model names with `$0`, `$1`, `$2` placeholders—or pin explicitly via `/provider/<name>/...`.
- **Automatic Failover**: Retries network errors, `5xx`, and `429` rate limits across remaining targets in weight order, rewriting model names per hop.
- **Deterministic Caching**: Replays identical non-streaming JSON and streaming SSE responses (`X-Cache: HIT`) across providers at zero token cost.
- **Offline Dashboard & Sessions**: Embedded Web UI (`localhost:8081`, zero CDN calls) with usage trends, payload inspection, and automatic multi-turn Coding Agent workflow aggregation (`/sessions`) with Markdown/JSON export.

| Overview & Trends | Audit Logs |
| :---: | :---: |
| ![Overview](docs/screenshot-overview.webp) | ![Logs](docs/screenshot-logs.webp) |

## Quick Start

### 1. Install

```bash
# macOS & Linux one-liner (supports --version, --prefix, --china)
curl -fsSL https://jiacai2050.github.io/menshen/install.sh | sh

# Or via Go (1.25+)
go install github.com/jiacai2050/menshen@latest
```

### 2. Configure & Run

```bash
mkdir -p ~/.config/menshen
menshen -gen-config > ~/.config/menshen/config.toml
```

Edit `~/.config/menshen/config.toml` with your providers (when only one provider is configured, `[model_routes]` is optional):

```toml
[providers.openai]
base_url = "https://api.openai.com/v1"
api_key = "${OPENAI_API_KEY}"

[providers.deepseek]
base_url = "https://api.deepseek.com"
api_key = "${DEEPSEEK_API_KEY}"

[providers.claude]
base_url = "https://api.anthropic.com/v1"
api_key = "${ANTHROPIC_API_KEY}"
capabilities = ["anthropic-messages"]

[model_routes]
"gpt-*"      = [{ provider = "openai" }]
"deepseek-*" = [{ provider = "deepseek" }]
"claude-*"   = [{ provider = "claude" }]
```

Start the gateway (API proxy on `:8080`, Dashboard on `localhost:8081`):

```bash
menshen -config ~/.config/menshen/config.toml
```

### 3. Connect Clients

Point any OpenAI or Anthropic client / agent to `http://localhost:8080`:

```bash
# OpenAI Chat Completions
curl http://localhost:8080/v1/chat/completions \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer your-auth-token" \
  -d '{"model": "gpt-4o", "messages": [{"role": "user", "content": "Hello!"}]}'

# Anthropic Messages (or set ANTHROPIC_BASE_URL=http://localhost:8080 for Claude Code)
curl http://localhost:8080/v1/messages \
  -H "Content-Type: application/json" \
  -H "x-api-key: your-auth-token" \
  -H "anthropic-version: 2023-06-01" \
  -d '{"model": "claude-sonnet-4-6", "max_tokens": 1024, "messages": [{"role": "user", "content": "Hello!"}]}'
```

## Documentation

Full guides and architecture deep-dives are available in the **[menshen Documentation](https://jiacai2050.github.io/menshen/docs/)**:

- [Getting Started](https://jiacai2050.github.io/menshen/docs/getting-started.html)
- [Configuration Reference](https://jiacai2050.github.io/menshen/docs/configuration.html)
- [Providers, Protocols & Model Routing](https://jiacai2050.github.io/menshen/docs/routing-and-models.html)
- [Failover & Resilience](https://jiacai2050.github.io/menshen/docs/failover.html)
- [Response Caching](https://jiacai2050.github.io/menshen/docs/caching.html)
- [Dashboard, Auditing & Sessions](https://jiacai2050.github.io/menshen/docs/dashboard-and-sessions.html)
- [Service Deployment (`launchd` & `systemd`)](https://jiacai2050.github.io/menshen/docs/deployment.html)
- [Development & Benchmarking](https://jiacai2050.github.io/menshen/docs/development.html)

## License

[Apache-2.0](LICENSE)
