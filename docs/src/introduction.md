# Introduction

menshen (门神) is a lightweight, local-first AI gateway written in Go. One binary, one SQLite file: no Docker, no Postgres, no Redis. It handles credential injection, model routing, failover, response caching, and local observability for your AI clients, with first-class support for coding-agent workflows.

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
    classDef local stroke:#0066cc,stroke-width:2px;
    classDef ext stroke:#64748b,stroke-width:1.5px;

    subgraph SG_Clients ["Clients & Agents"]
        direction TB
        C_OAI["OpenAI SDKs / Cursor"]
        C_ANT["Anthropic SDKs / Claude Code"]
    end
    style SG_Clients stroke:#64748b,stroke-width:1.5px;

    subgraph SG_Local ["Local Environment"]
        direction TB
        GW["menshen Gateway<br/>(:8080 API / :8081 Web UI)"]
        CFG["config.toml<br/>(Providers & Model Routes)"]
        DB[("SQLite WAL<br/>(Logs, Cache & Sessions)")]
        CFG --- GW
        GW --- DB
    end
    style SG_Local stroke:#0066cc,stroke-width:2px;

    subgraph SG_Upstreams ["Upstream Providers"]
        direction TB
        U_OAI["OpenAI / DeepSeek"]
        U_ANT["Anthropic Claude"]
        U_OR["OpenRouter / Ollama"]
    end
    style SG_Upstreams stroke:#64748b,stroke-width:1.5px;

    C_OAI -->|"OpenAI API"| GW
    C_ANT -->|"Anthropic API"| GW
    GW -->|"Auth & Model Rewrite"| U_OAI
    GW -->|"Auth & Model Rewrite"| U_ANT
    GW -->|"Failover / Standby"| U_OR

    class GW gateway;
    class CFG,DB local;
    class C_OAI,C_ANT,U_OAI,U_ANT,U_OR ext;
```

## Features

- **One Port, Two Protocols**: Native OpenAI and Anthropic API proxy (including SSE streaming) in a single binary. ([Routing](./routes.md))
- **Keep Keys Local**: Inject upstream keys from `config.toml` and expose only a local token to clients, or pass client keys through. No third-party cloud proxy. ([Configuration](./configuration.md))
- **Routing & Failover**: Match models with wildcards, rewrite names, split traffic by weight, and keep cold standbys for errors and `429` rate limits. Dry-run any decision in the Route Tester. ([Routing](./routes.md) · [Failover](./failover.md))
- **Zero-Token Caching**: Identical requests cost zero upstream tokens, even across providers. Replays both JSON and streaming SSE responses from SQLite. ([Caching](./caching.md))
- **Agent Session Reconstruction**: Turns hundreds of stateless agent requests into multi-turn timelines that survive restarts and context compaction; export as Markdown or JSON. Works with Claude Code, Cursor, and any OpenAI/Anthropic SDK. ([Sessions](./dashboard.md))
- **Offline Dashboard**: Embedded Web UI (`localhost:8081`) with usage trends, full audit payloads, and session timelines. No CDN, works air-gapped. ([Dashboard](./dashboard.md))
