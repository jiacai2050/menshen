# menshen (门神)

**menshen** is a lightweight, local-first AI gateway written in Go. One binary, one SQLite file: no Docker, no Postgres, no Redis. Your keys and traffic never leave your machine.

Built for coding-agent workflows: unified credentials, model routing with weighted failover, zero-token response caching, and automatic reconstruction of agent sessions from stateless HTTP traffic.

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

- **One Port, Two Protocols**: Native OpenAI and Anthropic API proxy (including SSE streaming) in a single binary.
- **Keep Keys Local**: Inject upstream API keys from `config.toml`; clients only see a local token. No third-party cloud proxy.
- **Routing & Failover**: Match models with wildcards, rewrite names, split traffic by weight, and keep cold standbys for errors and `429` rate limits.
- **Zero-Token Caching**: Identical requests cost zero upstream tokens, even across providers. Replays both JSON and streaming SSE responses.
- **Agent Session Reconstruction**: Turns hundreds of stateless agent requests into multi-turn timelines that survive restarts and context compaction; export as Markdown/JSON. Works with Claude Code, Cursor, and any OpenAI/Anthropic SDK.
- **Offline Dashboard & Route Tester**: Usage trends, full audit payloads, and dry-run routing decisions, all embedded with no CDN.

| Overview & Trends | Audit Logs |
| :---: | :---: |
| ![Overview](docs/screenshot/overview.webp) | ![Logs](docs/screenshot/logs.webp) |
| **Agent Sessions** | **Route Tester** |
| ![Sessions](docs/screenshot/sessions.webp) | ![Route Tester](docs/screenshot/route-tester.webp) |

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

[providers.openrouter]
base_url = "https://openrouter.ai/api/v1"
api_key = "${OPENROUTER_API_KEY}"
capabilities = ["openai-completions", "anthropic-messages"]

[model_routes]
"gpt-*"      = [{ provider = "openai" }]
"deepseek-*" = [{ provider = "deepseek" }]
"claude-*"   = [
  { provider = "claude" },
  { provider = "openrouter", model = "anthropic/$0", weight = 0 }, # cold standby: tried only on failure
]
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
- [Configuration](https://jiacai2050.github.io/menshen/docs/configuration.html)
- [Routing](https://jiacai2050.github.io/menshen/docs/routes.html)
- [Failover](https://jiacai2050.github.io/menshen/docs/failover.html)
- [Caching](https://jiacai2050.github.io/menshen/docs/caching.html)
- [Dashboard](https://jiacai2050.github.io/menshen/docs/dashboard.html)
- [Deployment](https://jiacai2050.github.io/menshen/docs/deployment.html)
- [Development](https://jiacai2050.github.io/menshen/docs/development.html)

## License

[Apache-2.0](LICENSE)
