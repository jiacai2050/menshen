# Introduction

menshen (门神) is a lightweight, local-first AI gateway written in Go. It sits between your AI clients (SDKs, CLI coding agents, editor plugins) and upstream LLM providers, handling credential injection, model routing, failover, response caching, and local logging in a single binary backed by SQLite.

> Landing page: <https://jiacai2050.github.io/menshen/>  
> Source code: <https://github.com/jiacai2050/menshen>

## Why menshen?

Using several tools (Claude Code, Cursor, custom scripts) across multiple providers (OpenAI, Anthropic, DeepSeek, OpenRouter, local Ollama or vLLM) creates a few recurring problems when there is no local gateway:

- Upstream API keys get copied into `.env` files and editor settings across projects.
- Switching models or working around a `429` rate limit means editing every client's configuration.
- Prompts, tool calls, token counts, and multi-step agent runs are scattered or never recorded locally.
- Identical requests keep hitting upstream APIs and paying for the same tokens again.

menshen handles these locally without routing your traffic or keys through a third-party cloud proxy.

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

- Proxies OpenAI-compatible (`/v1/chat/completions`, `/v1/responses`) and Anthropic-compatible (`/v1/messages`) APIs on one port, including SSE streaming.
- Stores real upstream credentials in `config.toml` (with `${ENV}` expansion) while giving clients a single local gateway token, or passes client auth headers through unchanged when a provider has no `api_key`.
- Routes requests by exact model name or `*` wildcards, splits traffic by `weight` (with `weight = 0` for cold standby), and rewrites upstream model names using `$0`, `$1`, and `$2` capture placeholders.
- Retries network errors, `5xx` responses, and `429` rate limits across remaining targets in weight order, rewriting the model name per hop and aborting immediately if the client disconnects.
- Caches non-streaming JSON and streaming SSE responses in SQLite using canonical SHA-256 keys, replaying matches with `X-Cache: HIT` across providers at zero token cost.
- Groups stateless Coding Agent turns into chronological workflows under `/sessions` across days, restarts, errors, and context compactions without custom client headers, with Markdown and JSON export.
- Embeds a Web dashboard on `localhost:8081` with no external CDN calls, showing request and token trends, per-provider and per-model breakdowns, full request/response logs, and session timelines.
