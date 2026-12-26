# N-06 修复单元测试报告（v1.0）

> 对应评审条目：`docs/tests/review-issues-v2.0.md` N-06（baggage 绕过头部透传白名单，且无长度约束）
> 分支：`fix/n06-baggage-whitelist` · 基线：`452dc6f`

## 改动
- `internal/syncproxy/trace.go`：propagator 从 `TraceContext + Baggage` 收窄为仅 `propagation.TraceContext{}`，不再提取或注入 `baggage`。
- `internal/syncproxy/forward.go`：`allowedOutboundHeader` 将 `baggage` 列入永久禁止头（与 `x-esb-*`、逐跳头同级），即使服务未配置 `pass_through_headers` 白名单也不透传。

## 单元测试
| 用例 | 预期 | 结果 |
|---|---|---|
| `TestBaggageIsNeverForwarded` | `allowedOutboundHeader("baggage", nil, nil) == false`，转发时上游收不到 `baggage` | PASS |
| `TestBaggageIsNotPropagated` | 启用 OTel 且入站带 `baggage` 与 `traceparent` 时，出站仅含 `traceparent`、不含 `baggage` | PASS |

## 验证命令与结果
```
gofmt -l internal/syncproxy                     # 空
go test -count=1 ./...                          # 全包通过
go test -race -count=1 ./internal/syncproxy     # 通过
go vet ./...                                    # 通过
go build ./...                                  # 通过
```
