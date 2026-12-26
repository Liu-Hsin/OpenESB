# OpenESB L1 P1 B1 会话令牌哈希存储单元测试报告 v1.0

| 项 | 内容 |
|---|---|
| 文档版本 | v1.0（首版） |
| 对应分支 | `feat/p1-b1-session-hash` |
| 设计依据 | `docs/development/l1-p1-hardening-v1.0.md` 第 4.2 节、第 7 节 |
| 测试类型 | Go 单元测试（SQLite 真库 `:memory:` 与临时文件库） |
| 结论 | **全部通过** |

## 1. 改动范围

- `internal/configstore/account.go`：新增 `hashSessionToken`（`sha256.Sum256` 后 `hex.EncodeToString`）；`CreateSession` 以摘要写 `sys_account_session.token`，`GetSession` / `DeleteSession` 以明文令牌摘要为查询键。`esb.Session.Token` 在 `CreateSession` 入参保持明文不变，`GetSession` 返回的 `Token` 为摘要值（调用方只用于 `DeleteSession`）。不做双读兼容，旧明文会话一次性失效；表结构不变。
- `internal/configstore/account_test.go`：补充哈希落库、明文不入 DB、明文令牌查询/登出、旧明文会话失效、过期清理用例。

## 2. 验收命令与结果

| 命令 | 结果 |
|---|---|
| `gofmt -l "D:/Development Project/GO/OpenESB-p1-b"` | 无输出（PASS） |
| `go -C "D:/Development Project/GO/OpenESB-p1-b" test -count=1 ./...` | 全包 PASS |
| `go -C "D:/Development Project/GO/OpenESB-p1-b" vet ./...` | PASS |
| `go -C "D:/Development Project/GO/OpenESB-p1-b" build ./...` | PASS |

## 3. 用例矩阵

| 编号 | 用例 | 预期 | 结果 |
|---|---|---|---|
| TC-01 | `TestSessionTokenIsHashedInDatabase`：`CreateSession` 传明文 | 入参 `session.Token` 保持明文不变；DB 列值为 64 位 SHA-256 十六进制摘要 | PASS |
| TC-02 | `TestSessionTokenIsHashedInDatabase`：明文不入 DB | 数据库文件原始字节不含明文令牌；列值不等于明文 | PASS |
| TC-03 | `TestSessionTokenIsHashedInDatabase`：`GetSession(明文)` / `DeleteSession(明文)` | 按明文查到会话且返回 `Token` 为摘要、账号 ID 一致；按明文登出后 DB 无残留行 | PASS |
| TC-04 | `TestLegacyPlaintextSessionIsInvalidated`：直插旧明文行 | `GetSession(旧明文)` 返回 `esb.ErrNotFound`；`DeleteSession(旧明文)` 不命中旧行（无双读兼容） | PASS |
| TC-05 | `TestPurgeExpiredSessionsUsesHashedTokens`：过期清理 | 过期摘要行被清理，有效摘要行保留且 token 为摘要 | PASS |
| TC-06 | `TestAccountSessionLifecycle`：按明文令牌查询、按账号批量撤销 | 返回的 `Token` 为摘要；撤销后两个明文令牌均查不到 | PASS |
| TC-07 | `TestAccountSessionPurgeRemovesExpiredOnly` / `TestAccountDeletionRemovesSessions` | 过期清理与账号级联删除在哈希存储下继续生效 | PASS |
| TC-08 | `internal/admin` 全量既有登录/会话/权限用例 | 明文令牌签发、鉴权、登出链路无回退 | PASS |

## 4. 迁移说明

升级后旧明文会话一次性失效（不做双读兼容），用户重新登录即可恢复；`sys_account_session` 表结构与 `pkg/esb` 契约均未改动。
