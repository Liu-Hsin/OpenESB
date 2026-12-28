# L2-P0 漏洞与缺陷扫描报告（v1.0）

- 扫描基线：`integration/l2-p0`（L2-P0 两线合并 + 集成修复后）
- 扫描日期：2026-12-28
- 工具：`gofmt`、`go vet`、`go test -race -count=1 ./...`、`govulncheck`（`golang.org/x/vuln/cmd/govulncheck@latest`，`GOPROXY=https://goproxy.cn,direct`）、`npm audit --omit=dev`、`bash -n`、YAML/JSON 静态解析、人工代码复核
- 说明：本轮**依赖未升级**，漏洞如实记录并给出建议，避免在 L2-P0 交付中夹带兼容性变更。

---

## 1. 依赖漏洞扫描结果（govulncheck）

**结论：11 条可达漏洞（call traces 命中），来自 4 个模块；另有 11 条仅存在于导入包、15 条仅存在于模块要求中但未被代码调用。**

| # | 漏洞 ID | 模块（当前 → 修复版本） | 摘要 | 可达入口 |
|---|---|---|---|---|
| 1 | GO-2026-7052 | `golang.org/x/net@v0.30.0` → `v0.64.0` | ReverseProxy 转发大量 trailers 时 CPU 过度消耗 | `internal/syncproxy/metrics.go:176` → `http2` |
| 2 | GO-2026-6617 | `golang.org/x/net@v0.30.0` → `v0.60.0` | HTTP/2 HPACK 编码器竞态导致服务端崩溃 | `internal/configstore/sqlite.go:484`、`metrics.go:168` |
| 3 | GO-2026-6616 | `go.opentelemetry.io/otel/sdk@v1.32.0` → `v1.33.0` | UTF-8 替换符绕过属性长度截断 | `internal/syncproxy/trace.go` |
| 4 | GO-2026-6612 | `golang.org/x/net@v0.30.0` → `v0.60.0` | HTTP/2 流双重流控退款 | 同上 `http2` 调用链 |
| 5 | GO-2026-6611 | `golang.org/x/net@v0.30.0` → `v0.60.0` | 重复初始窗口变更导致 CPU 过度消耗 | 同上 `http2` 调用链 |
| 6 | GO-2026-6603 | `golang.org/x/net@v0.30.0` → `v0.60.0` | HTTP/2 Trailer 头导致内存耗尽 | 同上 `http2` 调用链 |
| 7 | GO-2026-6505 | `go.opentelemetry.io/otel/exporters/otlp/otlptrace@v1.32.0` → `v1.45.0`（含 `otlptracehttp`、`sdk`） | 导出器配置日志可能泄露端点 URL | `internal/syncproxy/trace.go:128` |
| 8 | GO-2026-6348 | `google.golang.org/grpc@v1.67.1` → `v1.83.1` | HTTP/2 DATA 帧分片导致堆内存耗尽（OOM） | `otlptracehttp` 间接调用 |
| 9 | GO-2026-5426 | `go.opentelemetry.io/otel/sdk@v1.32.0` → `v1.45.0` | BSD kenv 未用绝对路径，可 PATH 劫持 | `internal/syncproxy/trace.go:144` |
| 10 | GO-2026-4985 | `go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp@v1.32.0` → `v1.43.0`（`otlptrace`/`sdk` 需 `v1.45.0`） | 超大 OTLP HTTP 响应体可致内存耗尽 | `internal/syncproxy/trace.go:128,151` |
| 11 | GO-2026-4394 | `go.opentelemetry.io/otel/sdk@v1.32.0` → `v1.40.0` | OTel Go SDK 资源检测 PATH 劫持可致任意代码执行 | `internal/syncproxy/trace.go:151`、`pkg/password/password.go:95` |

**修复建议（建议单开 L2-P2 依赖升级分支，不在 L2-P0 夹带）**：
- `go.opentelemetry.io/otel` 系列（6 个模块）：`v1.32.0` → `v1.48.0`（满足全部 OTel 修复下限）
- `golang.org/x/net`：`v0.30.0` → `v0.65.0`（满足 #1 `v0.64.0`）
- `google.golang.org/grpc`：`v1.67.1` → `v1.86.0`
- `modernc.org/sqlite`：`v1.34.5` → 最新稳定版（当前无已知可达漏洞，建议随升级复测）
- **兼容性注意**：`Dockerfile` 构建阶段为 `golang:1.22-bookworm`、`go.mod` 声明 `go 1.22`；升级 OTel 至 `v1.48.0` 时须核对最低 Go 版本要求，必要时同步升级 `go.mod` 和 `Dockerfile` 基础镜像，并全量回归 OTel 单元测试（`unit-p1-a3-otel-v1.0.md`）。

**前端依赖**：`npm audit --omit=dev` 结果 `total: 0`（prod 28 个依赖，dev 78，optional 53，无 info/low/moderate/high/critical）；`npm run build` 通过。

---

## 2. 集成期缺陷扫描与修复

人工复核两线新增文件与变更，发现并修复 4 处缺陷：

| 编号 | 级别 | 位置 | 问题 | 修复 |
|---|---|---|---|---|
| **BUG-01** | 高（功能） | `docker-compose.yml` | `ESB_CREDENTIAL_KEY`/`ESB_CREDENTIAL_KEYS` 只注入 `esb-admin`；`esb-proxy` 未持有密钥，导致管理台保存的下游凭据在转发时无法解密（`credential decryption is unavailable`） | 将两个变量上移到 `x-esb-common-env`，proxy 与 admin 共享同一主密钥/密钥环 |
| **BUG-02** | 中（安全） | `Dockerfile` | 运行镜像默认 `ESB_ADMIN_ADDR=:8081`，单容器独立运行时管理面监听所有网卡，偏离"admin 默认回环"基线 | 默认值改为 `127.0.0.1:8081`；compose 中显式覆盖 `:8081` 供同网络 esb-web 反代，且宿主机不发布 8081 |
| **BUG-03** | 中（运维） | `deployments/linux/env.example`、`deployments/linux/deploy.sh` | `proxy.env` 模板缺凭据密钥；`deploy.sh` preflight 只校验 admin 侧密钥，漏检 proxy 侧及双方一致性 | 模板补齐 proxy `ESB_CREDENTIAL_KEY` 与可选 `ESB_CREDENTIAL_KEYS`；preflight 增加 proxy 必填与 proxy/admin 一致性校验 |
| **BUG-04** | 低（健壮性） | `internal/admin/logs_api.go` | `redactAuditQueryError` 按字节截断 512 长度，可能切坏多字节 UTF-8 字符 | 改为按 rune 截断 |

另更新 1 处既有测试断言：`internal/admin/service_payload_test.go` 的 `TestServiceRejectsCredentialWithoutMasterKey` 期望 `400`，与新契约 `503 CREDENTIAL_ENCRYPTION_UNAVAILABLE` 对齐，并加断言错误码。

---

## 3. 静态与代码质量校验（实际输出）

| 检查 | 结果 |
|---|---|
| `gofmt -l .` | 空 |
| `go vet ./...` | 退出码 0，无输出 |
| `go test -race -count=1 ./...` | 19/19 包 ok（含 `internal/admin` 45.071s） |
| `go build ./...` | 退出码 0 |
| `bash -n deployments/linux/deploy.sh` | OK |
| `deployments/grafana/dashboard.json` | 合法 JSON，10 面板 / 11 表达式，引用指标 0 个未定义 |
| `deployments/prometheus/alerts.yml` | 15 条规则，均含 `for`/`severity`/`summary`/`description`；`esb_*` 指标名与 `metrics.go` 对齐（注释中的 `probe_*` 为外部探针导出指标） |
| `docker-compose.yml` | 13 个 `${VAR}` 在 `.env.example` 与 `deployments/linux/env.example` 均有说明，缺失 0；6 个必填项使用 `:?must be set` |
| 安全头/脱敏/SSRF/TLS/RBAC | 本轮新增代码未削弱任何既有安全机制；`handleLogs` 对查询错误做 DSN/SQL 脱敏后再写日志，响应只返回固定文案 |

---

## 4. 风险与未覆盖项

1. **依赖漏洞未修复**：11 条可达漏洞截至本报告仍存在，主要影响 HTTP/2 暴露面与可选 OTLP 追踪。若生产将 `esb-proxy` 直接暴露公网且启用 HTTP/2，建议尽快执行 L2-P2 依赖升级。
2. **实机未验证**：本机无 Docker/systemd/Prometheus/Grafana，容器构建、compose 启动、systemd 生命周期与告警触发需在目标 Linux 主机复验（见 `docs/tests/e2e-l2-p0-integration-v1.0.md` 第 5 节）。
3. **compose 口令变更陷阱**：MySQL 命名卷初始化后，仅修改 `.env` 中的 `ESB_MYSQL_PASSWORD` 不会更新已创建账号的口令；更换口令需同步在 MySQL 内 `ALTER USER` 或重建卷（先备份数据）。
