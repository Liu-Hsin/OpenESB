# N-05 修复单元测试报告（v1.0）

> 对应评审条目：`docs/tests/review-issues-v2.0.md` N-05（采样决定可被上游强制放大）
> 分支：`fix/n05-sampling-policy` · 基线：`452dc6f`

## 改动
`internal/syncproxy/trace.go` 的 `InitTracer`：`sdktrace.ParentBased` 增加 `WithRemoteParentSampled(sampler)` 与 `WithRemoteParentNotSampled(sampler)`，使**本地采样策略始终决定采样**，上游 `traceparent` 的 `sampled` 位不再强制放大或压低采样率；`trace_id` 提取与注入照常保留，链路关联不受影响。

## 单元测试
新增 `TestRemoteSampledFlagCannotAmplifyLocalSampling`（`internal/syncproxy/trace_test.go`）：

| 子用例 | 预期 | 结果 |
|---|---|---|
| `local never ignores remote sampled=1` | `SampleRate=0` 且上游 `sampled=1` → span 不采样 | PASS |
| `local always ignores remote sampled=0` | `SampleRate=1` 且上游 `sampled=0` → span 按本地策略采样 | PASS |

## 验证命令与结果
```
gofmt -l internal/syncproxy        # 空
go test -count=1 ./...             # 全包通过
go vet ./...                       # 通过
go build ./...                     # 通过
```
