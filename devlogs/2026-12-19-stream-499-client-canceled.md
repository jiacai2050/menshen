# 流式响应被误判为「客户端取消」（499 / client canceled stream）

## 现象

运行日志里大量出现：

```
[INFO] [req-1ef50164…] [aliyun] [499] POST /chat/completions (6.330s)
[INFO] [req-9e413b24…] [aliyun] client canceled stream: context canceled
```

直觉上像是客户端频繁超时 / 主动取消，或上游 aliyun 不稳定。

## 排查（真实 DB 证据）

对线上 DB 只读统计（近 7 天）：

| 指标 | 数值 | 结论 |
|------|------|------|
| 499 占比 | 539 / 684 = **78.8%** | 极高，全是 qwen4-max |
| 499 响应体含 `[DONE]` | **539 / 541 ≈ 99.6%** | 流其实完整结束了 |
| finish_reason | tool_calls 88% + stop 11%，length 0 | 都是自然结束 |
| 响应体大小 | 3.8KB ~ 451KB，全部非空 | 完整响应，不是空连接 |
| 平均时长 | 499 **9.53s** vs 200 7.6s | 499 反而更长 → **不是超时截断** |

抽查 `req-9e413b24…`：`status_code` 修复后为 200，`has_done=yes`，21107 字节，4.77s。

**响应明明完整送达，却被记成「客户端取消」。** 不是 aliyun 报错，也不是客户端超时。

## 问题是怎么发生的

一次流式请求其实**正常完成**了，但客户端收到结束标记后立刻关连接，代理把这次正常收尾误判成「客户端中途取消」。关键：**SSE 的「流结束」是应用层信号 `[DONE]`，而代理看的是传输层的连接 / context 状态，两者不同步。**

```mermaid
sequenceDiagram
    participant A as Agent 客户端
    participant M as menshen 代理
    participant U as aliyun 上游

    A->>M: POST /chat/completions (stream)
    M->>U: 转发请求, 绑定客户端 r.Context()
    U-->>M: SSE 数据块 ...
    U-->>M: data: [DONE]
    M-->>A: 写入 [DONE] 并 flush
    Note over A: 收到完整结果(tool call), 立即关连接
    A-xM: 关闭连接
    Note over M: 仍在 resp.Body.Read() 等上游 EOF
    Note over M,U: 竞态: 客户端关闭 vs 上游 FIN/EOF
    M->>M: r.Context() 被 cancel, 上游 read 返回 context.Canceled (抢在 io.EOF 前)
    Note over M: 误判为客户端取消 → 499 + client canceled stream
```

按时间顺序：

1. 客户端发起流式请求；menshen 转发给上游，**上游请求绑定客户端的 `r.Context()`**（`proxy.go:1119`）。
2. 上游陆续返回 SSE 数据，最后发 `data: [DONE]`（应用层「流结束」）。但上游连接**不会立刻 EOF**（linger）。
3. menshen 把 `[DONE]` 写给客户端并 flush；客户端（agent）拿到完整结果就**立即关闭连接**去执行工具。
4. menshen 回到 `resp.Body.Read()` 等上游 EOF。此时**客户端关闭**与**上游 FIN** 赛跑：客户端关闭 → `r.Context()` cancel → 上游 read 返回 `context.Canceled`，几乎总抢在 `io.EOF` 之前。
5. 旧代码见 `context.Canceled` 就认定「客户端取消」→ 记 499 + 打日志。但响应体里早已含完整 `[DONE]`——其实完整送达了。

## 根因

两个设计因素叠加：

- **上游请求生命周期绑死客户端 context**（`forwardUpstream`, `proxy.go:1119`）：
  ```go
  http.NewRequestWithContext(r.Context(), r.Method, joinUpstreamURL(base, r.URL), body)
  ```
  本意是「客户端走了就别再白嫖上游」，副作用是「客户端正常关连接」也变成「上游被取消」。
- **用传输层事件推断应用层语义**：`context.Canceled` 同时覆盖「完整后收尾」和「真中途断」，单看它无法区分。

### 本质：判定层级错配

代理用**传输层事件**（context 取消 / 连接关闭）推断**应用层语义**（流是否被中途放弃）。对 SSE 这俩不是一回事：

| | 应用层（该看的） | 传输层（旧代码看的） |
|---|---|---|
| 完整结束 | `[DONE]` / `finish_reason` | EOF **或** 客户端随后关闭 |
| 真取消 | 无 `[DONE]` 就断 | context.Canceled |

`context.Canceled` 同时覆盖「完整后收尾」和「真中途断」，单看它无法区分——这就是误判根源。

> 这不是 aliyun 的 bug，也不是 agent 的 bug，更不是网络问题，而是流式代理里「上游 linger + 客户端及时收尾 + context 绑定」三者叠加的固有竞态。任何把客户端 context 直接传给上游、又只用连接状态判断流结束的 SSE 代理都会遇到。

## 修复

核心思路：用**应用层完成信号**消歧。`OpenAIStreamAuditor.IsComplete()`（`protocol_openai.go:93`）在见到 `[DONE]` 时返回 true，正是现成的信号。

### 1. 状态码：完整流不再记 499（`proxy.go`）

```go
statusCode := resp.StatusCode
if clientCanceled && !auditor.IsComplete() {
    statusCode = statusClientClosedRequest // 499
} else if readFailed || writeFailed {
    statusCode = http.StatusBadGateway
}
```

完整送达但客户端随后挂断 → 保留 200；只有真正中途截断（无 `[DONE]`）才记 499。按数据约 99% 的误标 499 纠正为 200，缓存判定也更准（完整响应本就可缓存）。

### 2. 日志：完整流不打「client canceled stream」（`proxy.go` 两个 cancel 分支）

```go
if !auditor.IsComplete() {
    logInfo("[%s] [%s] client canceled stream: %v", …)
}
clientCanceled = true
```

完整后收尾 → 不打任何日志（末尾 `[200] POST …` 已记录该请求）；真截断 → 保留 INFO。INFO 不再被良性行为刷屏。

### 测试（`internal/proxy_test.go`）

- `TestProxyStreamClientClosedAfterCompleteLogs200`：上游发完整流（含 `[DONE]`）后 linger，客户端收到 `[DONE]` 才断开 → 断言 **200** 且日志**不含** `client canceled stream`。
- `TestProxyStreamClientCanceledLogs499`：中途截断（无 `[DONE]`）→ 断言 **499** 且日志**含** `client canceled stream`。
- 辅助 `cancelAfterDoneResponseWriter`：累积写入字节，见到 `[DONE]` 才 cancel，避免 chunk 切分误判。

## 验证

- 两个针对性测试 PASS，完整 `go test ./internal/` 通过
- `go vet ./...` + gofmt 干净
- 真实 DB 只读核对：修复后这类请求落库为 200

## 经验教训

1. **流式代理判断「流结束」要看应用层信号（`[DONE]` / `finish_reason`），不能只看连接 / context 状态。** 传输层关闭 ≠ 应用层取消。
2. **把下游 context 传给上游是双刃剑**：利于资源回收，但会让「客户端正常收尾」表现为上游 `context.Canceled`，必须用完整性信号消歧。
3. **指标异常先查数据再下结论**：78.8% 的 499 看似客户端问题，但「99.6% 含 `[DONE]`、499 平均时长反而更长」直接推翻了超时假设。
4. **状态码与日志要同步修**：只改状态码会留下误导性日志噪音；两者都应以同一完整性判定为准。

## 关联

- 同期发现并修复：响应缓存命中（`from_cache=1`）被误索引为会话新 turn，导致 turn 重复 / 虚假会话。已在 `saveExchangeSync` 与 `backfillSessionTurnsBatch` 跳过缓存命中，并清理历史 5 条重复 `session_turns`。与本问题同源——都是「重放 / 收尾」被误当成「新事件 / 取消」。
