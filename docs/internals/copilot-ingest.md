# GitHub Copilot CLI → menshen 接入方案

把 GitHub Copilot CLI 的模型调用记录进 menshen DB，复用现有 logs / sessions / usage / latency 仪表盘。

> 状态：**已实现**（共享工具 `internal/hookutil/`；客户端 `internal/copilot/` + `menshen -copilot-hook`；统一端点 `POST /__ingest`）。数据源基于本地 `~/.copilot/session-state/<session-id>/events.jsonl` 实测 schema 与 [GitHub Copilot hooks reference](https://docs.github.com/en/copilot/reference/hooks-reference)。

## 0. 目标与数据流

```
Copilot CLI 每轮结束（agentStop / subagentStop / preCompact）
  → Command hook: menshen -copilot-hook -config <menshen.toml>
  → 读 transcriptPath（events.jsonl），取新增 session.usage_record
  → 通过 usageId === apiCallId 关联 assistant.message，重建 OpenAI exchange
  → POST /__ingest（主 listen，网关鉴权，幂等）
  → menshen SaveIngestedExchange 落库 + 显式 session_id 索引
```

**核心原则与 Antigravity 一致：token 用量与耗时取自 `session.usage_record` 上报值，不靠重建 body 反推。**

## 1. 关键设计决策

| 决策点 | 推荐 | 备选 / 权衡 |
|--------|------|-------------|
| Hook 类型 | **Command hook（`exec` + `args`）** | HTTP hook 默认仅允许 `https://`，且只发元数据不含 `events.jsonl` 内容，还要额外设 `COPILOT_HOOK_ALLOW_LOCALHOST=1`（弃） |
| 触发事件 | **`agentStop` + `subagentStop` + `preCompact`** | `sessionEnd` 不带 `transcriptPath`（弃） |
| 粒度 | 每个 `session.usage_record` = 一条 exchange/turn | 按用户轮次聚合（不符 menshen 每请求模型，弃） |
| 关联键 | `usage.accounting.usageId` === `assistant.message.data.apiCallId` | 样本实测 **38/38** 精确匹配；多条 `assistant.message` 共享同一个 `apiCallId` 时合并 |
| 幂等 ID | **`copilot-<usage_record.id>`**（事件自身 UUID） | **`accounting.sequence` 在 subagent 中会重置回 1**，不能直接用 `<sessionId>-<sequence>` |
| session 分组 | 显式 `session_id = session.start.data.sessionId`，缺少或无法解析时回退到 hook stdin | 靠哈希链匹配（脆弱，弃） |
| body 格式 | 重建 OpenAI `chat.completion` 风格（兼容现有 UI / session 索引） | 存原始事件 JSON（UI 不友好） |
| capture 形态 | **集成进 menshen 主体，`-copilot-hook` 启动** | 独立二进制（多一个分发，弃） |
| 状态记录 | 本地 JSON 文件（`~/.gemini/` 外另放 `~/.copilot/menshen-capture/` 或统一 `~/.menshen/capture/copilot/`） | 服务端光标查询（多端点，弃） |
| 端点复用 | 统一复用 **`POST /__ingest`**（不保留 `/__ingest/agy` 别名） | 每个 Agent 新建一个重复 handler（冗余） |

## 2. Hook 配置（Copilot CLI）

用户级：`~/.copilot/hooks/menshen.json`（或 `$COPILOT_HOME/hooks/menshen.json`）。仓库级为 `.github/hooks/*.json`。

```json
{
  "version": 1,
  "hooks": {
    "agentStop": [
      {
        "type": "command",
        "exec": "/abs/path/menshen",
        "args": ["-copilot-hook", "-config", "/abs/path/menshen.toml"],
        "timeoutSec": 10
      }
    ],
    "subagentStop": [
      {
        "type": "command",
        "exec": "/abs/path/menshen",
        "args": ["-copilot-hook", "-config", "/abs/path/menshen.toml"],
        "timeoutSec": 10
      }
    ],
    "preCompact": [
      {
        "type": "command",
        "exec": "/abs/path/menshen",
        "args": ["-copilot-hook", "-config", "/abs/path/menshen.toml"],
        "timeoutSec": 10
      }
    ]
  }
}
```

stdin 输入需兼容两种字段命名（camelCase 与 VS Code 兼容 snake_case）：
- `sessionId` / `session_id`
- `transcriptPath` / `transcript_path`

Fail-open：始终 exit 0、输出 `{}`，错误写 stderr，绝不阻断 Copilot。

## 3. `events.jsonl` → menshen 映射

样本实测事件类型（节选）：
- `session.usage_record`：每次模型调用 1 条，含完整 token、延迟、模型、finishReason、usageId
- `assistant.message`：通过 `data.apiCallId` 关联 `usage_record`，可能因分块有多条
- `user.message`：用户输入（`data.content`）
- `tool.execution_start` / `tool.execution_complete`：通过 `data.toolCallId` 与 `assistant.message.data.toolRequests[].toolCallId` 精确匹配

### usage（关键，OpenAI 式——与 Antigravity 相反！）

实测样本（`seq=2`）：
- `inputTokens = 20630`
- `cacheReadTokens = 19893`
- `cacheWriteTokens = 734`
- `copilotUsage.tokenDetails`: `input=3, cache_read=19893, cache_write=734, output=218`
- 校验：`3 + 19893 + 734 = 20630`

因此 `inputTokens` **已经包含** `cacheReadTokens` 和 `cacheWriteTokens`：

```text
prompt_tokens     = usage.inputTokens
cached_tokens     = usage.cacheReadTokens
completion_tokens = usage.outputTokens
total_tokens      = usage.inputTokens + usage.outputTokens
duration_ms       = usage.duration   // 真实毫秒延迟，可直接用于 P50/P95 看板
```

> 对比：Antigravity 是 Anthropic 式（`input_tokens` 为 fresh-only，需要加 `cache_read_tokens`）；Copilot 是 OpenAI 式（`inputTokens` 已含缓存部分，**不要再加 `cacheReadTokens`**）。

### exchange 元信息

```text
id          = "copilot-" + usageRecordEvent.id
source      = "copilot"
session_id  = session.start.data.sessionId（缺少或无法解析时为 hook.sessionId 或 hook.session_id）
model       = usage.model
provider    = "copilot"
path        = "/copilot/events"
created_at  = usageRecordEvent.timestamp (RFC3339)
status_code = 200
duration_ms = usage.duration
```

### `response_body` ← 关联的 `assistant.message`(s)

按 `apiCallId == usage.accounting.usageId` 收集同一调用的所有 `assistant.message`：
- `content` → 拼接各条 `data.content`
- `reasoning_content` → 拼接各条 `data.reasoningText`（如有）
- `tool_calls` → 收集 `data.toolRequests[]`，直接使用真实 `toolCallId`、`name`、JSON 序列化 `arguments`
- `finish_reason` → 优先用 `usage.finishReason`，缺失时根据是否有 `tool_calls` 推断 `tool_calls` / `stop`

### `request_body` ← 历史上下文重建

遍历该 `usage_record` 之前的事件，按 OpenAI `messages` 格式重建可见上下文：
- `user.message` → `{"role": "user", "content": data.content}`
- `assistant.message`（按 `apiCallId` 合并）→ `{"role": "assistant", "content": ..., "tool_calls": ...}`
- `tool.execution_complete` → `{"role": "tool", "tool_call_id": data.toolCallId, "content": result/error}`

说明：
- Copilot CLI 支持 `system.message` 事件，若需要可取最新一条放在 `messages[0]`（`role: "system"`）。
- 请求体同样是语义重建，不保证与 wire request 逐字节一致，但 token/延迟指标完全准确。

## 4. 代码组织与复用

建议把 `internal/agy/` 中的通用 hook 基础设施抽出来，避免重复实现：

```text
internal/hookutil/          # 或 internal/ingest/
  client.go                 # postPayload / retrySpool / expandHome（区分永久 4xx 与可重试 401/403/5xx/网络错误）
  state.go                  # safeID / loadCursor / saveCursor / spoolPayload（原子写）
  types.go                  # 通用 Payload / Usage 结构

internal/agy/
  mapping.go                # Antigravity transcript_full.jsonl → Payload
  hook.go                   # 薄封装调用 hookutil

internal/copilot/
  mapping.go                # Copilot events.jsonl → Payload
  hook.go                   # 薄封装调用 hookutil（兼容 camelCase/snake_case stdin）
  mapping_test.go
  hook_test.go
```

服务端：
- 服务端 handler 与 agent 无关，已泛化为 `internal/ingest.go` 的 `handleIngest`，统一使用 `/__ingest`（不保留 `/__ingest/agy` 别名）。
- `main.go` 增加 `-copilot-hook` flag（复用 `runHook` 读取 `-config` 里的 `listen` 和 `auth.token`）。

## 5. Cursor 与 Spool 策略

- Copilot 的 `events.jsonl` 是只追加（append-only）的 JSONL，每条事件都有唯一 `id`（UUID）。
- Cursor 文件记录 `last_event_id`（或 `last_line` 行号 / 已处理的最后一条 `session.usage_record` 事件 ID），每次只扫描并发送新增的 `session.usage_record`。
- 父会话和子代理 hook 对同一 transcript 使用主 session ID 归组并共用 cursor；并发 hook 可能重复发送，但 DB 幂等去重。
- 失败时按原子写落盘到 spool 目录，下次 hook 重试；损坏 JSON 或不可重试的 `4xx`（`400`/`404`/`405`/`413`/`422`）直接丢弃，`401`/`403`/5xx/网络错误保留并中止本轮重试。
- DB 侧 `INSERT OR IGNORE` 保证即使 cursor 丢失或并发重放也不会产生重复记录。

## 6. 限制与待确认项

1. **subagent 归组**：Copilot 的 `events.jsonl` 中包含 subagent 的 `session.usage_record`（其 `accounting.sourceSessionId` 可能不同）。首期默认统一归入主 `sessionId`；若后续希望拆分子会话，可考虑用 `usage.accounting.sourceSessionId` 作为 `session_id`。
2. **builtin `general-purpose` 子 agent**：据文档不会触发 `subagentStop`，但它的 `session.usage_record` 仍会写入主 `events.jsonl`，下次主 `agentStop` 触发时会被一并补抓。
3. **工具输出体积**：`tool.execution_complete.data.result` 可能较大，必要时可做截断或沿用现有 `8 MiB` ingest 请求体上限（单条 payload 超限则跳过/截断工具输出）。
4. **重复/无 `assistant.message` 的调用**：若某些内部调用有 `session.usage_record` 但无对应 `assistant.message`（如压缩或纯服务端调用），仍应正常入库（`response_body` 置空或只填元信息），保证 token 统计不丢。
