# C-01 修复单元测试报告（v1.0）

> 对应评审条目：`docs/tests/review-issues-v2.0.md` C-01（入站 query 直接拼接进下游 URL）
> 分支：`fix/c01-merge-query` · 基线：`452dc6f`

## 改动
`internal/syncproxy/forward.go` 的 `mergeQuery` 由字符串拼接改为 `url.Values` 解析合并：
- **同名参数以下游 URL 固定参数为准**，入站不得覆盖 `token`、`version`、`page` 等固定参数
- 入站仅补充下游不存在的键，多值参数完整保留
- 任一 query 解析失败时不拼接原始字符串：目标非法返回空 query，入站非法仅保留目标参数

## 单元测试
新增 `internal/syncproxy/query_test.go`：

| 用例 | 预期 | 结果 |
|---|---|---|
| `TestMergeQueryTargetWinsOnCollision` 6 个子用例 | 冲突覆盖、空目标、空入站、多值、非法入站、非法目标 | PASS |
| `TestForwardCannotOverrideFixedTargetQuery` | 目标 `token=fixed&version=1` + 入站 `token=evil&biz=7` → 上游收到 `biz=7&token=fixed&version=1` | PASS |

## 验证命令与结果
```
gofmt -l internal/syncproxy        # 空
go test -count=1 ./...             # 全包通过
go vet ./...                       # 通过
go build ./...                     # 通过
```
