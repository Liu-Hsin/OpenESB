# OpenESB L1 生产级一流改造路线（设计稿）

> 状态：**设计稿，尚未实施**。本文只规划改动，不代表代码已变更。
> 基线版本：`v2.2.0` + Apache-2.0 许可证与双语 README（`master` `39794fe`）。

## 1. 目标与边界

**L1 定义**：在「同步 HTTP、低延迟、单二进制、运维极简」这条窄赛道上，把 OpenESB 做到敢接核心生产流量的水准。不与 Apache Camel 的 350+ 组件比广度，而是把可靠性、可观测性、安全与部署体验补齐。

**不做的范围**：多协议适配（MQ/JMS/SAP/HL7）、多步 EIP 编排与 Saga 补偿、可视化流程设计器——这些属于 L2/L3，见第 7 节。

## 2. 现状基线

### 2.1 已具备
- 三进程故障隔离：`esb-proxy`(:8080)、`esb-admin`(:8081)、`esb-web`(:8082)，共享 SQLite WAL 配置库
- 入站契约：`/Esb/Service/{system_code}` + `X-ESB-System-Name`、`X-ESB-Service-Id`、`X-ESB-Request-Id`；归属校验、严格 SSRF、私网精确授权
- 全量异步审计：请求/响应头与参数转 JSON，经有界队列批量写 MySQL；MySQL 不可达不阻断转发
- 管理面：Vue 3 管理台、RBAC（admin/operator/viewer）、账号管理、下游凭据 AES-GCM 加密、同源 `/api` 反代、手动重试
- 可观测基础：`/metrics`（Prometheus 文本格式，含 `esb_forward_total`、`esb_forward_duration_seconds`、`esb_reject_total`、`esb_audit_error_total`、`esb_retry_total`）与 `/healthz`
- 工程化：CI/CD、双语言 README、Apache-2.0、`scripts/deploy.ps1`、`v2.2.0` Release、500 并发压测基线

### 2.2 关键缺口
| 编号 | 缺口 | 影响 |
|---|---|---|
| G1 | `internal/syncproxy` 无限流、无熔断、无背压 | 洪峰或下游故障时可能拖垮总线自身 |
| G2 | 防重放依赖 `AsyncStore` 进程内 TTL 缓存（24h）；未配 MySQL 时 `noopAuditRepo` 直接放行 | 多副本下幂等失效，重启即丢 |
| G3 | `/healthz` 单一端点，无 live/ready 分离；无 OTel trace；`X-ESB-Request-Id` 未贯通日志与链路 | 接入公司监控体系需重造一遍 |
| G4 | 登录无限流、会话令牌未哈希存储、密钥无轮换、无启动期明文密钥检测 | 审计系统自身的安全短板 |
| G5 | 无 Docker/compose/systemd/K8s；配置无版本化与变更审计 | 部署与回滚成本高 |
| G6 | 「额外开销 ≤5ms」未实测达标 | 性能 SLO 缺少可复现证据 |

## 3. 分期总览

| 阶段 | 内容 | 粗估（单人全职） | 出口标准 |
|---|---|---|---|
| **第一弹 P0** | 限流 + 熔断 + 共享幂等 | 约 1 周 | G1/G2 清零，压测无显著回退 |
| **第二弹 P1** | live/ready + OTel trace + 安全加固 | 1–2 周 | G3/G4 清零 |
| **第三弹 P2** | 容器化 + 配置版本化/回滚 + 告警 SLO + 复测 | 1–2 周 | G5/G6 清零 |

## 4. 第一弹 P0 详细设计

### 4.1 限流（Rate Limiting）

**目标**：保护总线自身与下游，不因单租户洪峰耗尽 goroutine 与连接。

**设计**：
- 在 `internal/syncproxy/ratelimit.go` 新增轻量令牌桶（不改动 v1 基线 `internal/gateway/ratelimit.go`，避免耦合）
- 双层限流：全局 QPS + 按 `(system_code, service_id)` 维度的租户 QPS；租户表用 LRU 限制上限（如 4096），防止 key 膨胀
- 触发拒绝时返回 `429 / ESB_42901`，附 `Retry-After` 响应头；调用现有 `h.reject(...)` 写 `REJECTED` 审计，并由 `recordReject("ESB_42901")` 自动计入 `esb_reject_total{code}`
- 限流检查位置：在头校验、归属校验、服务查表**之后**，转发**之前**——拒绝信息需带上准确的 system/service 标签
- 运维手动重试入口（`POST /internal/retry` 与 `POST /api/logs/{id}/retry`）绕过限流，保证故障时可人工恢复

**环境变量（默认 0 = 关闭，零破坏性）**：
| 变量 | 默认 | 说明 |
|---|---|---|
| `ESB_GLOBAL_QPS` | `0` | 全局每秒请求上限，0 表示不限制 |
| `ESB_TENANT_QPS` | `0` | 单 `(system, service)` 每秒上限，0 表示不限制 |
| `ESB_RATE_LIMIT_TENANTS` | `4096` | 租户桶 LRU 容量 |

### 4.2 熔断（Circuit Breaker）

**目标**：下游持续失败时快速失败，避免拥堵与无效等待。

**设计**：
- 直接复用已导出的 `internal/retry.CircuitBreaker`（`NewCircuitBreaker` / `Allow` / `Record`），按 `service_id` 维护实例表（只增不删或带空闲清理，避免锁竞争）
- **失败判定**：网络错误、超时、上游 5xx 记为失败；上游 4xx 业务错误、总线自身校验拒绝不计入熔断样本
- 熔断打开时快速返回 `503 / ESB_50301`（`upstream circuit open`），不调用 B，不自动重试；同样写 `REJECTED` 审计并计入 `esb_reject_total{code}`
- 运维手动重试绕过熔断（运维主动决策，不被自动熔断策略拦截）
- 与限流组合顺序：先限流，后熔断

**环境变量（默认关闭）**：
| 变量 | 默认 | 说明 |
|---|---|---|
| `ESB_CIRCUIT_WINDOW_SEC` | `10` | 统计窗口 |
| `ESB_CIRCUIT_ERROR_RATE` | `0.5` | 触发熔断的错误率阈值 |
| `ESB_CIRCUIT_MIN_SAMPLES` | `10` | 最小样本数 |
| `ESB_CIRCUIT_COOLDOWN_SEC` | `30` | 熔断冷却时间 |
| `ESB_CIRCUIT_PROBES` | `3` | 半开探测请求数 |

### 4.3 共享幂等（Cross-Instance Replay Protection）

**目标**：多副本部署时避免重复 `X-ESB-Request-Id` 被重复转发。

**现状**：`AsyncStore.ExistsSuccessfulRequest` 仅查进程内 `dedup` map（TTL 24h）；MySQL 审计表 `esb_call_log` 已有普通索引 `idx_request_id (request_id)`，无需改表结构。

**设计**：
- `AsyncStore.ExistsSuccessfulRequest` 先查本地 TTL 缓存；未命中时，若 MySQL 可用，带短超时（200ms）执行 `SELECT 1 FROM esb_call_log WHERE request_id = ? AND esb_status = 'OK' LIMIT 1`
- **fail-open 降级**：MySQL 不可达或查询超时时，仅依赖本地缓存继续转发，不阻断主链路（保持「MySQL 挂了照样转发」的核心承诺）
- 本地缓存命中仍为快速路径，正常负载下几乎不增加转发延迟
- **边界说明**：在「两个副本同时收到同一 `request_id` 且 MySQL 尚未落库」的极窄竞态窗口内，仍可能重复；彻底解决需唯一索引 + 前置占位写入，属于 L2 的一致性增强，不在本弹范围
- 与现有 `MySQLStore.ExistsSuccessfulRequest`（直接查库）保持语义一致

## 5. 拟改动文件清单与顺序

| # | 文件 | 动作 | 说明 |
|---|---|---|---|
| 1 | `internal/syncproxy/ratelimit.go` + `_test.go` | 新增 | 令牌桶与 LRU 租户表 |
| 2 | `internal/syncproxy/breaker.go` + `_test.go` | 新增 | 按服务维度包装 `retry.CircuitBreaker` |
| 3 | `internal/syncproxy/config.go` | 修改 | 增加限流/熔断配置字段与默认值 |
| 4 | `internal/syncproxy/handler.go` | 修改 | 在转发前插入限流与熔断检查、转发后 `Record(success)` |
| 5 | `cmd/esb-proxy/main.go` | 修改 | 从环境变量装配新配置 |
| 6 | `internal/auditstore/async.go` + `_test.go` | 修改 | 共享幂等回查与降级逻辑 |
| 7 | `README.md` / `README_EN.md` | 修改 | 补环境变量、错误码与降级行为说明 |

**不改动**：v1 基线（`cmd/forwardmq`、`internal/gateway`、`internal/retry` 仅只读复用）、`pkg/esb` 契约、MySQL 表结构、前端代码。

## 6. 验证与验收标准

1. **单元与静态检查**：`go test -count=1 ./...`、`go vet ./...`、`go build ./...`、`gofmt -l .` 为空
2. **新增单测覆盖**：
   - 全局与租户限流触发、令牌回补、`Retry-After` 头、429 审计与指标
   - 熔断打开/半开/关闭状态迁移、4xx 不计失败、手动重试绕过
   - 共享幂等本地命中 / MySQL 回查命中 / MySQL 不可达 fail-open / 查询超时降级
3. **集成与压测**：
   - 500 并发压测复测，确认限流/熔断关闭时额外开销与既有基线可比
   - 开启限流后验证洪峰被削平且拒绝可审计
   - 断开 MySQL 验证转发与降级路径均不阻断
4. **验收门槛**：G1/G2 清零；无新增 panic、goroutine 泄漏或指标分家；双语文档同步。

## 7. 风险与还原

| 风险 | 缓解 |
|---|---|
| 默认关闭新特性，避免升级即改变既有行为 | 所有 QPS/熔断阈值为 0 时完全旁路 |
| 共享幂等回查 MySQL 带来延迟 | 200ms 短超时 + 本地命中快速路径 + fail-open |
| 手动重试被弹性策略误拦 | 明确绕过限流与熔断 |
| 改动影响 v1 基线 | 仅只读复用 `retry.CircuitBreaker`，其余在 v2 侧独立实现 |

**还原方式**：在独立本地分支 `feat/l1-resilience` 实施；不满意删除该分支即完整复原，`master` 不受影响。远程推送、建 PR 与合并均需另行授权。

## 8. 后续路线（P1 / P2）

**P1 · 可观测性与安全**
- 拆分 `/healthz/live` 与 `/healthz/ready`，接入 OpenTelemetry trace，让 `X-ESB-Request-Id` 成为贯通日志/指标/链路的 correlation ID
- 登录限流、会话令牌哈希存储、凭据主密钥轮换机制、启动期明文密钥检测（参照 Camel `security-policy` 的 warn/fail 分级）

**P2 · 部署与治理**
- `Dockerfile` + `docker-compose.yml` / systemd unit，补齐 Linux/macOS 部署脚本
- SQLite 配置变更审计与版本化回滚入口
- 告警与 SLO 模板（基于现有 Prometheus 指标）、可复现压测脚本与报告
- 复测「额外开销 ≤5ms」并形成正式性能基线

---

文档版本：v1.0（设计稿） · 基线：`39794fe` · 待皇上确认后开工。
