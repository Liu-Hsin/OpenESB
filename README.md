# OpenESB — 配置驱动的同步服务转发总线

[中文](README.md) | [English](README_EN.md)

OpenESB 是一套用 **Go + Vue 3** 实现的轻量级企业服务总线：A 系统调用统一入口 `/Esb/Service/{system_code}`，携带系统名、服务编号与请求标识；OpenESB 校验归属、查 SQLite 配置台账、同步调用 B 系统并原样回传响应；在配置 `ESB_MYSQL_DSN` 的前提下，请求/响应头、参数与报文经脱敏后全量异步落 MySQL 审计。系统**不自动重试**，失败仅记录，由运维在管理台手动重试。

> **项目文档**：想完整了解项目结构、工作原理、代码实现、部署、服务管理与运维实施，请阅读 [项目介绍与技术白皮书](docs/overview/project-overview-v1.0.md)；当前完整需求基线见 [需求文档 v3.1](docs/requirements/requirements-v3.1.md)。

> **当前状态**：最新发布 `v0.5.0`（遵循 SemVer 0.x：核心契约仍在演进，跨版本升级请阅读「升级与迁移说明」与 [CHANGELOG.md](CHANGELOG.md)）；`master` 已合流 L1 全部里程碑、代码审计 v1.0 全量修复（H/M/L/S）、残留安全加固两批（PR #32/#33：透传白名单交集、审计三级截断、重试脱敏解耦、登录限长、最后管理员事务化、query 签名一致性、SSRF 基线恒定化、路由目标管理员专属）、运维加固批次（PR #34：调用日志/幂等 claim/管理审计三类保留期、`esb_call_log` 自动迁移 InnoDB+utf8mb4）与验收收尾批次（PR #38：保留期裸跑 `RunOnce` 补齐 claim 清理；PR #39：审计 MySQL 连接池启动预热 + 空闲连接 60s 新鲜度淘汰 + 管理台读路径对陈旧连接单次自愈重试，消除"空闲后首查 500"问题），并通过真库保留期演练、管理审计与四页管理台浏览器 E2E、真库与三进程冒烟回归。发布物由 tag 触发的 CI 自动产出（linux amd64/arm64、darwin arm64、windows amd64）。
> v1.0 的异步 WAL 消息队列基线保留在 `cmd/forwardmq` 与 `internal/gateway`、`internal/queue`、`internal/dispatcher`、`internal/forwarder`、`internal/retry` 中，不参与同步主链路。

## 目录

- [核心能力](#核心能力)
- [架构与故障隔离](#架构与故障隔离)
- [构建与运行](#构建与运行)
- [一键部署脚本](#一键部署脚本windows--powershell)
- [容器与 Linux 部署](#容器与-linux-部署)
- [环境变量](#环境变量)
- [快速上手](#快速上手)
- [管理台与权限](#管理台与权限)
- [鉴权、凭据与密钥轮换](#鉴权凭据与密钥轮换)
- [校验、错误码与弹性策略](#校验错误码与弹性策略)
- [可观测性与安全策略](#可观测性与安全策略)
- [主要端点](#主要端点)
- [升级与迁移说明](#升级与迁移说明)
- [测试与文档](#测试与文档)
- [许可证](#许可证)

## 核心能力

| 能力 | 说明 |
|---|---|
| **统一入口与归属校验** | `ANY /Esb/Service/{system_code}`，必填 `X-ESB-System-Name`、`X-ESB-Service-Id`、`X-ESB-Request-Id`，严格校验系统与服务配对关系 |
| **同步转发** | 支持 5 种 HTTP 方法，B 的状态码、响应头与响应体原样回传；可选 JSON 报文转换 |
| **全量异步审计** | 需配置 `ESB_MYSQL_DSN`：请求/响应头、Query 参数与报文体转 JSON，敏感字段与参数值掩码为 `***` 后经有界队列批量落 MySQL；批量写入失败时降级为逐条插入隔离坏行；MySQL 配置后不可达不阻断转发。未配置 DSN 默认拒绝启动，仅 `ESB_ALLOW_NO_AUDIT=true` 可显式降级 |
| **入站弹性（P0）** | 全局 + 租户双令牌桶限流（429 / `ESB_42901` + `Retry-After`）；按 `system_code + "/" + service_id` 隔离的熔断器（503 / `ESB_50301`），窗口为固定时间桶、半开须全部探测成功才闭合；拒绝均写审计并计指标；默认关闭；运维手动重试同样受限流、熔断与最多 5 次尝试约束 |
| **跨实例原子去重（P0/三批）** | 转发前在 MySQL `esb_request_claim` 以 `(system_code, request_id)` 联合主键原子占位（409 / `ESB_40901`），失败释放占位；`system_code` 列宽 128 与系统码上限对齐（旧表自动扩宽），后台每分钟清理超过 15 分钟的 `CLAIMED` 残留；DB 不可达 fail-open 并计入 `esb_dedup_fallback_total` 与 ready 的 `dedup_fallbacks` |
| **可观测性（P1）** | `/healthz/live` 与 `/healthz/ready` 分离、官方 OpenTelemetry + OTLP HTTP trace、Prometheus `/metrics`（默认仅回环或 `ESB_METRICS_TOKEN`）、`trace_id` 贯通日志与链路；OTLP 导出失败、丢弃 span、审计禁用与去重降级均可在指标与健康检查中观测 |
| **安全治理（P1/二批/审计 v1）** | 可选数据面 HMAC-SHA256 入站认证（401 / `ESB_40101`，签名绑定方法、路径、排序 Query 与报文；配置密钥默认要求校验）、三进程可选 TLS 1.2+、管理端默认仅监听回环、RBAC 三角色与 `viewer` 白名单裁剪、登录失败限流（按 `(IP, 用户名)` + 全局用户名/IP 二级上限）、敏感头/JSON 字段/Query 参数脱敏、调用方凭据头默认不透传、会话令牌 SHA-256 哈希落库、AES-GCM 凭据密钥环（v2 以 `kid` 作 AAD）、运行时口令强度校验、最后管理员与自身账号保护、管理操作写入 `sys_admin_audit`、管理端与前端安全响应头、严格 SSRF（`pkg/netguard` 共享策略） |
| **运维友好** | Vue 3 管理台、同源 `/api` 反向代理（无需 CORS）、受控手动重试（拒绝重试含脱敏字段的记录）、审计连接池启动预热与空闲连接新鲜度淘汰（管理台读路径对陈旧连接单次自愈重试）、三类审计数据保留期治理、Windows 一键部署脚本 |

## 架构与故障隔离

| 进程 | 入口 | 端口默认 | 依赖 | 职责 |
|---|---|---|---|---|
| `esb-proxy` | `cmd/esb-proxy` | `:8080` | SQLite 配置库（必需）；MySQL 审计库（默认必填，异步） | `/Esb/Service/{code}` 同步转发、校验链、入站 HMAC 认证（绑定方法/路径/Query）、限流熔断、原子去重占位与残留清理、OTel trace、内部重试执行 |
| `esb-admin` | `cmd/esb-admin` | `127.0.0.1:8081` | SQLite + MySQL（懒连接） | 系统/服务/日志/账号管理 API、RBAC、安全策略与响应头、登录限流与过期会话清理、管理操作审计（`sys_admin_audit`）、手动重试经内部 HTTP 调 proxy |
| `esb-web` | `cmd/esb-web` | `:8082` | `web/dist` 静态产物 | Vue 3 管理界面托管与 SPA 回退；同源反代 `/api/` 到 admin |

| 共享层 | 目录 | 说明 |
|---|---|---|
| 共享契约 | `pkg/esb`、`pkg/secretbox`、`pkg/password`、`pkg/netguard` | 数据模型与仓库接口、AES-GCM 密钥环、PBKDF2 口令哈希、管理面与数据面共用的 SSRF 主机/IP 策略 |
| 同步转发引擎 | `internal/syncproxy` | 校验链、转发、转换、审计、重试、限流、熔断、健康检查、OTel trace |
| 配置库 / 审计库 | `internal/configstore`、`internal/auditstore` | SQLite 台账与账号会话；`AsyncStore` 有界队列 + 批量写 MySQL + 共享幂等回查 |
| 管理面 | `internal/admin` | 管理 API、RBAC、登录限流、启动期安全策略 |

**故障隔离**：`ESB_MYSQL_DSN` 必须配置（未配置默认拒绝启动，见 A-03）；**配置后** MySQL 不可达时 `esb-proxy` 照常启动与转发，审计进有界队列异步重试，`/healthz/ready` 仍为 `ready` 并标注 `degraded=true`；`esb-admin` 不可用时转发不受影响，管理界面仍可打开但 `/api/` 返回 502；`esb-web` 故障不影响后端。三进程共享同一份 SQLite 配置库（WAL 模式），配置热生效。

**同源访问**：浏览器只访问 `esb-web`（`:8082`），页面使用相对路径 `/api/...`，由 `esb-web` 反向代理到 `esb-admin`（默认 `http://127.0.0.1:8081`，可用 `ESB_ADMIN_UPSTREAM` 覆盖或设为 `off` 关闭）。默认部署**无需 CORS，也无需设置 `VITE_API_BASE`**。

## 构建与运行

Go 1.26.12+ 与 Node.js 18+；SQLite 采用纯 Go 驱动 `modernc.org/sqlite`，无需 CGO。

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
# 1) 转发引擎：ESB_MYSQL_DSN 必填；配置后 MySQL 不可达时依然可转发
$env:ESB_SQLITE_PATH = "./data/esb_config.db"
$env:ESB_MYSQL_DSN = "user:password@tcp(127.0.0.1:3306)/esb_audit?parseTime=true&charset=utf8mb4"
$env:ESB_INTERNAL_TOKEN = "<32 字节以上强随机串>"
$env:ESB_STRICT_SSRF = "true"
.\bin\esb-proxy.exe

# 2) 管理后端（默认只监听 127.0.0.1:8081）
$env:ESB_ADMIN_ADDR = "127.0.0.1:8081"
$env:ESB_SQLITE_PATH = "./data/esb_config.db"
$env:ESB_MYSQL_DSN = "user:password@tcp(127.0.0.1:3306)/esb_audit?parseTime=true&charset=utf8mb4"
$env:ESB_PROXY_URL = "http://127.0.0.1:8080"
$env:ESB_INTERNAL_TOKEN = "<与 proxy 一致>"
$env:ESB_ADMIN_TOKEN = "<自动化调用用强令牌>"   # 可选，等同超管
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

二进制输出到 `bin/`，日志到 `logs/`，PID 与进程启动时间签名写入 `run/*.pid`；`-Stop` 只结束签名匹配的实例，不会按进程名批量杀进程。启动后轮询三进程健康端点（默认 30 秒），任一失败自动回滚本次启动的进程并打印 stderr 尾部。脚本自身为 `ESB_ADMIN_ADDR` 设默认 `127.0.0.1:8081`、为 `ESB_TRUSTED_PROXIES` 设默认 `127.0.0.1,::1`；`ESB_MYSQL_DSN` 为 `esb-proxy` 必填项，为空且 `ESB_ALLOW_NO_AUDIT` 不为 `true` 时脚本直接失败，不再继续启动；若配置后 MySQL 不可达，`esb-admin` 的 `/healthz` 返回 503（`mysql: false`），脚本将其识别为降级存活并提示，不影响启动。

## 容器与 Linux 部署

L2-P0 提供容器与 Linux 交付模板（模板中的口令/密钥均为占位符，部署前必须替换）：

- **Docker Compose**：`Dockerfile`（多阶段构建，非 root 运行）+ `docker-compose.yml`（MySQL 8.0 + 三进程，健康检查与命名卷）。复制 `.env.example` 为 `.env` 并填好必填变量后执行 `docker compose up -d --build`；`esb-admin` 不向宿主机发布 8081，仅由 `esb-web` 同源反代。
- **Linux / systemd**：`deployments/systemd/openesb-{proxy,admin,web}.service`、`deployments/linux/deploy.sh`（`start|stop|restart|status|check`，只按 systemd 单元管理，不按进程名杀进程）与 `deployments/linux/env.example`（三进程 `EnvironmentFile` 模板，权限须为 `600`）；详见 `deployments/linux/README.md`。
- **开箱监控**：`deployments/prometheus/alerts.yml`（15 条告警规则）、`deployments/grafana/dashboard.json`（10 面板看板）与 [SLO 文档](docs/operations/slo-v1.0.md)。
- **关键一致性**：`esb-admin` 加密下游凭据、`esb-proxy` 解密，两者必须共享相同的 `ESB_CREDENTIAL_KEY` / `ESB_CREDENTIAL_KEYS`；`ESB_MYSQL_DSN` 的库名须与 MySQL 授权库一致且含 `parseTime=true`。

## 环境变量

### esb-proxy

| 变量 | 默认值 | 说明 |
|---|---|---|
| `ESB_PROXY_ADDR` | `:8080` | 转发监听地址 |
| `ESB_SQLITE_PATH` | `./data/esb_config.db` | 配置库路径 |
| `ESB_MYSQL_DSN` | 空（**默认必填**） | 异步审计目标；为空时默认拒绝启动并报错 `MySQL audit DSN is required...`。配置后不可达时仅告警不阻断转发 |
| `ESB_ALLOW_NO_AUDIT` | `false` | 仅当设为 `true` 且 `ESB_MYSQL_DSN` 为空时允许以 noop 审计启动（打印 WARN，全量审计与 `request_id` 幂等保护关闭，`/healthz/ready` 报 `degraded: true`、`audit_disabled: true`，`/metrics` 输出 `esb_audit_disabled 1`） |
| `ESB_INTERNAL_TOKEN` | 空 | 内部重试端点 `X-Internal-Token` 共享密钥；**为空时 `/internal/retry` 不注册（404）且手动重试不可用**（直接构造 handler 时 fail-closed 返 `503 / ESB_50302`） |
| `ESB_METRICS_TOKEN` | 空 | `/metrics` 访问令牌；为空时仅回环来源可访问；设置后非回环调用方须携带 `X-Metrics-Token` 或 `Authorization: Bearer <token>`（常量时间比较），否则返回 403 `FORBIDDEN` |
| `ESB_STRICT_SSRF` | `true` | 严格 SSRF；私网默认拒绝，可按服务勾选「允许此服务访问私有网段」放行 RFC1918 / IPv6 ULA，localhost、链路本地与元数据地址始终拒绝 |
| `ESB_DATA_AUTH_SECRET` | 空 | 数据面入站 HMAC-SHA256 签名密钥（按系统派生），调用方需携带 `X-ESB-Timestamp`（±300s 窗口）与 `X-ESB-Signature: sha256=<hex>`；规范串按换行依次拼接 `method`、`request_id`、`system_code`、`service_id`、`timestamp`、请求路径、按参数名排序编码的 Query 串，最后接请求体 |
| `ESB_DATA_AUTH_REQUIRED` | 空（按密钥推导） | 未设置或为空时按是否配置 `ESB_DATA_AUTH_SECRET` 自动推导：已配置密钥即默认强制校验，避免密钥被静默忽略；显式 `true`/`false` 优先。强制校验而密钥为空时拒绝请求；校验失败返回 `401 / ESB_40101` 并写审计 |
| `ESB_AUDIT_MASK_FIELDS` | `password,token,secret,api_key,card_no,id_card,mobile,phone` | JSON 审计报文字段与 URL Query 参数名的脱敏列表（逗号分隔，大小写不敏感子串匹配，命中值掩码为 `***`）；主链路、重试请求与重试审计记录统一生效；敏感头掩码始终生效 |
| `ESB_AUDIT_RETENTION_DAYS` / `ESB_AUDIT_RETENTION_INTERVAL` | `0` / `24h` | `esb-admin` 侧 `esb_call_log` 保留期作业：保留天数 `>0` 才启用；间隔默认 24h（最短 5m）。详见 [审计保留期运维手册](docs/operations/audit-retention-v1.0.md) |
| `ESB_AUDIT_ARCHIVE_DIR` | 空 | 过期审计 JSONL 归档目录；设置后先导出并回读校验行数，未配置时默认拒绝删除 |
| `ESB_AUDIT_RETENTION_DELETE` / `ESB_AUDIT_RETENTION_ALLOW_NO_ARCHIVE` | `false` / `false` | 删除开关：仅 `DELETE=true` 且归档校验成功（或显式开启 `ALLOW_NO_ARCHIVE=true`）才按批删除过期行；默认只归档不删除 |
| `ESB_CLAIM_RETENTION_DAYS` | `0` | `esb-admin` 侧 `esb_request_claim` 终态行（`claim_status='OK'` 幂等成功记录）保留天数：`>0` 才启用，按 `updated_at` 分批删除；`0` 永久保留。PENDING/失败行仍由 `ReapStaleClaims` 回收；清理周期复用 `ESB_AUDIT_RETENTION_INTERVAL` |
| `ESB_ADMIN_AUDIT_RETENTION_DAYS` | `0` | `esb-admin` 侧 `sys_admin_audit` 管理审计保留天数：`>0` 才启用，按 `created_at` 周期清理过期审计并输出删除行数；`0` 永久保留。清理间隔复用 `ESB_AUDIT_RETENTION_INTERVAL`（默认 1h） |
| `ESB_PROXY_TLS_CERT` / `ESB_PROXY_TLS_KEY` | 空 | 同时设置时启用 TLS（最低 TLS 1.2），未设置则明文监听 |
| `ESB_REQUEST_TIMEOUT_MS` | `10000` | 同步转发默认超时（上限 300000） |
| `ESB_MAX_BODY_BYTES` | `1048576` | 请求/响应报文上限 |
| `ESB_AUDIT_QUEUE_SIZE` / `ESB_AUDIT_BATCH_SIZE` / `ESB_AUDIT_FLUSH_MS` | `8192` / `64` / `200` | 异步审计队列容量、批量条数、刷盘间隔 |
| `ESB_GLOBAL_QPS` | `0` | 全局每秒请求上限，0 表示不启用限流 |
| `ESB_TENANT_QPS` | `0` | 单 `(system_code, service_id)` 每秒上限，0 表示不启用 |
| `ESB_RATE_LIMIT_TENANTS` | `4096` | 租户限流桶 LRU 容量 |
| `ESB_CIRCUIT_ERROR_RATE` | `0` | 按服务熔断的错误率阈值（如 `0.5`）；设为大于 0 时启用熔断 |
| `ESB_CIRCUIT_WINDOW_SEC` / `ESB_CIRCUIT_MIN_SAMPLES` | `10` / `10` | 熔断统计窗口（秒）与触发最小样本数 |
| `ESB_CIRCUIT_COOLDOWN_SEC` / `ESB_CIRCUIT_PROBES` | `30` / `3` | 熔断冷却时间（秒）与半开探测请求数 |
| `ESB_READY_MAX_AUDIT_FAILURES` | `0` | **60s 滑动窗口**内审计失败数阈值（非累计计数），故障恢复后窗口滑过即可恢复 ready；0 表示不因审计失败摘除就绪 |
| `ESB_OTEL_ENABLED` | `false` | 启用 OpenTelemetry trace 与 OTLP HTTP 导出 |
| `ESB_OTEL_ENDPOINT` | `http://127.0.0.1:4318` | OTLP HTTP Collector 地址 |
| `ESB_OTEL_SERVICE_NAME` | `esb-proxy` | OTel 服务名 |
| `ESB_OTEL_SAMPLE_RATE` | `1.0` | 采样率 `0.0–1.0`（由本地策略决定，不受上游 `sampled` 位放大） |

### esb-admin

| 变量 | 默认值 | 说明 |
|---|---|---|
| `ESB_ADMIN_ADDR` | `127.0.0.1:8081` | 管理 API 监听地址（默认仅回环，不再监听全部网卡） |
| `ESB_SQLITE_PATH` | `./data/esb_config.db` | 与 proxy 共享的配置库 |
| `ESB_MYSQL_DSN` | 空 | MySQL 审计读库（懒连接，故障不阻断启动） |
| `ESB_PROXY_URL` | `http://127.0.0.1:8080` | proxy 地址，用于手动重试 |
| `ESB_INTERNAL_TOKEN` | 空 | 需与 proxy 一致；proxy 未配置时内部重试端点关闭，手动重试不可用 |
| `ESB_ADMIN_TOKEN` | 空 | 非空时管理 API 额外接受 `X-Admin-Token` 或 Bearer Token；**等同超级管理员，完全绕过 RBAC 与登录限流**，仅供受信任的自动化调用，不得下发给只读用户 |
| `ESB_ADMIN_TLS_CERT` / `ESB_ADMIN_TLS_KEY` | 空 | 同时设置时启用 TLS（最低 TLS 1.2） |
| `ESB_ADMIN_USERNAME` / `ESB_ADMIN_PASSWORD` | 空 | 配置库中尚无账号时创建初始管理员；口令须为 12–1024 字符且不在常见弱口令表内，同一策略在账号创建/改密 API 运行时强制 |
| `ESB_ADMIN_DISPLAY_NAME` | `Administrator` | 初始管理员的显示名称 |
| `ESB_CREDENTIAL_KEY` | 空 | 下游鉴权凭据主密钥（Base64 编码 32 字节）；未配置时禁止保存含凭据的服务 |
| `ESB_CREDENTIAL_KEYS` | 空 | 密钥环 `kid:base64key,...`（首个为主密钥加密，其余仅解密），兼容 v1 与旧 v2 密文，支持零停机轮换 |
| `ESB_LOGIN_MAX_FAILURES` / `ESB_LOGIN_WINDOW_SEC` | `5` / `60` | 登录失败限流阈值与时间窗口（秒），按 `(客户端 IP, 用户名)` 计数；同一窗口内另设按用户名跨 IP 20 次、按 IP 跨用户名 50 次的全局上限 |
| `ESB_TRUSTED_PROXIES` | 空（仅信任回环） | 可信反向代理 CIDR 列表，用于解析真实客户端 IP；为空时仅信任回环代理 `127.0.0.1/32`、`::1/128`（同机 `esb-web` 反代默认生效，其他来源的 `X-Forwarded-For` 不被采信）；设为 `none` 彻底关闭 `X-Forwarded-For` 采信；非法值回退回环默认 |
| `ESB_SECURITY_POLICY` | `warn` | 启动期弱密钥检测分级：`warn` 仅告警、`fail` 拒绝启动、`off` 关闭；检查项含弱管理员口令、弱共享令牌、示例/低熵凭据密钥、缺少管理凭据（`no_admin_credentials`）与放宽 SSRF |
| `ESB_STRICT_SSRF` | `true` | 服务配置校验用 SSRF 策略 |
| `ESB_OTEL_ENABLED` / `ESB_OTEL_ENDPOINT` / `ESB_OTEL_SERVICE_NAME` | `false` / `http://127.0.0.1:4318` / `esb-admin` | 管理面 OTel 配置 |

### esb-web

| 变量 | 默认值 | 说明 |
|---|---|---|
| `ESB_WEB_ADDR` | `:8082` | 静态站监听地址 |
| `ESB_WEB_DIR` | `./web/dist` | Vue 构建产物目录 |
| `ESB_ADMIN_UPSTREAM` | `http://127.0.0.1:8081` | `/api/` 反向代理目标（仅 http/https 根地址，不含路径/凭据/查询串）；设为 `off` 关闭反代 |
| `ESB_WEB_TLS_CERT` / `ESB_WEB_TLS_KEY` | 空 | 同时设置时启用 TLS（最低 TLS 1.2） |
| `ESB_OTEL_ENABLED` / `ESB_OTEL_ENDPOINT` / `ESB_OTEL_SERVICE_NAME` | `false` / `http://127.0.0.1:4318` / `esb-web` | 前端服务 OTel 配置 |

## 快速上手

1. 首次启动前设置 `ESB_MYSQL_DSN`（`esb-proxy` 必填）、`ESB_ADMIN_USERNAME`、`ESB_ADMIN_PASSWORD` 与强 `ESB_INTERNAL_TOKEN`、`ESB_ADMIN_TOKEN`；如需下游鉴权，另设 `ESB_CREDENTIAL_KEY`（Base64 编码的 32 字节，可用 `secretbox.GenerateMasterKey` 生成）。管理面不再允许「无 token 且无账号」的开放模式，必须至少配置其中一项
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

6. **调用日志**：按系统、服务编号、状态或 `request_id` 查询，点击查看请求头/参数/报文与响应头/报文（头与参数以 JSON 展示）；失败记录可点击「手动重试」，`esb-admin` 通过内部 HTTP 调用 `esb-proxy` 重放原始请求，生成新的 `request_id` 并以 `retry_of_request_id` 关联原记录。重试同样受全局限流、熔断与「最多 5 次」尝试上限约束；记录含脱敏 `***`（请求头、Query 参数或报文字段）时返回 409 `RETRY_NOT_ALLOWED`，不再把占位符转发给上游。

## 管理台与权限

管理台账号采用预置角色模型，权限点由后端统一维护并在服务端逐项校验：

| 角色 | 权限 |
|---|---|
| 管理员 admin | 全部权限，含账号管理 |
| 运维 operator | 系统与服务配置、日志查看与重试 |
| 只读 viewer | 系统、服务与元数据日志的只读查看；日志列表/详情仅返回白名单字段（`id`/`request_id`/`system_code`/`service_id`/`http_method`/`resp_status`/`esb_status`/`duration_ms`/`attempt_no`/`created_at`/`retry_of_request_id`），不返回报文、头/参数、`target_url`/`src_path`/`error_msg` |

- 修改账号密码、角色或停用账号会立即撤销该账号的登录会话；仅修改显示名等非安全字段不再触发会话撤销
- `PUT /api/accounts/{id}` 中 `enabled` 可省略：省略继承原值（创建时默认 `true`），显式 `false` 才会停用；`password` 留空保持原口令，用户名、显示名与角色仍需完整提交
- 账号口令策略在运行时强制：12–1024 字符且不在常见弱口令表内，启动期与 API 共用同一校验
- 最后一个启用的管理员不可被删除、停用或降级（409 `LAST_ADMIN`）；当前登录账号不可删除、停用或降级（409 `SELF_ACCOUNT`）
- 会话令牌为 32 字节随机值，落库前做 SHA-256 哈希，数据库泄露不会直接暴露可用会话；过期会话由 `esb-admin` 启动后立即清理一次并每小时清理
- 登录接口按 `(客户端 IP, 用户名)` 做失败限流（默认 60s / 5 次），成功清零，超限时返回 `429 / TOO_MANY_ATTEMPTS` 与 `Retry-After`；同一窗口内另设按用户名跨 IP 20 次、按 IP 跨用户名 50 次的全局上限，抵御分布式撞库与单账号锁定型 DoS；账号不存在时亦执行等价口令校验以消除计时侧信道
- `ESB_TRUSTED_PROXIES` 为空时仅信任回环代理（`127.0.0.1/32`、`::1/128`），因此同机 `esb-web` 反代下仍按真实客户端 IP 计数；设为 `none` 时完全不采信 `X-Forwarded-For`
- 账号、系统、服务的新增/修改/删除与手动重试均写入 SQLite 配置库 `sys_admin_audit`（操作者、角色、动作、目标类型/ID 与摘要）
- 管理 API 不再回传内部错误原文：重试失败统一返回 502 `RETRY_FAILED`（`message` 固定为 `retry failed` 并附 `request_id`），细节只写服务端日志
- 原 `dashboard:read` 权限已移除，概览页改由 `logs:read` 控制（三个内置角色均具备）
- `ESB_ADMIN_TOKEN` 共享令牌机制保留，**等同超级管理员、完全绕过 RBAC 与登录限流**，仅供受信任的自动化调用

## 鉴权、凭据与密钥轮换

服务配置可声明总线访问下游系统时使用的凭据，支持 Bearer、Basic、API Key 与自定义请求头四种方式。凭据以 AES-GCM 密文存入配置库，管理接口只回显掩码占位符，编辑时留空表示保持原值不变。

**零停机密钥轮换**（`ESB_CREDENTIAL_KEYS`）：

1. 生成新密钥，将其置于 `ESB_CREDENTIAL_KEYS` 首位，旧密钥保留在列表中（可继续用 `ESB_CREDENTIAL_KEY` 兼容 v1 密文），重启三个进程
2. 备份 `esb_config.db` 后，将存量 `v1` 或旧 `kid` 密文重封为 `v2:<新kid>:<base64>` 格式
3. 确认无旧密文后从 `ESB_CREDENTIAL_KEYS` 移除旧密钥，重启完成轮换

凭据解密不可用时错误文案会同时提示 `ESB_CREDENTIAL_KEY` 与 `ESB_CREDENTIAL_KEYS`；proxy 首次读取密钥后由 `sync.Once` 缓存，密钥轮换后需重启 proxy 进程。历史未加密明文凭据不再兼容放行，会直接解密失败。v2 密文以密钥 `kid` 作为 AES-GCM 附加认证数据（AAD）绑定，改标 `kid` 将无法解密；升级前写入的无 AAD v2 密文仍兼容读取（仍按原 `kid` 定位密钥），重新密封后即带绑定。

服务还可声明允许透传至下游的请求头白名单（`pass_through_headers`）。白名单只能收窄部署级允许范围，无法绕过全局限制；`X-ESB-*`、逐跳头部与 W3C `baggage` 始终拒绝转发。

**默认透传与凭据头（S1）**：当部署级透传白名单（`HandlerConfig.PassThroughHeaders`）与服务级白名单均为空时，普通请求头默认透传，但凭据类请求头 —— `Authorization`、`Cookie`、`X-Api-Key`、`X-Auth-Token`、`X-CSRF-Token`、`Proxy-Authorization` —— **不再默认转发**；如需把调用方凭据透传给下游，必须在服务的透传请求头白名单中显式声明。总线自身配置的下游凭据仍始终覆盖调用方同名头，调用方无法伪造下游身份。

## 校验、错误码与弹性策略

- 必填头：`X-ESB-System-Name`、`X-ESB-Service-Id`、`X-ESB-Request-Id`（均限 128 字符以内）
- 请求头只接受完整写法，`Service-Id`、`X-Service-Id`、`X-Request-Id`、`Request-Id` 等旧写法或简写形式一律拒绝并提示正确名称
- 校验规则：`X-ESB-System-Name` 须与路径系统码指向同一系统（系统标识在管理台创建时限定 1–128 字符、仅字母/数字/`-`/`_`/`.`，且拒绝 `.` 与 `..`）；路径中的系统码限 128 字符以内且不能为 `.`/`..`
- 错误响应：`{"code":"ESB_40301","message":"...","request_id":"..."}`

| 场景 | HTTP | 错误码 |
|---|---|---|
| 缺少必填头或使用了简写头 | 400 | `ESB_40001` |
| 数据面入站签名校验失败 | 401 | `ESB_40101` |
| 系统标识与服务编号不匹配 | 403 | `ESB_40301` |
| 服务未配置或停用 | 404 | `ESB_40401` |
| 请求标识重复 | 409 | `ESB_40901` |
| 触发限流 | 429 | `ESB_42901`（附 `Retry-After`） |
| 下游熔断打开 | 503 | `ESB_50301` |
| 内部重试端点未启用（handler 直接构造） | 503 | `ESB_50302` |
| 目标不可达/超时 | 502 | `ESB_50201` |
| 目标返回非 2xx | 透传 B 的状态码与响应体 | — |

管理面补充错误码：

| 场景 | HTTP | 错误码 |
|---|---|---|
| 重试已成功记录，或记录含脱敏 `***`（请求头、Query 参数或报文字段） | 409 | `RETRY_NOT_ALLOWED` |
| 删除/停用/降级最后一个启用的管理员 | 409 | `LAST_ADMIN` |
| 删除/停用/降级当前登录账号 | 409 | `SELF_ACCOUNT` |
| 重试失败（命中限流、熔断打开、超过 5 次尝试上限或上游异常等） | 502 | `RETRY_FAILED`（`message` 固定为 `retry failed`，内部细节仅写服务端日志） |

**系统不自动重试**；失败仅记录，由运维在界面手动触发重试。重试要求 `AttemptNo < 5`（单条记录最多重试 5 次），重放前会拒绝含 `***` 的记录（409 `RETRY_NOT_ALLOWED`），新生成的审计记录中请求体/响应体/Query 参数同样脱敏，并复用主链路的全局限流与熔断。报文转换通过服务的 `transform_rule_json` 配置，未配置时直通；转换输出不做 HTML 转义（`<`/`>`/`&` 原样保留），创建/修改服务时会拒绝「一个来源路径是另一个来源路径前缀」的冲突规则。

**入站弹性（P0）**：限流与熔断默认关闭（阈值设为 0 时完全旁路）；启用后拒绝均写 `REJECTED` 审计并计入 `esb_reject_total{code}`。熔断器按 `system_code + "/" + service_id` 隔离（与限流租户键一致），不同系统的同名服务互不影响；统计窗口为固定时间桶（内存有界），半开状态须全部 `ESB_CIRCUIT_PROBES` 个探测成功才闭合。熔断仅统计上游 5xx、超时与网络错误，业务 4xx 不计入；运维手动重试同样受全局限流、熔断与尝试次数上限约束。

**跨实例原子去重（P0/三批）**：转发前在 MySQL 的 `esb_request_claim` 表以 `(system_code, request_id)` 联合主键原子占位，唯一键冲突即返 `409 / ESB_40901`；转发成功标记 `OK`，失败释放占位以便手动重试，不同系统的相同 `request_id` 互不干扰。`system_code` 列宽为 `VARCHAR(128)`，与系统码上限及 `esb_call_log.system_name` 对齐，旧表在首次刷盘初始化时按 `information_schema` 检测并自动 `ALTER` 扩宽；后台 reaper 每分钟清理超过 15 分钟仍为 `CLAIMED` 的残留行，避免崩溃后永久 409。若仓储不实现占位接口，退回 200ms 超时回查 MySQL（`esb_status='OK'`），本地内存去重表已移除；MySQL 不可达则 fail-open 并计入 `dedupFallbacks`，不阻断转发，同时暴露到 `esb_dedup_fallback_total` 指标与 `/healthz/ready` 的 `dedup_fallbacks`。

## 可观测性与安全策略

**健康检查**（三进程均提供）：
- `/healthz/live`：进程存活，无 IO 依赖，恒定 200
- `/healthz/ready`：流量准入。proxy 检查 SQLite 与 60s 滑动窗口内的审计失败数（MySQL 配置后不可达仍判 ready，附 `degraded=true`；显式 `ESB_ALLOW_NO_AUDIT=true` 降级时返回 `degraded: true`、`audit_disabled: true`），并输出 `audit_failures_window`、`dedup_fallbacks`、`otel_export_failures`、`otel_dropped_spans`；`dropped + failed > 0`、`dedup_fallbacks > 0`、OTLP 导出失败或丢弃 span 任一成立时标注 `degraded: true`；admin 要求 SQLite 可用、MySQL 降级标注；web 检查静态资源存在
- `/healthz`：向后兼容别名（部署脚本仍轮询此端点），保持既有行为（admin 无 MySQL 时返回 503；proxy 显式无审计降级时标注 `degraded: true`）
- `/healthz*` 保持无鉴权，供探针与部署脚本轮询；`/metrics` 按下方规则收敛

**指标与链路**：`GET /metrics`（`esb-proxy`）输出 Prometheus 文本格式（`esb_forward_total`、`esb_forward_duration_seconds`、`esb_reject_total`、`esb_audit_error_total`、`esb_audit_disabled`、`esb_otel_export_failure_total`、`esb_otel_dropped_spans_total`、`esb_retry_total`，接入去重降级来源时另输出 `esb_dedup_fallback_total`）。`/metrics` 仅允许回环来源，或携带 `ESB_METRICS_TOKEN` 的调用方（`X-Metrics-Token` 或 `Authorization: Bearer <token>`，常量时间比较），否则返回 403 `FORBIDDEN`。OTLP 批次导出失败时计入 `esb_otel_export_failure_total` 与 `esb_otel_dropped_spans_total`（导出器按设计不重试、不阻塞转发），失败与丢弃均反映在 ready 的 `degraded` 标注中；审计失败滑动窗口与去重 fail-open 同样反映在 ready 中。启用 OTel 后自动提取/注入 W3C `traceparent`（采样由本地 `ESB_OTEL_SAMPLE_RATE` 决定，不传播 `baggage`），错误与拒绝日志携带 `trace_id`，与 OTLP span 双向可查；`X-ESB-Request-Id` 作为业务侧 correlation ID 贯通请求、响应与审计。数据面服务 span 名称固定为 `Esb/Service`，`esb.system_code` 仅在系统码符合受限字符集时附加，`request_id`/`service_id` 截断到 128 字符，避免攻击者输入造成 span 基数爆炸。

**安全响应头与超时**：`esb-web` 与 `esb-admin` 的每个响应（含静态资源、健康检查、代理回复与错误响应）统一附加 `X-Content-Type-Options: nosniff`、`X-Frame-Options: DENY`、`Referrer-Policy: no-referrer` 与 `Content-Security-Policy`；请求经 TLS 时另加 `Strict-Transport-Security`。`esb-admin` 与 `esb-web` 的 HTTP 服务写超时为 60s（高于重试路径 30s 客户端超时），`esb-proxy` 写超时为转发超时 + 5s。

**审计脱敏**：JSON 报文字段与 URL Query 参数共用 `ESB_AUDIT_MASK_FIELDS`（大小写不敏感子串匹配，命中值写为 `***`，主链路与重试路径一致）；默认敏感头在 `Authorization`、`Cookie`、`X-Api-Key`、`Set-Cookie`、`Proxy-Authorization`、`X-CSRF-Token`、`X-Auth-Token` 基础上新增 `X-ESB-Signature`、`X-Internal-Token`、`X-Admin-Token`。审计 `src_path` 截断到 512 字符（按 rune），`target_url` 在管理台校验上限为 2048 字符，避免超长行毒化 MySQL 批量写入。

**启动期安全策略**（`ESB_SECURITY_POLICY`，默认 `warn`）：检测弱管理员口令、弱共享令牌、示例/低熵凭据密钥、缺少管理凭据（`no_admin_credentials`）与 `ESB_STRICT_SSRF=false`。`warn` 逐条输出告警日志；`fail` 在监听端口前拒绝启动；`off` 完全关闭。

## 升级与迁移说明

- **会话一次性失效**：会话令牌已改为 SHA-256 哈希落库且不做明文双读兼容，从旧版本升级后所有管理台会话立即失效，需重新登录
- **审计库新表**：原子去重会创建 `esb_request_claim` 表（联合主键 `(system_code, request_id)`），升级时需确保审计库账号具备 `CREATE TABLE` 权限，或提前执行建表
- **审计 DSN 必填**：`esb-proxy` 从 `v0.3.0` 起默认要求 `ESB_MYSQL_DSN`；无 MySQL 演示环境须显式设置 `ESB_ALLOW_NO_AUDIT=true`，并知悉全量审计与 `request_id` 幂等保护关闭
- **管理面监听收敛**：`ESB_ADMIN_ADDR` 默认改为 `127.0.0.1:8081`；如需对外暴露请显式配置地址并开启 TLS
- **开放模式关闭**：`esb-admin` 必须配置 `ESB_ADMIN_TOKEN` 或至少一个已启用管理员账号，否则所有请求返回 401
- **内部重试端点收敛**：`ESB_INTERNAL_TOKEN` 为空时 `esb-proxy` 不再注册 `/internal/retry`（404），手动重试不可用；且重放目标一律从配置的 `service.TargetURL` 解析，忽略提交记录中的 `target_url`

审计 v1.0 修复带来的升级注意点：

- **入站 HMAC 规范串变更（不兼容旧签名）**：规范串现按换行依次拼接 `method`、`request_id`、`system_code`、`service_id`、`timestamp`、请求路径、按参数名排序编码的 Query 串，最后接请求体；调用方必须按新规范重签，旧签名一律 401。未显式设置 `ESB_DATA_AUTH_REQUIRED` 时，只要配置了 `ESB_DATA_AUTH_SECRET` 即默认强制校验（显式设为 `false` 可保留仅配置不校验的旧行为）
- **重试语义变更**：含脱敏 `***`（请求头、Query 参数或报文字段）的记录不再重试，返回 409 `RETRY_NOT_ALLOWED`（此前会把 `***` 转发给上游并写入业务系统）；重试生成的审计记录对请求体/响应体/Query 参数统一脱敏；单条记录最多重试 5 次（`AttemptNo >= 5` 拒绝）；重试纳入全局限流与熔断
- **凭据头默认不透传**：`Authorization`、`Cookie`、`X-Api-Key`、`X-Auth-Token`、`X-CSRF-Token`、`Proxy-Authorization` 不再随默认透传发往下游；依赖总线透传调用方凭据的服务须在服务的透传请求头白名单中显式声明（总线自身配置的下游凭据不受影响）
- **审计 Query 参数脱敏**：新写入审计记录的查询参数按 `ESB_AUDIT_MASK_FIELDS` 掩码为 `***`；默认敏感头新增 `X-ESB-Signature`、`X-Internal-Token`、`X-Admin-Token`。历史记录保持原样
- **审计库列宽迁移**：`esb_request_claim.system_code` 由 `VARCHAR(64)` 扩宽为 `VARCHAR(128)`，首次刷盘初始化时自动检测并 `ALTER`（复合主键需重建索引），审计库账号需具备 `ALTER` 权限或提前手工执行迁移；迁移完成后后台 reaper 每分钟清理超过 15 分钟的 `CLAIMED` 残留行
- **配置库新增管理审计表**：SQLite 会自动创建 `sys_admin_audit` 表，账号、系统、服务的新增/修改/删除与手动重试会写入审计记录
- **SQLite 系统表迁移更安全**：迁移在事务内执行，迁移前用 `VACUUM INTO` 生成 `<配置库路径>.pre-migration.bak` 备份；迁移失败会回滚并拒绝启动，不再出现空表丢配置
- **管理台权限与账号行为变更**：移除未使用的 `dashboard:read` 权限，概览页改由 `logs:read` 控制；`PUT /api/accounts/{id}` 省略 `enabled` 继承原值，不再静默禁用账号；仅安全相关变更（密码、角色、停用）才撤销会话；最后一个启用的管理员与当前登录账号受 409 `LAST_ADMIN` / `SELF_ACCOUNT` 保护；运行时口令策略强制 12–1024 字符且非弱口令，旧弱口令账号改密时需满足新策略
- **登录限流默认值变化**：`ESB_TRUSTED_PROXIES` 为空时默认信任回环代理（`127.0.0.1/32`、`::1/128`），设 `none` 可关闭；新增按用户名跨 IP 20 次/窗口与按 IP 跨用户名 50 次/窗口二级上限；过期会话每小时清理
- **`/metrics` 访问收敛**：`esb-proxy` 的 `/metrics` 仅允许回环来源或携带 `ESB_METRICS_TOKEN` 的调用方，非回环采集需配置该变量并携带 `X-Metrics-Token` 或 `Authorization: Bearer`
- **管理 API 错误文案收敛**：重试失败统一返回 502 `RETRY_FAILED`（`message` 固定为 `retry failed`），不再回传内部主机名、SQL 或驱动错误；排障请查看服务端日志
- **响应头与写超时**：`esb-web` / `esb-admin` 统一输出 CSP、`X-Content-Type-Options`、`X-Frame-Options`、`Referrer-Policy`（TLS 下加 HSTS），写超时 60s；`viewer` 角色的日志详情改为白名单字段
- **`deploy.ps1` 默认值**：脚本默认 `ESB_ADMIN_ADDR=127.0.0.1:8081`、`ESB_TRUSTED_PROXIES=127.0.0.1,::1`；`ESB_MYSQL_DSN` 为空且 `ESB_ALLOW_NO_AUDIT` 不为 `true` 时直接失败

v0.5.0 验收收尾批次（PR #38 / #39）带来的行为变更（均向后兼容）：

- **保留期裸跑补齐 claim 清理**：直接调用 `RunOnce`（如运维手动触发或自定义调度）时也会执行幂等 claim 过期清理，与周期作业行为一致
- **审计连接池新鲜度**：连接最长寿命 30 分钟缩短为 5 分钟、空闲 60 秒的连接自动淘汰；`esb-admin` 与 `esb-proxy` 启动时后台预热 2 条连接（不阻断启动、失败仅 WARN）
- **管理台读路径自愈**：调用日志列表/详情查询遇陈旧池连接（`invalid connection`）自动重试一次；其余错误仍走固定安全诊断文案（`AUDIT_QUERY_FAILED`）
- **诊断文案收敛**：审计查询失败统一返回 500 `AUDIT_QUERY_FAILED`（固定文案），真实错误仅落服务端日志且经凭据/SQL 脱敏

## 主要端点

| 进程 | 路径 | 说明 |
|---|---|---|
| proxy | `ANY /Esb/Service/{system_code}` | 同步转发统一入口 |
| proxy | `POST /internal/retry` | 供 admin 调用的内部重试端点（`X-Internal-Token`；仅配置 `ESB_INTERNAL_TOKEN` 时注册） |
| proxy | `GET /healthz/live`、`/healthz/ready`、`/healthz` | 存活/就绪/兼容健康检查（无鉴权，供探针与部署脚本轮询） |
| proxy | `GET /metrics` | Prometheus 指标；仅回环来源或携带 `ESB_METRICS_TOKEN`（`X-Metrics-Token` / `Authorization: Bearer`）可访问，否则 403 |
| admin | `POST /api/auth/login`、`POST /api/auth/logout` | 登录签发会话、登出撤销会话 |
| admin | `GET /api/auth/session`、`GET /api/auth/roles` | 当前账号与权限、内置角色列表 |
| admin | `GET/POST /api/accounts`、`PUT/DELETE /api/accounts/{id}` | 账号管理（需 `accounts:*` 权限） |
| admin | `GET/POST /api/systems`、`PUT/DELETE /api/systems/{id}` | 系统台账 |
| admin | `GET/POST /api/services`、`PUT/DELETE /api/services/{id}` | 服务配置 |
| admin | `GET /api/logs`、`GET /api/logs/{id}` | 调用日志分页与详情 |
| admin | `POST /api/logs/{id}/retry` | 手动重试 |
| admin | `GET /healthz/live`、`/healthz/ready`、`/healthz` | 存活/就绪/兼容健康检查（无鉴权） |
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

文档按 `requirements/`、`development/`、`operations/`、`tests/`、`overview/` 分类，后续新需求与测试一律新建带版本号的文件，不覆盖旧文档；详见 [docs/README.md](docs/README.md)。

- `docs/overview/project-overview-v1.0.md` — **项目介绍与技术白皮书（v1.0）**：项目结构、工作原理、代码实现、项目部署、服务管理、运维实施
- `docs/development/l2-roadmap-v1.0.md` — L2 生产交付与治理路线图（P0/P1/P2）
- `docs/operations/slo-v1.0.md` — 服务等级目标（SLI、错误预算、告警对应与降级口径）
- `docs/operations/audit-retention-v1.0.md` — `esb_call_log` 审计保留期与 JSONL 归档运维手册
- `docs/operations/audit-pool-warmup-v1.0.md` — 审计连接池预热与陈旧连接自愈方案（根因分析、三层防线、测试计划）
- `docs/development/l2-p0-diagnostics-dev-v1.0.md` — L2-P0 可诊断性任务书（审计查询失败固定文案与脱敏日志）
- `docs/development/l2-p1-governance-perf-dev-v1.0.md`、`l2-p2-engineering-dev-v1.0.md` — L2-P1（治理与性能）与 L2-P2（工程规范化）任务书
- `docs/development/module-name-assessment-v1.0.md` — `go.mod` 模块名改名影响评估与迁移建议
- `docs/tests/e2e-l2-p1-p2-integration-v1.0.md`、`security-scan-l2-p1-p2-v1.0.md` — L2-P1/P2 集成回归与漏洞/缺陷扫描报告
- `docs/tests/perf-l2-p1-baseline-v1.0.md` — 500 并发性能复测、CPU profile 与优化后基线
- `docs/tests/e2e-l2-p0-integration-v1.0.md` — L2-P0 集成与全量回归测试报告（含目标机实机验收清单）
- `docs/tests/security-scan-l2-p0-v1.0.md` — L2-P0 漏洞与缺陷扫描报告（govulncheck 依赖漏洞与集成修复）
- `docs/tests/unit-l2-p0-*.md` — L2-P0 各小项单元测试与静态验证文档
- `docs/requirements/requirements-v3.1.md` — **当前完整需求文档（v3.1）**：在 v3.0 基线上纳入 L2-P0/P1/P2 验收收尾成果（审计数据治理、连接池预热自愈、可诊断性），更新差距清单与版本记录（取代 v3.0）
- `docs/requirements/requirements-v3.0.md` — 历史需求文档（v3.0，保留归档）
- `docs/requirements/requirements-v2.0.md` — 历史需求文档（v2.0，保留归档）
- `docs/development/agent-a-dev-v2.0.md`、`agent-b-dev-v2.0.md`、`agent-c-dev-v2.0.md` — v2 三 Agent 开发文档
- `docs/development/l1-roadmap-v1.0.md` — L1 生产级改造路线图
- `docs/development/l1-agent-a-dev-v1.0.md`、`l1-agent-b-dev-v1.0.md` — P0 双人任务书
- `docs/development/l1-p1-hardening-v1.0.md` — P1 加固方案（可观测性与安全）
- `docs/tests/e2e-p0-full-flow-v1.0.md` — P0 真库全流程端到端测试报告
- `docs/tests/e2e-p1-full-regression-v1.0.md` — P1 真库全流程回归测试报告
- `docs/tests/unit-p1-*.md` — P1 七个小项的单元测试文档
- `docs/tests/review-issues-v2.0.md` — 外部评审待修问题清单 v2.0
- `docs/tests/code-audit-v1.0.md` — 全项目代码审计报告 v1.0（基线 `8a6babf`，38 条发现）
- `docs/tests/audit-fixes-v1.0.md` — 审计 v1.0 修复对照报告（H1–H4 / M1–M17 / L1–L17 与补充项 S1–S3）
- `docs/tests/unit-fix-*.md` — 评审修复各小项的单元测试文档（第一至三批）
- `docs/tests/fix-d04-n09-readme-notes-v1.0.md` — README 口径与升级说明核对清单
- `docs/tests/v2-self-check-v2.1.md` — v2 自检、500 并发压测基线与已知缺口

## 许可证

本项目基于 [Apache License 2.0](LICENSE) 开源，详见仓库根目录的 `LICENSE` 文件。

English version: [README_EN.md](README_EN.md)
