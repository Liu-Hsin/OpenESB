# L1 开发者 A 任务书：入站弹性（限流 + 熔断）

> 母文档：`docs/development/l1-roadmap-v1.0.md` 第 4.1、4.2、5、6 节。
> 状态：**任务书，尚未实施**。基线 `master` `39794fe`（v2.2.0 + Apache-2.0 + 双语 README）。

## 1. 角色与边界

**负责**：为 `esb-proxy` 同步转发链路增加全局/租户限流与按服务维度的下游熔断。

**允许修改的文件**：
- `internal/syncproxy/ratelimit.go`（新增）、`internal/syncproxy/ratelimit_test.go`（新增）
- `internal/syncproxy/breaker.go`（新增）、`internal/syncproxy/breaker_test.go`（新增）
- `internal/syncproxy/config.go`
- `internal/syncproxy/handler.go`
- `cmd/esb-proxy/main.go`（仅 `proxyConfig` 结构体、`loadConfig()`、`newHandler()` 装配区）

**严禁触碰**：`internal/auditstore/*`、`pkg/esb/*`、`cmd/esb-proxy/main_test.go` 之外的 v1 基线（`cmd/forwardmq`、`internal/gateway`、`internal/retry` 仅只读复用）、`README.md` / `README_EN.md`、MySQL 表结构、`go.mod`。

> 文件边界由开发者 B 负责共享幂等（`internal/auditstore`），两条线零文件重叠；文档由集成阶段统一更新。

## 2. 必须遵守的共同契约

| 项 | 约定 |
|---|---|
| 默认行为 | 所有阈值默认 0 / 关闭，关闭时行为与现状完全一致 |
| 限流拒绝 | HTTP `429`，错误码 `ESB_42901`，响应头带 `Retry-After`（秒，向上取整，至少 1） |
| 熔断拒绝 | HTTP `503`，错误码 `ESB_50301`（`upstream circuit open`），绝不调用 B，不自动重试 |
| 审计 | 两种拒绝均走现有 `h.reject(w, r, &base, status, code, message)`，写 `ESBStatus = "REJECTED"` |
| 指标 | 调用现有 `recordReject(code)`；无需新增指标名，错误码会自动计入 `esb_reject_total{code}` |
| 手动重试 | `POST /internal/retry` 经 `Retry` 方法重放时**绕过限流与熔断**；调用 `h.reject` 的路径不受影响 |
| 校验顺序 | 头校验 / 归属校验 / 服务查表 **之后**，调用 B **之前**；组合顺序为先限流、后熔断 |

## 3. 详细设计

### 3.1 限流（`ratelimit.go`）

- 轻量令牌桶：全局桶 + 按 `(system_code, service_id)` 维度的租户桶，双层均需通过
- 参考 `internal/gateway/ratelimit.go` 的 `tokenBucket` / `refill` / `waitForToken` 算法，但在 `syncproxy` 包内**独立实现**（不导出、不修改 v1 基线）
- 租户桶用 LRU 管理，容量由 `ESB_RATE_LIMIT_TENANTS` 控制（默认 4096），淘汰最久未使用项防止内存膨胀
- `allow(key string, now time.Time) (bool, time.Duration)` 返回是否放行以及预计等待时长；拒绝时据此设置 `Retry-After`
- 全局 QPS 为 0 时跳过全局桶；租户 QPS 为 0 时跳过租户桶；两者均为 0 时 `allow` 恒真且零锁开销

### 3.2 熔断（`breaker.go`）

- 直接复用已导出的 `internal/retry.CircuitBreaker`：`NewCircuitBreaker(CircuitConfig{...})`、`Allow()`、`Record(success bool)`
- 按 `service_id` 维护 `map[string]*retry.CircuitBreaker`，使用 `sync.RWMutex` 保护；建议限制最大服务数或定期清理长期空闲项
- **成功判定**（传给 `Record`）：
  - `true`：B 返回 2xx 或业务 4xx（非 5xx）且响应体读取成功
  - `false`：网络错误、超时、上游 5xx、响应体读取失败
  - 总线自身的校验拒绝 / 限流拒绝 / 熔断拒绝**不计入**任何熔断样本
- 状态机（`Closed` → `Open` → `HalfOpen` → `Closed`）完全沿用 `retry.CircuitBreaker` 实现，不自造状态机
- 熔断开时直接 `h.reject(..., http.StatusServiceUnavailable, "ESB_50301", ...)`，返回后不再调用 `h.forward`

### 3.3 精确接入点

- `internal/syncproxy/handler.go`：
  - 服务查表与方法校验完成后（当前 L139 附近，转发前）插入限流与熔断检查，此时 `base` 已含准确的 `SystemCode` / `ServiceID`
  - 转发结果分支（当前 L180–L230 附近）依据 `err` / `response.StatusCode` 调用对应 breaker 的 `Record(success)`
  - `Retry` 方法（见 `internal/syncproxy/retry.go`）调用 `h.forward` 不经过上述检查即可满足「手动重试绕过」
- `internal/syncproxy/config.go`：`HandlerConfig` 增加 `GlobalQPS`、`TenantQPS`、`RateLimitTenants`、`CircuitEnabled`、`CircuitWindow`、`CircuitErrorRate`、`CircuitMinSamples`、`CircuitCooldown`、`CircuitProbes` 字段与 `withDefaults()` 默认值
- `cmd/esb-proxy/main.go`：`proxyConfig` 增字段，`loadConfig()` 解析环境变量，`newHandler()` 传入 `HandlerConfig`

### 3.4 环境变量

| 变量 | 默认 | 说明 |
|---|---|---|
| `ESB_GLOBAL_QPS` | `0` | 全局每秒上限，0 关闭 |
| `ESB_TENANT_QPS` | `0` | 单 `(system, service)` 每秒上限，0 关闭 |
| `ESB_RATE_LIMIT_TENANTS` | `4096` | 租户桶 LRU 容量 |
| `ESB_CIRCUIT_WINDOW_SEC` | `10` | 统计窗口（秒） |
| `ESB_CIRCUIT_ERROR_RATE` | `0.5` | 错误率阈值 |
| `ESB_CIRCUIT_MIN_SAMPLES` | `10` | 最小样本数 |
| `ESB_CIRCUIT_COOLDOWN_SEC` | `30` | 熔断冷却（秒） |
| `ESB_CIRCUIT_PROBES` | `3` | 半开探测请求数 |

> 仅当 `ESB_CIRCUIT_ERROR_RATE` 显式 > 0 时启用熔断（例如设为 0.5）；默认 0 表示关闭。

## 4. 单测与验收清单

1. 全局限流触发、令牌按时间回补、`Retry-After` 头正确、`429 / ESB_42901` 与 `esb_reject_total{code}` 计数
2. 租户限流互不影响：租户 A 触限不影响租户 B 转发
3. 租户 LRU 淘汰不 panic、不无限增长
4. 熔断打开/冷却/半开/恢复状态迁移；5xx 与网络错误计失败；上游 4xx 不计失败
5. 熔断打开时快速失败 `503 / ESB_50301`，且 mock B 的调用次数为 0
6. 手动重试绕过限流与熔断
7. 全关闭状态下既有 `handler_test.go` / `forward_test.go` 全部通过
8. `go test -count=1 ./...`、`go vet ./...`、`go build ./...`、`gofmt -l .` 全绿

## 5. 合并检查表（与开发者 B 集成时）

- [ ] 仅提交允许修改的文件，未触碰 `internal/auditstore`
- [ ] `cmd/esb-proxy/main.go` 无与 B 冲突的改动（B 不碰此文件）
- [ ] 合并后跑全量测试与 500 并发压测，确认限流/熔断关闭时开销可控
- [ ] 集成阶段由一人统一更新 `README.md` 与 `README_EN.md` 的环境变量与错误码表
