# 外部评审修复第一至三批 · 真库全流程回归报告 v1.0

> 对应评审清单：`docs/tests/review-issues-v2.0.md`（`docs/tests/review-issues-v2.0.md`）
> 测试基线：`docs/review-fixes-batch1` HEAD `02c9db0`（含第一批 7 项 + 第二批 4 项 + 第三批 3 项 + 双语 README 翻新）
> 测试日期：2026-12-27

## 1. 测试环境与约定

| 项 | 内容 |
|---|---|
| 真库 | MySQL 8.0.12 @ `127.0.0.1:3306`，库 `TestOpenESB`，DSN `TestOpenESB:TestOpenESB@tcp(127.0.0.1:3306)/TestOpenESB?parseTime=true&charset=utf8mb4` |
| 配置库 | 系统 Temp 下独立 SQLite `esb_r23_config.db`（未触碰仓库 `data/esb_config.db`） |
| 三进程 | `esb-proxy`(:8080)、`esb-admin`(`127.0.0.1:8081`)、`esb-web`(:8082)，由 `scripts/deploy.ps1` 托管 |
| 辅助工具 | 系统 Temp 下一次性 `mockb.go`（:9099，支持 ok/fail/hits/reset、回传 traceparent/Authorization/baggage）、`otelmock.go`（:4318 OTLP HTTP）、`dbtool.go`（真库查/清），用完即删 |
| 关键环境变量 | `ESB_MYSQL_DSN`、`ESB_INTERNAL_TOKEN`、`ESB_ADMIN_TOKEN`、`ESB_CREDENTIAL_KEY`、`ESB_OTEL_ENABLED=true`、`ESB_SECURITY_POLICY=warn`、`ESB_DATA_AUTH_SECRET`、`ESB_TENANT_QPS`、`ESB_CIRCUIT_*` |
| 清理约定 | 三进程按 `deploy.ps1 -Stop` 的 PID 签名停止；mock 按记录 PID 停止；真库测试记录全清；临时工具全删 |

## 2. 用例与实测结果

### 2.1 阶段 1 · 主链路、登录安全与基础审计

| 用例 | 预期 | 实际 | 结果 |
|---|---|---|---|
| 登录（经 web `/api` 反代） | 200 + 会话令牌 | 200，返回 admin 会话 | PASS |
| P1 会话令牌 SHA-256 落库 | 64 位 hex、不含明文 | 64 位且与 `sha256(token)` 一致 | PASS |
| 登录失败限流（B-01/P1） | 5×401 + 429 + `Retry-After` | `[401×5, 429]`，`Retry-After: 59` | PASS |
| 三进程 live/ready（P1） | 全部 200 | proxy/admin/web 全 200 | PASS |
| 管理 API 建系统与服务 | 201 | 201，通过 web 同源反代 | PASS |
| 主链路同步转发 + traceparent | 200、B 原样回传、响应头回显 | 200，`traceparent` 存在，`baggage` 为空 | PASS |
| 旧头 `Service-Id` 拒绝 | 400 / `ESB_40001` | 400，提示改用 `X-ESB-Service-Id` | PASS |
| 上游 500 透传 + 手动重试 | 500；重试 201 CallLog 并关联 | 500；重试 201，`retry_of_request_id` 正确 | PASS |

### 2.2 阶段 2 · 审计脱敏、角色裁剪与链路贯通

| 用例 | 预期 | 实际 | 结果 |
|---|---|---|---|
| B-02 JSON 字段级脱敏 | 敏感字段掩码为 `***` | 真库 `req={"api_key":"***","order_id":"m1","password":"***","phone":"***"}` | PASS |
| B-02 `viewer` 日志裁剪 | 不含报文/头/参数明细 | 仅 14 个元数据字段，无 `req_body`/`resp_body`/`*_headers_json`/`req_params_json` | PASS |
| B-02 `admin` 全量可见 | 可见审计明细（脱敏后） | `req_body`/`resp_body` 等字段齐全 | PASS |
| P1 `trace_id` 贯通 | 拒绝日志与 OTLP span 一致 | 日志 `a295a2fa…` 在 OTLP protobuf 字节中命中（累计 5 次导出） | PASS |

### 2.3 阶段 3 · A-01 入站认证、密钥环、原子去重与限流

| 用例 | 预期 | 实际 | 结果 |
|---|---|---|---|
| A-01 有效 HMAC 签名 | 200 | 200，按系统派生密钥签名通过 | PASS |
| A-01 无签名 / 过期时间戳 | 401 / `ESB_40101` | 均 401 / `ESB_40101` | PASS |
| A-01 篡改请求体 | 401 / `ESB_40101` | 401 / `ESB_40101` | PASS |
| A-01 跨系统签名 | 归属校验拒绝 | 403 / `ESB_40301`（认证前归属检查生效） | PASS |
| P1 密钥环解密 v1 凭据 | 注入 `Bearer e2e23-secret-token` | 200，出站 `Authorization` 正确 | PASS |
| B-03 跨重启原子去重 | 409 / `ESB_40901` | 稳态下重放 `E2E23-MAIN-001` → 409 / `ESB_40901` | PASS |
| P0 租户限流 | 2×200 + 4×429 | `[200,200,429×4]`，`Retry-After: 1`，429 写审计 | PASS |
| N-06 `baggage` 禁止透传 | 出站为空 | 出站 `"baggage":""` | PASS |

### 2.4 阶段 4 · 熔断、MySQL 降级、A-03 与 A-02

| 用例 | 预期 | 实际 | 结果 |
|---|---|---|---|
| P0 熔断触发与快速失败 | 5xx 触发 503，不再调用 B | `[500,500,503,503]`；打开态 `503 / ESB_50301`，mock B 命中 `2→2` | PASS |
| 熔断审计与半开恢复 | 503 落库，冷却后恢复 200 | 审计命中；冷却 6s 后探测 200 | PASS |
| MySQL 配置后不可达 | 转发不阻断，ready 降级 | 转发 200；proxy ready 200 `degraded=true`、`audit_failures_window=1`；admin ready `mysql:false` | PASS |
| A-03 空 DSN 默认拒绝启动 | 拒绝启动并输出明确错误 | 日志 `MySQL audit DSN is required...`，8180 未监听 | PASS |
| A-03 显式无审计降级 | `audit_disabled:true`、`degraded:true`、指标 | ready 返回两字段为 true；`/metrics` 输出 `esb_audit_disabled 1` | PASS |
| A-02 TLS 监听 | HTTPS 握手 200 | 自签证书下 `https://127.0.0.1:8180/healthz/live` → 200 | PASS |
| P1 启动期 `fail` 策略 | 弱配置拒绝启动 | 检出 4 项 finding 并拒绝启动，8181 未监听 | PASS |

## 3. 真库落盘核对

- `esb_call_log`：本次产生 32 条记录（OK / REJECTED / UPSTREAM_ERROR / 手动重试 UUID 记录），脱敏后 `password`/`token`/`api_key`/`phone` 均为 `***`
- `esb_request_claim`：首次启动时自动建表（联合主键 `(system_code, request_id)`），稳态成功请求均留下 `OK` 占位，共 8 条

## 4. 观察与偏差

1. **测试台断言误差（非产品缺陷）**：首轮脱敏断言误取最新一条不含敏感字段的重放审计；HMAC 首轮签名使用紧凑 JSON 而实际发送为带空格 JSON，导致字节不一致。均以专用用例复验通过。
2. **启动首请求 claim 窗口**：阶段 1 最早一条 `E2E23-MAIN-001` 在 `esb_request_claim` 表刚建立时未留下占位（重放一度返回 200），随后全部请求占位与重放 409 均正常。fail-open 设计保证转发不受影响；该启动初期 schema 与首个请求的短暂窗口建议纳入后续观察。
3. **A-01 与归属校验顺序**：跨系统签名先命中 `403 / ESB_40301` 归属校验而非 `401`，属预期安全行为（更早拒绝）。

## 5. 清理记录

- 三进程由 `deploy.ps1 -Stop` 按 PID 签名停止，mock B 与 OTLP mock 各按记录 PID 停止；8080/8081/8082/9099/4318/8180/8181 全空
- `esb_call_log` 删除 32 条、`esb_request_claim` 删除 8 条，真库恢复 **0 行**
- 临时 SQLite 配置库、自签 TLS 证书、辅助 Go 程序与日志全部删除

## 6. 验证命令

```
gofmt -l .
go test -count=1 ./...
go test -race -count=1 ./...
go vet ./...
go build ./...
```
