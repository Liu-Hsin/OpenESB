# N-01 修复单元测试报告（v1.0）

> 对应评审条目：`docs/tests/review-issues-v2.0.md` N-01（ready 的审计失败判据用累计计数，开启后会永久不就绪）
> 分支：`fix/n01-ready-audit-window` · 基线：`452dc6f`

## 改动
- `internal/auditstore/async.go`：新增 `failureTick` 滑动窗口记录；`Insert` 丢弃与 `worker.flush` 失败时各调用 `recordFailures(n)`；暴露 `RecentFailures(window time.Duration) int64` 与 10 分钟上限的过期清理。累计 `dropped`/`failed` 与 `Stats()` 保持不变。
- `internal/syncproxy/health.go`：`ProxyReadyCheck` 在 provider 实现 `RecentFailures` 时改用 `readyFailureWindow = 60s` 的窗口失败数判定就绪，并在 ready body 输出 `audit_failures_window`；未实现的 provider 回退累计值以兼容既有测试。故障恢复后窗口自然滑过，无需重启即可恢复 ready。

## 单元测试
| 用例 | 预期 | 结果 |
|---|---|---|
| `TestRecentFailuresWindow` | 记录 7 次失败，1 分钟窗口得 7；等待 3ms 后 1ms 窗口得 0 | PASS |
| `TestProxyReadyRecoversWithSlidingWindow` | 累计 200 但窗口内 10（阈值 5）→ 503；窗口归零后（累计仍 200）→ 200 ready | PASS |
| 原有 `TestProxyReadyStateMatrix` 等 | 全绿 | PASS |

## 验证命令与结果
```
gofmt -l internal/auditstore internal/syncproxy   # 空
go test -count=1 ./...                            # 全包通过
go vet ./...                                      # 通过
go build ./...                                    # 通过
```
