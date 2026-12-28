# OpenESB L2-P0 服务等级目标（SLO）示例模板（v1.0）

> **声明**：本文是示例运维模板，**可按实际业务与合规要求调整**，不构成产品默认承诺。口径与 `docs/overview/project-overview-v1.0.md`（4.12、5.3、7.1、7.2、7.6）、`internal/syncproxy/metrics.go`、`deployments/prometheus/alerts.yml` 及 `deployments/grafana/dashboard.json` 保持一致，不与现有契约矛盾。

## 1. 角色与数据源

| 数据源 | 作用 | 前提 |
|---|---|---|
| `esb-proxy` `GET /metrics` | 转发量、耗时、拒绝、审计错误、去重 fail-open、OTel、重试、`esb_audit_disabled` | 仅回环放行；跨主机抓取须配置 `ESB_METRICS_TOKEN` 并在请求头携带 `X-Metrics-Token` 或 Bearer；Prometheus job 名 `openesb`（白皮书 7.2） |
| `/healthz/ready` JSON（blackbox / JSON 探针） | 就绪可用性、`degraded` 与 `audit_async`（written/dropped/failed） | blackbox_exporter 仅能探 HTTP 状态（`probe_success`）；解析 `degraded` 布尔字段需 JSON 探针（如 `json_exporter`），导出 `probe_openesb_ready_degraded` |
| `esb-admin` `/healthz` | 管理面存活与降级存活判定 | MySQL 不可达时 `/healthz` 返回 503，而 `/healthz/ready` 为 200 且 `degraded=true`（白皮书 7.1） |
| Prometheus `up{job="openesb"}` | 抓取存活的粗粒度补充 | Prometheus 内建指标 |

## 2. SLI 定义

| 编号 | SLI | 表达式 / 口径 | 说明 |
|---|---|---|---|
| SLI-1 | 就绪可用性 | 排除计划维护窗口后，`probe_success{job="openesb-ready"} == 1` 的探测占比；辅以 `up{job="openesb"}` | 基于 `/healthz/ready`。`ready=200` 只要求 SQLite 可达（及未超 `ESB_READY_MAX_AUDIT_FAILURES`）；`degraded=true` 仍返回 200，故可用性 SLI 不直接反映审计/追踪降级，需结合 SLI-4 与外部探针告警 |
| SLI-2 | 转发成功率 | `sum(rate(esb_forward_total{status="OK"}[5m])) / clamp_min(sum(rate(esb_forward_total[5m])), 1)` | 分母仅含已到达上游的转发结果（`OK` / `UPSTREAM_ERROR` / `TIMEOUT`，见 `internal/syncproxy/handler.go`）；入站校验/鉴权/限流/熔断等拒绝记在 `esb_reject_total`，单列观测，不混入本分母 |
| SLI-3 | 转发延迟 | `sum(rate(esb_forward_duration_seconds_sum[5m])) / clamp_min(sum(rate(esb_forward_duration_seconds_count[5m])), 1)` | `esb_forward_duration_seconds` 为无 quantile 的 summary，只能得到**平均耗时近似值，不能给出真实 P50/P95**；指标按 system/service 维度聚合，耗时含下游处理时间。生效超时上限为 `min(timeout_ms, ESB_REQUEST_TIMEOUT_MS)`，默认 10000ms |
| SLI-4 | 审计完整性 | 由 `/healthz/ready` 的 `audit_async` 计算：`(written - dropped - failed) / clamp_min(written, 1)`；辅以 `esb_audit_error_total`、`esb_audit_disabled`、`esb_dedup_fallback_total` | 当前 `metrics.go` 未导出 `dropped`/`failed` 计数器，故审计完整性须从 ready JSON（或按周期采样差值）获取；`esb_audit_error_total` 仅覆盖同步路径检测到的失败。幂等占位 fail-open 另计，发生时存在重复请求风险窗口 |

## 3. SLO 目标与错误预算（30 天滚动窗口，示例值）

| SLO | 目标值 | 错误预算 | 统计与例外 |
|---|---|---|---|
| 就绪可用性（SLI-1） | 99.9% | 43.2 分钟 / 30 天（0.1% × 43200 分钟） | 排除事先公告的计划维护窗口；`not_ready`（503）与抓取失败计入不可用 |
| 转发成功率（SLI-2） | 99.9% | 0.1% 的到达上游请求 | 统计 `UPSTREAM_ERROR` 与 `TIMEOUT`；`esb_reject_total` 中的限流/熔断/签名失败单独分类核算 |
| 转发延迟（SLI-3） | 平均转发耗时 ≤ 2s（示例，按业务调整） | 超出 2s 的窗口占比 ≤ 1% | 仅作近似均值目标；**不承诺**白皮书 7.6 中尚未达成的「额外开销 ≤5ms」目标（见 `docs/tests/v2-self-check-v2.1.md`） |
| 审计完整性（SLI-4） | 审计写入成功率 ≥ 99.9%，且 `esb_audit_disabled != 1` | dropped + failed 占比 ≤ 0.1%；显式无审计模式 0 容忍 | 显式无审计降级窗口记为「审计 SLO 降级/不适用」，但仍需记录时长并触发 critical 告警；去重 fail-open 每次均须复盘 |

**错误预算消耗策略（示例）**：预算消耗 ≤50% 正常迭代；50%–100% 冻结高风险变更并优先稳定性修复；耗尽后仅发布故障修复与回滚，直至窗口滑出恢复。

## 4. 告警与 SLO 对应关系

| 告警（`deployments/prometheus/alerts.yml`） | severity | 对应 SLI / 保护目标 |
|---|---|---|
| `OpenESBProxyDown` | critical | SLI-1 可用性（抓取失败 / 进程不可用） |
| `OpenESBReadyProbeFailed` | warning | SLI-1 `/healthz/ready` 503 或不可达 |
| `OpenESBReadyDegraded` | warning | SLI-4 审计/幂等/追踪降级标注（需 JSON 探针） |
| `OpenESBUpstreamErrorRate` | warning | SLI-2 转发成功率（错误率 >5%） |
| `OpenESBUpstreamTimeoutRate` | warning | SLI-2 转发成功率（超时率 >2%） |
| `OpenESBForwardLatencyHigh` | warning | SLI-3 平均耗时 >2s（近似） |
| `OpenESBRejectSpike` | warning | 入站拒绝分布（42901/50301/40101/40901） |
| `OpenESBCircuitBreakerOpen` | warning | 熔断保护触发（50301） |
| `OpenESBRateLimitSustained` | warning | 限流保护触发（42901） |
| `OpenESBAuditErrors` | warning | SLI-4 同步路径审计写入失败 |
| `OpenESBDedupFallback` | warning | SLI-4 幂等占位 fail-open（重复请求风险） |
| `OpenESBAuditDisabled` | critical | SLI-4 显式无审计降级（`esb_audit_disabled == 1`） |
| `OpenESBOtelExportFailures` | warning | 追踪完整性（导出失败批次） |
| `OpenESBOtelDroppedSpans` | warning | 追踪完整性（span 丢弃） |
| `OpenESBRetrySpike` | warning | 上游故障后人工处置频次 |

## 5. 降级模式口径

| 模式 | 契约行为 | SLO 核算口径 |
|---|---|---|
| 无审计降级（`ESB_ALLOW_NO_AUDIT=true` 且 `ESB_MYSQL_DSN` 为空） | 转发与请求占位审计/幂等保护关闭，`/healthz/ready` 返回 200 但 `degraded=true`、`audit_disabled=true`，`esb_audit_disabled == 1` | SLI-1 仍按就绪探针统计；SLI-4 在该窗口标记为降级/不适用，但单独记录降级时长并触发 `OpenESBAuditDisabled` critical；不得将其计为「审计达标」 |
| 熔断打开（`ESB_50301`） | 服务级熔断拒绝，冷却后自动半开探测 | 属系统主动保护；在 `esb_reject_total{code="ESB_50301"}` 单列统计，纳入客户端可见影响的复盘，不静默从错误预算剔除 |
| 限流生效（`ESB_42901`） | 全局/租户 QPS 触发，响应附 `Retry-After` | 同上单列统计；若上游容量规划不足导致持续限流，应作为容量 SLO 问题处理 |
| MySQL 不可达（审计库） | proxy `/healthz/ready` 仍 200（转发不依赖同步审计），审计异步队列可能 dropped/failed，`degraded=true`；admin `/healthz` 返回 503、`/healthz/ready` 200 且 `degraded=true`，`/api/logs` 不可用 | SLI-1 仍统计 proxy 的就绪状态；SLI-4 受损并消耗审计错误预算；`deploy.sh check` 将 admin 503 识别为预期降级存活，不判脚本失败 |
| OTel 导出失败 | 按设计不重试、不阻塞转发；ready 标 `degraded=true`，不计 `not_ready` | 不影响 SLI-1/2/3，仅影响追踪完整性，通过 `OpenESBOtelExportFailures`/`OpenESBOtelDroppedSpans` 跟踪 |

## 6. 落地与校准提示

- 告警阈值（5%、2%、2s、20 次等）为示例起点，应在预发环境按真实流量与业务容忍度校准后再用于生产值守。
- `OpenESBReadyProbeFailed` 依赖 blackbox_exporter 探 `/healthz/ready`；`OpenESBReadyDegraded` 依赖 JSON 探针导出 `probe_openesb_ready_degraded`。未部署对应 exporter 时相关规则无序列、不会触发（详见 `deployments/prometheus/alerts.yml` 注释）。
- 看板 `deployments/grafana/dashboard.json` 仅引用 `internal/syncproxy/metrics.go` 中真实存在的 `esb_*` 指标与 Prometheus 内建 `up`；延迟面板已注明 summary 均值近似限制。
- 本轮交付仅做静态校验，未做实机压测或告警触发演练；SLO 数值需在实机运行一个完整统计周期后复核。
