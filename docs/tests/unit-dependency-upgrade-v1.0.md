# 依赖漏洞清理与兼容性回归报告（v1.0）

- 日期：2026-12-28
- 分支：`fix/dependency-vulnerabilities`（基线 `master` @ `f479e90`）
- 关联：`docs/tests/security-scan-l2-p0-v1.0.md`（记录升级前 11 条可达漏洞）
- 性质：依赖升级 + Go 构建基线提升 + OTel 测试夹具兼容性修复；无业务逻辑变更

---

## 1. 背景与目标

L2-P0 集成扫描通过 `govulncheck` 检出 11 条**可达**依赖漏洞，全部来自 4 个落后模块：`golang.org/x/net@v0.30.0`、`go.opentelemetry.io/otel/*@v1.32.0`、`google.golang.org/grpc@v1.67.1`（另 `filippo.io/edwards25519@v1.1.0` 存在 1 条不可达漏洞）。本次目标为把漏洞清零，并保证全量单测、竞态检测与四二进制构建继续通过。

## 2. 升级前后版本对照

| 模块 | 升级前 | 升级后 | 说明 |
|---|---|---|---|
| `go` 指令 | `1.22` | `1.26.0` | 由 `x/net@v0.65.0` 等修复版的最低 Go 要求决定 |
| `go.opentelemetry.io/otel` | `v1.32.0` | `v1.48.0` | 直接依赖，OTel 全家同步 |
| `go.opentelemetry.io/otel/trace` | `v1.32.0` | `v1.48.0` | 直接依赖 |
| `go.opentelemetry.io/otel/sdk` | `v1.32.0` | `v1.48.0` | 直接依赖 |
| `go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp` | `v1.32.0` | `v1.48.0` | 直接依赖 |
| `go.opentelemetry.io/otel/metric` | `v1.32.0` | `v1.48.0` | 间接依赖 |
| `go.opentelemetry.io/otel/exporters/otlp/otlptrace` | `v1.32.0` | `v1.48.0` | 间接依赖 |
| `go.opentelemetry.io/proto/otlp` | `v1.3.1` | `v1.11.0` | 间接依赖 |
| `golang.org/x/net` | `v0.30.0` | `v0.65.0` | 间接依赖，覆盖全部 5 条 x/net 漏洞 |
| `golang.org/x/sys` | `v0.27.0` | `v0.51.0` | 间接依赖 |
| `golang.org/x/text` | `v0.20.0` | `v0.45.0` | 间接依赖 |
| `google.golang.org/grpc` | `v1.67.1` | `v1.86.0` | 间接依赖 |
| `google.golang.org/protobuf` | `v1.35.1` | `v1.36.12` | 间接依赖 |
| `google.golang.org/genproto/googleapis/{api,rpc}` | `2024-11-04` | `2026-12-02` | 间接依赖 |
| `filippo.io/edwards25519` | `v1.1.0` | `v1.1.1` | 间接依赖，清零 1 条不可达漏洞 |
| `github.com/cenkalti/backoff/v4` | `v4.3.0` | 移除（由 `v7@v7.0.3` 取代） | 随 OTel 升级 |
| `go.opentelemetry.io/auto/sdk`、`otel/log`、`cespare/xxhash/v2` | — | 新增 | 随 OTel v1.48 引入 |

未改动业务直接依赖：`github.com/DATA-DOG/go-sqlmock@v1.5.2`、`github.com/go-sql-driver/mysql@v1.8.1`、`modernc.org/sqlite@v1.34.5`。

## 3. Go 基线变更

修复版依赖的最低 Go 版本已高于 1.22（`x/net@v0.64.0+` 要求 `go 1.26.0`，OTel `v1.45.0` 要求 `go 1.25.0`，`grpc@v1.83.1` 要求 `go 1.25.0`），因此同步提升：

| 文件 | 变更 | 原因 |
|---|---|---|
| `go.mod` | `go 1.22` → `go 1.26.0` | `go get` 按依赖约束自动提升 |
| `Dockerfile` | `FROM golang:1.22-bookworm` → `golang:1.26-bookworm` | 否则容器构建阶段无法编译 `go 1.26.0` 模块 |
| `.github/workflows/ci.yml` | 无需修改 | 已使用 `go-version-file: go.mod`，自动跟随 |
| `README.md` / `README_EN.md` | `Go 1.22+` → `Go 1.26+` | 现行构建前置条件说明 |
| `deployments/linux/README.md` | `Go 1.22+` → `Go 1.26+` | 现行 Linux 构建机前置条件 |

按「只增不改、带版本号」约定，既有带版本号的白皮书、需求文档与历史测试文档未覆盖修改；其中关于 Go 1.22+ 的历史表述以本报告与现行 README 为准。

## 4. 兼容性修复：OTel v1.48 全局 delegate 语义

升级后 `internal/syncproxy` 的 `TestDisabledTracerIsZeroOverheadBypass` 在多次/乱序执行时偶发失败（禁用 tracer 仍读到上游 `traceparent` 的 trace ID）。

- **根因**：OTel v1.48 引入全局 delegate，`otel.GetTracerProvider()` / `otel.GetTextMapPropagator()` 返回 delegate 本身；旧测试写法 `prev := otel.Get...(); defer otel.Set...(prev)` 相当于「把 delegate 设回自己」，被 SDK 判定为 `No delegate will be configured`，恢复不生效，导致 `TraceContext` propagator 泄漏到后续用例。
- **修复**：`internal/syncproxy/trace_test.go` 新增 `resetGlobalOTel()`，显式安装 `noop.NewTracerProvider()` 与 `propagation.NewCompositeTextMapPropagator()`；统一替换 `useTestTracerProvider` 与 4 处手动保存/恢复逻辑。
- **效果**：`go test -race -count=1 -shuffle=on ./internal/syncproxy` 连续 5 轮随机顺序全部通过；此前观察到的 `TestServeHTTPAcceptsSystemCodeHeaderMatchingPath` 偶发 403 亦未再复现。

## 5. 漏洞复扫结果

```
$ govulncheck -show verbose ./...
No vulnerabilities found.
```

| 指标 | 升级前 | 升级后 |
|---|---|---|
| 可达漏洞（`Your code is affected`） | 11 | **0** |
| 导入包中不可达漏洞 | 1（`edwards25519` GO-2026-4503） | **0** |
| `npm audit --omit=dev`（前端，未改动） | 0 | 0 |

原 11 条漏洞编号与修复对应关系：`GO-2026-7052`、`GO-2026-6617`、`GO-2026-6612`、`GO-2026-6611`、`GO-2026-6603`（`golang.org/x/net`）；`GO-2026-6616`、`GO-2026-6505`、`GO-2026-5426`、`GO-2026-4985`、`GO-2026-4394`（`go.opentelemetry.io/otel/*`）；`GO-2026-6348`（`google.golang.org/grpc`）。

## 6. 验证记录（实际输出）

| 检查 | 命令 | 结果 |
|---|---|---|
| 格式 | `gofmt -l .` | 空，无待格式化文件 |
| 静态 | `go vet ./...` | 0 错误 |
| 竞态全量 | `go test -race -count=1 ./...` | 16 个含测试包全部 `ok`，19/19 包（含 3 个无测试包）通过 |
| 顺序稳定性 | `go test -race -count=1 -shuffle=on ./internal/syncproxy` × 5 | 5/5 通过 |
| 构建 | `go build` × 4（`esb-proxy`、`esb-admin`、`esb-web`、`forwardmq`） | 全部成功 |
| 漏洞扫描 | `govulncheck -show verbose ./...` | `No vulnerabilities found.` |
| 前端审计 | `npm audit --omit=dev --json`（`web/`） | `vulnerabilities: {}` |

注：`go test -race -count=10 ./internal/syncproxy` 会触发既有 `TestWritePrometheusEmitsDeterministicEscapedMetrics` 的全局 Prometheus 计数器跨轮累积（`system="A"` 计数从 1 递增），这是同进程重复执行的测试设计限制，与依赖升级无关；`count=1` 与乱序执行均通过。

## 7. 未验证项与后续建议

- 本机无 Docker，未实际执行 `docker build` 验证 `golang:1.26-bookworm` 镜像构建；建议在有 Docker 的主机上做一次构建与启动冒烟。
- 目标主机需预装 Go 1.26+ 才能从源码构建；使用预编译二进制（含 L2-P0 发布包）运行不受 Go 版本影响，因为产物为静态纯 Go 二进制。
- 建议后续在 CI 中定期运行 `govulncheck`，避免依赖再次累积陈年漏洞。
