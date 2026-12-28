# L2-P0 线 B1 · 日志查询失败可诊断性单元测试报告（v1.0）

> 分支：`fix/l2-p0-logs-diagnostics` · 基线：`l2-p0-diagnostics` @ `7973a27`
> 设计依据：`docs/development/l2-p0-diagnostics-dev-v1.0.md` 第 2 节 B1、`docs/development/l2-roadmap-v1.0.md` 第 2 节 B1
> 对应差距：`docs/requirements/requirements-v3.0.md` GAP-11

## 1. 实现要点

| 项 | 变更 |
|---|---|
| `internal/admin/logs_api.go` | `handleLogs` 集合查询 `h.auditRepo.Query` 失败时，用 `slog.Default().Error("audit log query failed", ...)` 记录脱敏后的真实 error，结构化字段含 `error`、`error_type`、`page`、`page_size`；不记录 DSN 或 SQL 原文 |
| HTTP 错误响应 | 保持 `500`，码由 `INTERNAL` 细化为 `AUDIT_QUERY_FAILED`，固定文案 `"audit log query failed; check ESB_MYSQL_DSN and /healthz"`，绝不回显底层错误 |
| `redactAuditQueryError` | 使用标准库 `regexp` 依次截断 SQL 片段、替换 `user:password@tcp(...)` 形式 DSN、脱敏 `password=...` 与 `user:pass@` 凭据，长度上限 512 字符；无新外部依赖 |
| 既有行为 | `h.auditRepo == nil` 仍返回 `503 REPOSITORY_UNAVAILABLE`；所有 2xx 成功路径与字段保持不变 |

## 2. 用例清单（`internal/admin/logs_api_diagnostics_test.go`）

| 用例 | 覆盖内容 | 结果 |
|---|---|---|
| `TestLogsQueryFailureLogsDiagnosticsAndReturnsSafeMessage` | 注入返回含 DSN 密码与 `SELECT` 语句错误的 `failingAuditRepo`；断言 500、`AUDIT_QUERY_FAILED` 与固定提示文案；响应体不含密码/SQL/连接地址；服务端日志含真实诊断文本与 `error`/`page`/`page_size` 字段且不含密码/SQL | PASS |
| `TestLogsNilAuditRepoKeeps503` | `auditRepo == nil` 时既有 `503 REPOSITORY_UNAVAILABLE` 与文案不变 | PASS |
| `TestRedactAuditQueryError` | DSN userinfo + SQL、key=value 密码、普通错误（原样保留）三种脱敏矩阵 | PASS |

## 3. 执行命令与实际输出

```
gofmt -l .
# 输出为空（0 个待格式化文件）

go vet ./...
# 无诊断输出，退出码 0

go test -race -count=1 ./...
# 全部 19 个包 ok，0 FAIL（含 internal/admin 41.554s、internal/syncproxy 5.684s）
# cmd/esb-admin 5.197s / cmd/esb-proxy 4.237s / cmd/esb-web 3.474s / cmd/forwardmq 4.824s
# internal/admin 41.554s / internal/auditstore 2.496s / internal/configstore 4.490s
# internal/dispatcher 2.037s / internal/forwarder 10.629s / internal/gateway 2.853s
# internal/observability [no test files] / internal/queue 2.082s / internal/retry 1.925s
# internal/syncproxy 5.684s / pkg/contract [no test files] / pkg/esb [no test files]
# pkg/netguard 1.666s / pkg/password 6.963s / pkg/secretbox 1.900s

go build ./...
# 无输出，退出码 0
```

## 4. 兼容性说明

- 状态码保持 `500`，仅错误码由 `INTERNAL` 细化为 `AUDIT_QUERY_FAILED`；调用方按 HTTP 状态判断的逻辑不受影响，按 `code` 精确匹配的客户端需同步识别新码。
- 注：首次全量 `-race` 运行时 `internal/syncproxy` 的 `TestServeHTTPAcceptsSystemCodeHeaderMatchingPath` 出现一次偶发 403（与本次 `internal/admin` 改动无关，两个包测试进程独立）；单独复跑与后续全量 `-race` 均 PASS。
