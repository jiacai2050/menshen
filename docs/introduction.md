# Introduction

menshen (门神) is a local-first AI gateway in one Go binary. Keys stay local, routing fails over on its own, and agent sessions follow you across tools.

> Landing page: <https://jiacai2050.github.io/menshen/>  
> Source code: <https://github.com/jiacai2050/menshen>

## Why menshen?

Using multiple tools (Claude Code, Cursor, scripts) across multiple providers (OpenAI, Anthropic, DeepSeek, OpenRouter, Ollama) without a local gateway leads to familiar friction:

- Upstream API keys get scattered across `.env` files and editor settings.
- Switching models or dodging `429` rate limits means editing every client.
- Prompts, token usage, and multi-step agent runs are hard to inspect locally.
- Identical requests keep hitting upstream APIs and paying for the same tokens.

menshen solves these locally: your keys and traffic never pass through a third-party cloud proxy.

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

## Features

- **Centralized Key Management**: All upstream keys live in one local `config.toml`; clients only see a local gateway token (or pass their own keys through). Keys never leave your machine, and no third-party cloud proxy is involved. ([Configuration](./configuration.md))
- **Automatic Routing & Failover**: Glob patterns route models to weighted primaries and cold standbys, with model-name rewriting, retries, and request hedging on errors and `429` rate limits, before your client sees a failure. Dry-run any decision in the Route Tester. ([Routing](./routes.md) · [Failover](./failover.md))
- **Session Sync Across Agents**: Traffic from Claude Code, Cursor, or any OpenAI/Anthropic SDK is reassembled into full conversation timelines: every turn, tool call, retry, and context compaction. Export as Markdown or JSON and continue the same conversation in a different agent. ([Sessions](./dashboard.md))
- **Agent Integrations**: For agents that can't point at a custom base URL, menshen captures their model calls through native hooks (`POST /__ingest`) instead of proxying. Antigravity (`menshen -agy-hook`) and GitHub Copilot CLI (`menshen -copilot-hook`) are supported today. ([Antigravity](./antigravity.md) · [GitHub Copilot CLI](./copilot.md))
