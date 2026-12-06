# menshen 会话（Sessions）与工作流聚合设计

本文介绍 menshen 的 **Sessions（会话工作流）** 设计方案：如何通过单张轻量 SQLite 索引表 `session_turns` 和分层前缀链匹配算法，把无状态的 OpenAI / Anthropic 代理日志聚合成跨多天的工作流，并提供毫秒级查询与 Markdown / JSON 导出。

---

## 1. 问题背景与核心直觉

在扁平审计日志（`/logs`）中，一个执行 50 到 300 步工具调用的 Coding Agent 会迅速刷屏，而且每条请求都重复带着完整的历史对话。Sessions（`/sessions`）的目标是把这些单次 HTTP 请求还原成按时间顺序排列的工作流，方便复盘、统计和导出。

这件事在透明代理场景下有两个现实难点：
1. **拿不到客户端的 Session ID**：绝大多数 Agent（Cursor、Cline、各类 CLI 工具）只发标准的 OpenAI / Anthropic 请求，用户无法控制它们加自定义 Header。实测两份本地真实库共 1,960 条记录，携带显式会话标识的为 0 条。
2. **对话会跨多天、会报错、也会被压缩**：一个真实工作流可能跨越数天，中途可能重启网关、遇到 400/499 后切换模型，或者触发上下文压缩（Compact）。

**核心直觉其实很简单**：LLM API 是无状态的，客户端每推进一轮，都会把之前的历史消息原样带回来。因此，只要在上一轮结束时给对话历史拍几张“指纹快照”存进索引，下一轮请求到达时，就能用它携带的历史消息直接对上暗号——哪怕隔了几天、重启了进程，也能准确接上。

---

## 2. 整体架构：写时归类，读时零 BLOB 扫描

如果完全不改数据库、每次打开页面时再扫全库 `request_bodies` 做聚类，会带来三个硬伤：页面打开慢且内存峰值高、跨 14 天/90 天窗口时动态派生的会话 ID 会漂移导致 404、关闭 `log_request_body` 后聚类直接失效。

因此，方案采用**“写时单次归类、读时只查元数据”**的架构：

```mermaid
flowchart LR
    classDef hot stroke:#0066cc,stroke-width:2px;
    classDef db stroke:#10b981,stroke-width:2px;
    classDef ui stroke:#f59e0b,stroke-width:2px;

    Client["Client / Coding Agent"] --> Proxy["Proxy 热路径<br/>(零额外阻塞)"]
    Proxy -->|"异步入队 s.queue"| Worker["Storage.worker<br/>(单协程串行写)"]

    subgraph SG_Write ["写时单次归类 (同一事务)"]
        direction TB
        Parse["提取消息哈希<br/>input / after_reply / last_pair"]
        Match["四层索引匹配<br/>Tier 0 -> 1 -> 2 -> 3"]
        Parse --> Match
    end

    Worker --> Parse
    Match -->|"O(log N) 查索引 + INSERT"| ST[("session_turns<br/>(轻量索引表)")]
    Worker -->|"存元数据 & Body"| Logs[("request_logs / bodies")]

    subgraph SG_Read ["Dashboard 读路径"]
        direction TB
        List["GET /__report/sessions<br/>纯元数据 GROUP BY (0 次读 BLOB)"]
        Detail["GET /__report/session-detail<br/>WHERE session_id = ? (只读该会话 BLOB)"]
    end

    ST --> List
    ST --> Detail
    Logs -.->|"仅详情页按需读取"| Detail

    class Proxy,Worker hot;
    class ST,Logs db;
    class List,Detail ui;
```

### 为什么只建 1 张 `session_turns` 轻表？

- **不改 `request_logs`**：避免老库执行 `ALTER TABLE` 迁移，也不会把 `request_logs` 行变宽而拖慢已有的 Usage 统计报表。
- **不建可变的 `sessions` 汇总表**：如果单独维护一张汇总表，当 `Cleanup` 清理掉某个跨保留期会话的前半段轮次时，累计 `turns` 和 `tokens` 会出现漂移，还要额外清理孤儿行。用 `session_turns` 配合外键 `ON DELETE CASCADE`，列表页直接做纯元数据 `GROUP BY session_id`（0 次读 BLOB），清理自动完成，计数也不会漂移。

---

## 3. 核心算法：消息指纹与四层匹配

### 3.1 请求里的消息角色，以及哪些内容参与哈希

一次标准的 LLM 对话请求（OpenAI `/chat/completions` 或 Anthropic `/v1/messages`）里，消息列表通常包含以下 5 类角色（`role`）：

| 角色（`role`） | 含义与常见来源 | 是否进入前缀链 | 原因说明 |
| :--- | :--- | :--- | :--- |
| `system` | 全局人设与环境说明（OpenAI 在 `messages` 开头，Anthropic 在顶层 `system` 字段） | **排除** | Coding Agent 常在里面注入当前时间、git 状态、打开的文件列表，每轮内容可能动态变化；混入前缀链会导致每轮断链。单独存 `system_hash` 作辅助参考。 |
| `developer` | OpenAI 新一代模型（o1 / o3 / GPT-5 等）引入的开发者指令角色，作用等同于 `system` | **排除** | 与 `system` 性质相同，合并计入 `system_hash`。 |
| `user` | 用户输入的问题或指令（注：Anthropic 协议把工具返回结果 `tool_result` 也包在 `user` 块里，解析时会拆成独立的 `tool` 消息） | **进入** | 对话的核心驱动内容，跨轮回传时保持稳定。 |
| `assistant` | 模型的回复，可能含正文 `content`、工具调用 `tool_calls` / `tool_use`，以及思考过程 `reasoning_content` / `thinking` | **进入（排除思考过程）** | 客户端回传历史时经常剥离 `thinking` / `reasoning_content`，因此只哈希正文和工具调用，不哈希思考过程。 |
| `tool` | 工具执行后的返回结果（OpenAI 独立 `role: "tool"` + `tool_call_id`；Anthropic 为拆出的 `tool_result`） | **进入** | 构成 Agent 工具调用链的关键状态，带唯一 `tool_call_id`。 |

剔除 `system` 和 `developer` 后，对每条剩余消息 `m` 算一个 16 位十六进制（64-bit）短哈希 `h = shortSHA256(normalized(m))`：
- **纳入计算**：`role`、标准化后的 `content`（`\r\n` 统一为 `\n` 并 `TrimSpace`）、`tool_call_id`，以及 `tool_calls`（`id`、`name`、JSON 键序规范化后的 `arguments`，空串视作 `{}`）。
- **不纳入计算**：`reasoning_content` / `thinking` 块。

### 3.2 累积前缀链与三张“对暗号”快照

把剔除 system 后的消息列表 `msgs`（0-based 下标：`msgs[0], msgs[1], ...`）逐层串起来，形成一条类似区块链的**累积前缀链**。用 `chain(0..i)` 表示从 `msgs[0]` 到 `msgs[i]`（含两端）的累积哈希：

```mermaid
flowchart LR
    classDef msg stroke:#64748b,stroke-width:1.5px;
    classDef hash stroke:#0066cc,stroke-width:2px;

    M0["msgs[0]: user<br/>(h0)"] --> C0["chain(0..0) = hash(h0)"]
    C0 --> C1["chain(0..1) = hash(chain(0..0) | h1)"]
    M1["msgs[1]: assistant<br/>(h1)"] --> C1
    C1 --> C2["chain(0..2) = hash(chain(0..1) | h2)"]
    M2["msgs[2]: tool / user<br/>(h2)"] --> C2
    C2 --> C3["chain(0..3) = hash(chain(0..2) | h3)"]
    M3["本轮回复<br/>(h3)"] --> C3

    class M0,M1,M2,M3 msg;
    class C0,C1,C2,C3 hash;
```

每完成一轮 `(req, resp)`，就对这一轮拍下 **3 张不同范围的快照**，分别记为 **`PI`**、**`PA`**、**`PL`**，专门留给下一轮对暗号：

```text
下标:          0    1    2                       回复
第 2 轮发送：[ u1 , a1 , u2 ]  --->  模型回复：[ a2 ]
             |<------------>|                  |<-->|
               PI = input_hash = chain(0..2)（发出去时的全量快照）
             |<------------------------------------>|
                      PA = after_reply_hash = chain(0..2 + a2)（回复完后的全量快照）
                       |<-------------------------->|
                               PL = last_pair_hash = hash(u2 | a2)（只拍最后一问一答）
```

下面逐个说明 **`PA`**、**`PI`**、**`PL`**（以及辅助字段 `system_hash`、`resp_anchor`）**怎么写、怎么读**。

---

#### ① `PA`（`after_reply_hash`，回复完后的全量快照 — 日常主力）

- **怎么写（落盘时）**：
  - 仅当上游返回 **2xx** 且解析出非空模型回复 `resp` 时写入；报错（4xx/5xx/499）或空回复时写 `""`（不进入局部索引）。
  - 计算方式：`PA = shortSHA256(PI + "|" + hash(resp))`。
  - 例如本轮发 `[u1(0), a1(1), u2(2)]`（`PI = chain(0..2)`），回复 `a2`，则写入 `PA = chain(0..2 + a2)`。
- **怎么读（新请求匹配时 — Tier 1a）**：
  - 在新请求的非 system 消息中找到**最后一条 `assistant` 消息**的下标 `a`。比如新请求是 `[u1(0), a1(1), u2(2), a2(3), u3(4)]`，则 `a = 3`（对应 `a2`）。
  - 算出查询值 `Q_PA = chain(0..a)`（即 `msgs[0..3]` = `[u1, a1, u2, a2]`，刚好截到 `a2` 为止，自动去掉刚追加的 `u3` 或多条 `tool_result`）。
  - 查询 SQL：
    ```sql
    SELECT session_id, system_hash
    FROM session_turns
    WHERE after_reply_hash = ?   -- 传入 Q_PA = chain(0..a)，匹配历史 PA
    ORDER BY created_at DESC
    LIMIT 5;
    ```
  - 无时间窗口限制（跨 3 天、24 天照常命中）。若命中多条，优先选 `system_hash` 一致的记录，其次选最近一条。

---

#### ② `PI`（`input_hash`，发出去时的全量快照 — 重试与容错兜底）

- **怎么写（落盘时）**：
  - 只要请求包含至少 1 条非 system 消息就写入，**即使本轮 400 / 499 / 500 报错没拿到回复也会写**。
  - 计算方式：`PI = chain(0..n-1)`，即本轮全部 `n` 条非 system 输入消息的累积哈希末端值。
  - 例如本轮发 `[u1(0), a1(1), u2(2)]`，写入 `PI = chain(0..2)`。
- **怎么读（新请求匹配时 — 三种兜底路径）**：
  1. **Tier 1b（绕过上一轮回复的 SSE / 格式差异）**：Tier 1a 未命中且 `a >= 2` 时，跳过最后一条可能存在差异的 `assistant` 消息 `msgs[a]`，算出它之前的累积前缀 `Q_PI_before = chain(0..a-1)`（例如 `[u1(0), a1(1), u2(2), a2_drift(3), u3(4)]` 跳过 `a2_drift`，拿 `msgs[0..2]` = `[u1, a1, u2]`）去查历史 `PI`：
     ```sql
     SELECT session_id, system_hash
     FROM session_turns
     WHERE input_hash = ?       -- 传入 Q_PI_before = chain(0..a-1)，匹配历史 PI
     ORDER BY created_at DESC
     LIMIT 5;
     ```
  2. **Tier 1b-err（首步报错后 10 分钟内切模型或续跑）**：Tier 1a 未命中且 `n >= 2` 时，拿首条消息哈希 `Q_PI_first = chain(0..0)` 查最近 10 分钟内的历史 `PI`：
     ```sql
     SELECT session_id, has_error, system_hash
     FROM session_turns
     WHERE input_hash = ?       -- 传入 Q_PI_first = chain(0..0)，匹配历史 PI
       AND created_at >= ?      -- now - 10 分钟
     ORDER BY created_at DESC
     LIMIT 5;
     ```
     仅当命中行 `has_error = 1` 或 `after_reply_hash == ""`（缺失 `PA`）时合并，避免误合已有正常 `PA` 的会话。
  3. **Tier 1c（原样重试 / Regenerate）**：用本轮完整输入 `Q_PI_full = chain(0..n-1)` 查历史 `PI`：
     ```sql
     SELECT session_id, created_at, has_error, system_hash
     FROM session_turns
     WHERE input_hash = ?       -- 传入 Q_PI_full = chain(0..n-1)，匹配历史 PI
     ORDER BY created_at DESC
     LIMIT 1;
     ```
     - `n >= 2`：多轮历史足够独特，直接合并。
     - `n == 1`：必须满足 `间隔 <= 5 分钟` 且（上轮 `has_error = 1` 或 `system_hash` 一致）才合并，防止周一和周五两次独立的 `"hi"` 或 `"review unstaged changes"` 被误合。

---

#### ③ `PL`（`last_pair_hash`，最后一问一答局部快照 — 滑动窗口压缩专用）

- **怎么写（落盘时）**：
  - 仅当 2xx 成功、回复非空，**且**（最后一条输入 + 本轮回复总长度 `>= 32` 字符，或回复含 `tool_calls`）时写入；极短对话（如 `"ok"` / `"yes"`）留空，避免跨会话碰撞。
  - 计算方式：抛开开头旧历史，只拼最后一条输入和本轮回复：`PL = shortSHA256(h_{n-1} + "|" + hash(resp))`。
- **怎么读（新请求匹配时 — Tier 2）**：
  - 当 Tier 1 全量快照都未命中（说明最旧的历史被截断了）且 `a >= 1` 时，取新请求里最后一条 `assistant`（`m_a`）和它前面紧邻的消息（`m_{a-1}`），算 `Q_PL = shortSHA256(h_{a-1} + "|" + h_a)` 去查历史 `PL`：
    ```sql
    SELECT session_id, created_at, system_hash, tool_calls
    FROM session_turns
    WHERE last_pair_hash = ?   -- 传入 Q_PL，匹配历史 PL
      AND created_at >= ?      -- now - 24h (最宽窗口)
    ORDER BY created_at DESC
    LIMIT 5;
    ```
  - 命中后再按上下文收紧时间窗：`m_a` 含 `tool_calls` 允许 24 小时内；否则 `system_hash` 一致允许 6 小时内，不一致仅允许 30 分钟内。匹配后归入原会话并标记 `compacted = 1`。

---

#### ④ 辅助字段：`system_hash` 与 `resp_anchor`

- **`system_hash`**：
  - **写**：将顶层 `system` 字段或开头的 `system`/`developer` 消息拼接后算 `shortSHA256`。
  - **读**：不建索引，只在 Tier 1 多候选打破平局、Tier 1b-err / 1c 守卫以及 Tier 2 时间窗判定时做等值比较。
- **`resp_anchor`**：
  - **写**：2xx 成功且回复纯文本 `>= 40` 字符时，截取前 80 个字符存入。
  - **读（Tier 3 摘要替换压缩）**：仅当 `n <= 3` 且首条用户消息 `>= 80` 字时，查最近 6 小时内最新的 20 条记录：
    ```sql
    SELECT session_id, resp_anchor
    FROM session_turns
    WHERE created_at >= ?      -- now - 6h
      AND resp_anchor != ''
    ORDER BY created_at DESC
    LIMIT 20;
    ```
    在内存中检查 `strings.Contains(firstUserText, resp_anchor)`，命中则归入原会话并标记 `compacted = 1`。

---

### 3.3 四层匹配决策流程图

把上述规则串起来，每条新请求在 `Storage.worker` 落库时按如下顺序决策（所有查找均走 SQLite 索引）：

```mermaid
flowchart TD
    classDef start stroke:#0066cc,stroke-width:2px;
    classDef hit stroke:#10b981,stroke-width:2px;
    classDef compact stroke:#8b5cf6,stroke-width:2px;
    classDef newsess stroke:#f59e0b,stroke-width:2px;

    Start["新请求入库<br/>非system消息数 n, 最后assistant下标 a"] --> T0{"Tier 0: 带 previous_response_id<br/>或 conversation / session_ ?<br/>(排除 prompt_cache_key)"}
    T0 -->|"命中索引"| Hit0["复用 session_id<br/>(无时间窗限制)"]
    T0 -->|"未命中"| T1a{"Tier 1a (主力): a >= 0 且<br/>查 PA: after_reply_hash = chain(0..a) ?"}

    T1a -->|"命中索引"| Hit1["复用 session_id<br/>(跨任意多天 / 支持Fork)"]
    T1a -->|"未命中"| T1b{"Tier 1b (容错): 查 PI<br/>1) a >= 2 命中 input_hash = chain(0..a-1)<br/>2) n >= 2 且10m内命中首步报错 chain(0..0)"}

    T1b -->|"命中索引"| Hit1
    T1b -->|"未命中"| T1c{"Tier 1c (重试): 查 PI<br/>input_hash = chain(0..n-1) ?<br/>(n>=2直接中; n=1须<=5m且同sys/报错)"}

    T1c -->|"命中"| Hit1
    T1c -->|"未命中"| T2{"Tier 2 (滑窗压缩): a >= 1 且<br/>查 PL: last_pair_hash = hash(m_{a-1}|m_a)<br/>在时间窗内 (6h / 30m / tool 24h)?"}

    T2 -->|"命中索引"| HitC["复用 session_id<br/>标记 compacted = 1"]
    T2 -->|"未命中"| T3{"Tier 3 (摘要压缩): n <= 3 且首条>=80字<br/>6h内最新20条 resp_anchor 为其子串?"}

    T3 -->|"命中"| HitC
    T3 -->|"未命中"| New["新建会话<br/>session_id = sess-reqID前12位"]

    class Start start;
    class Hit0,Hit1 hit;
    class HitC compact;
    class New newsess;
```

> **关于 Tier 0 的刻意限制**：OpenAI 的 `prompt_cache_key` 用于前缀缓存路由，多个无关会话可能共享同一个 key，因此**不纳入** Tier 0。

---

## 4. 七个真实场景演练

### 场景 1：跨 3 天续聊 + 中途重启进程（Tier 1a 主力路径）

```text
周一 10:00  Req A1: [ u1 ]  ---> 回复 a1
            落库: session_id = sess-A1, PI = PI_A1, PA = PA_A1

  ... 间隔 3 天，期间 menshen 重启过两次（内存已清空）...

周四 15:00  Req A2: [ u1(0), a1(1), tool_1(2) ]
            1. 找到最后一条 assistant = a1 (下标 a = 1)
            2. 计算 Q_PA = chain(0..1) = hash(hash(u1) | hash(a1)) = PA_A1
            3. 查 SQL: WHERE after_reply_hash = 'PA_A1'
            => 命中 sess-A1（无时间窗限制，不依赖内存缓存）
```

### 场景 2：周一和周五各跑一次相同的 `"review unstaged changes"`（防误合并）

```text
周一 10:00  Req A1: [ "review unstaged changes" ]  ---> 回复 a1 ("发现3个问题...")
            落库: sess-A1, PI = PI_same, PA = PA_Mon

周五 10:00  Req B1: [ "review unstaged changes" ]  (n = 1, 无 assistant)
            1. Tier 1a 跳过 (a = -1)
            2. Tier 1c 查 PI = PI_same 找到了 A1，但 n == 1 且间隔超过 5 分钟
            => 拒绝合并，新建独立会话 sess-B1 ---> 回复 b1 ("改动在proxy.go...")
            落库: sess-B1, PI = PI_same, PA = PA_Fri

周五 10:01  Req B2: [ "review unstaged changes"(0), b1(1), tool_1(2) ]
            => 算出 Q_PA = chain(0..1) = PA_Fri (不同于 PA_Mon)，归入 sess-B1
            => 后续周一的 sess-A1 继续聊时算出 PA_Mon，归回 sess-A1，两者互不串线
```

### 场景 3：客户端剥离思考过程，或 SSE 断流少字（Tier 1b 兜底）

```text
情况 A（剥离思考过程，DeepSeek / Claude 常见）：
  第 1 步回复: thinking="让我分析一下...", content="建议改3处"
  第 2 步回传: content="建议改3处"  (thinking 被客户端删了)
  => 哈希计算排除了 thinking/reasoning，Q_PA == PA，Tier 1a 直接命中

情况 B（SSE 断流或客户端微调了上一轮回复文本）：
  第 2 步输入: [ u1(0), a1(1), u2(2) ]  -> 落库 PI = PI_2 = chain(0..2)
  第 2 步回复: a2 (SSE 末尾少了1个换行) -> 落库 PA = PA_2_broken
  第 3 步输入: [ u1(0), a1(1), u2(2), a2_clean(3), u3(4) ]  (a = 3)
  1. Tier 1a 算到 a2_clean 得 Q_PA = chain(0..3) != PA_2_broken (未命中)
  2. Tier 1b 跳过 a2_clean，算前面的 msgs[0..2] 得 Q_PI_before = chain(0..2) = PI_2
  3. 查 SQL: WHERE input_hash = 'PI_2'
  => 命中第 2 步的 PI，不断链
```

### 场景 4：第 1 步发 OpenAI 报错 `400`，11 秒后切 Claude 跑完 250 步（Tier 1b-err）

```text
10:01:36  Req C1 (OpenAI, HTTP 400): [ u1(0): "参考 run-monkey.sh 写脚本..." ]
          => 报错无回复，落库: session_id = sess-C1, has_error = 1, PI = PI_C1, PA = ""

10:01:47  Req C2 (Claude, HTTP 200): [ u1(0): "参考 run-monkey.sh 写脚本...", m_retry(1) ] (n = 2)
          1. Tier 1a 未命中 (C1 没有 PA)
          2. Tier 1b-err 查 10 分钟内 input_hash = Q_PI_first = chain(0..0) = PI_C1，发现 C1 且 has_error = 1
          => 合并进 sess-C1，后续 250+ 步 Claude 请求统一归在同一个工作流中
```

### 场景 5：从第 3 轮回退修改提问（对话分叉 Fork）

```mermaid
flowchart LR
    classDef main stroke:#0066cc,stroke-width:2px;
    classDef fork stroke:#10b981,stroke-width:2px;

    T1["Step 1<br/>[u1] -> a1"] --> T2["Step 2<br/>[..., u2] -> a2"]
    T2 --> T3["Step 3<br/>[..., u3] -> a3<br/>PA = PA_3"]
    T3 --> T4A["Step 4a (原分支)<br/>[..., u4_old] -> a4_old"]
    T3 -->|"用户回退修改 u4<br/>Q_PA = chain(0..5) 依然等于 PA_3"| T4B["Step 4b (新分支)<br/>[..., u4_new] -> a4_new"]

    class T1,T2,T3,T4A main;
    class T4B fork;
```

因为 `session_turns` 每一轮都索引了自己的 `PA`（`after_reply_hash`，而不只存最后一轮），从第 3 轮分叉出来的 Step 4b 算出 `Q_PA = PA_3`，依然直接命中 Step 3，归属原会话。

### 场景 6：滑动窗口 Compact（最旧的 10 轮被砍掉，Tier 2）

```text
第 15 步（压缩前）：
  输入: [ u1, a1, ..., u14, a14, u15 ]  ---> 回复 a15 ("已修改 storage.go")
  落库: PL = hash(u15 | a15) = PL_15

第 16 步（滑动窗口删掉了 u1..a10）：
  输入: [ u11, a11, ..., u15, a15, u16 ]
  1. 开头缺失 -> Tier 1 的 PA / PI 均失配
  2. Tier 2 取最后一条 assistant (a15) 及其前一条 (u15)，算 Q_PL = hash(u15 | a15) = PL_15
  3. 查 SQL: WHERE last_pair_hash = 'PL_15' AND created_at >= now - 6h
  => 命中第 15 步的 PL，并标记 compacted = 1（时间线上显示 "⚡ Context Compacted" 分隔线）
```

### 场景 7：摘要替换 Compact（如 Claude Code `/compact`，Tier 3）

```text
第 20 步（触发总结）：
  输入: [ u1, a1, ..., "请把以上对话总结成摘要" ]
  => 带着完整历史，由 Tier 1a 归入原会话
  => 回复: "工作总结：已完成 session_turns 表结构设计，下一步实现 storage.go..."
  => 落库: resp_anchor 截取前 80 字

第 21 步（用摘要开新上下文）：
  输入: [ u_new: "以下是之前对话摘要：\n工作总结：已完成 session_turns 表结构设计，下一步实现 storage.go...\n\n请继续写代码" ]
  1. Tier 1 / Tier 2 均失配
  2. n <= 3 且 u_new >= 80 字 -> 触发 Tier 3
  3. 查最近 6h 最新 20 条 resp_anchor（不读 BLOB），发现第 20 步的 resp_anchor 是 u_new 的子串
  => 接回原会话，并标记 compacted = 1
```

---

## 5. SQLite 表结构与老库回填

理解了上述匹配逻辑后，再看 `session_turns` 的表结构就很直观——它与 `request_logs` 保持 1:1 级联关系，只存列表展示所需的极少量元数据和上面提到的匹配索引字段：

```mermaid
erDiagram
    request_logs ||--|| response_logs : "1:1 CASCADE"
    request_logs ||--o| usage_logs : "1:1 CASCADE"
    request_logs ||--o| request_bodies : "1:1 BLOB (详情页才读)"
    request_logs ||--o| response_bodies : "1:1 BLOB (详情页才读)"
    request_logs ||--|| session_turns : "1:1 轻量索引表 CASCADE"

    session_turns {
        TEXT request_id PK
        TEXT session_id "会话ID (有索引)"
        INTEGER created_at "时间戳 (有索引)"
        INTEGER compacted "是否发生Compact"
        TEXT title "首条用户Prompt摘要"
        INTEGER messages_count "消息总数"
        INTEGER tool_calls "工具调用数"
        INTEGER has_error "是否报错(>=400)"
        TEXT explicit_id "原生会话ID (局部索引)"
        TEXT system_hash "系统提示词指纹"
        TEXT input_hash "发出时全量快照 (局部索引)"
        TEXT after_reply_hash "回复后全量快照 (局部索引)"
        TEXT last_pair_hash "最后一问一答快照 (局部索引)"
        TEXT response_id "Responses API ID (局部索引)"
        TEXT resp_anchor "回复前80字摘要锚点"
    }
```

### 建表 DDL

```sql
CREATE TABLE IF NOT EXISTS session_turns (
    request_id       TEXT PRIMARY KEY,
    session_id       TEXT NOT NULL,
    created_at       INTEGER NOT NULL,
    compacted          INTEGER NOT NULL DEFAULT 0,
    title              TEXT NOT NULL DEFAULT '',
    last_input_preview TEXT NOT NULL DEFAULT '',
    messages_count     INTEGER NOT NULL DEFAULT 0,
    tool_calls       INTEGER NOT NULL DEFAULT 0,
    has_error        INTEGER NOT NULL DEFAULT 0,
    explicit_id      TEXT NOT NULL DEFAULT '',
    system_hash      TEXT NOT NULL DEFAULT '',
    input_hash       TEXT NOT NULL DEFAULT '',
    after_reply_hash TEXT NOT NULL DEFAULT '',
    last_pair_hash   TEXT NOT NULL DEFAULT '',
    response_id      TEXT NOT NULL DEFAULT '',
    resp_anchor      TEXT NOT NULL DEFAULT '',
    FOREIGN KEY(request_id) REFERENCES request_logs(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_st_session_created ON session_turns(session_id, created_at ASC);
CREATE INDEX IF NOT EXISTS idx_st_created_session ON session_turns(created_at DESC, session_id);
CREATE INDEX IF NOT EXISTS idx_st_after_reply     ON session_turns(after_reply_hash, created_at DESC) WHERE after_reply_hash != '';
CREATE INDEX IF NOT EXISTS idx_st_input_hash      ON session_turns(input_hash, created_at DESC)       WHERE input_hash != '';
CREATE INDEX IF NOT EXISTS idx_st_last_pair       ON session_turns(last_pair_hash, created_at DESC)   WHERE last_pair_hash != '';
CREATE INDEX IF NOT EXISTS idx_st_explicit        ON session_turns(explicit_id, created_at DESC)      WHERE explicit_id != '';
CREATE INDEX IF NOT EXISTS idx_st_response_id     ON session_turns(response_id)                       WHERE response_id != '';
```

### 老库自动分批回填

升级后首次启动时，无需手动执行迁移脚本，后台会自动追平历史记录：

```mermaid
flowchart LR
    classDef step stroke:#0066cc,stroke-width:2px;
    classDef done stroke:#10b981,stroke-width:2px;

    Boot["启动 OpenStorage<br/>CREATE TABLE IF NOT EXISTS session_turns"] --> Query["查未索引旧记录<br/>LEFT JOIN ... IS NULL<br/>ORDER BY created_at ASC LIMIT 200"]
    Query --> Check{"本批条数 > 0 ?"}
    Check -->|"是"| Batch["逐条解析哈希 -> 匹配归类<br/>小事务写入 session_turns<br/>立即释放 BLOB 内存"]
    Batch --> Query
    Check -->|"否 (全部追平)"| Done["回填结束<br/>后续启动零开销"]

    class Boot,Query,Batch step;
    class Done done;
```

---

## 6. 真实库实证、接口与已知边界

### 两份本地真实数据库实证结果

| 测试数据库 | 记录规模 | 协议分布 | 实证效果 |
| :--- | :--- | :--- | :--- |
| 库 1（OpenAI / DeepSeek） | 393 条 | OpenAI 391 + Claude 2 | 3 个跨天长工作流（最高 127 步 / 31 小时）200/200 步全部连续命中；多次 `"hi"` 独立切分不误合 |
| 库 2（OpenAI + Claude 混合） | 1,567 条 | OpenAI 1,044 + Claude 523（0 条显式会话头） | 聚为 14 个多轮工作流，单会话最长 289 步 / 574.7 小时（24 天）；12 次“首步报错 400/499 后 11 秒切 Claude 续跑 250+ 步”均通过 Tier 1b-err 完整衔接 |

### 页面与报表接口（`/sessions`、`/sessions/<id>`）
- **列表接口（`GET /__report/sessions`）**：支持 `days`（默认 `14`）、`min_turns`（默认 `2`，对应 `Multi-turn only`，走 SQL `HAVING COUNT(*) >= ?`）、`limit`（默认 `200`）与 `offset`，0 次 BLOB 读取。
- **详情接口（`GET /__report/session-detail?id=<session_id>`）**：直接走 `WHERE st.session_id = ? ORDER BY st.created_at ASC`（不受 `days` 窗口限制），自动去重历史上下文，按步骤展示增量，折叠 Thinking / Tool Call / Tool Output，支持 Copy Markdown、Export Markdown（`.md`）和 Export JSON（`.json`）。

### 已知边界（无状态代理的信息论极限）
1. **缓存重放导致的相同首轮歧义**：若两个独立会话发出完全相同的首条 prompt、具有相同的 `system_hash`，且均命中 menshen 缓存拿到了完全相同的响应 `r`，两者的 `after_reply_hash` 会相同；进入第 2 轮时会按最近活跃优先归属。
2. **带外改写摘要**：若客户端用未经过 menshen 的外部模型生成摘要，或大幅改写了上一轮回复，且没有显式会话 ID，算法会保守拆分为新会话，避免跨会话污染。
3. **独立 Subagent**：主 Agent 派发出的全新上下文子 Agent 拥有独立首条消息且无历史前缀重叠，若无共享显式会话 ID，将展示为独立子会话。
