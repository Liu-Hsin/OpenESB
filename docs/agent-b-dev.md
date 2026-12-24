# Agent B 开发文档 · 消费转发与可靠性治理（Go）

| 项目 | 内容 |
|---|---|
| 文档版本 | v1.0 |
| 目标读者 | Agent B（独立开发，无需等待 Agent A） |
| 开发语言 | Go 1.22+ |
| 需求依据 | `docs/requirements.md`（第 4、5.2、6、7、11 节） |
| 职责范围 | 分区调度、有序位点提交、Worker 池、按 host 连接池、目标隔离与背压、指数退避重试、延迟队列、DLQ、熔断、优雅关闭 |

---

## 1. 任务目标与边界

### 1.1 你要交付什么

一个可被 `cmd/forwardmq/main.go` 直接装配的消费转发包，仅依赖冻结契约 `contract.QueueStore` 工作，不关心消息如何接入或持久化。

### 1.2 严格禁止（Do NOT）

- 禁止实现 HTTP 接入 API、鉴权、WAL、分区哈希、幂等去重（Agent A 的职责）
- 禁止修改 `pkg/contract/`（除非收到双方确认的契约变更指令）
- 禁止写入 `internal/gateway/`、`internal/queue/` 与 `cmd/`
- 禁止无界 goroutine、无界队列、每次转发新建 `http.Client`、无超时的 HTTP 请求
- 禁止引入外部中间件依赖；尽量只用标准库

### 1.3 对外暴露的 API（必须严格一致）

```go
package forwarder

func NewForwarder(cfg ForwarderConfig, store contract.QueueStore) *Forwarder
func (f *Forwarder) Run(ctx context.Context) error
```

---

## 2. 工程结构与文件清单

```
pkg/contract/                  # 只读
  message.go / store.go / errors.go / metrics.go

internal/dispatcher/           # Agent B 负责
  scheduler.go                 # 每分区调度协程，批量 Fetch
  ordered_commit.go            # 有序位点提交器（防乱序丢消息）
  config.go

internal/forwarder/            # Agent B 负责
  forwarder.go                 # Forwarder 结构、Run(ctx)、优雅关闭
  worker_pool.go               # 固定 Worker 池
  host_pool.go                 # 按 host 独立 http.Transport + 信号量 + 令牌桶
  http_client.go               # 单次转发执行、超时三件套、响应体限流
  config.go

internal/retry/                # Agent B 负责
  backoff.go                   # 指数退避 + 抖动
  timing_wheel.go              # 时间轮延迟队列
  dlq.go                       # 死信判定与 PutDLQ 投递
  circuit_breaker.go           # 熔断状态机
  config.go

*_test.go                      # 各包单元测试
```

---

## 3. 共享契约速查

完整定义见 `docs/requirements.md` 第 4 节。你只调用三个方法：

- `Fetch(ctx, partition, offset, limit)`：从 `offset`（含）起最多 `limit` 条，**不阻塞**，无消息返回空切片
- `Commit(ctx, partition, offset)`：提交已连续处理到的位点；必须按 offset 升序、连续调用，不得回退
- `PutDLQ(ctx, msg, reason)`：写入死信分区，返回 DLQ offset

---

## 4. 详细设计

### 4.1 有序位点提交（`ordered_commit.go`）—— 最关键的正确性保证

同分区的消息会被并发转发，完成顺序可能乱序。**绝不能让先完成的高 offset 消息直接 Commit**，否则中间未完成的消息在重启后会被跳过。

实现每分区一个 `OrderedCommitter`：

```go
type OrderedCommitter struct {
    store      contract.QueueStore
    partition  int32
    mu         sync.Mutex
    next       int64            // 下一个可提交的 offset，初始为 Fetch 的首条 offset
    pending    map[int64]bool   // 已处理完成但等待前序完成的 offset
    inflight   int64            // 当前在途数量
}
```

算法：
1. `Track(offset)`：调度器分发消息前调用，`inflight++`
2. `Done(offset, success bool)`：
   - 若 `success == false` 且消息已转入重试或 DLQ，仍视为「本轮处理完成」，可推进位点（因为消息已由延迟队列或 DLQ 另行保管）
   - 加锁，将 `offset` 记入 `pending`
   - `for pending[next] { delete(pending, next); next++; 需要提交的位点 = next - 1 }`
   - 解锁后调用 `store.Commit(ctx, partition, 位点)`；提交失败需重试直至成功或上下文取消
   - `inflight--`
3. 位点提交失败时禁止跳过，需持续重试并告警

### 4.2 分区调度器（`scheduler.go`）

- 每个分区启动 1 个 goroutine，维护 `cursor`（本分区下一个待拉取 offset）
- 循环：`Fetch(ctx, partition, cursor, 100)` → 对每条消息调用 `committer.Track(offset)` → 投入 Worker 池（或延迟队列）→ `cursor += len(msgs)`
- 无消息时 `time.Sleep(10ms)`（退避至 50ms 上限），收到 `ctx.Done()` 时退出
- **防重复拉取**：`ctx` 取消时不再 Fetch；已 Fetch 的消息必须全部完成并推进位点后才算退出完成
- 每分区在途上限（如 512），避免单分区塞满 Worker 池导致其他分区饥饿

### 4.3 Worker 池（`worker_pool.go`）

- 固定 `Workers`（默认 256）个 goroutine，消费有界任务 channel（容量 = Workers × 2）
- 任务结构：`type task struct { msg *contract.Message; committer *OrderedCommitter }`
- `Submit` 在池满时阻塞（由调度器背压），**禁止动态扩容 goroutine**
- 每个 Worker 执行 `http_client.go` 的转发，然后调用 `committer.Done(msg.Offset, ok)`

### 4.4 按 host 连接池与隔离（`host_pool.go`）

```go
type hostClient struct {
    transport  *http.Transport
    semaphore  chan struct{}   // 容量 = HostConcurrency
    limiter    *TokenBucket    // 速率 = HostQPS
    breaker    *CircuitBreaker
    lastUsed   atomic.Int64
}
```

- 使用 `sync.RWMutex + map[string]*hostClient` 缓存，key 为 `url.Parse(target).Host`（含端口）
- 每个 `http.Transport` 独立配置：
  - `MaxIdleConnsPerHost = HostConcurrency`
  - `MaxConnsPerHost = HostConcurrency`
  - `IdleConnTimeout = 90s`
  - `DialContext` 使用 `net.Dialer{Timeout: ConnectTimeout}`
- 定时清理（每 5 分钟）超过 10 分钟未使用的 hostClient，调用 `CloseIdleConnections()`
- 转发前顺序获取：`breaker.Allow()` → `limiter.Allow()`（阻塞等待或退避）→ `semaphore <- struct{}{}`；释放顺序相反，必须使用 `defer`
- **隔离保证**：某 host 的 semaphore 或 breaker 耗尽，只阻塞该 host 的任务，不影响其他 host 的 Worker

### 4.5 单次转发执行（`http_client.go`）

1. 构造 `http.Request`，设置 `context.WithTimeout(ctx, TotalTimeout)`
2. 透传 `Message.Headers` 白名单字段 + `X-Trace-Id` + `X-Message-Id` + `X-Attempt`
3. 若 `Message.Body != nil` 使用 `bytes.NewReader(msg.Body)`
4. 使用 `http.Client{Transport: hostClient.transport, Timeout: TotalTimeout}` 发起请求
5. 响应头超时由 `Transport.ResponseHeaderTimeout` 控制
6. 使用 `io.LimitReader(resp.Body, MaxResponseBytes+1)` 读取并立即 `Close()`，超限判定为失败
7. 判定：
   - `200 <= status < 300` → 成功
   - `408`、`429`、`5xx`、网络/超时错误 → 可重试失败
   - 其他 `4xx` → 不可重试失败（直接进 DLQ）

### 4.6 指数退避与时间轮（`backoff.go` / `timing_wheel.go`）

- 退避公式：`delay = min(BaseDelay << attempt, MaxDelay)`，再乘以 `1 + rand.Float64()*0.2` 抖动；`BaseDelay=1s`、`MaxDelay=60s`
- 时间轮：60 个槽 × 1s 粒度，环形指针每秒推进一格；每个槽是 `[]*contract.Message` 切片
- 到期消息重新提交给 Worker 池（不重新走调度器 Fetch，避免 offset 混乱），`Attempt` 已在投递前 +1
- 时间轮使用单 goroutine 驱动，槽访问加锁；进程关闭时把未到期消息持久化回 `PutDLQ` 或打告警日志（本版本选择写入 DLQ，附 reason `shutdown_pending_retry`，避免重启丢失）

### 4.7 死信判定与投递（`dlq.go`）

满足任一条件调用 `store.PutDLQ(ctx, msg, reason)`：
- `msg.Attempt >= msg.MaxAttempts`（`reason = "max_attempts_exceeded"`）
- 不可重试的 4xx（`reason = "non_retryable_4xx"`）
- 目标 URL 解析失败（`reason = "invalid_target_url"`）

随后调用 `committer.Done(msg.Offset, true)` 推进位点，保证 DLQ 已落盘才提交原位点。

### 4.8 熔断状态机（`circuit_breaker.go`）

| 状态 | 行为 |
|---|---|
| Closed | 滑动窗口 10s 统计成功/失败；样本 ≥ 10 且错误率 > 50% → Open |
| Open | 直接拒绝，冷却 30s；到期 → HalfOpen |
| HalfOpen | 放行最多 3 个探测请求；全部成功 → Closed；任一失败 → Open 并重置冷却 |

状态转换加锁保护，记录 `fmq_circuit_state{target}` 指标（可选）。

### 4.9 Run(ctx) 与优雅关闭（`forwarder.go`）

启动顺序：
1. 初始化 store 依赖、hostPool、retry 时间轮、workerPool、各分区调度器
2. 启动所有 goroutine，用 `errgroup` 或 `sync.WaitGroup` 管理
3. 阻塞等待 `ctx.Done()`

关闭顺序（严格按序）：
1. 停止所有分区调度器，不再 `Fetch` 新消息
2. 等待 Worker 池排空在途转发（超时 30s 后强制取消）
3. 停止时间轮，未到期重试消息写入 DLQ（`shutdown_pending_retry`）
4. 等待所有 `Commit` 完成
5. 关闭 hostPool 空闲连接，返回

---

## 5. 配置项

```go
type ForwarderConfig struct {
    Workers           int           // 256
    FetchBatch        int           // 100
    FetchIntervalMS   int           // 10
    MaxFetchIntervalMS int          // 50
    PartitionInflight int           // 512
    HostConcurrency   int           // 32
    HostQPS           int           // 100
    ConnectTimeout    time.Duration // 3s
    ResponseHeaderTimeout time.Duration // 5s
    TotalTimeout      time.Duration // 10s
    MaxResponseBytes  int64         // 1 << 20
    BaseDelay         time.Duration // 1s
    MaxDelay          time.Duration // 60s
    CircuitWindow     time.Duration // 10s
    CircuitErrorRate  float64       // 0.5
    CircuitMinSamples int           // 10
    CircuitCooldown   time.Duration // 30s
    ShutdownTimeout   time.Duration // 30s
}
```

---

## 6. 可观测实现

- 使用 `log/slog` 输出 JSON 日志，必含 `ts`、`level`、`msg`、`trace_id`（从 `Message.Headers["X-Trace-Id"]` 读取）
- 必须上报共享指标：`fmq_forward_total{target,code}`、`fmq_forward_duration_seconds{target}`、`fmq_retry_total{target}`、`fmq_dlq_total{reason}`
- `code` 标签取值：`2xx`、`4xx`、`5xx`、`timeout`、`circuit_open`

---

## 7. 测试计划

### 7.1 单元测试（必须全部通过）

| 测试文件 | 用例 |
|---|---|
| `ordered_commit_test.go` | 顺序完成、乱序完成不跳位点、重复 offset 幂等、Commit 失败重试 |
| `backoff_test.go` | 退避上限、抖动范围、attempt 递增 |
| `timing_wheel_test.go` | 到期触发、多槽轮转、关闭排空 |
| `circuit_breaker_test.go` | Closed→Open→HalfOpen→Closed、探测失败续冻、并发安全 |
| `host_pool_test.go` | 同 host 复用 Transport、不同 host 隔离、信号量限流、空闲清理 |
| `http_client_test.go` | 2xx 成功、5xx 可重试、400 不可重试、超时、超大响应体 |
| `forwarder_test.go` | 用 mock `QueueStore` 跑通完整链路、优雅关闭 |

### 7.2 故障注入测试（使用 `httptest.Server`）

1. 下游返回 200：验证 `Commit` 位点正确推进
2. 下游前 2 次 500、第 3 次 200：验证按退避重试后成功，消息不丢
3. 下游持续 500：验证达到 `MaxAttempts` 后进入 DLQ 且原位点推进
4. 下游 A 睡眠 5s、下游 B 立即 200：验证 B 不被 A 阻塞
5. 下游持续 5xx 触发熔断：验证冷却期内直接拒绝，半开后恢复
6. 关闭 `Forwarder.Run` 的 ctx：验证在途请求完成后才退出，无 goroutine 泄漏

### 7.3 性能基线

本地 `httptest` / 高性能 mock 下游下验证转发 ≥ 5,000 QPS、P99 ≤ 50ms，并用 `go test -race` 与 `pprof` 检查数据竞争与内存泄漏。

---

## 8. 验收标准（Done 定义）

- [ ] `pkg/contract` 未做任何修改
- [ ] `NewForwarder` / `Run(ctx)` 签名完全一致，仅依赖 `contract.QueueStore`
- [ ] `go test -race ./internal/dispatcher/... ./internal/forwarder/... ./internal/retry/...` 全绿
- [ ] 有序位点提交、6 项故障注入测试全部通过
- [ ] 性能基线达标，无 goroutine 泄漏
- [ ] 提供一份简短自检报告：暴露的符号、配置说明、已知限制

> 完成后不要修改 `cmd/`、`pkg/contract/` 或 Agent A 的目录；装配由集成阶段完成。
