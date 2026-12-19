# Antigravity → menshen 接入方案

把 Antigravity（Google 反重力 agent）的模型调用记录进 menshen DB，复用现有 logs / sessions / usage 仪表盘。

> 状态：**已实现**（客户端 `internal/agy/` + `menshen -agy-hook`；服务端 `internal/agy_ingest.go` + `/__ingest/agy`）。用户指南见 `docs/antigravity.md`。下文保留设计决策；已按推荐默认落地（显式 session_id、重建 OpenAI body、工具输出预览、短超时 POST+spool），并修复了 review 提出的 6 项问题（原子幂等、retrySpool 永久/可重试区分、cursor defer 保存、IPv6 host、路径校验、空 Args）。数据源样本见 `devlogs/`。

## 0. 目标与数据流

```
Antigravity 每次模型调用后
  → PostInvocation hook
  → capture 工具读 transcript_full.jsonl，按 step_index 取新增 PLANNER_RESPONSE
  → 映射成 menshen exchange（usage 用 transcript 上报值）
  → POST /__ingest/agy（主 listen，网关鉴权，幂等）
  → menshen SaveExchange 落库 + session 索引
```

**核心原则：token 用量取自 transcript 上报的 `input/output/cache_read`，不靠重建 body 反推。**
即使请求体重建不完整，token 指标也准确——把「指标准确」和「body 保真」解耦。

## 1. 关键设计决策（推荐 + 备选）

| 决策点 | 推荐 | 备选 / 权衡 |
|--------|------|-------------|
| 粒度 | 每个 `PLANNER_RESPONSE` = 一条 exchange/turn | 按用户轮次聚合（不符 menshen 每请求模型，弃） |
| session 分组 | ingest 带**显式 `session_id`=conversationId**，menshen 强制归组 | 靠 menshen 哈希链匹配（需重建完整增长上下文，脆弱） |
| body 格式 | 重建 **OpenAI chat.completion 风格**（兼容现有 UI/session 索引） | 存原始 transcript JSON（UI 不友好） |
| 请求体保真 | 重建可见上下文（user/assistant/tool），**接受缺隐藏 system prompt** | 拿不到真实 wire 请求，语义级记录的固有限制 |
| 幂等 | `request_id = agy-<conv>-<step_index>`，DB 主键去重 | 增量 step_index 跟踪只是优化，DB 去重是兜底 |
| capture 形态 | **集成进 menshen 主体，`-agy-hook` 启动（已定）** | 独立 `cmd/agy-capture` 二进制（多一个分发，弃） |
| hook 阻塞 | 短超时 POST + 失败 spool 本地文件待重试，**始终 exit 0 / `{}`** | 纯异步 spool + 独立 daemon（更复杂） |
| 状态记录 | **本地 JSON 文件（每会话一个，已定）** | menshen 光标查询（多端点 + 往返，弃） |
| 工具输出 | 默认存 transcript 预览；可选读 `steps/N/output.txt` 全量 | 全量更大更慢 |
| **端点位置** | **主 listen（API listener），path `/__ingest/agy`**（已定） | dashboard listener（弃） |

## 2. Ingest API 契约

- **Path**：`POST /__ingest/agy`
- **Listener**：**主 listen**（`ServeAPIHTTP`，如 `:8080`），**不是** dashboard listener
- **鉴权**：沿用网关 auth。`auth.enable=true` 时需 `Authorization: Bearer <token>` 或 `x-api-key: <token>`；capture 必须带 token
- **注册位置**：`ServeAPIHTTP` 鉴权检查之后、`findProtocol` 分发之前：
  ```go
  if r.URL.Path == "/__ingest/agy" {
      g.handleAgyIngest(w, r)
      return
  }
  ```

请求体：
```json
{
  "id": "agy-fed6c094-3",
  "source": "antigravity",
  "session_id": "fed6c094-775d-4457-b807-286c2eeffe92",
  "model": "gemini-helium-medium",
  "provider": "antigravity",
  "path": "/antigravity/transcript",
  "created_at": "2026-12-19T10:26:45Z",
  "status_code": 200,
  "duration_ms": 0,
  "request_body": { "model": "...", "messages": [ ... ] },
  "response_body": { "choices": [ { "message": { "role":"assistant", "content":"...", "reasoning_content":"...", "tool_calls":[] } } ] },
  "usage": { "prompt_tokens":12608, "completion_tokens":270, "total_tokens":12878, "cached_tokens":0 }
}
```

响应：
- `200 {"ingested":true}`
- 重复 `200 {"ingested":false,"duplicate":true}`
- 校验失败 `400`；未鉴权 `401`

## 3. Transcript → menshen 映射

### usage（关键，Anthropic 式）
```
prompt_tokens     = input_tokens + cache_read_tokens
cached_tokens     = cache_read_tokens
completion_tokens = output_tokens
total_tokens      = input_tokens + cache_read_tokens + output_tokens
```
依据：`input_tokens` 是 fresh（未缓存）prompt，`cache_read_tokens` 是缓存命中部分；
样本中 cache_read 随上下文累积单调增长（12609→16002→…→36426），input 只是增量。

### response_body ← PLANNER_RESPONSE
- `content` → message.content
- `thinking` → message.reasoning_content
- `tool_calls` → message.tool_calls

### request_body ← 该 step 之前的上下文重建为 messages
- `USER_INPUT` → user 消息（提取 `<USER_REQUEST>` 内文）
- 先前 `PLANNER_RESPONSE` → assistant 消息（content + tool_calls）
- `GENERIC`（工具结果）→ tool 消息

### 其它字段
- `session_id` = conversationId（显式归组）
- `created_at` = step.created_at（ISO UTC）→ UnixMilli
- `provider` = "antigravity"，`path` = "/antigravity/transcript"（标明语义级来源）
- `duration_ms`：transcript 无模型耗时，暂置 0（或相邻 step 时间差近似，待定）
- `GENERIC` 工具步**不单独落库**（无 token），折进下一模型轮的 request 上下文

## 4. Capture 逻辑（`menshen -agy-hook`）

集成进 menshen 主体，默认仍起 server；加 `-agy-hook` 则作为 hook 客户端运行：

- `CLIOptions` 加 `AgyHook bool`；`ParseCLI` 加 `-agy-hook` flag
- `main.go` 分发顺序：`-version` → `-gen-config` → `-agy-hook` → 默认 server
- 实现在 `internal/agy` 包的 `RunAgyHook(endpoint, token)`，**fail-open（始终 exit 0 / 输出 `{}`）**
- **复用 `-config`**：main.go 从配置推导 endpoint（`listen` 端口 + 127.0.0.1）与 token（`auth.token`）作为参数传入，`internal/agy` 不依赖 internal.Config
- hook 模式是**客户端**，需另有正常 server 在跑；不启动 storage/server

处理步骤：

1. 读 stdin payload → 拿 `conversationId`、`transcriptPath`
2. 读状态文件（按 conv 记录 `last_step_index`）
3. 解析 transcript，取 `step_index > last` 的 **PLANNER_RESPONSE**
4. 对每个新 step：重建 request/response + usage → `POST /__ingest/agy`（短超时，带网关 token）
5. 成功 → 更新 `last_step_index`；失败 → spool 到本地文件，下次重试
6. 始终输出 `{}`、exit 0（fail-open，不阻塞 agent）

### 状态记录（本地文件，已定）

- **位置**：`~/.gemini/menshen-capture/state/<conversationId>.json`（用户目录，不污染工作区，不用 /tmp）
- **内容**：
  ```json
  { "last_step_index": 5, "updated_at": "2026-12-19T10:27:01Z" }
  ```
- **读**：启动时读该文件取 `last`；文件不存在 / 损坏 → `last = -1`
- **写**：**POST 成功后**才推进 `last` 到该 step，原子写回（写临时文件再 `os.Rename`，rename 原子，防写一半被读到）
- **并发**：每会话独立文件，不同会话（含并行 subagent）互不竞争
- **spool**：失败 step 落 `~/.gemini/menshen-capture/spool/`，下次运行重试
- **失败 / 漂移**：POST 失败不推进 `last`；状态丢失最多重处理整段，但 DB 主键幂等（`agy-<conv>-<step>`）忽略重复——**状态是优化，DB 去重是正确性兜底**

注意事项：
- **增量用 `step_index`（全局递增），不要用 `invocationNum`**——后者每个用户轮次重置为 0
- 网关 token 从 `-config` 的 `auth.token` 读取（不硬编码）；endpoint 由 `listen` 推导
- 状态 / spool 目录：`~/.gemini/menshen-capture/`（hook cwd 是工作区，需绝对路径）
- 工具输出截断：transcript 的 GENERIC content 可能含 `file:///…/steps/N/output.txt` 引用，按需读全量

## 5. 代码组织

`internal/agy` 包**只放 hook 客户端**（含共享的 Payload 契约）；server 端 handler 留在 internal。

```
internal/agy/        # 仅 hook 客户端
  hook.go      # RunAgyHook(endpoint, token)：读 stdin + 增量 + POST
  mapping.go   # transcript step → Payload（usage / body 重建）
  state.go     # 本地状态文件 + spool
  types.go     # Payload 契约（client marshal / server unmarshal 共享）
  *_test.go
```

server 端（internal 包）：
- `internal/agy_ingest.go`（新）：`handleAgyIngest`——解码 `agy.Payload` → 转 RequestLog/ResponseLog/UsageLog → 幂等 + 显式 session → 复用 `SaveExchange`
- `internal/proxy.go`：`ServeAPIHTTP` 鉴权后注册 `/__ingest/agy` → `g.handleAgyIngest`
- `internal/storage.go`：显式 session_id 落库支持（小改）
- `internal/config.go`：`CLIOptions.AgyHook` + `-agy-hook` flag
- `main.go`：`-agy-hook` 分发→读 config 推导 endpoint/token→`agy.RunAgyHook(endpoint, token)`（fail-open）

**导入方向单向 `internal → internal/agy`**（server 引用 Payload 类型）；hook 包不 import internal（RunAgyHook 参数化 endpoint/token），无环，**无需 Store 接口**。

- **幂等落库**：`request_logs.id` 主键，重复 INSERT OR IGNORE / 先查存在
- **显式 session**：ingest 用传入 session_id 直写 session_turn（绕过 hash 匹配）

## 6. 文件清单

| 文件 | 改动 |
|------|------|
| `internal/agy/hook.go`（新） | RunAgyHook：读 stdin + 增量 + POST |
| `internal/agy/mapping.go`（新） | transcript → Payload 映射 |
| `internal/agy/state.go`（新） | 本地状态文件 + spool |
| `internal/agy/types.go`（新） | Payload 契约 |
| `internal/agy_ingest.go`（新） | server handler `handleAgyIngest` + 幂等 + 显式 session |
| `internal/proxy.go` | `ServeAPIHTTP` 注册 `/__ingest/agy` |
| `internal/storage.go` | 显式 session_id 落库支持 |
| `internal/config.go` | `CLIOptions.AgyHook` + `-agy-hook` flag |
| `main.go` | `-agy-hook` 分发 |
| `internal/agy/*_test.go`（新） | 映射、增量、状态 |
| `internal/agy_ingest_test.go`（新） | server handler 幂等、session 归组 |
| `devlogs/` 或 docs | 接入说明 + hooks.json 示例 |

## 7. 测试

- ingest：重复 POST 同 id → 只落一条；usage 映射正确；同 conv 多 turn → 一个 session；未带 token → 401
- 映射单测：input+cache_read→prompt；tool_calls/thinking 重建；USER_REQUEST 提取
- capture：增量（step_index 推进）、fail-open、spool 重试
- e2e：ingest 后 dashboard 能查到 antigravity 会话

## 8. 局限（需知晓）

1. **请求体非 wire 原文**：缺隐藏 system prompt，是语义级重建（token 仍准，因取自上报值）
2. **duration 缺失**：transcript 无模型耗时
3. **工具输出可能截断**：默认预览
4. **session 机制**：menshen 现有 session UI 假设完整增长上下文；显式 session + 重建上下文需验证 `buildSessionDetail` 渲染正常（可能要小调）

## 9. 待拍板

1. session 分组：**显式 session_id**（推荐）还是哈希重建？
2. body：重建 OpenAI 格式（推荐）还是存原始 transcript？
3. capture：~~扩展 Go agy-capture~~ → **已定：集成进主体 `-agy-hook`**
4. hook：短超时 POST+spool（推荐）还是纯异步 daemon？
5. 工具输出：预览（推荐）还是读全量？

> 端点位置已定：主 listen + `/__ingest/agy` + 网关鉴权。

## 附：hooks.json 示例

```json
{
  "menshen-capture": {
    "PostInvocation": [
      { "type": "command", "command": "/abs/path/menshen -agy-hook -config /abs/path/menshen.toml" }
    ]
  }
}
```
