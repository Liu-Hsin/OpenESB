# L1 P1 A3 · OpenTelemetry Trace 单元测试报告

> 分支：`feat/p1-a3-otel` · 基线：`feat/p1-a2-correlation`（`91be198`）
> 设计依据：`docs/development/l1-p1-hardening-v1.0.md` 第 3.2、5、6、7 节

## 1. 实现要点

- 官方 OTel 依赖锁定在 `go.mod` / `go.sum`：`go.opentelemetry.io/otel v1.32.0`、`/sdk v1.32.0`、`/exporters/otlp/otlptrace/otlptracehttp v1.32.0`。
  - 说明：`proxy.golang.org` 返回 502 Bad Gateway，改用 `GOPROXY=https://goproxy.cn,direct` 拉取官方模块并 `go mod tidy` 锁定；未伪造依赖或 `go.sum`。
- `internal/syncproxy/trace.go`：
  - `ESB_OTEL_ENABLED`(false) / `ESB_OTEL_ENDPOINT`(http://127.0.0.1:4318) / `ESB_OTEL_SERVICE_NAME`(进程名) / `ESB_OTEL_SAMPLE_RATE`(1.0，ParentBased 采样)。
  - 默认关闭：`InitTracer` 返回 `(nil, nil)`，不替换全局 TracerProvider/Propagator，转发与日志与今日完全一致。
  - 启用时从入站提取 W3C `traceparent`/`tracestate`，建 `Esb/Service/{system_code}` server span，属性含 `esb.request_id`、`esb.system_code`、`esb.service_id`、`esb.outcome`、`http.status_code`。
  - `InjectTraceHeaders` 在 `forward.go` 出站头过滤之后调用，保证 B 收到 `traceparent`/`tracestate`；`X-ESB-*` 清理逻辑不变。
  - `countingExporter` 静默吞掉并计数导出失败（`ExportFailureCount()`），不阻断转发；三进程 `main()` 退出前 `ShutdownTracer(ctx)`（5s 超时）冲刷尾部 span。
  - admin/web 通过 `TraceMiddleware` 建 server span；web 反代默认保留入站 `traceparent`。

## 2. 用例清单（`internal/syncproxy/trace_test.go`）

| 用例 | 覆盖内容 |
|---|---|
| `TestTraceConfigFromEnv` | 四个环境变量默认值、覆盖值、采样率上下界钳制、`/v1/traces` 端点路径规范化 |
| `TestDisabledTracerIsZeroOverheadBypass` | 未启用时 `InitTracer` 旁路、不提取/不注入 `traceparent`、`trace_id` 为空串 |
| `TestContextExtractInjectAndSpanAttributes` | 从入站 `traceparent`/`tracestate` 提取并注入出站头；span 名、trace ID 与全部 5 项属性断言 |
| `TestExportFailureIsCountedSilently` | 导出器报错时返回 nil 且 `ExportFailureCount()` 递增 |
| `TestInitTracerExportsToOTLPHTTPCollector` | 本地 OTLP HTTP mock collector 实际收到 `POST /v1/traces` 与非空 protobuf 负载 |
| `TestServeHTTPInjectsOutboundTraceAfterHeaderFilter` | 服务级 `PassThroughHeaders` 排除 `traceparent` 时，B 仍收到含原 trace ID 的 `traceparent`；`X-ESB-Request-Id` 贯通；span 属性与 JSON 日志 `trace_id` 一致 |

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

结论：OTel 默认旁路、上下文提取/注入、span 属性、OTLP 导出与静默失败计数全绿。
