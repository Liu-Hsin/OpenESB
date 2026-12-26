# B-05 修复单元测试报告（v1.0）

> 对应评审条目：`docs/tests/review-issues-v2.0.md` B-05（开放模式兜底分支仍在）
> 分支：`fix/b05-close-open-mode` · 基线：`452dc6f`

## 改动
`internal/admin/auth.go`：删除「无 `ESB_ADMIN_TOKEN` 且无账号库 → 返回全权限 principal」的 fail-open 分支，改为无条件返回 `authentication required`；`esb-admin` 现必须配置 `ESB_ADMIN_TOKEN` 或至少有一个已启用账号才能访问管理 API。启动期安全策略仍将开放配置报告为 `open_mode` finding，但行为已由「静默放行」变为「明确拒绝」。

同步更新 `internal/admin/handler_test.go` 与 `service_payload_test.go`：依赖原开放模式的测试夹具显式提供 `APIToken` 与 `X-Admin-Token`，走真实认证路径。

## 单元测试
| 用例 | 预期 | 结果 |
|---|---|---|
| `TestOpenModeIsFailClosed` | 无 token、无账号库时 `GET /api/systems` → 401 | PASS |
| `TestSystemsCRUDAndAuth` | 未授权 401、带正确 token 201 | PASS |
| `internal/admin` 其余全部测试 | 在显式 token 夹具下全绿 | PASS |

## 验证命令与结果
```
gofmt -l internal/admin        # 空
go test -count=1 ./...         # 全包通过
go vet ./...                   # 通过
go build ./...                 # 通过
```

## 备注
README 的开放模式相关口径留待第三批 D-04 统一修订；本次不改动已有文档。
