# L2-P0 线 A · 开箱监控静态验证文档（v1.0）

- 分支：`feat/l2-p0-observability`（基线 `l2-p0-delivery` @ `7973a27`）
- 验证日期：2026-12-28
- 验证方式：**未做实机运行，仅静态校验**。本机无 Prometheus / Grafana / blackbox_exporter / json_exporter 运行环境，也无 PyYAML / js-yaml；使用自编 Python 3.13 YAML 子集静态解析器（支持块映射/序列、流式集合、引号闭合、缩进与 Tab 检查）+ Python `json` 标准库完成语法解析，并交叉核对 `internal/syncproxy/metrics.go` 的真实指标名。

## 1. 新增文件

| 文件 | 说明 |
|---|---|
| `deployments/prometheus/alerts.yml` | 1 个 `groups`、15 条规则，覆盖白皮书 7.2 全部 9 个 `esb_*` 指标、关键错误码、`up{job="openesb"}` 与 `/healthz/ready` 探针/degraded；每条含 `for`、`labels.severity`、`annotations.summary`/`description`（含排查指引）。 |
| `deployments/grafana/dashboard.json` | 合法 Grafana dashboard JSON（`uid=openesb-l2-p0`、`schemaVersion=39`、10 个面板、11 条 PromQL），覆盖 QPS/错误率、延迟（summary 近似，注明无 P50/P95）、拒绝原因分布、审计与去重 fail-open、审计降级、OTel 导出健康、手动重试与实例存活。 |
| `docs/operations/slo-v1.0.md` | SLI 定义与数据源、30 天 99.9% 目标与错误预算、告警对应表、降级模式（无审计/熔断/限流/MySQL 不可达/OTel 失败）口径与「示例模板可按实际业务调整」声明。 |

## 2. 静态校验实际输出

```
alerts.yml static parse: OK, groups = 1 rules = 15
all rules have for/severity/annotations.summary+description: OK
rule names: ['OpenESBUpstreamErrorRate', 'OpenESBUpstreamTimeoutRate', 'OpenESBForwardLatencyHigh', 'OpenESBRejectSpike', 'OpenESBCircuitBreakerOpen', 'OpenESBRateLimitSustained', 'OpenESBAuditErrors', 'OpenESBDedupFallback', 'OpenESBAuditDisabled', 'OpenESBOtelExportFailures', 'OpenESBOtelDroppedSpans', 'OpenESBRetrySpike', 'OpenESBProxyDown', 'OpenESBReadyProbeFailed', 'OpenESBReadyDegraded']
dashboard.json parse: OK, panels = 10 uid = openesb-l2-p0
dashboard target expressions: 11
real metrics in metrics.go: ['esb_audit_disabled', 'esb_audit_error_total', 'esb_dedup_fallback_total', 'esb_forward_duration_seconds', 'esb_otel_dropped_spans_total', 'esb_otel_export_failure_total', 'esb_reject_total', 'esb_retry_total', 'esb_forward_total']
alert metrics: ['esb_audit_disabled', 'esb_audit_error_total', 'esb_dedup_fallback_total', 'esb_forward_duration_seconds_count', 'esb_forward_duration_seconds_sum', 'esb_forward_total', 'esb_otel_dropped_spans_total', 'esb_otel_export_failure_total', 'esb_reject_total', 'esb_retry_total', 'probe_openesb_ready_degraded', 'probe_success', 'up']
dashboard metrics: ['esb_audit_disabled', 'esb_audit_error_total', 'esb_dedup_fallback_total', 'esb_forward_duration_seconds_count', 'esb_forward_duration_seconds_sum', 'esb_forward_total', 'esb_otel_dropped_spans_total', 'esb_otel_export_failure_total', 'esb_reject_total', 'esb_retry_total', 'up']
real metrics missing in alerts: ['esb_forward_duration_seconds']
real metrics missing in dashboard: ['esb_forward_duration_seconds']
```

`esb_forward_duration_seconds` 为 summary 类型，实际以 `_sum` 与 `_count` 派生序列使用（见 `internal/syncproxy/metrics.go:183-201`），因此 9 个真实指标全部被覆盖，无伪造指标名。

## 3. 指标与表达式核对

- `metrics.go` 真实 `esb_*` 指标共 9 个，告警与看板中全部 `esb_*` 指标名均与其一致（或为 summary 的 `_sum`/`_count` 派生名）。
- 非 `esb_*` 指标仅 3 个且均已注明来源：`up`（Prometheus 内建）、`probe_success`（blackbox_exporter 探 `/healthz/ready`）、`probe_openesb_ready_degraded`（JSON 探针导出 `degraded` 字段）；已在 `alerts.yml` 与 `slo-v1.0.md` 明确说明 blackbox_exporter 无法解析 JSON 响应体，未部署 JSON 探针时 `OpenESBReadyDegraded` 无序列、不会触发。
- 关键错误码覆盖：`esb_reject_total{code=~"ESB_42901|ESB_50301|ESB_40101|ESB_40901"}`（`OpenESBRejectSpike`），另对 `ESB_50301`/`ESB_42901` 给出专项规则。
- 白皮书 7.2 参考规则对应：`OpenESBUpstreamErrorRate`、`OpenESBAuditErrors`、`OpenESBDedupFallback`、`OpenESBProxyDown` 均保留并补充 `for`/`severity`/`description`。
- Grafana `dashboard.json` 未引用 `probe_*` 或任何不存在的指标；延迟面板注明仅可计算平均耗时近似，不能给出 P50/P95。

## 4. 未验证项

- 未运行 `promtool check rules` / `promtool test rules`（本机无 promtool）。
- 未导入 Grafana 实机渲染，未验证告警触发、探针 exporter 配置与错误预算实际消耗；需在目标环境实机验收。
