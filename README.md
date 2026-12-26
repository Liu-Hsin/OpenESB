# OpenESB ForwardMQ

[中文](README.md) | [English](README_EN.md)

配置驱动的**同步服务转发总线**：A 系统调用统一入口，携带系统名与服务编号，OpenESB 校验归属、按配置查得 B 系统接口地址，同步转发并将 B 的响应原路回传 A；全过程请求/响应头、请求参数与报文落库审计，失败仅由运维手动重试。

> v2.1 起按故障域拆分为 **三个独立进程**（转发 / 管理 / 前端），任一组件故障不再拖垮其余进程。v1.0 的异步 WAL 消息队列基线保留在 `cmd/forwardmq` 与 `internal/gateway`、`internal/queue`、`internal/dispatcher`、`internal/forwarder`、`internal/retry` 中，不参与同步主链路。

## 架构速览

| 进程 | 入口 | 端口默认 | 依赖 | 职责 |
|---|---|---|---|---|
| `esb-proxy` | `cmd/esb-proxy` | `:8080` | SQLite 配置库（必需）；MySQL 审计库（可选，异步） | `/Esb/Service/{code}` 同步转发、归属校验、可选转换、内部重试执行 |
| `esb-admin` | `cmd/esb-admin` | `:8081` | SQLite + MySQL（懒连接） | 系统/服务/日志管理 API；手动重试经内部 HTTP 调 `esb-proxy` |
| `esb-web` | `cmd/esb-web` | `:8082` | `web/dist` 静态产物 | Vue 3 管理界面托管与 SPA 回退；同源反代 `/api/` 到 `esb-admin` |

**故障隔离**：MySQL 不可达时 `esb-proxy` 照常启动与转发，审计进有界队列异步重试并告警；`esb-admin` 不可用时转发不受影响，管理界面仍可打开但 `/api/` 返回 502；`esb-web` 构建或启动失败不影响后端。三进程共享同一份 SQLite 配置库（WAL 模式），配置热生效。

**同源访问**：浏览器只访问 `esb-web`（`:8082`），页面使用相对路径 `/api/...`，由 `esb-web` 反向代理到 `esb-admin`（默认 `http://127.0.0.1:8081`，可用 `ESB_ADMIN_UPSTREAM` 覆盖或设为 `off` 关闭）。因此默认部署**无需 CORS，也无需设置 `VITE_API_BASE`**。

| 共享层 | 目录 | 说明 |
|---|---|---|
| 共享契约 | `pkg/esb` | `System` / `Service` / `CallLog` 与 `ConfigRepo` / `AuditRepo` |
| 同步转发引擎 | `internal/syncproxy` | 校验链、转发、转换、审计、重试与内部重试端点 |
| 配置库 | `internal/configstore` | SQLite 系统与服务台账 |
| 审计库 | `internal/auditstore` | `AsyncStore` 有界队列 + 后台批量写 MySQL；本地防重放去重 |

## 构建

```powershell
go mod tidy
go build -o esb-proxy.exe ./cmd/esb-proxy
go build -o esb-admin.exe ./cmd/esb-admin
go build -o esb-web.exe ./cmd/esb-web
go build -o forwardmq.exe ./cmd/forwardmq   # 可选：v1 异步基线
```

前端产物 `web/dist/` 不纳入版本库，运行前需先构建。默认留空 `VITE_API_BASE`，由 `esb-web` 同源反代 `/api/`；仅当把静态产物放到其他域名/网关且不经过 `esb-web` 时，才在构建期指定 `VITE_API_BASE`：

```powershell
cd web
npm ci
$env:VITE_API_BASE = ""   # 同源反代默认留空；外置静态托管时填 esb-admin 地址
npm run build
cd ..
```

## 运行

分别启动三个进程（顺序任意，无启动强依赖）：

```powershell
# 1) 转发引擎：MySQL 未启动时依然可转发
$env:ESB_SQLITE_PATH = "./data/esb_config.db"
$env:ESB_MYSQL_DSN = "user:password@tcp(127.0.0.1:3306)/esb_audit?parseTime=true&charset=utf8mb4"
$env:ESB_INTERNAL_TOKEN = "change-me-internal-token"
.\esb-proxy.exe

# 2) 管理后端
$env:ESB_ADMIN_ADDR = ":8081"
$env:ESB_SQLITE_PATH = "./data/esb_config.db"
$env:ESB_MYSQL_DSN = "user:password@tcp(127.0.0.1:3306)/esb_audit?parseTime=true&charset=utf8mb4"
$env:ESB_PROXY_URL = "http://127.0.0.1:8080"
$env:ESB_INTERNAL_TOKEN = "change-me-internal-token"
$env:ESB_ADMIN_TOKEN = "change-me-admin-token"   # 可选，自动化调用用
$env:ESB_ADMIN_USERNAME = "admin"                # 首次启动时创建初始管理员
$env:ESB_ADMIN_PASSWORD = "change-me-strong-password"
$env:ESB_CREDENTIAL_KEY = "<base64 32 字节>"     # 下游鉴权凭据的加密主密钥
.\esb-admin.exe

# 3) 前端静态站（同源反代 /api 到 esb-admin）
$env:ESB_WEB_ADDR = ":8082"
$env:ESB_WEB_DIR = "./web/dist"
$env:ESB_ADMIN_UPSTREAM = "http://127.0.0.1:8081"   # 默认值，设为 off 可关闭反代
.\esb-web.exe
```

启动后：
- 管理界面：`http://localhost:8082/`（页面内 `/api/*` 由 `esb-web` 反代至 `esb-admin`，浏览器只与 8082 同源）
- 转发入口：`http://localhost:8080/Esb/Service/{system_code}`
- 管理 API 直连：`http://localhost:8081/api/...`（或经 `http://localhost:8082/api/...`）

### 一键部署脚本（Windows / PowerShell）

`scripts/deploy.ps1` 统一负责三进程的构建、启动、停止与状态查询；密钥只从环境变量读取，不写入脚本：

```powershell
$env:ESB_INTERNAL_TOKEN = "change-me-internal-token"
$env:ESB_ADMIN_USERNAME = "admin"
$env:ESB_ADMIN_PASSWORD = "change-me-strong-password"
$env:ESB_CREDENTIAL_KEY = "<base64 32 字节>"
$env:ESB_MYSQL_DSN = "user:password@tcp(127.0.0.1:3306)/esb_audit?parseTime=true&charset=utf8mb4"
.\scripts\deploy.ps1            # 缺失二进制或 web/dist 时自动构建并启动

.\scripts\deploy.ps1 -Build     # 强制重建后启动
.\scripts\deploy.ps1 -Status    # 查看三进程状态
.\scripts\deploy.ps1 -Stop      # 仅停止本脚本启动的实例
```

二进制输出到 `bin/`，日志到 `logs/`，PID 与进程启动时间签名写入 `run/*.pid`；`-Stop` 只结束签名匹配的实例，不会按进程名批量杀进程。启动后轮询三进程健康端点（默认 30 秒），任一失败自动回滚本次启动的进程并打印 stderr 尾部。未配置 `ESB_MYSQL_DSN` 时，`esb-admin` 的 `/healthz` 会返回 503（`mysql: false`），脚本将其识别为降级存活并提示，不影响启动。

### 环境变量

**esb-proxy**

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
| `ESB_CIRCUIT_WINDOW_SEC` | `10` | 熔断统计窗口（秒） |
| `ESB_CIRCUIT_MIN_SAMPLES` | `10` | 熔断触发的最小样本数 |
| `ESB_CIRCUIT_COOLDOWN_SEC` | `30` | 熔断冷却时间（秒） |
| `ESB_CIRCUIT_PROBES` | `3` | 熔断半开状态的探测请求数 |

**esb-admin**

| 变量 | 默认值 | 说明 |
|---|---|---|
| `ESB_ADMIN_ADDR` | `:8081` | 管理 API 监听地址 |
| `ESB_SQLITE_PATH` | `./data/esb_config.db` | 与 proxy 共享的配置库 |
| `ESB_MYSQL_DSN` | 空 | MySQL 审计读库（懒连接，故障不阻断启动） |
| `ESB_PROXY_URL` | `http://127.0.0.1:8080` | proxy 地址，用于手动重试 |
| `ESB_INTERNAL_TOKEN` | 空 | 需与 proxy 一致 |
| `ESB_ADMIN_TOKEN` | 空 | 非空时管理 API 额外接受 `X-Admin-Token` 或 Bearer Token，校验通过即拥有全部权限 |
| `ESB_ADMIN_USERNAME` | 空 | 配置库中尚无账号时，用它与 `ESB_ADMIN_PASSWORD` 创建初始管理员 |
| `ESB_ADMIN_PASSWORD` | 空 | 初始管理员密码，仅在创建账号时读取一次 |
| `ESB_ADMIN_DISPLAY_NAME` | `Administrator` | 初始管理员的显示名称 |
| `ESB_CREDENTIAL_KEY` | 空 | 下游鉴权凭据的加密主密钥，Base64 编码的 32 字节；未配置时禁止保存含凭据的服务 |
| `ESB_STRICT_SSRF` | `true` | 服务配置校验用 SSRF 策略 |

**esb-web**

| 变量 | 默认值 | 说明 |
|---|---|---|
| `ESB_WEB_ADDR` | `:8082` | 静态站监听地址 |
| `ESB_WEB_DIR` | `./web/dist` | Vue 构建产物目录 |
| `ESB_ADMIN_UPSTREAM` | `http://127.0.0.1:8081` | `/api/` 反向代理目标（仅 http/https 根地址，不含路径/凭据/查询串）；设为 `off` 关闭反代，仅托管静态资源 |

## 快速上手

1. 首次启动前设置 `ESB_ADMIN_USERNAME` 与 `ESB_ADMIN_PASSWORD`，`esb-admin` 会在空库中创建初始管理员；如需下游鉴权，另设 `ESB_CREDENTIAL_KEY`（Base64 编码的 32 字节）
2. 打开管理界面 → **登录**：使用上一步创建的账号登录
3. **系统管理**：新增系统，填系统 `A`（即统一入口标识）与可选的系统描述，界面自动生成入口 `/Esb/Service/A`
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

B 系统的状态码、响应头与响应体将原样返回给 A 系统；同时 `X-ESB-Request-Id` 会写入响应头。

6. **调用日志**：按系统、服务编号、状态或 `request_id` 查询，点击查看请求头/参数/报文与响应头/报文（头与参数以 JSON 展示）；失败记录可点击「手动重试」，`esb-admin` 通过内部 HTTP 调用 `esb-proxy` 重放原始请求，生成新的 `request_id` 并以 `retry_of_request_id` 关联原记录。

### 账号与权限

管理台账号采用预置角色模型，权限点由后端统一维护并在服务端逐项校验：

| 角色 | 权限 |
|---|---|
| 管理员 admin | 全部权限，含账号管理 |
| 运维 operator | 系统与服务配置、日志查看与重试 |
| 只读 viewer | 系统、服务与日志的只读查看 |

修改账号角色或停用账号会立即撤销该账号的登录会话。`ESB_ADMIN_TOKEN` 共享令牌机制保留，自动化调用不受角色限制。

### 下游鉴权与透传请求头

服务配置可声明总线访问下游系统时使用的凭据，支持 Bearer、Basic、API Key 与自定义请求头四种方式。凭据以 AES-GCM 密文存入配置库，主密钥来自 `ESB_CREDENTIAL_KEY`，管理接口只回显掩码占位符，编辑时留空表示保持原值不变。

服务还可声明允许透传至下游的请求头白名单。白名单只能收窄部署级允许范围，无法绕过全局限制；`X-ESB-*` 与逐跳头部始终拒绝转发。

### 校验与错误码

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

**入站弹性**：限流与熔断默认关闭（阈值设为 0 时完全旁路）；启用后拒绝均写 `REJECTED` 审计并计入 `esb_reject_total{code}`。熔断仅统计上游 5xx、超时与网络错误，业务 4xx 不计入；运维手动重试绕过限流与熔断。

**跨实例防重放**：先查本地 TTL 缓存，未命中时带 200ms 超时回查 MySQL（仅认 `esb_status='OK'` 的记录）；MySQL 不可达或超时则 fail-open 降级为本地缓存，不阻断转发。

## 主要端点

| 进程 | 路径 | 说明 |
|---|---|---|
| proxy | `ANY /Esb/Service/{system_code}` | 同步转发统一入口 |
| proxy | `POST /internal/retry` | 供 admin 调用的内部重试端点（`X-Internal-Token`） |
| proxy | `GET /healthz`、`/metrics` | 健康检查与 Prometheus 指标 |
| admin | `POST /api/auth/login`、`POST /api/auth/logout` | 登录签发会话、登出撤销会话 |
| admin | `GET /api/auth/session`、`GET /api/auth/roles` | 当前账号与权限、内置角色列表 |
| admin | `GET/POST /api/accounts`、`PUT/DELETE /api/accounts/{id}` | 账号管理（需 `accounts:*` 权限） |
| admin | `GET/POST /api/systems`、`PUT/DELETE /api/systems/{id}` | 系统台账 |
| admin | `GET/POST /api/services`、`PUT/DELETE /api/services/{id}` | 服务配置 |
| admin | `GET /api/logs`、`GET /api/logs/{id}` | 调用日志分页与详情 |
| admin | `POST /api/logs/{id}/retry` | 手动重试 |
| admin | `GET /healthz` | 管理面健康状态 |
| web | `ANY /api/*` | 同源反向代理至 `ESB_ADMIN_UPSTREAM`；管理后端不可达时返回 502 `{"code":"ESB_50202","message":"admin upstream unavailable"}` |
| web | `GET /*` | Vue 静态资源与 SPA 回退（`index.html`） |
| forwardmq | `POST /v1/messages` 等 | v1 可选异步队列基线接口 |

## 测试

```powershell
go test ./...
go vet ./...
go test -race ./...
```

## 文档

文档按 `requirements/`、`development/`、`tests/` 分类，后续新需求与测试一律新建带版本号的文件，不覆盖旧文档；详见 [docs/README.md](docs/README.md)。

- `docs/requirements/requirements-v2.0.md` — 完整需求文档（v2.0）
- `docs/development/agent-a-dev-v2.0.md` — Agent A 同步转发引擎开发文档
- `docs/development/agent-b-dev-v2.0.md` — Agent B 双库与管理 API 开发文档
- `docs/development/agent-c-dev-v2.0.md` — Agent C Vue 管理界面开发文档
- `docs/development/l1-roadmap-v1.0.md` — L1 生产级改造路线图与双人任务书索引
- `docs/tests/e2e-p0-full-flow-v1.0.md` — L1 P0 真库全流程端到端测试报告
- `docs/tests/v2-self-check-v2.1.md` — v2 自检、500 并发压测基线与已知缺口

## 许可证

本项目基于 [Apache License 2.0](LICENSE) 开源，详见仓库根目录的 `LICENSE` 文件。

English version: [README_EN.md](README_EN.md)
