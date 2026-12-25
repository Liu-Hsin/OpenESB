# OpenESB ForwardMQ

配置驱动的**同步服务转发总线**：A 系统调用统一入口，携带系统名与服务编号，OpenESB 校验归属、按配置查得 B 系统接口地址，同步转发并将 B 的响应原路回传 A；全过程请求/响应头、请求参数与报文落库审计，失败仅由运维手动重试。

> v1.0 的异步 WAL 消息队列基线仍保留在 `internal/gateway`、`internal/queue`、`internal/dispatcher`、`internal/forwarder`、`internal/retry` 中，作为可选异步模式与留痕，不参与同步主链路。

## 架构速览

| 层 | 目录 | 说明 |
|---|---|---|
| 共享契约 | `pkg/esb` | `System` / `Service` / `CallLog` 与 `ConfigRepo` / `AuditRepo` |
| 同步转发引擎 | `internal/syncproxy` | 头校验、归属校验、查表、可选转换、同步转发、全量审计、手动重试 |
| 配置库（SQLite） | `internal/configstore` | 系统与服务台账，配置热生效 |
| 审计库（MySQL） | `internal/auditstore` | 调用日志，头与参数以 JSON 列存储 |
| 管理 API | `internal/admin` | 系统/服务 CRUD、日志查询与详情、手动重试、Vue 静态托管 |
| Vue 管理界面 | `web/` | Vue 3 + Vite，`web/dist` 构建产物已随仓库提供，由 Go 托管 |
| 装配入口 | `cmd/forwardmq` | 单进程挂载 v2 同步链路、管理 API 与 v1 基线 |

## 构建

```powershell
go mod tidy
go build ./cmd/forwardmq
```

前端产物 `web/dist/` 不纳入版本库，运行前需先构建（Go 服务通过 `ESB_WEB_DIR` 默认托管 `./web/dist`）：

```powershell
cd web
npm ci
npm run build
cd ..
```

## 运行

**前置条件**：MySQL 审计库可用（启动会自动建表 `esb_call_log`），`ESB_MYSQL_DSN` 为必填项；管理界面需已执行上述前端构建。

```powershell
$env:ESB_MYSQL_DSN = "user:password@tcp(127.0.0.1:3306)/esb_audit?parseTime=true&charset=utf8mb4"
$env:ESB_ADMIN_TOKEN = "change-me-admin-token"   # 可选，设置后管理 API 需鉴权
.\forwardmq.exe
```

启动后同一端口提供：
- 管理界面：`http://localhost:8080/`
- 转发入口：`http://localhost:8080/Esb/Service/{system_code}`
- 管理 API：`http://localhost:8080/api/...`

### 环境变量

| 变量 | 默认值 | 说明 |
|---|---|---|
| `ESB_MYSQL_DSN` | **必填** | MySQL 审计库 DSN |
| `ESB_LISTEN_ADDR` | `:8080` | 监听地址（兼容 `FMQ_API_ADDR`） |
| `ESB_SQLITE_PATH` | `./data/esb_config.db` | SQLite 配置库路径 |
| `ESB_WEB_DIR` | `./web/dist` | Vue 构建产物目录 |
| `ESB_ADMIN_TOKEN` | 空 | 非空时管理 API 要求 `X-Admin-Token` 或 Bearer Token |
| `ESB_REQUEST_TIMEOUT_MS` | `10000` | 同步转发默认超时（上限 300000） |
| `ESB_MAX_BODY_BYTES` | `1048576` | 审计报文记录上限 |
| `ESB_STRICT_SSRF` | `true` | 是否启用严格 SSRF 防护；开启时私网默认拒绝，可在服务配置中勾选「允许此服务访问私有网段」单独放行 RFC1918 / IPv6 ULA，localhost、链路本地与元数据地址始终拒绝 |

亦支持 `-config config.yaml` 加载旧版 YAML 配置，环境变量优先级更高。完整配置见 `docs/requirements.md` 第 11 节。

## 快速上手

1. 打开管理界面 → **系统管理**：新增系统，填系统简称 `A` 与系统名称 `A-SYSTEM`，界面自动生成入口 `/Esb/Service/A`
2. **服务配置**：为该系统新增服务，填服务编号 `SVC_ORDER_CREATE` 与 B 系统接口地址 `https://b.example.com/api/order`。若 B 系统在内网（RFC1918 / IPv6 ULA 私有网段），需勾选「允许此服务访问私有网段」；`localhost`、链路本地与元数据地址无论是否勾选都会被严格 SSRF 拒绝
3. A 系统带上三个请求头调用入口：

```bash
curl -X POST "http://localhost:8080/Esb/Service/A?biz=1" \
  -H "X-ESB-System-Name: A-SYSTEM" \
  -H "X-ESB-Request-Id: req-20261225-0001" \
  -H "Service-Id: SVC_ORDER_CREATE" \
  -H "Content-Type: application/json" \
  -d '{"order_id":"10001"}'
```

B 系统的状态码、响应头与响应体将原样返回给 A 系统；同时 `X-ESB-Request-Id` 会写入响应头。

4. **调用日志**：按系统、服务编号、状态或 `request_id` 查询，点击行查看请求头/参数/报文与响应头/报文（头与参数以 JSON 展示）；失败记录可点击「手动重试」，系统会按原始请求重放并生成新的 `request_id`，以 `retry_of_request_id` 关联原记录。

### 校验与错误码

- 必填头：`X-ESB-System-Name`、`Service-Id`（兼容 `X-ESB-Service-Id`）、`X-ESB-Request-Id`
- 校验规则：系统名与服务编号必须在台账中配对，且归属路径上的系统简称
- 错误响应：`{"code":"ESB_40301","message":"...","request_id":"..."}`

| 场景 | HTTP | 错误码 |
|---|---|---|
| 缺少必填头 | 400 | `ESB_40001` |
| 系统名与服务编号不匹配 | 403 | `ESB_40301` |
| 服务未配置或停用 | 404 | `ESB_40401` |
| 请求标识重复 | 409 | `ESB_40901` |
| 目标不可达/超时 | 502 | `ESB_50201` |
| 目标返回非 2xx | 透传 B 的状态码与响应体 | — |

**系统不自动重试**；失败仅记录，由运维在界面手动触发重试。报文转换通过服务的 `transform_rule_json` 配置，未配置时直通。

## 主要端点

| 路径 | 说明 |
|---|---|
| `ANY /Esb/Service/{system_code}` | 同步转发统一入口 |
| `GET/POST /api/systems`、`PUT/DELETE /api/systems/{id}` | 系统台账 |
| `GET/POST /api/services`、`PUT/DELETE /api/services/{id}` | 服务配置 |
| `GET /api/logs`、`GET /api/logs/{id}` | 调用日志分页与详情 |
| `POST /api/logs/{id}/retry` | 手动重试 |
| `GET /healthz`、`/readyz`、`/metrics` | 健康检查与指标 |
| `POST /v1/messages` 等 | v1 可选异步队列基线接口 |

## 测试

```powershell
go test ./...
go vet ./...
go test -race ./...
```

## 文档

- `docs/requirements.md` — 完整需求文档（v2.0）
- `docs/agent-a-dev.md` — Agent A 同步转发引擎开发文档
- `docs/agent-b-dev.md` — Agent B 双库与管理 API 开发文档
- `docs/agent-c-dev.md` — Agent C Vue 管理界面开发文档
