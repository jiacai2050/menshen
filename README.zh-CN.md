# menshen (门神)

[English](README.md) | 简体中文

一个 Go 二进制实现的本地优先 AI 网关。

面向 Coding Agent 工作流：统一密钥管理，带权重容灾的模型路由，多 Agent 会话同步。

**[官网](https://jiacai2050.github.io/menshen/)** · **[文档](https://jiacai2050.github.io/menshen/docs/)**

```mermaid
flowchart LR
    classDef gateway stroke:#c92a2a,stroke-width:2px;
    classDef local stroke:#0066cc,stroke-width:1.5px;
    classDef ext stroke:#6b7280,stroke-width:1.2px;

    subgraph SG_Clients ["客户端 & Agent"]
        direction TB
        ProxyClients["代理客户端<br/>SDK · Cursor · Claude Code"]
        HookAgents["Hook 捕获 Agent<br/>Antigravity · Copilot CLI"]
    end
    style SG_Clients stroke:#6b7280,stroke-width:1.2px,stroke-dasharray:4 4;

    subgraph SG_Local ["本地控制面 (menshen)"]
        direction TB
        GW["API 网关 (:8080)<br/>鉴权 · 路由 · 容灾 · 缓存"]
        DB[("SQLite WAL<br/>日志 · 会话 · 用量")]
        UI["仪表盘 (:8081)<br/>趋势 · 日志 · 路由测试"]
        GW --> DB
        DB --> UI
    end
    style SG_Local stroke:#0066cc,stroke-width:2px;

    subgraph SG_Upstreams ["上游 Provider"]
        direction TB
        Cloud["云端 API<br/>OpenAI · Anthropic · DeepSeek"]
        Other["OpenRouter · Ollama<br/>兼容 API"]
    end
    style SG_Upstreams stroke:#6b7280,stroke-width:1.2px,stroke-dasharray:4 4;

    ProxyClients -->|"OpenAI / Anthropic API"| GW
    HookAgents -.->|"POST /__ingest"| GW
    GW -->|"鉴权 & 模型改写"| SG_Upstreams

    class GW gateway;
    class DB,UI local;
    class ProxyClients,HookAgents,Cloud,Other ext;
```

## 亮点

- **Key 集中管理**：所有上游密钥只存放在本地一份 `config.toml` 里，不经过任何第三方云代理；客户端只会看到本地网关 token（也可以透传自己的密钥）。
- **自动路由与容灾**：用 glob 模式把模型路由到带权重的主 provider 和冷备 provider，支持模型名改写、错误与 `429` 限流时的重试和请求对冲——在你的客户端感知到失败之前完成切换。
- **会话跨 Agent 同步**：Claude Code、Cursor 或任何 OpenAI/Anthropic SDK 的流量会被重建成完整会话时间线：每一轮对话、工具调用、重试、上下文压缩。导出为 Markdown/JSON，换一个 Agent 接着聊。
- **Agent 集成**：对于无法自定义 base URL 的 Agent，menshen 通过其原生 hook（`POST /__ingest`）捕获模型调用，而非代理转发。目前已支持 [Antigravity](https://jiacai2050.github.io/menshen/docs/antigravity.html)（`menshen -agy-hook`）与 [GitHub Copilot CLI](https://jiacai2050.github.io/menshen/docs/copilot.html)（`menshen -copilot-hook`）。

| 总览与趋势 | 审计日志 |
| :---: | :---: |
| ![总览](docs/screenshot/overview.webp) | ![日志](docs/screenshot/logs.webp) |
| **Agent 会话** | **路由测试器** |
| ![会话](docs/screenshot/sessions.webp) | ![路由测试器](docs/screenshot/route-tester.webp) |

## 快速开始

### 1. 安装

```bash
# macOS & Linux 一行安装（支持 --version、--prefix、--china）
curl -fsSL https://jiacai2050.github.io/menshen/install.sh | sh

# 或通过 Go 安装（1.25+）
go install github.com/jiacai2050/menshen@latest
```

### 2. 配置并启动

```bash
mkdir -p ~/.config/menshen
menshen -gen-config > ~/.config/menshen/config.toml
```

编辑 `~/.config/menshen/config.toml` 填入你的 provider（只配置一个 provider 时，`[model_routes]` 可省略）：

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
  { provider = "openrouter", model = "openai/$0", weight = 2 }, # 80/20 流量分配
]
"deepseek-*" = [{ provider = "deepseek" }]
"claude-*"   = [
  { provider = "claude" },
  { provider = "openrouter-claude", model = "anthropic/$0", weight = 0 }, # 冷备：仅在失败时尝试
]
```

启动网关（API 代理在 `:8080`，Dashboard 在 `localhost:8081`）：

```bash
menshen -config ~/.config/menshen/config.toml
```

### 3. 接入客户端

把任何 OpenAI 或 Anthropic 客户端 / Agent 指向 `http://localhost:8080`：

```bash
# OpenAI Chat Completions
curl http://localhost:8080/chat/completions \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer your-auth-token" \
  -d '{"model": "gpt-4o", "messages": [{"role": "user", "content": "Hello!"}]}'

# Anthropic Messages（Claude Code 可设置 ANTHROPIC_BASE_URL=http://localhost:8080）
curl http://localhost:8080/v1/messages \
  -H "Content-Type: application/json" \
  -H "x-api-key: your-auth-token" \
  -H "anthropic-version: 2023-06-01" \
  -d '{"model": "claude-sonnet-4-6", "max_tokens": 1024, "messages": [{"role": "user", "content": "Hello!"}]}'
```

## 文档

完整指南与架构详解见 **[menshen 文档](https://jiacai2050.github.io/menshen/docs/)**：

- [快速上手](https://jiacai2050.github.io/menshen/docs/getting-started.html)
- [配置](https://jiacai2050.github.io/menshen/docs/configuration.html)
- [厂商配置](https://jiacai2050.github.io/menshen/docs/providers.html)
- [路由](https://jiacai2050.github.io/menshen/docs/routes.html)
- [容灾](https://jiacai2050.github.io/menshen/docs/failover.html)
- [缓存](https://jiacai2050.github.io/menshen/docs/caching.html)
- [Dashboard](https://jiacai2050.github.io/menshen/docs/dashboard.html)
- [Antigravity 集成](https://jiacai2050.github.io/menshen/docs/antigravity.html)
- [GitHub Copilot CLI 集成](https://jiacai2050.github.io/menshen/docs/copilot.html)
- [部署](https://jiacai2050.github.io/menshen/docs/deployment.html)
- [开发](https://jiacai2050.github.io/menshen/docs/development.html)

## 许可证

[Apache-2.0](LICENSE)
