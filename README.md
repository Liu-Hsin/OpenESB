# OpenESB — 配置驱动的同步服务转发总线

[中文](README.md) | [English](README_EN.md)

OpenESB 是一套用 **Go + Vue 3** 实现的轻量级企业服务总线：A 系统调用统一入口 `/Esb/Service/{system_code}`，携带系统名、服务编号与请求标识；OpenESB 校验归属、查 SQLite 配置台账、同步调用 B 系统并原样回传响应；请求/响应头、参数与报文全量异步落 MySQL 审计。系统**不自动重试**，失败仅记录，由运维在管理台手动重试。

> **当前状态**：已发布 `v2.2.0`；`master` 已合流 L1 P0（限流、熔断、共享幂等）与 L1 P1（live/ready、OTel trace、登录限流、会话哈希、凭据密钥环、启动期安全策略）并通过真库全流程回归。
> v1.0 的异步 WAL 消息队列基线保留在 `cmd/forwardmq` 与 `internal/gateway`、`internal/queue`、`internal/dispatcher`、`internal/forwarder`、`internal/retry` 中，不参与同步主链路。

## 目录

- [核心能力](#核心能力)
- [架构与故障隔离](#架构与故障隔离)
- [构建与运行](#构建与运行)
- [一键部署脚本](#一键部署脚本windows--powershell)
- [环境变量](#环境变量)
- [快速上手](#快速上手)
- [管理台与权限](#管理台与权限)
- [鉴权、凭据与密钥轮换](#鉴权凭据与密钥轮换)
- [校验、错误码与弹性策略](#校验错误码与弹性策略)
- [可观测性与安全策略](#可观测性与安全策略)
- [主要端点](#主要端点)
- [测试与文档](#测试与文档)
- [许可证](#许可证)

## 核心能力

| 能力 | 说明 |
|---|---|
| **统一入口与归属校验** | `ANY /Esb/Service/{system_code}`，必填 `X-ESB-System-Name`、`X-ESB-Service-Id`、`X-ESB-Request-Id`，严格校验系统与服务配对关系 |
| **同步转发** | 支持 5 种 HTTP 方法，B 的状态码、响应头与响应体原样回传；可选 JSON 报文转换 |
| **全量异步审计** | 请求/响应头与参数转 JSON，连同报文经有界队列批量落 MySQL；MySQL 不可达不阻断转发 |
| **入站弹性（P0）** | 全局 + 租户双令牌桶限流（429 / `ESB_42901` + `Retry-After`）；按服务维度熔断（503 / `ESB_50301`）；拒绝均写审计并计指标；默认关闭 |
| **跨实例防重放（P0）** | 本地 TTL 命中优先，未命中带 200ms 超时回查 MySQL `esb_status='OK'`；DB 不可达 fail-open 降级 |
| **可观测性（P1）** | `/healthz/live` 与 `/healthz/ready` 分离、官方 OpenTelemetry + OTLP HTTP trace、Prometheus `/metrics`、`trace_id` 贯通日志与链路 |
| **安全治理（P1）** | RBAC 三角色、登录失败限流、会话令牌 SHA-256 哈希落库、AES-GCM 凭据加密与密钥环轮换、启动期弱口令检测、严格 SSRF |
| **运维友好** | Vue 3 管理台、同源 `/api` 反向代理（无需 CORS）、运维手动重试、Windows 一键部署脚本 |

## 架构与故障隔离

| 进程 | 入口 | 端口默认 | 依赖 | 职责 |
|---|---|---|---|---|
| `esb-proxy` | `cmd/esb-proxy` | `:8080` | SQLite 配置库（必需）；MySQL 审计库（可选，异步） | `/Esb/Service/{code}` 同步转发、校验链、限流熔断、OTel trace、内部重试执行 |
| `esb-admin` | `cmd/esb-admin` | `:8081` | SQLite + MySQL（懒连接） | 系统/服务/日志/账号管理 API、RBAC、安全策略、手动重试经内部 HTTP 调 proxy |
| `esb-web` | `cmd/esb-web` | `:8082` | `web/dist` 静态产物 | Vue 3 管理界面托管与 SPA 回退；同源反代 `/api/` 到 admin |

| 共享层 | 目录 | 说明 |
|---|---|---|
| 共享契约 | `pkg/esb`、`pkg/secretbox`、`pkg/password` | 数据模型与仓库接口、AES-GCM 密钥环、PBKDF2 口令哈希 |
| 同步转发引擎 | `internal/syncproxy` | 校验链、转发、转换、审计、重试、限流、熔断、健康检查、OTel trace |
| 配置库 / 审计库 | `internal/configstore`、`internal/auditstore` | SQLite 台账与账号会话；`AsyncStore` 有界队列 + 批量写 MySQL + 共享幂等回查 |
| 管理面 | `internal/admin` | 管理 API、RBAC、登录限流、启动期安全策略 |

**故障隔离**：MySQL 不可达时 `esb-proxy` 照常启动与转发，审计进有界队列异步重试，`/healthz/ready` 仍为 `ready` 并标注 `degraded=true`；`esb-admin` 不可用时转发不受影响，管理界面仍可打开但 `/api/` 返回 502；`esb-web` 故障不影响后端。三进程共享同一份 SQLite 配置库（WAL 模式），配置热生效。

**同源访问**：浏览器只访问 `esb-web`（`:8082`），页面使用相对路径 `/api/...`，由 `esb-web` 反向代理到 `esb-admin`（默认 `http://127.0.0.1:8081`，可用 `ESB_ADMIN_UPSTREAM` 覆盖或设为 `off` 关闭）。默认部署**无需 CORS，也无需设置 `VITE_API_BASE`**。

## 构建与运行

Go 1.22+ 与 Node.js 18+；SQLite 采用纯 Go 驱动 `modernc.org/sqlite`，无需 CGO。

```powershell
go mod tidy
go build -o bin/esb-proxy.exe ./cmd/esb-proxy
go build -o bin/esb-admin.exe ./cmd/esb-admin
go build -o bin/esb-web.exe ./cmd/esb-web
go build -o bin/forwardmq.exe ./cmd/forwardmq   # 可选：v1 异步基线
```

前端产物 `web/dist/` 不纳入版本库，运行前需先构建。默认留空 `VITE_API_BASE`，由 `esb-web` 同源反代 `/api/`；仅当静态产物放到其他域名/网关且不经过 `esb-web` 时，才在构建期指定 `VITE_API_BASE`：

```powershell
cd web
npm ci
$env:VITE_API_BASE = ""   # 同源反代默认留空；外置静态托管时填 esb-admin 地址
npm run build
cd ..
```

Linux / macOS 同等可用（去掉 `.exe` 即可）：

```bash
go build -o bin/esb-proxy ./cmd/esb-proxy
go build -o bin/esb-admin ./cmd/esb-admin
go build -o bin/esb-web ./cmd/esb-web
(cd web && npm ci && npm run build)
```

分别启动三个进程（顺序任意，无启动强依赖）：

```powershell
# 1) 转发引擎：MySQL 未启动时依然可转发
$env:ESB_SQLITE_PATH = "./data/esb_config.db"
$env:ESB_MYSQL_DSN = "user:password@tcp(127.0.0.1:3306)/esb_audit?parseTime=true&charset=utf8mb4"
$env:ESB_INTERNAL_TOKEN = "<32 字节以上强随机串>"
$env:ESB_STRICT_SSRF = "true"
.\bin\esb-proxy.exe

# 2) 管理后端
$env:ESB_ADMIN_ADDR = ":8081"
$env:ESB_SQLITE_PATH = "./data/esb_config.db"
$env:ESB_MYSQL_DSN = "user:password@tcp(127.0.0.1:3306)/esb_audit?parseTime=true&charset=utf8mb4"
$env:ESB_PROXY_URL = "http://127.0.0.1:8080"
$env:ESB_INTERNAL_TOKEN = "<与 proxy 一致>"
$env:ESB_ADMIN_TOKEN = "<自动化调用用强令牌>"   # 可选
$env:ESB_ADMIN_USERNAME = "admin"               # 空库中创建初始管理员
$env:ESB_ADMIN_PASSWORD = "<12 位以上强密码>"
$env:ESB_CREDENTIAL_KEY = "<base64 32 字节>"    # 下游鉴权凭据主密钥
.\bin\esb-admin.exe

# 3) 前端静态站（同源反代 /api 到 esb-admin）
$env:ESB_WEB_ADDR = ":8082"
$env:ESB_WEB_DIR = "./web/dist"
$env:ESB_ADMIN_UPSTREAM = "http://127.0.0.1:8081"   # 默认值，设为 off 可关闭反代
.\bin\esb-web.exe
```

启动后：
- 管理界面：`http://localhost:8082/`（页面内 `/api/*` 由 `esb-web` 反代至 `esb-admin`，浏览器只与 8082 同源）
- 转发入口：`http://localhost:8080/Esb/Service/{system_code}`
- 管理 API 直连：`http://localhost:8081/api/...`（或经 `http://localhost:8082/api/...`）

## 一键部署脚本（Windows / PowerShell）

`scripts/deploy.ps1` 统一负责三进程的构建、启动、停止与状态查询；密钥只从环境变量读取，不写入脚本：

```powershell
$env:ESB_INTERNAL_TOKEN = "<32 字节以上强随机串>"
$env:ESB_ADMIN_USERNAME = "admin"
$env:ESB_ADMIN_PASSWORD = "<12 位以上强密码>"
$env:ESB_CREDENTIAL_KEY = "<base64 32 字节>"
$env:ESB_MYSQL_DSN = "user:password@tcp(127.0.0.1:3306)/esb_audit?parseTime=true&charset=utf8mb4"
.\scripts\deploy.ps1            # 缺失二进制或 web/dist 时自动构建并启动

.\scripts\deploy.ps1 -Build     # 强制重建后启动
.\scripts\deploy.ps1 -Status    # 查看三进程状态
.\scripts\deploy.ps1 -Stop      # 仅停止本脚本启动的实例
```

二进制输出到 `bin/`，日志到 `logs/`，PID 与进程启动时间签名写入 `run/*.pid`；`-Stop` 只结束签名匹配的实例，不会按进程名批量杀进程。启动后轮询三进程健康端点（默认 30 秒），任一失败自动回滚本次启动的进程并打印 stderr 尾部。未配置 `ESB_MYSQL_DSN` 时，`esb-admin` 的 `/healthz` 返回 503（`mysql: false`），脚本将其识别为降级存活并提示，不影响启动。

## 环境变量

### esb-proxy

| 变量 | 默认值 | 说明 |
|---|---|---|
| `ESB_PROXY_ADDR` | `:8080` | 转发监听地址 |
| `ESB_SQLITE_PATH` | `./data/esb_config.db` | 配置库路径（唯一必需依赖） |
| `ESB_MYSQL_DSN` | 空 | 异步审计目标，可留空；不可达时仅告警不阻断转发 |
| `ESB_INTERNAL_TOKEN` | 空 | 内部重试端点 `X-Internal-Token` 共享密钥 |
| `ESB_STRICT_SSRF` | `true` | 严格 SSRF；私网默认拒绝，可按服务勾选「允许此服务访问私有网段」放行 RFC1918 / IPv6 ULA，localhost、链路本地与元数据地址始终拒绝 |
| `ESB_REQUEST_TIMEOUT_MS` | `10000` | 同步转发默认超时（上限 300000） |
| `ESB_MAX_BODY_BYTES` | `1048576` | 请求/响应报文上限 |
| `ESB_AUDIT_QUEUE_SIZE` / `ESB_AUDIT_BATCH_SIZE` / `ESB_AUDIT_FLUSH_MS` | `8192` / `64` / `200` | 异步审计队列容量、批量条数、刷盘间隔 |
| `ESB_GLOBAL_QPS` | `0` | 全局每秒请求上限，0 表示不启用限流 |
| `ESB_TENANT_QPS` | `0` | 单 `(system_code, service_id)` 每秒上限，0 表示不启用 |
| `ESB_RATE_LIMIT_TENANTS` | `4096` | 租户限流桶 LRU 容量 |
| `ESB_CIRCUIT_ERROR_RATE` | `0` | 按服务熔断的错误率阈值（如 `0.5`）；设为大于 0 时启用熔断 |
| `ESB_CIRCUIT_WINDOW_SEC` / `ESB_CIRCUIT_MIN_SAMPLES` | `10` / `10` | 熔断统计窗口（秒）与触发最小样本数 |
| `ESB_CIRCUIT_COOLDOWN_SEC` / `ESB_CIRCUIT_PROBES` | `30` / `3` | 熔断冷却时间（秒）与半开探测请求数 |
| `ESB_READY_MAX_AUDIT_FAILURES` | `0` | ready 的审计失败计数阈值，0 表示不因审计失败摘除就绪 |
| `ESB_OTEL_ENABLED` | `false` | 启用 OpenTelemetry trace 与 OTLP HTTP 导出 |
| `ESB_OTEL_ENDPOINT` | `http://127.0.0.1:4318` | OTLP HTTP Collector 地址 |
| `ESB_OTEL_SERVICE_NAME` | `esb-proxy` | OTel 服务名 |
| `ESB_OTEL_SAMPLE_RATE` | `1.0` | 采样率 `0.0–1.0` |

### esb-admin

| 变量 | 默认值 | 说明 |
|---|---|---|
| `ESB_ADMIN_ADDR` | `:8081` | 管理 API 监听地址 |
| `ESB_SQLITE_PATH` | `./data/esb_config.db` | 与 proxy 共享的配置库 |
| `ESB_MYSQL_DSN` | 空 | MySQL 审计读库（懒连接，故障不阻断启动） |
| `ESB_PROXY_URL` | `http://127.0.0.1:8080` | proxy 地址，用于手动重试 |
| `ESB_INTERNAL_TOKEN` | 空 | 需与 proxy 一致 |
| `ESB_ADMIN_TOKEN` | 空 | 非空时管理 API 额外接受 `X-Admin-Token` 或 Bearer Token，校验通过即拥有全部权限 |
| `ESB_ADMIN_USERNAME` / `ESB_ADMIN_PASSWORD` | 空 | 配置库中尚无账号时创建初始管理员；密码建议 ≥12 位 |
| `ESB_ADMIN_DISPLAY_NAME` | `Administrator` | 初始管理员的显示名称 |
| `ESB_CREDENTIAL_KEY` | 空 | 下游鉴权凭据主密钥（Base64 编码 32 字节）；未配置时禁止保存含凭据的服务 |
| `ESB_CREDENTIAL_KEYS` | 空 | 密钥环 `kid:base64key,...`（首个为主密钥加密，其余仅解密），兼容 v1 密文，支持零停机轮换 |
| `ESB_LOGIN_MAX_FAILURES` / `ESB_LOGIN_WINDOW_SEC` | `5` / `60` | 登录失败限流阈值与时间窗口（秒） |
| `ESB_TRUSTED_PROXIES` | 空 | 可信反向代理 CIDR 列表，用于解析真实客户端 IP；未配置时不采信 `X-Forwarded-For` |
| `ESB_SECURITY_POLICY` | `warn` | 启动期弱密钥检测分级：`warn` 仅告警、`fail` 拒绝启动、`off` 关闭 |
| `ESB_STRICT_SSRF` | `true` | 服务配置校验用 SSRF 策略 |
| `ESB_OTEL_ENABLED` / `ESB_OTEL_ENDPOINT` / `ESB_OTEL_SERVICE_NAME` | `false` / `http://127.0.0.1:4318` / `esb-admin` | 管理面 OTel 配置 |

### esb-web

| 变量 | 默认值 | 说明 |
|---|---|---|
| `ESB_WEB_ADDR` | `:8082` | 静态站监听地址 |
| `ESB_WEB_DIR` | `./web/dist` | Vue 构建产物目录 |
| `ESB_ADMIN_UPSTREAM` | `http://127.0.0.1:8081` | `/api/` 反向代理目标（仅 http/https 根地址，不含路径/凭据/查询串）；设为 `off` 关闭反代 |
| `ESB_OTEL_ENABLED` / `ESB_OTEL_ENDPOINT` / `ESB_OTEL_SERVICE_NAME` | `false` / `http://127.0.0.1:4318` / `esb-web` | 前端服务 OTel 配置 |

## 快速上手

1. 首次启动前设置 `ESB_ADMIN_USERNAME`、`ESB_ADMIN_PASSWORD` 与强 `ESB_INTERNAL_TOKEN`、`ESB_ADMIN_TOKEN`；如需下游鉴权，另设 `ESB_CREDENTIAL_KEY`（Base64 编码的 32 字节，可用 `secretbox.GenerateMasterKey` 生成）
2. 打开管理界面 → **登录**：使用初始管理员账号登录；连续 5 次密码错误将触发 429 限流
3. **系统管理**：新增系统，填系统 `A`（即统一入口标识）与可选描述，界面自动生成入口 `/Esb/Service/A`
4. **服务配置**：为该系统新增服务，填服务编号 `SVC_ORDER_CREATE` 与 B 系统接口地址 `https://b.example.com/api/order`。若 B 系统在内网（RFC1918 / IPv6 ULA），勾选「允许此服务访问私有网段」；`localhost`、链路本地与元数据地址无论是否勾选都会被严格 SSRF 拒绝
5. A 系统带上三个请求头调用 `esb-proxy`：

```bash
curl -X POST "http://localhost:8080/Esb/Service/A?biz=1" \
  -H "X-ESB-System-Name: A" \
  -H "X-ESB-Request-Id: req-20261225-0001" \
  -H "X-ESB-Service-Id: SVC_ORDER_CREATE" \
  -H "Content-Type: application/json" \
  -d '{"order_id":"10001"}'
```

B 系统的状态码、响应头与响应体原样返回给 A 系统；同时 `X-ESB-Request-Id` 写入响应头；启用 OTel 时出站自动注入 `traceparent`。

6. **调用日志**：按系统、服务编号、状态或 `request_id` 查询，点击查看请求头/参数/报文与响应头/报文（头与参数以 JSON 展示）；失败记录可点击「手动重试」，`esb-admin` 通过内部 HTTP 调用 `esb-proxy` 重放原始请求，生成新的 `request_id` 并以 `retry_of_request_id` 关联原记录。

## 管理台与权限

管理台账号采用预置角色模型，权限点由后端统一维护并在服务端逐项校验：

| 角色 | 权限 |
|---|---|
| 管理员 admin | 全部权限，含账号管理 |
| 运维 operator | 系统与服务配置、日志查看与重试 |
| 只读 viewer | 系统、服务与日志的只读查看 |

- 修改账号角色或停用账号会立即撤销该账号的登录会话
- 会话令牌为 32 字节随机值，落库前做 SHA-256 哈希，数据库泄露不会直接暴露可用会话
- 登录接口按 `(客户端 IP, 用户名)` 做失败限流（默认 60s / 5 次），成功清零，超限时返回 `429 / TOO_MANY_ATTEMPTS` 与 `Retry-After`
- `ESB_ADMIN_TOKEN` 共享令牌机制保留，自动化调用不受角色与登录限流限制

## 鉴权、凭据与密钥轮换

服务配置可声明总线访问下游系统时使用的凭据，支持 Bearer、Basic、API Key 与自定义请求头四种方式。凭据以 AES-GCM 密文存入配置库，管理接口只回显掩码占位符，编辑时留空表示保持原值不变。

**零停机密钥轮换**（`ESB_CREDENTIAL_KEYS`）：

1. 生成新密钥，将其置于 `ESB_CREDENTIAL_KEYS` 首位，旧密钥保留在列表中（可继续用 `ESB_CREDENTIAL_KEY` 兼容 v1 密文），重启三个进程
2. 备份 `esb_config.db` 后，将存量 `v1` 或旧 `kid` 密文重封为 `v2:<新kid>:<base64>` 格式
3. 确认无旧密文后从 `ESB_CREDENTIAL_KEYS` 移除旧密钥，重启完成轮换

服务还可声明允许透传至下游的请求头白名单。白名单只能收窄部署级允许范围，无法绕过全局限制；`X-ESB-*` 与逐跳头部始终拒绝转发。

## 校验、错误码与弹性策略

- 必填头：`X-ESB-System-Name`、`X-ESB-Service-Id`、`X-ESB-Request-Id`
- 请求头只接受完整写法，`Service-Id`、`X-Service-Id`、`X-Request-Id`、`Request-Id` 等旧写法或简写形式一律拒绝并提示正确名称
- 校验规则：`X-ESB-System-Name` 必须是系统标识，且与服务编号配对后归属路径上的同一系统
- 错误响应：`{"code":"ESB_40301","message":"...","request_id":"..."}`

| 场景 | HTTP | 错误码 |
|---|---|---|
| 缺少必填头或使用了简写头 | 400 | `ESB_40001` |
| 系统标识与服务编号不匹配 | 403 | `ESB_40301` |
| 服务未配置或停用 | 404 | `ESB_40401` |
| 请求标识重复 | 409 | `ESB_40901` |
| 触发限流 | 429 | `ESB_42901`（附 `Retry-After`） |
| 下游熔断打开 | 503 | `ESB_50301` |
| 目标不可达/超时 | 502 | `ESB_50201` |
| 目标返回非 2xx | 透传 B 的状态码与响应体 | — |

**系统不自动重试**；失败仅记录，由运维在界面手动触发重试。报文转换通过服务的 `transform_rule_json` 配置，未配置时直通。

**入站弹性（P0）**：限流与熔断默认关闭（阈值设为 0 时完全旁路）；启用后拒绝均写 `REJECTED` 审计并计入 `esb_reject_total{code}`。熔断仅统计上游 5xx、超时与网络错误，业务 4xx 不计入；运维手动重试绕过限流与熔断。

**跨实例防重放（P0）**：先查本地 TTL 缓存，未命中时带 200ms 超时回查 MySQL（仅认 `esb_status='OK'` 的记录）；MySQL 不可达或超时则 fail-open 降级为本地缓存，不阻断转发。

## 可观测性与安全策略

**健康检查**（三进程均提供）：
- `/healthz/live`：进程存活，无 IO 依赖，恒定 200
- `/healthz/ready`：流量准入。proxy 检查 SQLite 与审计队列丢弃计数（MySQL 不可达仍判 ready，附 `degraded=true`）；admin 要求 SQLite 可用、MySQL 降级标注；web 检查静态资源存在
- `/healthz`：向后兼容别名，保持既有行为（admin 无 MySQL 时返回 503）

**指标与链路**：`GET /metrics` 输出 Prometheus 文本格式（`esb_forward_total`、`esb_forward_duration_seconds`、`esb_reject_total`、`esb_audit_error_total`、`esb_retry_total`）。启用 OTel 后自动提取/注入 W3C `traceparent`，错误与拒绝日志携带 `trace_id`，与 OTLP span 双向可查；`X-ESB-Request-Id` 作为业务侧 correlation ID 贯通请求、响应与审计。

**启动期安全策略**（`ESB_SECURITY_POLICY`，默认 `warn`）：检测弱管理员口令、弱共享令牌、示例/低熵凭据密钥、开放模式与 `ESB_STRICT_SSRF=false`。`warn` 逐条输出告警日志；`fail` 在监听端口前拒绝启动；`off` 完全关闭。

## 主要端点

| 进程 | 路径 | 说明 |
|---|---|---|
| proxy | `ANY /Esb/Service/{system_code}` | 同步转发统一入口 |
| proxy | `POST /internal/retry` | 供 admin 调用的内部重试端点（`X-Internal-Token`） |
| proxy | `GET /healthz/live`、`/healthz/ready`、`/healthz`、`/metrics` | 存活/就绪/兼容健康检查与 Prometheus 指标 |
| admin | `POST /api/auth/login`、`POST /api/auth/logout` | 登录签发会话、登出撤销会话 |
| admin | `GET /api/auth/session`、`GET /api/auth/roles` | 当前账号与权限、内置角色列表 |
| admin | `GET/POST /api/accounts`、`PUT/DELETE /api/accounts/{id}` | 账号管理（需 `accounts:*` 权限） |
| admin | `GET/POST /api/systems`、`PUT/DELETE /api/systems/{id}` | 系统台账 |
| admin | `GET/POST /api/services`、`PUT/DELETE /api/services/{id}` | 服务配置 |
| admin | `GET /api/logs`、`GET /api/logs/{id}` | 调用日志分页与详情 |
| admin | `POST /api/logs/{id}/retry` | 手动重试 |
| admin | `GET /healthz/live`、`/healthz/ready`、`/healthz` | 存活/就绪/兼容健康检查 |
| web | `ANY /api/*` | 同源反向代理至 `ESB_ADMIN_UPSTREAM`；管理后端不可达时返回 502 `{"code":"ESB_50202","message":"admin upstream unavailable"}` |
| web | `GET /healthz/live`、`/healthz/ready` | 静态站存活与就绪 |
| web | `GET /*` | Vue 静态资源与 SPA 回退（`index.html`） |
| forwardmq | `POST /v1/messages` 等 | v1 可选异步队列基线接口 |

## 测试与文档

```powershell
go test ./...
go test -race ./...
go vet ./...
```

文档按 `requirements/`、`development/`、`tests/` 分类，后续新需求与测试一律新建带版本号的文件，不覆盖旧文档；详见 [docs/README.md](docs/README.md)。

- `docs/requirements/requirements-v2.0.md` — 完整需求文档（v2.0）
- `docs/development/agent-a-dev-v2.0.md`、`agent-b-dev-v2.0.md`、`agent-c-dev-v2.0.md` — v2 三 Agent 开发文档
- `docs/development/l1-roadmap-v1.0.md` — L1 生产级改造路线图
- `docs/development/l1-agent-a-dev-v1.0.md`、`l1-agent-b-dev-v1.0.md` — P0 双人任务书
- `docs/development/l1-p1-hardening-v1.0.md` — P1 加固方案（可观测性与安全）
- `docs/tests/e2e-p0-full-flow-v1.0.md` — P0 真库全流程端到端测试报告
- `docs/tests/e2e-p1-full-regression-v1.0.md` — P1 真库全流程回归测试报告
- `docs/tests/unit-p1-*.md` — P1 七个小项的单元测试文档
- `docs/tests/v2-self-check-v2.1.md` — v2 自检、500 并发压测基线与已知缺口

## 许可证

本项目基于 [Apache License 2.0](LICENSE) 开源，详见仓库根目录的 `LICENSE` 文件。

English version: [README_EN.md](README_EN.md)
