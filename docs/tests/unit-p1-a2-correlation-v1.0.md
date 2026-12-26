# L1 P1 A2 · 日志关联字段单元测试报告

> 分支：`feat/p1-a2-correlation` · 基线：`feat/p1-a1-health`（`9a7ecb7`）
> 设计依据：`docs/development/l1-p1-hardening-v1.0.md` 第 3.3、7 节

## 1. 实现要点

- `HandlerConfig` 新增可注入函数 `TraceIDFromContext func(context.Context) string`，默认 `nil`。
- `Handler.logFields(ctx, call)` 固定输出 `request_id`、`trace_id`、`system_code`、`service_id`；未注入提取器时 `trace_id` 为 `""`，避免破坏既有日志字段断言。
- `X-ESB-Request-Id` 的请求入站、转发 B、响应回传贯通逻辑保持不变；业务侧 correlation ID 与基础设施侧 `trace_id` 各自独立。

## 2. 用例清单（`internal/syncproxy/correlation_test.go`）

| 用例 | 覆盖内容 |
|---|---|
| `TestLogFieldsTraceIDDefaultEmpty` | 未注入提取器时 `trace_id` 为空串，且 `request_id` / `system_code` / `service_id` 保持原值 |
| `TestLogFieldsTraceIDExtractor` | 注入上下文提取器后 `trace_id` 与上下文中的 trace ID 一致，`request_id` 不丢失 |
| `TestServeHTTPLogTraceIDAndRequestIDCorrelation` | 子用例 `default_empty_trace_id` 与 `injected_trace_id`：通过真实 `ServeHTTP` + JSON `slog` 日志捕获，验证日志行同时含 `trace_id` 与 `request_id=req-1`，`X-ESB-Request-Id` 原样转发到上游并回传响应头 |

## 3. 执行命令与结果

```
gofmt -l "D:/Development Project/GO/OpenESB-p1-a"
# 输出为空

go -C "D:/Development Project/GO/OpenESB-p1-a" test -count=1 ./...
# 全部 14 个包 ok，0 FAIL

go -C "D:/Development Project/GO/OpenESB-p1-a" vet ./...
# 无诊断输出，退出码 0

go -C "D:/Development Project/GO/OpenESB-p1-a" build ./...
# 无输出，退出码 0
```

结论：`trace_id` 日志字段与注入机制就绪，`X-ESB-Request-Id` 贯通无回退。
