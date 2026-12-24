# 接口转发型高并发消息队列 · 完整需求文档

| 项目 | 内容 |
|---|---|
| 文档版本 | v1.0 |
| 创建日期 | 2026-12-24 |
| 状态 | 评审通过，可分发开发 |
| 读者 | 项目负责人、Agent A、Agent B、测试与运维 |
| 开发语言 | Go 1.22+ |
| 关联文档 | `docs/agent-a-dev.md`、`docs/agent-b-dev.md` |

---

## 1. 项目概述

### 1.1 背景与产品定位

本系统是一套**面向 HTTP 接口转发场景的高并发消息队列服务**。上游业务系统将需要投递到第三方或内部 HTTP 接口的请求作为消息写入队列，系统负责持久化、排队、受控并发转发、失败重试与死信兜底。

它不同于通用消息中间件（Kafka / RabbitMQ）：通用中间件只保证「消息送到消费者」，而本系统**直接承担 HTTP 转发职责**，因此必须处理下游接口的慢响应、抖动、限流、不可用、SSRF 等实际问题。

### 1.2 核心目标

1. **高吞吐**：单机写入 ≥ 10,000 QPS，转发吞吐 ≥ 5,000 QPS（下游健康、本地回环测试基线）
2. **不丢消息**：At-least-once 投递语义，进程重启后可从持久化位点恢复
3. **不拖垮下游**：按目标域名隔离连接池与并发上限，配合限流、熔断、背压
4. **可并行开发**：职责边界与共享契约冻结，两名开发者 / 两个 Agent 可独立开工并直接装配

### 1.3 术语表

| 术语 | 定义 |
|---|---|
| 消息（Message） | 一次待转发的 HTTP 请求描述，含目标 URL、方法、头、体、投递元数据 |
| 分区（Partition） | 队列的逻辑分片，按目标 host 哈希分配；分区内有序、分区间并行 |
| 位点（Offset） | 分区内单调递增的消息序号，从 0 开始 |
| WAL | Write-Ahead Log，消息落盘前必须先顺序写入的日志 |
| 组提交（Group Commit） | 将多个并发写请求合并为一次 fsync，降低磁盘 IOPS 消耗 |
| DLQ | Dead Letter Queue，超过最大重试次数后的死信队列 |
| 背压（Backpressure） | 队列水位过高时主动限制或拒绝生产，保护系统不 OOM |

---

## 2. 业务范围与使用场景

### 2.1 典型场景

- Webhook 事件推送（订单、支付、物流状态回调）
- 第三方 API 异步调用（短信、邮件、风控、数据同步）
- 内部微服务间的异步 HTTP 通知
- 需要削峰填谷的接口调用（上游突发流量，下游能力有限）

### 2.2 用户角色

| 角色 | 操作 |
|---|---|
| 生产者服务 | 调用 `POST /v1/messages` 提交转发任务 |
| 平台运维 | 查看健康检查、监控指标、队列水位、DLQ 告警 |
| 开发者 | 按本文档契约接入或二次开发 |

### 2.3 端到端流程

```
生产者 → [接入鉴权/限流/幂等] → [分区路由] → [WAL 顺序写] → [有界内存队列]
                                                              ↓
目标接口 ← [HTTP 连接池转发] ← [Worker 池] ← [调度器按分区拉取]
              ↓ 失败
        [指数退避延迟队列] → 重试；超限 → [DLQ]
              ↓ 成功
        [提交位点] → [WAL 分段回收]
```

---

## 3. 总体架构

### 3.1 分层设计

| 层 | 归属 | 职责 |
|---|---|---|
| 接入层 | Agent A | HTTP API、鉴权签名、生产者限流、幂等去重、分区路由 |
| 存储层 | Agent A | 有界环形队列、WAL 组提交、位点管理、分段回收、DLQ 存储 |
| 调度层 | Agent B | 分区拉取调度、延迟队列、有序位点提交 |
| 转发层 | Agent B | Worker 池、按 host 连接池、超时控制、目标隔离与背压 |
| 可靠性层 | Agent B | 指数退避重试、DLQ 投递、熔断状态机 |
| 可观测层 | 双方 | 结构化日志、traceID、Prometheus 指标、健康检查 |

### 3.2 部署形态与演进

- **第一阶段（本版本）**：单机单进程，`cmd/forwardmq/main.go` 统一装配 Agent A 与 Agent B 的 `internal` 包，二者通过内存态 `QueueStore` 接口直连，不引入任何外部中间件
- **第二阶段（预留）**：将 `QueueStore` 替换为 gRPC 实现，接入与转发独立部署
- **第三阶段（预留）**：分区副本 + Raft 选主 + 消费者组 + Helm/K8s 部署

### 3.3 并发模型

| 角色 | 数量 | 职责 |
|---|---|---|
| 网络 I/O 线程（goroutine） | 每连接 1 个，由 net/http 管理 | 非阻塞读写请求，不执行阻塞转发 |
| 持久化线程 | 每分区 1 个 writer | 顺序写 WAL + 组提交，杜绝并发写盘 |
| 调度协程 | 每分区 1 个 | 按位点拉取批量消息并分发给 Worker |
| 转发 Worker | 固定池（默认 256） | 执行 HTTP 转发，受每 host 信号量约束 |
| 延迟队列协程 | 1 个 | 时间轮驱动重试消息到期重投 |

**核心原则**：高并发靠非阻塞 I/O + 有限 Worker + 连接池复用，禁止无界 goroutine、无界队列、每次请求新建 `http.Client`。

---

## 4. 共享契约（冻结，双方共同维护）

> 本节为两个 Agent 的唯一协作依据，定义在 `pkg/contract/` 中。任何字段或接口变更必须双方确认，禁止单方面修改。

### 4.1 目录归属

| 路径 | 归属 | 说明 |
|---|---|---|
| `pkg/contract/` | 共同 | 冻结契约：类型、接口、错误码、指标常量 |
| `internal/gateway/` | Agent A | HTTP 接入、鉴权、限流、幂等 |
| `internal/queue/` | Agent A | 分区、环形队列、WAL、位点、DLQ 存储 |
| `internal/dispatcher/` | Agent B | 分区调度、有序位点提交 |
| `internal/forwarder/` | Agent B | Worker 池、按 host 连接池、限流熔断 |
| `internal/retry/` | Agent B | 指数退避、时间轮延迟队列、DLQ 投递 |
| `cmd/forwardmq/` | 主程序装配 | 由项目负责人或双方在集成阶段完成 |

### 4.2 核心数据结构

```go
package contract

type Message struct {
    ID             string            // 全局唯一，UUIDv7
    IdempotencyKey string            // 幂等键，可为空
    Partition      int32             // 分区号
    Offset         int64             // 分区内单调递增，从 0 开始
    TargetURL      string            // 目标接口地址
    Method         string            // GET/POST/PUT/DELETE/PATCH
    Headers        map[string]string // 白名单透传请求头
    Body           []byte
    CreatedAt      int64             // unix ms
    Attempt        int32             // 已投递次数，首次入队为 0
    NextRetryAt    int64             // 0 表示立即投递，否则为 unix ms
    MaxAttempts    int32             // 最大投递次数，默认 5
}
```

### 4.3 共享接口

```go
package contract

import "context"

type QueueStore interface {
    // Enqueue 持久化并入队一条消息，返回分区内 offset。
    // 队列满返回 ErrQueueFull；WAL 写失败返回 ErrStorage。
    Enqueue(ctx context.Context, msg *Message) (offset int64, err error)

    // Fetch 从指定分区的 offset 开始拉取最多 limit 条消息（含该 offset）。
    // 无消息时返回空切片且不阻塞。
    Fetch(ctx context.Context, partition int32, offset int64, limit int) ([]*Message, error)

    // Commit 提交指定分区已连续处理完成的位点（该 offset 本身已处理）。
    // 必须持久化 checkpoint，并保证单调不回退。
    Commit(ctx context.Context, partition int32, offset int64) error

    // PutDLQ 将死信消息写入独立 DLQ 分区并返回 DLQ offset。
    PutDLQ(ctx context.Context, msg *Message, reason string) error
}
```

### 4.4 装配接口约定

```go
// Agent A 提供
func NewQueueStore(cfg StoreConfig) (contract.QueueStore, error)
func (s *QueueStore) Close() error
func NewIngress(cfg IngressConfig, store contract.QueueStore) *Ingress
func (i *Ingress) Handler() http.Handler

// Agent B 提供
func NewForwarder(cfg ForwarderConfig, store contract.QueueStore) *Forwarder
func (f *Forwarder) Run(ctx context.Context) error
```

### 4.5 错误码

| 错误码 | 常量名 | 含义 | HTTP 状态码 |
|---|---|---|---|
| `0` | `CodeOK` | 成功 | 200 / 202 |
| `40001` | `CodeInvalidParam` | 参数非法 | 400 |
| `40101` | `CodeUnauthorized` | 鉴权或签名失败 | 401 |
| `42901` | `CodeRateLimited` | 生产者限流 | 429 |
| `42902` | `CodeQueueFull` | 队列已满 | 429 |
| `50001` | `CodeInternal` | 内部错误 | 500 |

### 4.6 指标命名

| 指标名 | 标签 | 含义 |
|---|---|---|
| `fmq_enqueue_total` | `partition,code` | 入队总数 |
| `fmq_queue_depth` | `partition` | 队列当前深度（Gauge） |
| `fmq_wal_fsync_duration_seconds` | `partition` | WAL fsync 耗时 |
| `fmq_forward_total` | `target,code` | 转发总数及结果分类 |
| `fmq_forward_duration_seconds` | `target` | 转发耗时 |
| `fmq_retry_total` | `target` | 进入重试总数 |
| `fmq_dlq_total` | `reason` | 进入 DLQ 总数 |

### 4.7 日志与链路规范

- 全部使用 JSON 结构化日志，必含字段：`ts`、`level`、`msg`、`trace_id`
- 入队时生成 `trace_id`，存于 `Message.Headers["X-Trace-Id"]`，转发时透传，实现端到端串联
- 禁止打印完整请求体、鉴权密钥与目标接口敏感头

---

## 5. 功能需求清单

### 5.1 Agent A：接入与队列存储

| 编号 | 优先级 | 需求 | 验收标准 |
|---|---|---|---|
| FR-A1 | P0 | 提供 `POST /v1/messages` 接收转发任务 | 校验 target_url 协议仅 http/https、method 白名单、body ≤ 1MB、headers 数量 ≤ 32；非法返回 `40001` |
| FR-A2 | P0 | 鉴权与 HMAC-SHA256 签名校验 | 校验 `X-API-Key` 与 `X-Signature`，时间戳窗口 ±5min，使用 `hmac.Equal` 常量时间比较；失败返回 `40101` |
| FR-A3 | P0 | 生产者限流 | 全局与单租户令牌桶，超限返回 `42901` 与 `Retry-After` 头 |
| FR-A4 | P0 | 幂等去重 | 相同 `idempotency_key` 在 24h TTL 内重复提交返回首次 offset，不重复入队；LRU 容量上限 100 万 |
| FR-A5 | P0 | 分区路由 | 按 `target_url` 的 host 做 FNV-1a 哈希取模，默认 16 分区；同 host 恒定落同一分区 |
| FR-A6 | P0 | 有界环形队列 + WAL 组提交 | 每分区有界容量默认 10 万条；先顺序写 WAL 再返回 202；攒批 128 条或 5ms 定时 fsync；队列满返回 `42902` |
| FR-A7 | P0 | 位点管理与分段回收 | 实现 `Fetch/Commit/PutDLQ`；位点持久化到 checkpoint 文件；WAL 按 64MB 分段，仅回收所有位点之前的分段 |
| FR-A8 | P0 | 崩溃恢复 | 重启后加载 checkpoint 并重放其后 WAL 记录，CRC 校验失败截断损坏尾部，未提交消息仍可被拉取 |
| FR-A9 | P1 | 队列状态查询 | `GET /v1/queues` 返回各分区深度、已提交位点、DLQ 数量 |

### 5.2 Agent B：消费转发与可靠性

| 编号 | 优先级 | 需求 | 验收标准 |
|---|---|---|---|
| FR-B1 | P0 | 分区调度器 | 每分区 1 个调度协程，批量 `Fetch` 100 条；分区内有序提交位点、分区间并行 |
| FR-B2 | P0 | 固定 Worker 池 | 默认 256 个 goroutine，禁止无界创建；任务队列有界 |
| FR-B3 | P0 | 按目标 host 独立连接池 | 每 host 独立 `http.Transport`；超时三件套：连接 3s / 响应头 5s / 整体 10s；读取响应体上限 1MB；2xx 判成功并 `Commit` |
| FR-B4 | P0 | 目标隔离与并发背压 | 每 host 独立并发信号量（默认 32）+ 令牌桶限速（默认 100 QPS）；单 host 拥塞不阻塞其他 host |
| FR-B5 | P0 | 指数退避重试 | 失败按 `min(1s × 2^attempt, 60s) + 随机抖动(0~20%)` 计算 `NextRetryAt`，写入延迟队列；到期后 `Attempt+1` 重投 |
| FR-B6 | P0 | 死信队列 | `Attempt >= MaxAttempts` 或不可重试错误（4xx 除 408/429）时调用 `PutDLQ`，随后 `Commit` 原位点 |
| FR-B7 | P0 | 熔断与半开恢复 | 滑动窗口 10s 内错误率 > 50% 且样本 ≥ 10 触发熔断；冷却 30s 后半开探测，成功恢复，失败续冻 |
| FR-B8 | P0 | 有序位点提交 | 同分区消息允许并发转发完成，但必须按 offset 连续推进提交位点，防止高位先提交导致丢消息 |
| FR-B9 | P0 | 优雅关闭与可观测 | 收到取消信号后停止拉取 → 排空在途转发 → 提交位点 → 退出（超时 30s 强制）；上报共享指标 |

---

## 6. 非功能需求

| 类别 | 指标 / 要求 |
|---|---|
| 性能 | 写入 ≥ 10,000 QPS、入队 P99 ≤ 10ms；转发 ≥ 5,000 QPS、本地回环转发 P99 ≤ 50ms |
| 可靠性 | At-least-once；WAL 写失败必须拒绝入队，不得静默丢消息；进程重启不丢已 202 的消息 |
| 容量 | 单分区队列 10 万条，16 分区共 160 万条常驻内存上限；WAL 按段清理防止磁盘无限增长 |
| 安全 | 目标 URL 白名单或禁内网网段校验（防 SSRF）；HMAC 签名；透传 Header 白名单；禁止输出密钥日志 |
| 可观测 | 结构化日志 + traceID；7 项共享 Prometheus 指标；`/healthz`、`/readyz` |
| 可运维 | 配置全部由 YAML + 环境变量覆盖；优雅关闭；无外部中间件依赖即可启动 |
| 兼容性 | Go 1.22+；Linux / macOS；仅依赖标准库与必要轻依赖 |

---

## 7. HTTP API 规范

### 7.1 提交转发任务

`POST /v1/messages`

请求头：
```
Content-Type: application/json
X-API-Key: <api-key>
X-Timestamp: <unix-ms>
X-Signature: <hex(HMAC-SHA256(secret, timestamp + "." + body))>
```

请求体：
```json
{
  "target_url": "https://api.example.com/webhook",
  "method": "POST",
  "headers": {"Content-Type": "application/json", "X-Biz-Id": "12345"},
  "body": "eyJldmVudCI6InBhaWRfdXNjY2VzcyJ9",
  "idempotency_key": "order-20261224-0001",
  "max_attempts": 5
}
```
> `body` 采用 base64 编码，以支持任意二进制内容。

成功响应 `202 Accepted`：
```json
{"code": 0, "message_id": "019a...", "partition": 3, "offset": 1042}
```

失败响应 `429 Too Many Requests`：
```json
{"code": 42902, "message": "queue full", "retry_after": 1}
```

### 7.2 健康检查

- `GET /healthz`：进程存活，返回 200
- `GET /readyz`：WAL 可写且队列未持续满载，返回 200，否则 503

### 7.3 队列状态（P1）

`GET /v1/queues` 返回各分区 `depth`、`committed_offset`、`dlq_count`。

---

## 8. 数据持久化与恢复规范

1. **WAL 记录格式**：`[magic:4B][length:4B][crc32:4B][timestamp:8B][payload:JSON]`，每条消息一条记录
2. **写入顺序**：`Enqueue` 先追加 WAL 缓冲 → 组提交 fsync → 写入内存环形队列 → 返回 offset；fsync 失败立即返回 `50001` 且不入内存队列
3. **位点持久化**：`Commit` 按分区写入 checkpoint 文件，采用临时文件 + rename 原子替换，避免半写
4. **分段与回收**：单段 64MB，段名按起始 offset 命名；仅当某段的最大 offset 小于该分区已提交位点时，才可安全删除
5. **恢复流程**：加载 checkpoint → 定位对应 WAL 段 → 顺序重放后续记录 → CRC 校验失败时截断损坏尾部并记录告警 → 重建内存队列（不超过容量上限的部分）

---

## 9. 里程碑与验收计划

| 阶段 | 内容 | 验收方式 |
|---|---|---|
| M1 骨架联调 | 双方完成契约包与构造函数，`main.go` 装配成功并启动 | 进程启动、`/healthz` 返回 200 |
| M2 单节点闭环 | 入队 → 转发 → 位点提交全链路打通 | 提交 1 条消息到 mock 接口，下游收到且位点推进到 1 |
| M3 可靠性 | 重试、DLQ、幂等、崩溃恢复、限流熔断 | 故障注入测试（见各开发文档） |
| M4 性能验收 | 压测与 pprof 调优 | 达到第 6 节性能指标，持续 10 分钟无内存泄漏 |

---

## 10. 风险、依赖与范围外

### 10.1 主要风险

| 风险 | 缓解措施 |
|---|---|
| 下游接口长时间 5xx 引发积压 | 每 host 信号量 + 熔断 + 队列水位限流，宁可拒收不 OOM |
| 同分区并发转发完成乱序导致位点误提交 | 有序位点提交机制（见 FR-B8） |
| WAL 磁盘写放大 | 组提交 + 顺序写 + 64MB 分段回收 |
| 转发服务被用作内网探测跳板 | 目标 URL 校验：禁止内网私网段、localhost、元数据地址 |
| 双 Agent 契约漂移 | `pkg/contract` 冻结，变更需双方确认 |

### 10.2 范围外（本版本不做）

- 集群化、分区副本、Raft 选主、消费者组
- 转发结果同步回传生产者、复杂路由规则与消息转换
- 管理控制台 UI、多租户计费、权限中心对接
- 精确一次（Exactly-once）端到端语义

---

## 11. 配置参考

| 配置项 | 默认值 | 说明 |
|---|---|---|
| `FMQ_PARTITIONS` | 16 | 分区数 |
| `FMQ_QUEUE_CAPACITY` | 100000 | 单分区有界队列容量 |
| `FMQ_WAL_DIR` | `./data/wal` | WAL 目录 |
| `FMQ_WAL_SEGMENT_MB` | 64 | 单段大小 |
| `FMQ_WAL_BATCH_SIZE` | 128 | 组提交攒批条数 |
| `FMQ_WAL_FLUSH_INTERVAL_MS` | 5 | 组提交最大等待时间 |
| `FMQ_API_ADDR` | `:8080` | 接入监听地址 |
| `FMQ_WORKERS` | 256 | 转发 Worker 数 |
| `FMQ_HOST_CONCURRENCY` | 32 | 单目标域名最大并发 |
| `FMQ_HOST_QPS` | 100 | 单目标域名限速 |
| `FMQ_MAX_ATTEMPTS` | 5 | 最大投递次数 |
| `FMQ_HTTP_CONNECT_TIMEOUT_MS` | 3000 | 连接超时 |
| `FMQ_HTTP_HEADER_TIMEOUT_MS` | 5000 | 响应头超时 |
| `FMQ_HTTP_TOTAL_TIMEOUT_MS` | 10000 | 整体超时 |
