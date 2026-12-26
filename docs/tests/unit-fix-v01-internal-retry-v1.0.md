# V-01 修复单元测试报告（v1.0）

> 对应评审条目：V-01（内部重试端点未授权访问与目标地址注入）
> 分支：`fix/v01-internal-retry` · 基线：`452dc6f`（master / v2.3.0）

## 改动

三道防线各自收紧，任一道单独成立即可阻断该漏洞：

- `internal/syncproxy/internal_retry.go`：`ESB_INTERNAL_TOKEN` 为空时不再放行，`ServeHTTP` 直接返回 `503 / ESB_50302`（fail-closed）；仅当 token 非空且 `X-Internal-Token` 常量时间相等时继续处理。
- `internal/syncproxy/retry.go`：重试目标固定取自服务配置 `service.TargetURL`，删除「入参 `old.TargetURL` 非空则覆盖」的分支；提交记录里的 `target_url` 不再参与拨号，只随审计留痕。
- `cmd/esb-proxy/main.go`：`/internal/retry` 仅在 `ESB_INTERNAL_TOKEN` 非空时注册；未配置时该路径返回 404。

## 单元测试

| 用例 | 预期 | 结果 |
|---|---|---|
| `TestInternalRetryHandlerFailsClosedWithoutToken`（`internal/syncproxy/internal_retry_test.go`） | handler 以空 token 构造，POST `/internal/retry` → `503 / ESB_50302` | PASS |
| `TestInternalRetryRouteAbsentWithoutToken`（`cmd/esb-proxy/main_test.go`） | 未配置 `ESB_INTERNAL_TOKEN` 时请求 `/internal/retry` → `404` | PASS |
| `TestRetryIgnoresSubmittedTargetURL`（`internal/syncproxy/retry_test.go`） | 历史记录 `target_url` 指向伪造上游时，重试只访问配置的 `service.TargetURL`，伪造服务器 0 次命中，审计 `target_url` 等于配置值 | PASS |
| `TestInternalRetryRequiresToken`（既有） | 配置 token 时缺 token → 401；正确 token 可通过 | PASS |

## 验证命令与结果

```
gofmt -l .                       # 空
go test -count=1 ./...           # 全包通过
go vet ./...                     # 通过
```
