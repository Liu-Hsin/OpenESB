# A-03 修复单元测试报告（v1.0）

> 对应评审条目：`docs/tests/review-issues-v2.0.md` §2 A-03（不配 MySQL 仍然静默丢审计，且 ready 认为一切正常）
> 分支：`fix/a03-audit-fail-closed` · 基线：`ea2346b`

## 改动

- `cmd/esb-proxy/main.go`：新增 `auditDSNRequiredMessage` 与 `resolveAuditRepo`。`ESB_MYSQL_DSN` 为空时默认拒绝启动并输出明确错误：`MySQL audit DSN is required; set ESB_MYSQL_DSN or ESB_ALLOW_NO_AUDIT=true for explicit degradation`；仅 `ESB_ALLOW_NO_AUDIT=true` 时允许 `noopAuditRepo` 启动，并打印显眼 WARN（全量审计与 `request_id` 幂等保护均关闭，ready 报 `degraded=true`）。legacy `/healthz` 在无异步审计时输出 `audit_disabled: true` 与 `degraded: true`。未触碰 `main()` 末尾 `ListenAndServe`。
- `internal/syncproxy/health.go`：`ProxyReadyCheck` 在 `stats == nil` 时输出 `audit_async: "disabled"`、`audit_disabled: true`、`degraded: true`，并同步指标；有异步审计时输出 `audit_disabled: false`。
- `internal/syncproxy/metrics.go`：新增 `esb_audit_disabled` gauge（`# TYPE esb_audit_disabled gauge`），提供 `SetAuditDisabled(bool)` / `AuditDisabled()`，不改变现有 Prometheus 指标格式。

## 用例清单与实测结果

| 用例 | 覆盖点 | 预期 | 结果 |
|---|---|---|---|
| `TestResolveAuditRepoRejectsMissingDSNByDefault` | 未配 DSN 且未设显式降级开关 | 返回 `auditDSNRequiredMessage` 错误，不返回任何 repo | PASS |
| `TestResolveAuditRepoAllowsExplicitDegradation` | `ESB_ALLOW_NO_AUDIT=true` 显式降级 | 返回 `noopAuditRepo`，WARN 含 `AUDIT DISABLED` / `full auditing` / `request_id idempotency protection`，`esb_audit_disabled 1` | PASS |
| `TestResolveAuditRepoWithConfiguredDSN` | 配置 DSN 正常装配 | 返回 `AsyncStore`，`esb_audit_disabled` 清零 | PASS |
| `TestProxyHealthDoesNotRequireMySQL` | legacy `/healthz` 降级标注 | `status=ok`、`audit_async=disabled`、`audit_disabled=true`、`degraded=true` | PASS |
| `TestProxyLiveAndReadyEndpoints` | `/healthz/live` 与 `/healthz/ready` | live=200 alive；ready=200 但 `degraded=true`、`audit_disabled=true` | PASS |
| `TestProxyReadyStateMatrix` | 6 组 SQLite/审计/`ESB_READY_MAX_AUDIT_FAILURES` 组合 | 无审计分支 `degraded=true`；有审计分支 `audit_disabled=false` | PASS |
| `TestProxyReadyExposesAuditDisabledMetric` | `ReadyResult` 与 `/metrics` 联动 | 无审计→`esb_audit_disabled 1`；恢复审计→`esb_audit_disabled 0` | PASS |
| `TestWritePrometheusEmitsDeterministicEscapedMetrics` | Prometheus 输出兼容 | 含 `# TYPE esb_audit_disabled gauge` 且两次输出一致 | PASS |

## 验证命令与结果

```
gofmt -l "D:/Development Project/GO/OpenESB-r2-b"          # 空
go -C "D:/Development Project/GO/OpenESB-r2-b" test -count=1 ./...  # 全包通过
go -C "D:/Development Project/GO/OpenESB-r2-b" vet ./...          # 通过
go -C "D:/Development Project/GO/OpenESB-r2-b" build ./...        # 通过
```
