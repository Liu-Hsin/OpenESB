# N-02 修复单元测试报告（v1.0）

> 对应评审条目：`docs/tests/review-issues-v2.0.md` N-02（OTLP 导出失败完全不可见）
> 分支：`fix/n02-otel-export-visibility` · 基线：`452dc6f`

## 改动
- `internal/syncproxy/metrics.go`：`WritePrometheus` 新增 `esb_otel_export_failure_total` counter，值取自 `ExportFailureCount()`。
- `internal/syncproxy/health.go`：`ProxyReadyCheck` 的响应体新增 `otel_export_failures` 字段；计数 >0 时 `degraded=true`，但**不改变 ready 布尔值**，避免 collector 故障摘除转发流量。

## 单元测试
| 用例 | 预期 | 结果 |
|---|---|---|
| `TestOTLPExportFailuresAreVisibleInMetricsAndReady` | 触发一次 `countingExporter` 导出失败后，`/metrics` 输出含递增的 `esb_otel_export_failure_total`，`/healthz/ready` 含 `otel_export_failures` 且 `degraded=true`、仍为 200 | PASS |
| 原有健康矩阵与 trace 测试 | 全绿（`degraded` 断言兼容全局导出失败计数） | PASS |

## 验证命令与结果
```
gofmt -l internal/syncproxy        # 空
go test -count=1 ./...             # 全包通过
go vet ./...                       # 通过
go build ./...                     # 通过
```
