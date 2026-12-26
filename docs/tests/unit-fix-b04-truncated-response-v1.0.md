# B-04 修复单元测试报告（v1.0）

> 对应评审条目：`docs/tests/review-issues-v2.0.md` B-04（响应体截断仍以原状态码返回）
> 分支：`fix/b04-truncated-response` · 基线：`452dc6f`

## 改动
`internal/syncproxy/handler.go`：成功路径在 `readLimited` 返回 `truncated=true` 时，不再以 `response.StatusCode` 回传截断报文，而是写 `UPSTREAM_ERROR` 审计、`finishSpan("UPSTREAM_ERROR", 502)`，并向调用方返回 `502 / ESB_50201`（`upstream response exceeded configured body limit`）。审计保留上游原始 `RespStatus`，便于排障；熔断记录默认失败样本（`breakerOutcome=false`）。

## 单元测试
新增 `internal/syncproxy/truncation_test.go`：

| 用例 | 预期 | 结果 |
|---|---|---|
| `TestTruncatedUpstreamResponseReturns502NotOriginalStatus` | 上游 200 + 128 字节 body，`MaxBodyBytes=32` → 502 / `ESB_50201`，审计 `UPSTREAM_ERROR` 且 `RespStatus=200`、`ErrorMsg` 含超限说明 | PASS |
| `TestCompleteUpstreamResponseStillReturnsOriginalStatus` | 完整响应仍透传 201 与原 body | PASS |

## 验证命令与结果
```
gofmt -l internal/syncproxy        # 空
go test -count=1 ./internal/syncproxy   # ok
go vet ./...                       # 通过
go build ./...                     # 通过
```
