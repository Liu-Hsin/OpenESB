# B-03 修复单元测试报告（v1.0）

> 对应评审条目：`docs/tests/review-issues-v2.0.md` §3 B-03（`request_id` 去重仍是 check-then-insert，索引仍非唯一）
> 分支：`fix/b03-request-claim` · 基线：`17c2aea`（`fix/a03-audit-fail-closed`）

## 改动

- `pkg/esb/repositories.go`：新增可选接口 `RequestClaimer`（`ClaimRequest` / `CompleteRequest` / `ReleaseRequest`），不改动 `AuditRepo` 签名，所有既有测试桩与 `noopAuditRepo` 保持兼容。
- `internal/auditstore/mysql.go`：新增独立建表语句 `requestClaimSchema`（`esb_request_claim`，主键 `(system_code, request_id)`，含 `claim_status`、`created_at`、`updated_at` 与 `idx_claim_status` 索引）；`NewMySQL` 建表时一并初始化；实现 `ClaimRequest`（MySQL 1062 唯一键冲突返回 `false, nil`）、`CompleteRequest`、`ReleaseRequest`。
- `internal/auditstore/async.go`：`AsyncStore` 实现 `RequestClaimer` 并委托 `MySQLStore`；首次刷盘时初始化 `requestClaimSchema`；DB 不可达时与 `ExistsSuccessfulRequest` 一致 fail-open（返回 `true, nil`）并计入 `dedupFallback`。
- `internal/syncproxy/handler.go`：dedup 区优先调用 `ClaimRequest(r.Context(), system.SystemCode, requestID)`，冲突返回 `409 / ESB_40901`；不支持该接口的 repo 退回 `ExistsSuccessfulRequest`；2xx 成功且未截断时调用 `CompleteRequest(..., "OK")`，其余失败/拒绝路径通过 `defer` 调用 `ReleaseRequest` 以便手动重试。未改动入站认证接入区与 CallLog 脱敏调用。

## 用例清单与实测结果

| 用例 | 覆盖点 | 预期 | 结果 |
|---|---|---|---|
| `TestRequestClaimSchemaDefinesCompositePrimaryKey` | 建表语句 | 含 `(system_code, request_id)` 联合主键及状态索引 | PASS |
| `TestClaimRequestUniqueKeyConflictIsNotAnError` | sqlmock 模拟 1062 / 普通 DB 错误 | 首次 `true,nil`；冲突 `false,nil`；DB 错误返回 error | PASS |
| `TestCompleteAndReleaseRequestUseSystemScopedClaims` | 状态更新与释放 | UPDATE/DELETE 均按 `(system_code, request_id)` 定位 | PASS |
| `TestAsyncStoreClaimFailsOpenAndCountsFallback` | DB 不可达降级 | ClaimRequest 返回 `true,nil` 且 `DedupFallbacks()` 累加；1062 冲突仍返回 `false,nil` | PASS |
| `TestConcurrentSameRequestIDOnlyOneClaimAndForward` | 24 并发同 ID | 仅 1 次转发与 1 个 201，其余 23 个 409/ESB_40901，claim 状态 `OK` | PASS |
| `TestSameRequestIDIsolatedBySystemCode` | 跨系统同 ID | A/B 两系统同 `request_id` 均成功转发，状态各自 `OK` | PASS |
| `TestFailedForwardReleasesClaimForRetry` | 失败释放 | 首次上游 500 后 claim 释放，同 ID 重试成功并置 `OK` | PASS |
| `TestClaimFailOpenDoesNotBlockForwarding` | fail-open 场景 | 两次同 ID 均放行转发 | PASS |
| `TestLegacyRepoFallsBackToExistsSuccessfulRequest` | 退回路径兼容 | 仅实现 `AuditRepo` 的桩走旧逻辑，返回 409/ESB_40901 | PASS |

## 验证命令与结果

```
gofmt -l "D:/Development Project/GO/OpenESB-r2-b"          # 空
go -C "D:/Development Project/GO/OpenESB-r2-b" test -count=1 ./...  # 全包通过
go -C "D:/Development Project/GO/OpenESB-r2-b" vet ./...          # 通过
go -C "D:/Development Project/GO/OpenESB-r2-b" build ./...        # 通过
```
