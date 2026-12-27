# menshen (门神)

[![CI](https://github.com/jiacai2050/menshen/actions/workflows/ci.yml/badge.svg)](https://github.com/jiacai2050/menshen/actions/workflows/ci.yml)
[![Atomgit](https://atomgit.com/jiacai2050/menshen/star/badge.svg)](https://atomgit.com/jiacai2050/menshen)
[![GitLab Stars](https://img.shields.io/gitlab/stars/jiacai2050%2Fmenshen?style=flat&label=GitLab%20stars&logo=gitlab)](https://gitlab.com/jiacai2050/menshen)
[![Release](https://img.shields.io/github/v/release/jiacai2050/menshen)](https://github.com/jiacai2050/menshen/releases)
[![License](https://img.shields.io/github/license/jiacai2050/menshen)](LICENSE)

English | [简体中文](README.zh-CN.md)

A local-first AI gateway in one Go binary.

Built for coding-agent workflows: centralized key management, model routing with weighted failover, and session sync across agents.

**[Website](https://jiacai2050.github.io/menshen/)** · **[Documentation](https://jiacai2050.github.io/menshen/docs/)**

```mermaid
flowchart LR
    classDef gateway stroke:#c92a2a,stroke-width:2px;
    classDef local stroke:#0066cc,stroke-width:1.5px;
    classDef ext stroke:#6b7280,stroke-width:1.2px;

    subgraph SG_Clients ["Clients & Agents"]
        direction TB
        ProxyClients["Proxy Clients<br/>SDKs · Cursor · Claude Code"]
        HookAgents["Hook Agents<br/>Antigravity · Copilot CLI"]
    end
    style SG_Clients stroke:#6b7280,stroke-width:1.2px,stroke-dasharray:4 4;

    subgraph SG_Local ["Local Control Plane (menshen)"]
        direction TB
        GW["API Gateway (:8080)<br/>Auth · Route · Failover · Cache"]
        DB[("SQLite WAL<br/>Logs · Sessions · Usage")]
        UI["Dashboard (:8081)<br/>Trends · Logs · Route Tester"]
        GW --> DB
        DB --> UI
    end
    style SG_Local stroke:#0066cc,stroke-width:2px;

    subgraph SG_Upstreams ["Upstream Providers"]
        direction TB
        Cloud["Cloud APIs<br/>OpenAI · Anthropic · DeepSeek"]
        Other["OpenRouter · Ollama<br/>Compatible APIs"]
    end
    style SG_Upstreams stroke:#6b7280,stroke-width:1.2px,stroke-dasharray:4 4;

    ProxyClients -->|"OpenAI / Anthropic API"| GW
    HookAgents -.->|"POST /__ingest"| GW
    GW -->|"Auth & Rewrite"| SG_Upstreams

    class GW gateway;
    class DB,UI local;
    class ProxyClients,HookAgents,Cloud,Other ext;
```

## Highlights

- **Centralized Key Management**: All upstream keys live in one local `config.toml`; clients only see a local gateway token (or pass their own keys through). Keys never leave your machine, and no third-party cloud proxy is involved.
- **Automatic Routing & Failover**: Glob patterns route models to weighted primaries and cold standbys, with model-name rewriting, retries, and request hedging on errors and `429` rate limits, before your client sees a failure.
- **Session Sync Across Agents**: Traffic from Claude Code, Cursor, or any OpenAI/Anthropic SDK is reassembled into full conversation timelines: every turn, tool call, retry, and context compaction. Export as Markdown/JSON and continue the same conversation in a different agent.
- **Agent Integrations**: For agents that can't use a custom API endpoint, menshen captures their model calls through native hooks (`POST /__ingest`) instead of proxying. [Antigravity](https://jiacai2050.github.io/menshen/docs/antigravity.html) (`menshen -agy-hook`) and [GitHub Copilot CLI](https://jiacai2050.github.io/menshen/docs/copilot.html) (`menshen -copilot-hook`) are supported today.

| Overview & Trends | Audit Logs |
| :---: | :---: |
| ![Overview](docs/screenshot/overview.webp) | ![Logs](docs/screenshot/logs.webp) |
| **Agent Sessions** | **Route Tester** |
| ![Sessions](docs/screenshot/sessions.webp) | ![Route Tester](docs/screenshot/route-tester.webp) |

## Quick Start

### 1. Install

```bash
# macOS & Linux one-liner (supports --version, --prefix, --china)
curl -fsSL https://jiacai2050.github.io/menshen/install.sh | bash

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
base_url = "https://api.anthropic.com"
api_key = "${ANTHROPIC_API_KEY}"
capabilities = ["anthropic-messages"]

[providers.openrouter]
base_url = "https://openrouter.ai/api/v1"
api_key = "${OPENROUTER_API_KEY}"
capabilities = ["openai-completions"]

[providers.openrouter-claude]
base_url = "https://openrouter.ai/api"
api_key = "${OPENROUTER_API_KEY}"
capabilities = ["anthropic-messages"]

[model_routes]
"gpt-*"      = [
  { provider = "openai", weight = 8 },
  { provider = "openrouter", model = "openai/$0", weight = 2 }, # 80/20 traffic split
]
"deepseek-*" = [{ provider = "deepseek" }]
"claude-*"   = [
  { provider = "claude" },
  { provider = "openrouter-claude", model = "anthropic/$0", weight = 0 }, # cold standby: tried only on failure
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
curl http://localhost:8080/chat/completions \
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
- [Providers](https://jiacai2050.github.io/menshen/docs/providers.html)
- [Routing](https://jiacai2050.github.io/menshen/docs/routes.html)
- [Failover](https://jiacai2050.github.io/menshen/docs/failover.html)
- [Caching](https://jiacai2050.github.io/menshen/docs/caching.html)
- [Dashboard](https://jiacai2050.github.io/menshen/docs/dashboard.html)
- [Antigravity Capture](https://jiacai2050.github.io/menshen/docs/antigravity.html)
- [GitHub Copilot CLI Capture](https://jiacai2050.github.io/menshen/docs/copilot.html)
- [Deployment](https://jiacai2050.github.io/menshen/docs/deployment.html)
- [Development](https://jiacai2050.github.io/menshen/docs/development.html)

## License

[Apache-2.0](LICENSE)
