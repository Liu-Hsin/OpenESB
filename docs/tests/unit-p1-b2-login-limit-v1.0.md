# OpenESB L1 P1 B2 登录限流与可信代理单元测试报告 v1.0

| 项 | 内容 |
|---|---|
| 文档版本 | v1.0（首版） |
| 对应分支 | `feat/p1-b2-login-limit` |
| 设计依据 | `docs/development/l1-p1-hardening-v1.0.md` 第 4.1 节、第 5 节、第 7 节 |
| 测试类型 | Go 单元测试（`httptest` + 内存账号仓库） |
| 结论 | **全部通过** |

## 1. 改动范围

- 新增 `internal/admin/login_limiter.go`：`(client_ip, username)` 维度滑动之外的固定窗口失败计数（默认 60s / 5 次），可配 `ESB_LOGIN_MAX_FAILURES` / `ESB_LOGIN_WINDOW_SEC`；成功清零；超限返回 `429 / TOO_MANY_ATTEMPTS` 与 `Retry-After`；LRU 上限 4096 并惰性清理过期条目；`ESB_TRUSTED_PROXIES` CIDR 白名单解析 `X-Forwarded-For`（仅可信对端才从右向左取首个非可信地址，否则一律取 `RemoteAddr` host）。
- 修改 `internal/admin/handler.go`：`handler` 增加 `loginLimiter` 字段，在 `NewHandlerWithAccounts` 中从环境变量构建。
- 修改 `internal/admin/accounts_api.go`：`handleLogin` 解码凭据后、校验密码前接入限流检查；失败累加、成功清零；超限在写响应前设置 `Retry-After`。
- 新增 `internal/admin/login_limiter_test.go`。

## 2. 验收命令与结果

| 命令 | 结果 |
|---|---|
| `gofmt -l "D:/Development Project/GO/OpenESB-p1-b"` | 无输出（PASS） |
| `go -C "D:/Development Project/GO/OpenESB-p1-b" test -count=1 ./...` | 全包 PASS |
| `go -C "D:/Development Project/GO/OpenESB-p1-b" vet ./...` | PASS |
| `go -C "D:/Development Project/GO/OpenESB-p1-b" build ./...` | PASS |
| `go -C "D:/Development Project/GO/OpenESB-p1-b" test -race -count=1 ./internal/admin` | PASS |

## 3. 用例矩阵

| 编号 | 用例 | 预期 | 结果 |
|---|---|---|---|
| TC-01 | `TestLoginLimiterThresholdAndIsolation` | 同 IP+用户 5 次失败后第 6 次 429 / `TOO_MANY_ATTEMPTS` + `Retry-After`；换用户名或换 IP 不受影响 | PASS |
| TC-02 | `TestLoginLimiterSuccessClearsFailures` | 2 次失败后成功登录清零，须再满 3 次失败才触发 429 | PASS |
| TC-03 | `TestLoginLimiterWindowExpires` | `ESB_LOGIN_WINDOW_SEC=1` 窗口过期后可正常登录 | PASS |
| TC-04 | `TestLoginLimiterTrustedProxyAndSpoofedForwardedFor` | 仅可信对端解析 XFF 最右侧非可信地址；不可信对端、全可信 XFF、最右侧非法项均回退对端 IP | PASS |
| TC-05 | `TestLoginLimiterForgedForwardedForCannotBypassLimit` | 可信代理后真实客户端失败满阈值后，伪造左侧 XFF 不能绕过 429 | PASS |
| TC-06 | `TestLoginLimiterLRUBoundAndExpiryCleanup` | 超过 4096 键时淘汰最旧条目；过期条目惰性清理 | PASS |
| TC-07 | `TestParseTrustedProxiesRejectsInvalidCIDR` | 非法 CIDR 报错，空项忽略，纯 IP 视为单主机 CIDR | PASS |
| TC-08 | `internal/admin` 既有登录/账号用例 | 无回退 | PASS |

## 4. 实现说明

由于 `(client_ip, username)` 组合键中的 `username` 来自 JSON 请求体，`handleLogin` 先解码凭据，再在密码校验之前执行限流判定（含空用户名/空密码尝试），确保不进入密码哈希校验即被拦截。
