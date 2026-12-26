# B-01 修复单元测试报告（v1.0）

> 对应评审条目：`docs/tests/review-issues-v2.0.md` B-01（登录限流已加，但计时侧信道未修）
> 分支：`fix/b01-login-timing` · 基线：`ea2346b`

## 改动

- `pkg/password/password.go`：新增 `DummyHash()`（固定 salt、相同 `pbkdf2-sha256$120000` 参数，`sync.Once` 惰性初始化）与 `VerifyDummy(plaintext)`（调用 `Verify(DummyHash(), plaintext)`，恒定时间且始终返回 `false`）。
- `internal/admin/accounts_api.go`：`handleLogin` 移除 `||` 短路跳过验证的写法；账号不存在、查询失败或账号禁用时显式执行 `password.VerifyDummy(input.Password)`，与存在账号密码错误路径执行等价 PBKDF2 工作量；合法凭据路径保持不变。

## 单元测试

| 文件 / 用例 | 预期 | 结果 |
|---|---|---|
| `pkg/password/password_test.go` `TestDummyHashMatchesRealWorkFactor` | `DummyHash()` 稳定且算法/轮数与 `Hash` 一致；`VerifyDummy` 恒为 `false`；与真实 `Verify` 耗时比在 `[0.5, 2.0]` 且均 ≥5ms | PASS |
| `internal/admin/login_timing_test.go` `TestLoginDoesNotLeakAccountExistenceByTiming` |不存在账号 / 存在账号密码错 / 畸形哈希快速失败三条路径交错 3 轮中位数断言：前两者均 ≥5ms 且 ≥5×快速失败基线，彼此耗时比在 `[0.4, 2.5]`；禁用账号同样 ≥5ms；正确密码仍登录成功 | PASS |

## 验证命令与结果

```
gofmt -l "D:/Development Project/GO/OpenESB-r2-a"        # 空
go -C "D:/Development Project/GO/OpenESB-r2-a" test -count=1 ./...  # 18 包全绿
go -C "D:/Development Project/GO/OpenESB-r2-a" vet ./...           # 通过
go -C "D:/Development Project/GO/OpenESB-r2-a" build ./...         # 通过
```
