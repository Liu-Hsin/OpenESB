# Agent A 开发文档 · 接入与队列存储服务（Go）

| 项目 | 内容 |
|---|---|
| 文档版本 | v1.0 |
| 目标读者 | Agent A（独立开发，无需等待 Agent B） |
| 开发语言 | Go 1.22+ |
| 需求依据 | `docs/requirements.md`（第 4、5.1、6、7、8、11 节） |
| 职责范围 | HTTP 接入、鉴权签名、限流、幂等、分区路由、有界队列、WAL 组提交、位点与 DLQ 存储、崩溃恢复 |

---

## 1. 任务目标与边界

### 1.1 你要交付什么

一个可被 `cmd/forwardmq/main.go` 直接装配的接入与存储包，实现冻结契约 `contract.QueueStore`，并暴露 HTTP 接入处理器。

### 1.2 严格禁止（Do NOT）

- 禁止向目标接口发起任何 HTTP 请求（这是 Agent B 的职责）
- 禁止实现重试退避、熔断、Worker 池、延迟队列
- 禁止修改 `pkg/contract/`（除非收到双方确认的契约变更指令）
- 禁止写入 `internal/dispatcher/`、`internal/forwarder/`、`internal/retry/` 与 `cmd/`
- 禁止使用无界队列、无界 map 缓存、无超时的文件锁
- 禁止引入 Kafka / etcd / Redis 等外部中间件依赖；尽量只用标准库

### 1.3 对外暴露的 API（必须严格一致）

```go
package gateway

func NewIngress(cfg IngressConfig, store contract.QueueStore) *Ingress
func (i *Ingress) Handler() http.Handler

package queue

func NewQueueStore(cfg StoreConfig) (contract.QueueStore, error)
func (s *QueueStore) Close() error
```

---

## 2. 工程结构与文件清单

```
pkg/contract/                  # 只读，由项目负责人提供
  message.go                   # Message 结构
  store.go                     # QueueStore 接口
  errors.go                    # 错误码与哨兵错误
  metrics.go                   # 指标名常量

internal/gateway/              # Agent A 负责
  ingress.go                   # Ingress 结构、Handler()、路由注册
  auth.go                      # API-Key 与 HMAC-SHA256 签名校验
  ratelimit.go                 # 令牌桶（全局 + 单租户）
  idempotency.go               # 幂等去重表（TTL + LRU）
  validate.go                  # 请求参数校验、JSON/base64 解析、URL 白名单
  handler_messages.go          # POST /v1/messages
  handler_health.go            # GET /healthz、/readyz、/v1/queues
  config.go                    # IngressConfig
  *_test.go                    # 单元测试

internal/queue/                # Agent A 负责
  store.go                     # QueueStore 实现、Enqueue/Fetch/Commit/PutDLQ
  partition.go                 # 分区路由（FNV-1a on host）、分区结构
  ring.go                      # 有界环形队列
  wal.go                       # WAL 追加、组提交、分段切分
  wal_reader.go                # 恢复重放、CRC 校验、损坏尾部截断
  checkpoint.go                # 位点持久化（原子 rename）
  config.go                    # StoreConfig
  *_test.go                    # 单元测试
```

---

## 3. 共享契约速查

完整定义见 `docs/requirements.md` 第 4 节。实现时直接使用以下语义：

- `Enqueue`：先持久化 WAL，再入内存队列，返回分区内 offset；WAL 失败返回 `contract.ErrStorage`，队列满返回 `contract.ErrQueueFull`
- `Fetch(partition, offset, limit)`：返回从 `offset` 开始（含）最多 `limit` 条消息；无消息返回空切片，**不阻塞**
- `Commit(partition, offset)`：提交已连续处理到的位点，必须持久化且单调不回退；小于当前位点直接幂等返回 nil
- `PutDLQ(msg, reason)`：写入独立 DLQ 分区，返回 DLQ offset；reason 作为元数据记录

---

## 4. 详细设计

### 4.1 分区与路由（`partition.go`）

```go
type Partition struct {
    ID            int32
    mu            sync.RWMutex
    ring          *RingBuffer
    committed     int64          // 已提交位点
    nextOffset    int64          // 下一条可分配 offset，从 0 开始
}
```

- 分区数由 `StoreConfig.Partitions` 决定（默认 16）
- 路由算法：`h := fnv.New32a(); h.Write([]byte(host)); idx := int32(h.Sum32() % uint32(partitions))`
- `host` 从 `url.Parse(targetURL).Hostname()` 提取，统一小写
- 每个分区持有独立的 `writer`（WAL 组提交通道）与 `checkpoint` 文件

### 4.2 有界环形队列（`ring.go`）

```go
type RingBuffer struct {
    buf      []*contract.Message
    head     int
    count    int
    capacity int
    mu       sync.Mutex
}
```

- `Push(m) bool`：满则立即返回 false，由上层映射为 `ErrQueueFull`
- `Pop() (*contract.Message, bool)`：空则返回 false
- `RangeFrom(offset, limit)`：按 offset 读取而不弹出（消息保留直到位点提交后由清理逻辑按位点回收）；实现上可直接用 `baseOffset + head` 计算索引并做边界检查
- 重要：`Fetch` **不消费**消息，消费推进由 `Commit` 驱动；避免 Agent B 拉取后崩溃导致消息丢失

### 4.3 WAL 与组提交（`wal.go`）

**记录格式**（二进制帧）：
```
[magic:4B "FMQ1"][length:4B big-endian][crc32:4B IEEE][timestamp:8B unix-ms][payload:JSON]
```
`crc32` 覆盖 `timestamp + payload`。

**组提交流程**：
1. 每个分区启动 1 个 writer goroutine，拥有 `pending chan writeReq` 与 `timer`
2. `Enqueue` 将消息编码后放入 `pending`，等待 `writeReq.done` channel
3. writer 攒批：收到首条后启动 `FlushInterval`（默认 5ms）定时器；当批大小达到 `BatchSize`（默认 128）或定时器触发时，将整批追加到段文件并**只执行一次 `Sync()`**
4. writer 将结果（offset 或 error）通过 `done` 回传给各等待者
5. 只有 `Sync()` 成功后，才允许把消息写入内存环形队列并返回 offset

**分段管理**：
- 段文件命名：`wal-{partition:04d}-{startOffset:020d}.log`
- 当前段大小超过 `SegmentMB`（默认 64）时切换新段
- 回收：`Commit` 后检查最早段的最大 offset 是否 < 已提交位点，满足则关闭并删除

### 4.4 位点持久化（`checkpoint.go`）

- 每分区一个 `checkpoint-{partition:04d}.json`，内容 `{"committed": <int64>}`
- 写入流程：写临时文件 `*.tmp` → `Sync()` → `os.Rename` 覆盖目标文件
- `Commit` 频繁时可每 100 次或 100ms 刷一次，但进程退出（`Close`）时必须强制刷盘；**注意**：若允许异步刷盘，则重启后可能重复投递已处理消息（At-least-once 可接受），但绝不可回退提交位点

### 4.5 崩溃恢复（`wal_reader.go`）

`NewQueueStore` 启动时按分区执行：
1. 读取 checkpoint，得到 `committed`
2. 按 startOffset 升序列出 WAL 段文件，定位并跳过 `offset <= committed` 的记录
3. 顺序解码剩余记录，校验 magic 与 crc32；遇到损坏记录时**截断该段至损坏位置之前**并打告警日志，保留之前的有效记录
4. 将恢复出的消息按序填入内存环形队列，重建 `nextOffset`
5. 若有效消息超过队列容量，仅保留最新 `capacity` 条并告警（磁盘 WAL 仍完整）

### 4.6 鉴权与签名（`auth.go`）

- 请求头：`X-API-Key`、`X-Timestamp`（unix ms）、`X-Signature`
- 签名原文：`timestamp + "." + string(rawBody)`，算法 `HMAC-SHA256(secret, 原文)`，输出 hex
- 校验：`abs(now - timestamp) <= 5min`，使用 `hmac.Equal` 做常量时间比较
- 密钥映射由 `IngressConfig.APIKeys map[string]string` 提供（key → secret）
- 失败统一返回 `40101`

### 4.7 幂等去重（`idempotency.go`）

- 结构：`map[string]idempotentEntry` + 双向链表实现 LRU，容量默认 100 万，TTL 24h
- `GetOrReserve(key, newOffset)`：
  - key 为空 → 直接放行
  - 命中且未过期 → 返回已有 offset，不写入队列
  - 未命中 → 占位并写入队列；若 WAL 写失败须撤销占位（rollback）
- 并发安全：单把 `sync.Mutex` 保护；查询与占位必须原子完成，防止并发重复提交

### 4.8 限流（`ratelimit.go`）

- 令牌桶：`capacity`、`refillRate`（token/s）、`tokens`、`lastTime`，`sync.Mutex` 保护
- 全局桶 + 每 `X-API-Key` 一个桶（懒创建，上限 10 万租户防止内存膨胀）
- 超限返回 `42901` 与 `Retry-After` 头

### 4.9 请求校验（`validate.go`）

- `target_url`：必须 `url.Parse` 成功，Scheme 仅 http/https，Host 非空
- **SSRF 防护**：拒绝 `localhost`、`.local`、IPv4 私网段（10/8、172.16/12、192.168/16、127/8、169.254/16）及 IPv6 回环/链路本地地址
- `method`：仅 GET / POST / PUT / DELETE / PATCH
- `headers`：数量 ≤ 32，禁止透传 `Host`、`Content-Length`、`Connection`、`X-API-Key`、`X-Signature`
- `body`：base64 解码后 ≤ 1MB
- `max_attempts`：默认 5，范围 1~20

### 4.10 并发模型与锁粒度

| 锁 | 保护对象 | 原则 |
|---|---|---|
| `Partition.mu` | ring、committed、nextOffset | 只在内存操作期间持有，**绝不跨 fsync 持锁** |
| `wal.writer` | 段文件写句柄 | 单分区单 writer goroutine，无锁 |
| `idempotency.mu` | LRU 表 | 查+占位原子，WAL 失败回滚 |
| `ratelimit.mu` | 令牌桶 | 单次 CAS 式更新，临界区极短 |

**Enqueue 时序**：鉴权 → 限流 → 校验 → 幂等占位 → 分区路由 → WAL 组提交（等待 fsync）→ 加内存队列 → 返回 202；任一步失败都回滚幂等占位。

---

## 5. 配置项

```go
type StoreConfig struct {
    Partitions         int    // 16
    DataDir            string // "./data"
    QueueCapacity      int    // 100000
    WALSegmentBytes    int64  // 64 << 20
    WALBatchSize       int    // 128
    WALFlushIntervalMS int    // 5
}

type IngressConfig struct {
    Addr           string            // ":8080"（由 main 使用，Handler 不绑定端口）
    APIKeys        map[string]string // api-key -> hmac-secret
    GlobalQPS      int               // 20000
    TenantQPS      int               // 5000
    IdempotentTTL  time.Duration     // 24h
    IdempotentCap  int               // 1000000
}
```

环境变量覆盖规则见 `docs/requirements.md` 第 11 节。

---

## 6. HTTP 接口实现要求

| 路径 | 方法 | 成功 | 失败 |
|---|---|---|---|
| `/v1/messages` | POST | `202` + `{"code":0,"message_id":...,"partition":...,"offset":...}` | 按错误码映射状态码，响应体 `{"code":...,"message":...}` |
| `/healthz` | GET | `200 {"status":"ok"}` | — |
| `/readyz` | GET | WAL 可写返回 200 | 不可写返回 503 |
| `/v1/queues` | GET | `200` 返回各分区 depth / committed_offset / dlq_count | — |

- 请求体读取必须限制最大字节（如 2MB），防止超大 body 打爆内存
- 所有响应设置 `Content-Type: application/json; charset=utf-8`
- 生成 `trace_id`（UUIDv7）并写入日志与 `Message.Headers["X-Trace-Id"]`

---

## 7. 可观测实现

- 使用 `log/slog` 输出 JSON 日志，必含 `ts`、`level`、`msg`、`trace_id`
- 指标以轻量 atomic counter / gauge 暴露在 `/metrics`（Prometheus 文本格式，无需引入 client_golang 亦可；若引入则保持指标名一致）
- 必须上报：`fmq_enqueue_total{partition,code}`、`fmq_queue_depth{partition}`、`fmq_wal_fsync_duration_seconds{partition}`

---

## 8. 测试计划

### 8.1 单元测试（必须全部通过）

| 测试文件 | 用例 |
|---|---|
| `ring_test.go` | 空弹出、满拒绝、环绕读写、并发 Push/Pop 无数据竞争（`go test -race`） |
| `wal_test.go` | 单条写入、组提交批量、CRC 校验、损坏尾部截断、分段切换与旧段回收 |
| `checkpoint_test.go` | 原子写入、位点单调不回退、重启恢复 |
| `store_test.go` | Enqueue→Fetch→Commit 全流程、队列满返回 `ErrQueueFull`、PutDLQ |
| `idempotency_test.go` | 重复 key 返回原 offset、TTL 过期、LRU 淘汰、并发占位仅一次成功 |
| `auth_test.go` | 正确签名、错误签名、过期时间戳、重放窗口 |
| `ratelimit_test.go` | 限速触发、令牌恢复、租户隔离 |
| `validate_test.go` | 各类非法 URL（含内网地址）、非法方法、超大 body、危险 Header |

### 8.2 故障注入测试

1. 写入 1000 条后强制 `os.Exit(1)`（子进程方式），重启验证消息不丢、位点正确
2. 手动破坏 WAL 尾部字节，重启验证截断后仍可恢复有效记录
3. 填满队列验证返回 `42902` 且不 OOM

### 8.3 性能基线

使用 `go test -bench` 或自建压测脚本，单分区 + 16 分区两种配置，验证写入 ≥ 10,000 QPS、入队 P99 ≤ 10ms。

---

## 9. 验收标准（Done 定义）

- [ ] `pkg/contract` 未做任何修改
- [ ] 所有列出的 API 与构造函数签名完全一致
- [ ] `go test -race ./internal/gateway/... ./internal/queue/...` 全绿
- [ ] 崩溃恢复、WAL 损坏、队列满三项故障测试通过
- [ ] 性能基线达标，无 goroutine 泄漏（`pprof` 检查）
- [ ] 提供一份简短自检报告：暴露的符号、配置说明、已知限制

> 完成后不要修改 `cmd/`、`pkg/contract/` 或 Agent B 的目录；装配由集成阶段完成。
