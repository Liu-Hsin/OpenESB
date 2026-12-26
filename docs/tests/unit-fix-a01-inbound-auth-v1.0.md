# A-01 修复单元测试报告（v1.0）

> 对应评审条目：`docs/tests/review-issues-v2.0.md` A-01（同步入口仍然没有入站身份认证）
> 分支：`fix/a01-inbound-auth` · 基线：`ea2346b`

## 改动

- 新增 `internal/syncproxy/inbound_auth.go`：
  - `ESB_DATA_AUTH_SECRET`（HMAC 主密钥，可选）、`ESB_DATA_AUTH_REQUIRED`（默认 `false`，零破坏性）。
  - 按系统派生密钥 `HMAC-SHA256(secret, system_code)`，避免跨系统签名重放。
  - 签名覆盖 `request_id + "\n" + system_code + "\n" + service_id + "\n" + timestamp + "\n" + body`；请求头 `X-ESB-Timestamp`（Unix 秒，±300s 窗口）与 `X-ESB-Signature: sha256=<hex>`，使用 `hmac.Equal` 恒定时间比较。
  - `Required=true` 但 `Secret` 为空时 fail-closed（全部拒绝），不静默旁路。
- `internal/syncproxy/config.go`：`HandlerConfig.DataAuth *DataAuthConfig` 支持测试注入；未注入时从环境变量读取。
- `internal/syncproxy/handler.go`：在 `X-ESB-System-Name` 与路径系统归属校验之后接入；失败返回 `401 / ESB_40101`，经 `reject(...)` 写 `REJECTED` 审计并计入 `esb_reject_total`。未触碰 `requestAlreadySucceeded` 去重区。

## 单元测试

新增 `internal/syncproxy/inbound_auth_test.go`：

| 用例 | 预期 | 结果 |
|---|---|---|
| `TestInboundAuthValidSignatureAndAudit` | 正确签名放行转发，审计 `OK` | PASS |
| `TestInboundAuthFailuresAuditAndMetric/missing_signature_headers` | 缺失时间戳/签名 → `401 / ESB_40101` + `REJECTED` 审计 | PASS |
| `TestInboundAuthFailuresAuditAndMetric/wrong_signature` | 错误密钥签名 → `401 / ESB_40101` | PASS |
| `TestInboundAuthFailuresAuditAndMetric/expired_timestamp` | 过期 301s → `401 / ESB_40101` | PASS |
| `TestInboundAuthFailuresAuditAndMetric/future_timestamp_outside_window` | 未来 301s → `401 / ESB_40101` | PASS |
| `TestInboundAuthFailuresAuditAndMetric/cross-system_signature_replay` | 以系统 B 签名访问系统 A → `401 / ESB_40101` | PASS |
| `TestInboundAuthFailuresAuditAndMetric/request_body_tampering` | 签名后篡改 body → `401 / ESB_40101` | PASS |
| `TestInboundAuthFailuresAuditAndMetric/required_without_configured_secret_fails_closed` | 开启但未配密钥 → `401 / ESB_40101` | PASS |
| `TestInboundAuthFailuresAuditAndMetric`（汇总断言） | 上游零调用，审计 `REJECTED` 且 `esb_reject_total{code="ESB_40101"}` 递增 | PASS |
| `TestInboundAuthDisabledBypassesCheck` | 未启用时无签名头仍正常转发并审计 `OK` | PASS |
| `TestInboundAuthKeyDerivationAndEnv` | 按系统派生密钥不同、长度 32 字节；环境变量解析与默认值 | PASS |

## 验证命令与结果

```
gofmt -l "D:/Development Project/GO/OpenESB-r2-a"        # 空
go -C "D:/Development Project/GO/OpenESB-r2-a" test -count=1 ./...  # 18 包全绿
go -C "D:/Development Project/GO/OpenESB-r2-a" vet ./...           # 通过
go -C "D:/Development Project/GO/OpenESB-r2-a" build ./...         # 通过
```
