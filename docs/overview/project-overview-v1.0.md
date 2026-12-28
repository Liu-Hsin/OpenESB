# OpenESB 项目介绍与技术白皮书

| 项目 | 内容 |
|---|---|
| 文档版本 | v1.0 |
| 修订日期 | 2026-12-28 |
| 适用代码 | `master`（在 `v0.3.0` 预发布之后合入审计 v1.0 修复的主体；Go 模块名 `github.com/openesb/forwardmq`） |
| 状态 | 长期维护文档，随架构与实现变化新建版本 |
| 读者 | 架构师、研发、测试、运维、安全与项目管理者 |
| 关联文档 | [README.md](../../README.md)、[requirements-v3.0.md](../requirements/requirements-v3.0.md)、[audit-fixes-v1.0.md](../tests/audit-fixes-v1.0.md) |

本文档从“是什么—怎么搭—怎么跑—怎么写—怎么上线—怎么管—怎么运维”七个视角完整介绍 OpenESB，可作为新成员入门、方案评审、部署实施与日常运维的统一参考。

---

## 目录

1. [项目总览](#1-项目总览)
2. [项目结构](#2-项目结构)
3. [工作原理](#3-工作原理)
4. [代码实现](#4-代码实现)
5. [项目部署](#5-项目部署)
6. [服务管理](#6-服务管理)
7. [运维实施](#7-运维实施)
8. [附录](#8-附录)

---

## 1. 项目总览

### 1.1 一句话定位

OpenESB 是一套用 **Go + Vue 3** 实现的**配置驱动的同步服务转发总线**：调用方（A 系统）只需访问统一入口 `/Esb/Service/{system_code}` 并携带三个约定请求头，总线完成身份与归属校验、查询 SQLite 配置台账、同步调用目标系统（B 系统）并**原样回传响应**；同时把请求/响应头、参数与报文脱敏后异步落 MySQL 审计。总线**不自动重试**，失败记录由运维在管理台手动重放。

- **不写代码即可接入**：新增一条 A→B 转发只需要在管理台登记“系统 + 服务 + 目标地址”，配置热生效，无需重启。
- **调用方只认三样东西**：统一入口路径里的系统标识、请求头 `X-ESB-System-Name`、`X-ESB-Service-Id`、`X-ESB-Request-Id`。
- **调用可追溯**：每一次成功、拒绝、上游失败或超时都会生成审计记录；运维可按时间、系统、服务、状态、请求标识检索并查看详情。
- **故障可控**：限流、熔断、原子去重、入站签名、凭据加密、TLS、RBAC、安全响应头与健康探针构成生产级防护面；三进程拆分让转发面不因管理面或审计库故障而中断。

### 1.2 要解决的问题

典型企业集成场景中，A 系统要调用 B 系统的接口，常见痛点包括：

| 痛点 | OpenESB 的回答 |
|---|---|
| 点对点调用散落各处，地址、鉴权、超时各自硬编码 | 统一入口 + 配置台账，目标地址、方法、超时、下游鉴权集中管理 |
| 调用方身份与接口归属难以强约束 | 路径系统码、`X-ESB-System-Name`、`X-ESB-Service-Id` 三方归属校验，拒绝越权与错配 |
| 出问题查不到原始请求与响应 | MySQL 审计库记录头、Query 参数、报文体、状态码、耗时、错误信息，敏感字段脱敏 |
| 上游偶发失败被自动重试放大副作用 | 明确**不自动重试**；人工确认后在管理台一键重放，保留 `retry_of_request_id` 与 `attempt_no` 轨迹 |
| 下游在内网，SSRF 防护与业务诉求冲突 | 默认严格 SSRF；按服务单独勾选“允许访问私有网段”，localhost/链路本地/元数据地址始终拒绝 |
| 多实例重复提交同一请求 | 审计库 `esb_request_claim` 以 `(system_code, request_id)` 联合主键原子占位，冲突返回 `409`，崩溃残留由后台回收 |
| 管理面暴露面过大 | 管理后端默认仅监听回环、RBAC 三角色、登录限流、会话哈希、安全响应头、三进程可选 TLS |

### 1.3 核心特性

| 维度 | 能力 |
|---|---|
| **同步转发** | `ANY /Esb/Service/{system_code}`，支持 GET/POST/PUT/PATCH/DELETE；按服务配置改写目标方法；下游响应状态码、响应头、响应体原样回传，响应头附加 `X-ESB-Request-Id` |
| **配置驱动** | SQLite 配置库（WAL）存系统、服务、账号、会话、管理审计；三个进程共享同一份配置库，配置每次请求实时读取、热生效 |
| **全量异步审计** | 请求/响应头、Query 参数与报文体写入 MySQL `esb_call_log`；有界队列 + 批量插入 + 坏行逐条回退；MySQL 不可达不阻断转发；`ESB_MYSQL_DSN` 默认必填 |
| **跨实例幂等** | `esb_request_claim` 原子占位；成功置 `OK`，失败释放；后台每分钟回收超过 15 分钟的 `CLAIMED` 残留；数据库异常 fail-open 并计量 |
| **入站弹性** | 全局 + 租户双令牌桶限流（`429 / ESB_42901` + `Retry-After`）；按 `system_code/service_id` 隔离的熔断器（`503 / ESB_50301`）；默认关闭，阈值设为 0 完全不启用 |
| **手动重试** | `POST /api/logs/{id}/retry` 经 `esb-admin` 通过内部 HTTP 调用 `esb-proxy` 的 `/internal/retry`；重放目标取自服务配置，重试生成新 `request_id`、`attempt_no + 1`；上限 5 次；含脱敏 `***` 的记录拒绝重试；同样受限流与熔断约束 |
| **入站认证** | 可选 HMAC-SHA256 签名：`X-ESB-Timestamp`（±300 秒）+ `X-ESB-Signature: sha256=<hex>`；签名覆盖方法、请求标识、系统码、服务编号、时间戳、路径、排序 Query 与请求体；配置密钥即默认强制校验 |
| **下游鉴权** | Bearer / Basic / API Key / 自定义请求头；凭据 AES-GCM 加密存储，密钥环 `ESB_CREDENTIAL_KEYS` 支持零停机轮换；管理接口只回显掩码 |
| **安全治理** | RBAC 三角色八权限；登录限流（IP+用户名、用户名跨 IP、IP 跨用户名三级）；会话令牌 SHA-256 落库；口令 PBKDF2 哈希；管理操作审计 `sys_admin_audit`；安全响应头（CSP 等）；三进程可选 TLS 1.2+；启动期安全策略检查 |
| **报文转换** | `transform_rule_json` 声明 JSON 字段映射/模板；不配置时零开销直通；拒绝来源路径前缀冲突；输出不做 HTML 转义 |
| **可观测性** | `/healthz/live`、`/healthz/ready`、`/healthz`；Prometheus `/metrics`（回环或令牌）；OpenTelemetry + OTLP HTTP trace；结构化 JSON 日志带 `request_id` 与 `trace_id` |
| **管理台** | Vue 3 单页应用：概览、系统管理、服务配置、调用日志（详情抽屉/筛选/手动重试）、账号与权限；`esb-web` 同源反代 `/api`，默认部署无需 CORS |

### 1.4 技术栈

| 层次 | 选型 | 说明 |
|---|---|---|
| 后端语言 | Go 1.22+ | 单二进制部署，原生并发 |
| Web 框架 | 标准库 `net/http` | 无第三方 Web 框架依赖 |
| 配置存储 | SQLite（`modernc.org/sqlite`） | 纯 Go 驱动，无需 CGO |
| 审计存储 | MySQL 8（`go-sql-driver/mysql v1.8.1`） | 审计与跨实例幂等占位 |
| 链路追踪 | `go.opentelemetry.io/otel v1.32.0` + OTLP HTTP | 采样由本地策略决定 |
| 前端 | Vue 3 + Vite + TypeScript + Vue Router + flatpickr | 构建产物 `web/dist` 由 `esb-web` 托管 |
| 前端运行 | Node.js 18+（CI 使用 Node 22） | `npm ci && npm run build` |
| 脚本 | PowerShell 5.1+（`scripts/deploy.ps1`） | Windows 一键构建/启停/体检 |
| CI | GitHub Actions | gofmt、vet、`go test -race`、构建、前端构建、打包 |
| 许可证 | Apache License 2.0 | 见仓库根 `LICENSE` |

### 1.5 与 v1 异步基线的关系

仓库保留了 v1 的异步消息队列基线：`cmd/forwardmq` 与 `internal/gateway`、`internal/queue`、`internal/dispatcher`、`internal/forwarder`、`internal/retry`、`pkg/contract`。这套代码仍可独立构建和运行（`POST /v1/messages` 等），但**不参与同步主链路**：

- 同步主链路只使用 `internal/syncproxy`、`internal/admin`、`internal/configstore`、`internal/auditstore` 与 `pkg/esb`、`pkg/netguard`、`pkg/password`、`pkg/secretbox`；
- 唯一被主链路复用的基线代码是 `internal/retry/circuit_breaker.go`（熔断器实现）；
- 构建脚本与 CI 仍构建 `forwardmq` 二进制，便于对照与回退，但日常部署只需要 `esb-proxy`、`esb-admin`、`esb-web` 三个进程。

### 1.6 术语表

| 术语 | 定义 |
|---|---|
| 系统标识（`system_code`） | 接入系统的唯一标识，如 `A`；同时是统一入口路径 `/Esb/Service/{system_code}` 与请求头 `X-ESB-System-Name` 的取值 |
| 服务编号（`service_id`） | 接口编号或接口服务名称，由请求头 `X-ESB-Service-Id` 传入，是路由主键之一 |
| 请求标识（`request_id`） | 请求头 `X-ESB-Request-Id` 的值；审计与幂等的主键（按系统隔离） |
| 统一入口 | `/Esb/Service/{system_code}`，A 系统唯一需要知道的地址 |
| 目标地址（`target_url`） | 配置台账中登记的 B 系统接口完整 URL（http/https） |
| 透传请求头 | 服务级白名单 `pass_through_headers`，只能收窄部署级允许范围；凭据头默认不透传 |
| 下游鉴权 | 总线访问 B 系统时使用的凭据（Bearer/Basic/API Key/自定义头），AES-GCM 加密存储 |
| 审计状态（`esb_status`） | `OK` / `REJECTED` / `UPSTREAM_ERROR` / `TIMEOUT` |
| 幂等占位（claim） | 转发前在 MySQL `esb_request_claim` 中原子占用 `(system_code, request_id)` 的行为 |
| 手动重试 | 运维在管理台对失败记录点击重试，复用原请求重放并生成新审计记录，`retry_of_request_id` 关联原记录 |
| 三进程 | `esb-proxy`（数据面）、`esb-admin`（管理面）、`esb-web`（管理台静态站 + `/api` 反代） |

---

## 2. 项目结构

### 2.1 顶层目录

```text
OpenESB/
├── .github/workflows/ci.yml      # CI：Go 检查/测试/构建 + 前端构建 + 打包
├── .gitattributes                # 统一 LF 行尾
├── .gitignore                    # 忽略 /data/ /bin/ /logs/ /run/ /web/dist/ 等
├── LICENSE                       # Apache License 2.0
├── README.md                     # 中文说明（快速上手、环境变量、升级说明）
├── README_EN.md                  # 英文说明（与中文对齐）
├── go.mod / go.sum               # Go 模块定义（module github.com/openesb/forwardmq）
├── cmd/                          # 可执行入口（4 个）
│   ├── esb-proxy/                # 数据面：同步转发引擎（:8080）
│   ├── esb-admin/                # 管理面：配置/日志/账号 API（默认 127.0.0.1:8081）
│   ├── esb-web/                  # 前端静态站 + /api 同源反代（:8082）
│   └── forwardmq/                # v1 异步队列基线（不参与同步主链路）
├── internal/                     # 业务实现（按进程/领域分包）
│   ├── syncproxy/                # 同步转发引擎：校验、转发、转换、限流、熔断、重试、审计脱敏、健康、trace
│   ├── admin/                    # 管理 API：认证、RBAC、系统/服务/日志/账号、登录限流、安全策略
│   ├── configstore/              # SQLite 配置库：系统/服务/账号/会话/管理审计
│   ├── auditstore/               # MySQL 审计库：异步队列、批量写入、幂等占位、查询
│   ├── gateway/                  # v1 基线：异步网关入口
│   ├── dispatcher/               # v1 基线：分区调度与有序提交
│   ├── forwarder/                # v1 基线：主机池、工作池、HTTP 客户端
│   ├── queue/                    # v1 基线：WAL、环形队列、检查点
│   ├── retry/                    # 熔断器（主链路复用）+ v1 退避/时间轮/DLQ
│   └── observability/            # 日志辅助（v1 基线）
├── pkg/                          # 可复用共享包
│   ├── esb/                      # 领域模型、仓库接口、权限/角色、管理审计类型
│   ├── contract/                 # v1 基线消息契约
│   ├── netguard/                 # SSRF 主机/IP 共享策略
│   ├── password/                 # PBKDF2-HMAC-SHA256 口令哈希与弱口令策略支持
│   └── secretbox/                # AES-GCM 凭据封装与密钥环（v1/v2 密文）
├── web/                          # Vue 3 管理台
│   ├── src/api/                  # HTTP 客户端、鉴权、类型、toast
│   ├── src/components/           # 日志详情抽屉、服务/系统表单弹窗、JSON 视图
│   ├── src/views/                # 登录、概览、系统、服务、日志、账号
│   ├── src/router/               # 路由与权限守卫
│   └── src/styles/               # 全局样式
├── scripts/
│   └── deploy.ps1                # Windows 一键构建/启动/体检/状态/停止
├── docs/                         # 文档（见 2.6）
├── data/                         # 运行时生成：esb_config.db（SQLite，git 忽略）
├── bin/                          # 构建产物：esb-proxy/admin/web(.exe)（git 忽略）
├── logs/                         # 运行日志：logs/esb-*.err.log / .out.log（git 忽略）
└── run/                          # PID 与启动时间签名：run/esb-*.pid（git 忽略）
```

### 2.2 可执行入口 `cmd/`

| 入口 | 二进制 | 默认监听 | 核心职责 | 主要源码 |
|---|---|---|---|---|
| `cmd/esb-proxy` | `esb-proxy` | `:8080`（`ESB_PROXY_ADDR`） | 同步转发、校验链、入站签名、限流熔断、幂等占位、审计异步写、内部重试、健康检查、指标、OTel、可选 TLS | `main.go`、`tls.go` |
| `cmd/esb-admin` | `esb-admin` | `127.0.0.1:8081`（`ESB_ADMIN_ADDR`） | 管理 API、RBAC、登录与会话、登录限流、启动期安全策略、凭据密钥初始化、过期会话清理、健康检查、OTel、可选 TLS | `main.go`、`main_test.go` |
| `cmd/esb-web` | `esb-web` | `:8082`（`ESB_WEB_ADDR`） | 托管 `web/dist`（SPA 回退）、`/api/*` 同源反代到 admin、安全响应头、健康检查、OTel、可选 TLS | `main.go`、`proxy.go`、`tls_test.go` |
| `cmd/forwardmq` | `forwardmq` | 由 v1 基线配置 | v1 异步入队基线，仅供对照/兼容 | `main.go`、`env.go`、`metrics.go` |

### 2.3 核心包 `internal/`

| 包 | 职责 | 关键文件 |
|---|---|---|
| `internal/syncproxy` | 同步转发引擎全部数据面逻辑 | `handler.go`（主流程）、`validate.go`、`forward.go`、`credential.go`、`transform.go`、`audit.go`、`masking.go`、`ratelimit.go`、`breaker.go`、`retry.go`、`internal_retry.go`、`inbound_auth.go`、`health.go`、`trace.go`、`metrics.go`、`config.go` |
| `internal/admin` | 管理 API 与安全治理 | `handler.go`、`auth.go`、`accounts_api.go`、`systems_api.go`、`services_api.go`、`service_payload.go`、`logs_api.go`、`http_retryer.go`、`login_limiter.go`、`security_policy.go`、`config.go` |
| `internal/configstore` | SQLite 配置库与迁移 | `sqlite.go`、`account.go` |
| `internal/auditstore` | MySQL 审计库与异步写 | `mysql.go`、`insert.go`、`query.go`、`async.go` |
| `internal/retry` | 熔断器（主链路）与 v1 退避/时间轮/DLQ | `circuit_breaker.go`（主链路复用）、`backoff.go`、`timing_wheel.go`、`dlq.go` |
| `internal/gateway`、`dispatcher`、`forwarder`、`queue`、`observability` | v1 异步基线 | 不参与同步主链路 |

### 2.4 共享包 `pkg/`

| 包 | 内容 |
|---|---|
| `pkg/esb` | `System`、`Service`、`CallLog`、`LogQuery`、`Account`、`Session`；`ConfigRepo`/`AuditRepo`/`RequestClaimer`/`AccountRepo` 接口；权限点 `logs:read`/`logs:retry`/`systems:read`/`systems:write`/`services:read`/`services:write`/`accounts:read`/`accounts:write` 与三种内置角色；`AdminAuditEntry`/`AdminAuditRepo` |
| `pkg/netguard` | `ValidateHost`/`IsBlockedHostname`/`IsPublicIP`：管理面保存校验与数据面转发/拨号共用同一套 SSRF 策略 |
| `pkg/password` | `Hash`/`Verify`/`VerifyDummy`：PBKDF2-HMAC-SHA256 口令哈希，存储格式 `pbkdf2-sha256$<rounds>$<salt>$<hash>`，参数边界校验 |
| `pkg/secretbox` | `Keyring`/`Box`：AES-256-GCM 加密下游凭据；`v2:<kid>:<base64(nonce||ciphertext)>` 格式以 `kid` 作 AAD；兼容旧 `ESB_CREDENTIAL_KEY` 的 v1 无前缀密文 |
| `pkg/contract` | v1 基线消息契约（主链路不使用） |

### 2.5 前端 `web/`

```text
web/src/
├── main.ts                 # 应用入口
├── App.vue                 # 布局、侧边导航（按权限显示）、顶栏
├── styles/main.css         # 全局样式变量与组件样式
├── utils.ts                # 时间/格式化等工具
├── api/
│   ├── client.ts           # fetch 封装：30s 超时、Bearer 会话、错误归一化为 ApiError、toast 提示
│   ├── auth.ts             # 会话恢复、权限判定 can()、登录/登出
│   ├── types.ts            # 前端类型（System/Service/CallLog/Permission 等）
│   └── toast.ts            # 轻提示
├── router/index.ts         # 路由表与 beforeEach 权限守卫（无会话→/login；无权限→/dashboard）
├── components/
│   ├── LogDetailDrawer.vue # 调用详情抽屉（请求/响应头、参数、报文体、耗时、重试按钮）
│   ├── ServiceFormDialog.vue # 服务新增/编辑（含鉴权、透传头、转换规则、私有网段）
│   ├── SystemFormDialog.vue  # 系统新增/编辑
│   └── JsonViewer.vue      # JSON 美观展示
└── views/
    ├── LoginView.vue       # 账号登录
    ├── DashboardView.vue   # 概览（由 logs:read 控制）
    ├── SystemsView.vue     # 系统管理
    ├── ServicesView.vue    # 服务配置（按系统筛选）
    ├── LogsView.vue        # 调用日志：筛选、分页、详情、手动重试
    └── AccountsView.vue    # 账号与权限（accounts:* 控制）
```

### 2.6 脚本、CI 与文档

| 路径 | 说明 |
|---|---|
| `scripts/deploy.ps1` | 一键脚本：构建（Go 三进程 + 前端）、启动、健康体检、失败回滚、`-Status`、`-Stop`、`-Build`、`-HealthTimeoutSec` |
| `.github/workflows/ci.yml` | Go job：`gofmt -l`、`go vet ./...`、`go test -race -count=1 ./...`、构建 4 个二进制并上传制品；Web job：`npm ci`、`npm run build`；Package job（master push）：打包 `openesb-linux-amd64.tar.gz` |
| `docs/README.md` | 文档索引与版本规范（只增不改、`<主题>-vX.Y.md`） |
| `docs/overview/` | 项目介绍与技术白皮书（本文档） |
| `docs/requirements/` | 需求文档：`requirements-v2.0.md`（历史）、`requirements-v3.0.md`（当前） |
| `docs/development/` | 设计、路线图与开发任务书（历史归档，保持原样） |
| `docs/tests/` | 单元测试、端到端回归、代码审计与修复对照报告 |

### 2.7 测试布局

Go 测试与被测代码同目录（`*_test.go`），覆盖重点：

- `internal/syncproxy/*_test.go`：校验链、转发与透传、入站签名、限流、熔断、重试、脱敏、截断、健康检查、OTel trace、配置覆盖；
- `internal/admin/*_test.go`：鉴权、RBAC、登录限流、账号保护、服务校验、SSRF、日志角色裁剪、重试映射、管理审计；
- `internal/auditstore/*_test.go`：批量写入与坏行回退、占位/reaper、失败滑动窗口、关闭刷盘；
- `internal/configstore/*_test.go`：SQLite 迁移与备份、账号会话哈希；
- `cmd/esb-*/*_test.go`：入口配置解析、TLS、健康检查包装、安全响应头、metrics 鉴权；
- `pkg/*/*_test.go`：`netguard`、`password`、`secretbox`。

---

## 3. 工作原理

### 3.1 三进程与部署拓扑

```text
                        ┌──────────────────────────── 浏览器（运维） ────────────────────────────┐
                        │  http(s)://host:8082/  页面 fetch /api/...（同源，无 CORS）            │
                        ▼                                                                        │
   A 系统 ── http(s) ──► ┌────────────────────┐      ┌───────────────────────────┐              │
   /Esb/Service/{code}   │  esb-web  :8082    │ ───► │  esb-admin  127.0.0.1:8081 │ ◄────────────┘
   三个 X-ESB-* 请求头   │ 静态资源 + SPA 回退│ /api │  管理 API、RBAC、登录限流 │
                         │ /api 反向代理      │      │  安全策略、会话清理       │
                         └────────────────────┘      └─────────┬─────────────────┘
                                                               │ 读/写同一 SQLite（WAL）
   ┌─────────────────────────────────────────────┐              ▼
   │            esb-proxy  :8080                 │      ┌────────────────────┐
   │  数据面：校验链 → 查表 → 幂等 → 限流 → 熔断  │─────►│  data/esb_config.db │
   │  → 转换 → 同步转发 → 审计 → 响应回传        │      │  SQLite（三进程共享）│
   │  内部重试 /internal/retry、/metrics、健康    │      └────────────────────┘
   └──────────┬───────────────────────┬──────────┘
              │ 同步 HTTP（透传/下游鉴权）       │ 异步批量写（有界队列）
              ▼                                ▼
      B 系统（target_url）              ┌──────────────────────┐
                                        │  MySQL  esb_call_log │
                                        │  esb_request_claim   │
                                        └──────────────────────┘
```

| 进程 | 默认监听 | 必需依赖 | 可选/降级依赖 | 故障影响面 |
|---|---|---|---|---|
| `esb-proxy` | `:8080` | SQLite 配置库、`ESB_MYSQL_DSN`（启动配置必填） | MySQL 审计库（运行期不可达仅降级告警） | 数据面中断 |
| `esb-admin` | `127.0.0.1:8081` | SQLite 配置库 | MySQL 审计读库（懒连接，不可达则 `/api/logs` 失败、`/healthz` 503）；proxy（手动重试） | 管理 API 不可用，转发不受影响；浏览器经 `esb-web` 看到 `502 ESB_50202` |
| `esb-web` | `:8082` | `web/dist` 静态产物 | `esb-admin`（`/api` 反代不可达返回 `502 ESB_50202`） | 管理台无法访问，后端转发不受影响 |

SQLite 使用 WAL 模式（`journal_mode=WAL`、`busy_timeout=5000`、`foreign_keys=ON`），三进程共享同一文件；`esb-proxy` 每次请求实时查表，配置修改无需重启即可生效。

### 3.2 同步转发主链路

```text
A 系统
  │  任意方法  http://host:8080/Esb/Service/A?biz=1
  │  X-ESB-System-Name: A
  │  X-ESB-Service-Id:  SVC_ORDER_CREATE
  │  X-ESB-Request-Id:  req-20261225-0001
  │  （可选）X-ESB-Timestamp / X-ESB-Signature
  ▼
esb-proxy Handler.ServeHTTP
  1. 读取请求体（上限 MaxBodyBytes=1MB，超限 413 / ESB_40001），构建审计草稿（默认 REJECTED）
  2. 方法校验（GET/POST/PUT/PATCH/DELETE）→ 拒绝简写请求头 → 必填请求头校验（≤128 字符）
  3. 解析路径 system_code（≤128 字符，禁止 . / ..）→ 查系统（启用）→ 校验 X-ESB-System-Name 归属
  4. 入站 HMAC 校验（如启用）→ 查服务（启用）→ 写入审计 target_url
  5. 原子幂等占位（MySQL esb_request_claim；失败即释放）
  6. 目标 URL/SSRF 校验 + 服务方法合法性校验
  7. 限流（全局 + 租户令牌桶）→ 熔断器 check（按 system_code/service_id）
  8. 请求转换（若配置 transform_rule_json）→ 更新审计报文（脱敏后）
  9. 同步转发：合并 Query、按白名单透传请求头、注入三个 X-ESB-* 头、下游鉴权、禁用重定向
 10. 读取响应（上限 1MB，超限截断并按失败处理）→ 响应转换（若配置）
 11. 记录审计（状态 OK / UPSTREAM_ERROR / TIMEOUT、状态码、耗时、错误）
 12. 成功时完成占位（OK）；回传 B 的状态码、响应头、响应体，附加 X-ESB-Request-Id
  ▼
B 系统 target_url
```

关键语义：

- **同步**：A 等待 B 的响应；超时取 `min(service.timeout_ms, ESB_REQUEST_TIMEOUT_MS)`，默认 `10000ms`，上限 `300000ms`。
- **不自动重试**：B 返回非 2xx、超时或网络失败，只记录并回传，不会自动发起第二次调用。
- **状态映射**：B 返回 2xx → `OK`；B 返回非 2xx → `UPSTREAM_ERROR`（B 的状态码与响应体原样透传）；连接失败/超时统一返回 `502 ESB_50201`，审计区分 `TIMEOUT` 与 `UPSTREAM_ERROR`；响应体超限截断同样按 `502 ESB_50201` 处理，避免把不完整数据当成功返回。
- **响应头**：除逐跳头等由 `copyResponse` 处理外，附加 `X-ESB-Request-Id`。

### 3.3 校验顺序与拒绝语义

拒绝按以下顺序短路，且每一次拒绝都会写入一条 `REJECTED` 审计并计入 `esb_reject_total{code}`：

| 顺序 | 校验 | 失败结果 |
|---|---|---|
| 1 | 请求体读取与大小（> `ESB_MAX_BODY_BYTES`） | `413 ESB_40001`（读失败 `400`） |
| 2 | HTTP 方法（GET/POST/PUT/PATCH/DELETE） | `405 ESB_40001` |
| 3 | 拒绝简写头：`X-Request-Id`、`Request-Id`、`X-System-Name`、`System-Name`、`X-Service-Id`、`Service-Id` | `400 ESB_40001`（提示正确头名） |
| 4 | 必填头 `X-ESB-System-Name`、`X-ESB-Service-Id`、`X-ESB-Request-Id`（非空且 ≤128 字符） | `400 ESB_40001` |
| 5 | 路径 `system_code` 合法 | `404 ESB_40401` |
| 6 | 系统存在且启用 | `404 ESB_40401` |
| 7 | `X-ESB-System-Name` 与路径系统为同一系统 | `403 ESB_40301` |
| 8 | 入站 HMAC 签名（启用时） | `401 ESB_40101` |
| 9 | 服务存在且启用 | `404 ESB_40401` |
| 10 | 幂等占位（已成功或占位冲突） | `409 ESB_40901`；占位查询异常 `500 ESB_50001` |
| 11 | 目标 URL / SSRF / 服务方法合法 | `404 ESB_40401` |
| 12 | 全局限流或租户限流 | `429 ESB_42901` + `Retry-After` |
| 13 | 熔断器打开 | `503 ESB_50301` |
| 14 | 请求转换失败 | `500 ESB_50001` |
| 15 | 上游不可达 / 超时 / 响应截断 | `502 ESB_50201` |
| 16 | 响应转换失败 | `500 ESB_50001` |

错误响应统一为：

```json
{"code":"ESB_40301","message":"system header does not match path system","request_id":"req-20261225-0001"}
```

并附带响应头 `X-ESB-Request-Id`。

### 3.4 路由与下游调用

- **目标地址**：`target_url` 必须为 http/https、含主机名、不含用户信息（`user:pass@`）。
- **Query 合并**：目标 URL 自带的 Query 与入站 Query 合并；同名参数下**目标 URL 中固定的参数优先**（`mergeQuery` 语义）。
- **请求头**：
  - 始终不透传：`Host`、`Content-Length`、`Connection`、`Proxy-Connection`、`Proxy-Authorization`、`Proxy-Authenticate`、`Keep-Alive`、`Transfer-Encoding`、`Upgrade`、`TE`、`Trailer`、`Baggage` 与全部 `X-ESB-*`；逐跳头由 `connectionHeaderNames` 识别；
  - 服务配置了 `pass_through_headers` 时，仅白名单内的请求头可透传；
  - 未配置任何白名单时，普通请求头默认透传，但凭据类头（`Authorization`、`Cookie`、`X-Api-Key`、`X-Auth-Token`、`X-CSRF-Token`、`Proxy-Authorization`）**不默认透传**，必须在白名单显式声明；
  - 出站固定写入 `X-ESB-Request-Id`、`X-ESB-System-Name`、`X-ESB-Service-Id`（并删除历史 `Service-Id`）；
  - 启用 OTel 时注入 W3C `traceparent`，不传播 `baggage`。
- **下游鉴权**：`none`/`bearer`/`basic`/`api_key`/`custom_header`；凭据解密失败或缺失时转发失败；总线配置的凭据始终覆盖调用方同名头，调用方无法伪造下游身份。
- **HTTP 客户端**：按目标 `scheme://host`（区分是否允许私网）缓存 `http.Client` 与连接池（`MaxIdleConnsPerHost=64`、`MaxConnsPerHost=128`、连接超时 3s、响应头超时 5s、TLS 握手 5s、空闲连接 90s）；**禁止跟随重定向**（`CheckRedirect` 返回 `http.ErrUseLastResponse`），3xx 原样回传调用方。
- **SSRF 防护**：`ESB_STRICT_SSRF=true`（默认）时，保存阶段与运行阶段都校验主机；运行时在自定义 `DialContext` 中对域名解析出的每个 IP 做判定（DNS rebinding 防护），并禁用环境代理；逐服务可勾选 `allow_private_target` 放行 RFC1918/IPv6 ULA，`localhost`、链路本地与云元数据地址始终拒绝。

### 3.5 幂等与原子去重

```text
请求 → ClaimRequest(system_code, request_id)
        ├─ INSERT esb_request_claim ... 'CLAIMED' 成功  → claimed=true，继续转发
        ├─ 唯一键冲突(1062)                            → claimed=false → 409 ESB_40901
        └─ 其他数据库错误                               → fail-open（返回 claimed=true）并 dedupFallbacks+1

转发结束：
  ├─ 成功（B 2xx） → CompleteRequest(status="OK")        （占位保留，后续同 request_id 409）
  ├─ 失败（任何异常/非 2xx/超时/拒绝/转换失败） → defer ReleaseRequest（删除占位，允许人工重试）
  └─ 进程崩溃留下 CLAIMED → 后台 reaper 每分钟删除 updated_at > 15 分钟的 CLAIMED 行
```

- 幂等键是 `(system_code, request_id)` 联合主键，不同系统的相同 `request_id` 互不干扰。
- 占位查询超时 200ms；MySQL 不可达时 fail-open，不阻断转发，并累计 `esb_dedup_fallback_total` 与 ready 的 `dedup_fallbacks`。
- 仓储未实现 `RequestClaimer` 时（理论上仅测试替身），退回 `ExistsSuccessfulRequest` 回查 `esb_status='OK'` 的历史记录。
- 手动重试生成新的 `request_id`，不参与 claim 占位，因此同一原请求可以多次人工重放，但受 5 次尝试上限约束。

### 3.6 限流与熔断

**限流（令牌桶）**

- 两个维度：`ESB_GLOBAL_QPS`（全局）与 `ESB_TENANT_QPS`（单租户）。租户键 `tenantKey = system_code + "/" + service_id`，租户桶用 LRU 限制在 `ESB_RATE_LIMIT_TENANTS`（默认 4096）个。
- 阈值 `0` 表示该维度不启用；两者均为 0 时完全旁路。
- 被拒绝时计算建议等待秒数写入 `Retry-After`，返回 `429 ESB_42901`。

**熔断（按服务隔离）**

- `ESB_CIRCUIT_ERROR_RATE > 0` 时启用（如 `0.5`）。
- 统计窗口为固定时间桶（默认窗口 10s，60 个桶），最小样本 `ESB_CIRCUIT_MIN_SAMPLES`（默认 10），冷却 `ESB_CIRCUIT_COOLDOWN_SEC`（默认 30s），半开探测数 `ESB_CIRCUIT_PROBES`（默认 3）。
- 状态机：

```text
Closed ──(窗口内样本≥min_samples 且错误率≥阈值)──► Open
Open   ──(冷却时间到)──► HalfOpen ──(全部 probes 成功)──► Closed
                                  └─(任一 probe 失败)──► Open
```

- 计入口径：仅上游 5xx、超时、网络错误算失败；业务 4xx 记为成功（`statusCode < 500`）；请求转换失败不进入熔断统计，响应转换失败也不计入；被熔断拒绝（`503 ESB_50301`）不计入熔断样本。
- 熔断键与限流租户键一致，跨系统同名服务互不影响；手动重试使用相同键，同样受限流与熔断约束。

### 3.7 手动重试链路

```text
运维（浏览器） POST /api/logs/{id}/retry
   │  （经 esb-web 反代到 esb-admin；需要 logs:retry 权限）
   ▼
esb-admin handler.handleLogs
   ├─ 读取审计记录（GetByID）；不存在 → 404 NOT_FOUND
   ├─ 记录 esb_status == OK → 409 RETRY_NOT_ALLOWED
   ├─ HTTPRetryer.Retry：POST {ESB_PROXY_URL}/internal/retry，头 X-Internal-Token，
   │   body 为原查询到的那条 CallLog JSON（响应体最多读取限制、不跟随重定向、30s 超时）
   ▼
esb-proxy internalRetryHandler（仅当 ESB_INTERNAL_TOKEN 非空时注册；token 为空直接 503 ESB_50302）
   ├─ 常量时间比较 X-Internal-Token；不匹配 → 401 ESB_40101
   ├─ 解析 CallLog（≤1MB）→ Handler.Retry
   ▼
Retry(ctx, old)
   ├─ AttemptNo ≥ 5 → 拒绝
   ├─ 历史记录含脱敏 "***"（请求头/Query 参数/命中的 JSON 字段）→ 409 RETRY_NOT_ALLOWED
   ├─ 重新查系统与服务（须启用）；目标地址一律取 service.TargetURL（忽略记录里的 target_url）
   ├─ 限流 / 熔断（同一租户键）
   ├─ 生成新 request_id（UUIDv7 风格，16 字节随机 + 毫秒时间戳）
   ├─ 重建请求：原头（值为 *** 的头跳过）、原 Query、原请求体（按 ESB_MAX_BODY_BYTES 校验）
   ├─ 走与主链路相同的 forward（透传规则、下游鉴权、目标校验、超时）
   ├─ 写入新审计记录：retry_of_request_id=原 request_id，attempt_no=原+1，报文体与参数脱敏
   └─ 返回新记录；失败时也写审计，并返回错误
   ▼
esb-admin 写入管理审计 log.retry → 201 返回新 CallLog；失败映射为 502 RETRY_FAILED（细节只写日志）
```

要点：重试是“重放业务请求”，不是“自动重试”。它不经过 claim 占位，生成的新 `request_id` 可用于在日志页追踪；原记录保留。

### 3.8 异步审计链路

```text
主链路/重试/拒绝路径 → Insert(call)
   │  审计字段已脱敏：
   │   - 请求/响应头按 SensitiveHeaders 掩码为 "***"
   │   - Query 参数按 ESB_AUDIT_MASK_FIELDS 掩码
   │   - JSON 报文字段按同一字段表掩码；文本存原文，二进制存 "base64:<...>"
   │   - src_path 按 rune 截断 512 字符，避免毒化批量写入
   ▼
AsyncStore.Insert（非阻塞）
   ├─ 入队成功 → 返回
   └─ 队列满 → 丢弃并计数 dropped（同时计入 60s 失败窗口）→ 不阻塞转发
   ▼
worker（默认 2 个）
   ├─ 攒批（BatchSize=64）或每 FlushInterval=200ms 刷盘
   ├─ 批量 INSERT esb_call_log
   │    ├─ 成功 → written += 行数
   │    └─ 失败 → 逐条 Insert 回退，隔离坏行（H1 修复），按实际成功/失败计数
   ├─ 失败记录写入 60×1s 环形桶，供 /healthz/ready 的 audit_failures_window 使用
   └─ 进程优雅退出（Close）时先 cancel，再用独立 context 刷完残留批次
   ▼
MySQL esb_call_log
```

- 审计库连接是懒加载（`sql.Open` 不立即拨号）；`esb-proxy` 启动时即使 MySQL 不可达也能启动并转发，只是 `degraded=true`。
- 启动时 `Initialize` 逻辑在首次刷盘阶段确保 `esb_call_log` 与 `esb_request_claim` 存在，并将旧版 `esb_request_claim.system_code` 从窄列自动扩宽到 128。
- `ESB_ALLOW_NO_AUDIT=true` 且 `ESB_MYSQL_DSN` 为空时，`esb-proxy` 使用 noop 审计：审计与幂等保护关闭，`/healthz/ready` 返回 `audit_disabled: true`、`degraded: true`，`/metrics` 输出 `esb_audit_disabled 1`。

### 3.9 管理面鉴权与权限

```text
请求 → esb-admin
  ├─ 优先：Authorization: Bearer <session-token>
  │     └─ 以 SHA-256(token) 查 sys_account_session → 过期/账号停用则删除并拒绝
  │        → 取账号角色的权限集合
  ├─ 其次：X-Admin-Token 或 Authorization: Bearer <ESB_ADMIN_TOKEN>（常量时间比较）
  │     └─ 超级管理员：拥有全部权限，绕过 RBAC 与登录限流
  └─ 都没有 → 401 UNAUTHORIZED（无开放模式；未配置任何凭据时全部拒绝）
  ▼
permissionForPath(path, method) → requirePermission(...) → 具体 handler
```

- 会话令牌：32 字节随机 → Base64URL；落库仅存 SHA-256 摘要；有效期 12 小时；后台启动即清理一次过期会话，此后每小时清理。
- 登录失败限流（`esb-admin` 进程内存）：按 `(客户端IP, 用户名)` 默认 60 秒 5 次；同一窗口内另有“用户名跨 IP 20 次”“IP 跨用户名 50 次”的全局上限；成功登录清零；超限 `429 TOO_MANY_ATTEMPTS` + `Retry-After`。客户端 IP 解析遵循 `ESB_TRUSTED_PROXIES`（默认只信任回环代理）。
- 账号口令：PBKDF2-HMAC-SHA256；运行时强制 12–1024 字符且不在常见弱口令表；登录时对不存在的账号执行 dummy 校验，消除计时侧信道。
- 角色权限矩阵：

| 权限点 | admin | operator | viewer |
|---|---|---|---|
| `logs:read`（概览、日志列表/详情） | ✅ | ✅ | ✅（仅白名单字段） |
| `logs:retry`（手动重试） | ✅ | ✅ | ❌ |
| `systems:read` | ✅ | ✅ | ✅ |
| `systems:write` | ✅ | ✅ | ❌ |
| `services:read` | ✅ | ✅ | ✅ |
| `services:write` | ✅ | ✅ | ❌ |
| `accounts:read` | ✅ | ❌ | ❌ |
| `accounts:write` | ✅ | ❌ | ❌ |

- `viewer` 的日志列表与详情只返回白名单字段：`id`、`request_id`、`system_code`、`service_id`、`http_method`、`resp_status`、`esb_status`、`duration_ms`、`attempt_no`、`created_at`、`retry_of_request_id`；不包含请求/响应头、参数、报文、`target_url`、`src_path`、`error_msg`。

### 3.10 前端同源访问

- 浏览器只访问 `esb-web`（`:8082`）。页面内所有请求走相对路径 `/api/...`，由 `esb-web` 反向代理到 `esb-admin`（`ESB_ADMIN_UPSTREAM`，默认 `http://127.0.0.1:8081`）。
- 因此默认部署**无需 CORS、无需 `VITE_API_BASE`**；只有把 `web/dist` 放到其他站点且不经过 `esb-web` 时，才需在构建期设置 `VITE_API_BASE`。
- `esb-web` 反代保留 `X-Forwarded-*`；`esb-admin` 依据 `ESB_TRUSTED_PROXIES` 采信回环代理的 `X-Forwarded-For` 以识别真实客户端 IP。
- 前端会话令牌存放在浏览器 `localStorage`（键 `openesb.session`）；当前已知局限见 7.9。

---

## 4. 代码实现

### 4.1 `cmd/esb-proxy`（数据面入口）

启动顺序：

1. 初始化 JSON 日志（输出到 stderr，`logs/esb-proxy.err.log`）。
2. `syncproxy.InitTracer(TraceConfigFromEnv("esb-proxy"))`：按 `ESB_OTEL_ENABLED` 决定是否启用 OTLP HTTP trace；失败只告警不阻断启动。
3. `configstore.NewSQLite(...)`：SQLite 打不开或 schema 初始化失败 → 直接退出（数据面强依赖配置库）。
4. `resolveAuditRepo(cfg, logger)`：
   - `ESB_MYSQL_DSN` 为空且未显式设置 `ESB_ALLOW_NO_AUDIT=true` → 报错 `MySQL audit DSN is required; set ESB_MYSQL_DSN or ESB_ALLOW_NO_AUDIT=true for explicit degradation` 并退出（fail-closed；见 5.10 的 A-03 说明）；
   - 显式 `ESB_ALLOW_NO_AUDIT=true` → 使用 `noopAuditRepo`，打印 WARN，`syncproxy.SetAuditDisabled(true)`；
   - 配置了 DSN → `auditstore.NewAsync(AsyncConfig{DSN, QueueSize, BatchSize, FlushInterval})`，并 `defer Close()`。
5. `newHandler(cfg, cfgRepo, auditRepo, asyncStore)` 组装路由：

| 路由 | 处理器 | 说明 |
|---|---|---|
| `/Esb/Service/` | `syncproxy.Handler` | 同步转发主入口 |
| `/internal/retry` | `syncproxy.NewInternalRetryHandler(proxy, token)` | **仅当 `ESB_INTERNAL_TOKEN` 非空时注册**；为空时返回 404 |
| `/healthz/live` | `syncproxy.LiveHandler("proxy")` | 恒定 200（无 IO） |
| `/healthz/ready` | `syncproxy.ReadyHandler` + `ProxyReadyCheck` | SQLite + 审计失败窗口 + OTel 指标 |
| `/healthz` | 内联处理器 | 兼容旧探针：输出 `status/sqlite/role/audit_async`，SQLite 失败返回 503；无审计存储时标 `degraded:true`、`audit_disabled:true` |
| `/metrics` | `newMetricsHandler(cfg.MetricsToken)` | 回环来源直接放行；否则要求 `X-Metrics-Token` 或 `Authorization: Bearer`（常量时间比较）；失败 403 `FORBIDDEN` |

6. `http.Server` 参数：`ReadHeaderTimeout=5s`、`ReadTimeout=10s`、`WriteTimeout=转发超时+5s`、`IdleTimeout=90s`；收到 SIGINT/SIGTERM 后 15 秒优雅关闭；TLS 证书变量 `ESB_PROXY_TLS_CERT`/`ESB_PROXY_TLS_KEY` 同时设置时启用 TLS（最低 TLS 1.2）。

### 4.2 `cmd/esb-admin`（管理面入口）

1. 初始化日志与 OTel（`TraceConfigFromEnv("esb-admin")`）。
2. 打开 SQLite 配置库（失败退出）。
3. 配置了 `ESB_MYSQL_DSN` 时用 `auditstore.NewLazyMySQL` 创建审计读仓储：**懒连接**，不在此阶段 ping/建表，MySQL 不可达不阻断启动；未配置则 `auditRepo=nil`（日志接口返回 `503 REPOSITORY_UNAVAILABLE`，`/healthz` 报 `mysql:false`）。
4. 组装处理器链（由内到外）：
   `admin.NewHandlerWithAccounts(AdminConfig{APIToken, StrictSSRF, DisableStatic:true}, cfgRepo, auditRepo, cfgRepo, NewHTTPRetryer(ProxyURL, InternalToken))`
   → `syncproxy.HealthRoutes(..., "admin", AdminReadyCheck(cfgRepo, auditRepo))`
   → `admin.SecurityHeaders(...)`（让 `/healthz*` 也带安全响应头）
   → `syncproxy.TraceMiddleware(..., "Esb/Admin/HTTP")`。
5. `ensureBootstrapAccount`：当配置库无任何账号且提供了 `ESB_ADMIN_USERNAME` / `ESB_ADMIN_PASSWORD` 时，创建启用状态的初始管理员（口令需通过强度策略）；否则跳过（已有账号时不覆盖口令）。
6. 启动后台 `runSessionPurger`：启动即清理一次过期会话，之后每小时一次（`sessionPurgeInterval = time.Hour`）。
7. `admin.ApplySecurityPolicy(...)`：按 `ESB_SECURITY_POLICY`（`warn|fail|off`，默认 `warn`）执行启动期检查；`fail` 模式下发现弱口令/弱令牌/弱凭据密钥/缺少管理凭据/放宽 SSRF 会在监听前退出。
8. `http.Server`：`ReadHeaderTimeout=5s`、`ReadTimeout=10s`、`WriteTimeout=60s`（高于重试客户端 30 秒超时）、`IdleTimeout=90s`；监听默认 `127.0.0.1:8081`；可选 TLS（`ESB_ADMIN_TLS_CERT`/`ESB_ADMIN_TLS_KEY`）。

### 4.3 `cmd/esb-web`（管理台网关）

1. 初始化日志与 OTel（`TraceConfigFromEnv("esb-web")`）。
2. 读取 `ESB_WEB_ADDR`（默认 `:8082`）、`ESB_WEB_DIR`（默认 `./web/dist`）、`ESB_ADMIN_UPSTREAM`（默认 `http://127.0.0.1:8081`）。`ESB_ADMIN_UPSTREAM` 为空或 `off` 时不启用反代；反代目标必须是 http/https、含主机、无凭据/查询串/片段/路径，否则启动失败。
3. 组装处理器：`TraceMiddleware(securityHeaders(HealthRoutes(newWebHandler(...), "web", WebReadyCheck(dir))))`。
4. `newWebHandler`：
   - `/api` 或 `/api/` 前缀 → `httputil.ReverseProxy`（`Rewrite` 中 `SetURL(target)` + `SetXForwarded()`；拨号 5s、响应头 30s、空闲 64/主机、空闲连接 90s）；后端不可达时 `ErrorHandler` 返回 `502 {"code":"ESB_50202","message":"admin upstream unavailable"}`；
   - 其余路径 → 静态文件处理器：仅接受 GET/HEAD；`filepath.Clean` 后做 `Rel` 越界检查（防止目录穿越）；命中文件直接 `ServeFile`，未命中回退 `index.html`（SPA 路由）。
5. `securityHeaders`：所有响应（静态、反代、错误）附加 `X-Content-Type-Options: nosniff`、`X-Frame-Options: DENY`、`Referrer-Policy: no-referrer`、`Content-Security-Policy: default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'`；TLS 下追加 HSTS。
6. `http.Server`：`ReadHeaderTimeout=5s`、`WriteTimeout=60s`、`IdleTimeout=90s`；可选 TLS（`ESB_WEB_TLS_CERT`/`ESB_WEB_TLS_KEY`）。

### 4.4 `internal/syncproxy`（同步转发引擎）

| 文件 | 职责与关键点 |
|---|---|
| `handler.go` | `Handler` 结构（cfg、cfgRepo、auditRepo、transportPool、rateLimiter、serviceBreakers）；`ServeHTTP` 完整校验链与转发编排；`reject` 写审计+指标+日志；`insertAudit` 使用 2s 超时的独立 context；`serviceTimeout` 回退与截断；`readLimited` 限制读取 `MaxBodyBytes+1`；`truncateRunes` 512 字符截断 `SrcPath` |
| `validate.go` | `validateRequiredHeaders`（三头非空且 ≤128 字符）；`rejectAbbreviatedHeaders`（拒绝 6 种简写并提示正确头名）；`systemCodeFromPath`（前缀、非空、≤128、不含 `/`、禁止 `.`/`..`）；`supportedMethod`；`validateTarget`（http/https、无用户信息、SSRF 委托 `netguard.ValidateHost`） |
| `forward.go` | `transportPool`：按 `scheme://host` + 是否允许私网缓存 `http.Client`；严格 SSRF 下自定义 `DialContext`（解析后逐 IP 判定、禁用环境代理）并禁用重定向；`mergeQuery`（下游固定 Query 参数优先）；`allowedOutboundHeader`（逐跳头/`baggage`/`X-ESB-*` 永不透传；服务白名单优先；无白名单时凭据头默认拦截）；`applyDownstreamAuth`（none/bearer/basic/api_key/custom_header；总线凭据覆盖调用方同名头）；`copyResponse` 回传响应 |
| `credential.go` | 通过 `secretbox` 解密 `AuthCredential`；`sync.Once` 读取密钥环境变量（命中后缓存，轮换需重启 proxy）；解密失败给出提示 `ESB_CREDENTIAL_KEY`/`ESB_CREDENTIAL_KEYS` |
| `transform.go` | `transformJSON`：只处理 JSON 内容类型（或可解析 JSON），按 `request_map`/`response_map` 做点路径映射与模板替换；`json.Encoder.SetEscapeHTML(false)`；源路径前缀冲突在保存阶段已拒绝 |
| `audit.go` | `auditHeaders`（按 `SensitiveHeaders` 掩码为 `***`）；`encodeBody`（UTF-8 文本原样存，二进制存 `base64:<...>`）；`decodeBody` 对应解码 |
| `masking.go` | `matchesAuditMaskField`（大小写不敏感子串匹配）；`maskAuditBody`（遍历 JSON 对象/数组掩码命中字段）；`maskAuditParams`（Query 参数值掩码）；常量 `auditMaskValue="***"`；字段表来自 `ESB_AUDIT_MASK_FIELDS`（默认 8 项） |
| `ratelimit.go` | 全局令牌桶 + 租户令牌桶（LRU 上限 `ESB_RATE_LIMIT_TENANTS`）；`allow(tenant, now)`；`retryAfterSeconds` 计算 |
| `breaker.go` | `serviceBreakers`：按租户键维护独立 `retry.CircuitBreaker`；`allow(key)` / `record(key, success)` |
| `retry.go` | `Handler.Retry`：`maxRetryAttempts=5`；`recordContainsMaskedData`（头/Query/JSON 字段含 `***`）；重查系统与服务；共享限流熔断；生成新 `request_id`；目标取 `service.TargetURL`；重建请求并复用 `forward`；写新审计并返回 |
| `internal_retry.go` | `NewInternalRetryHandler`：空 token → `503 ESB_50302`（直接构造时的兜底）；`X-Internal-Token` 常量时间比较；解析体 ≤1MB；错误语义映射（脱敏拒绝 → 409 `RETRY_NOT_ALLOWED`，其他 → 502 `ESB_50201`，细节只写日志） |
| `inbound_auth.go` | `DataAuthConfigFromEnv`（`ESB_DATA_AUTH_SECRET` / `ESB_DATA_AUTH_REQUIRED`，未设置时由密钥推导）；`deriveDataAuthKey = HMAC-SHA256(secret, system_code)`；`inboundSignaturePayload`（8 段 `\n` 连接）；`authenticateInbound`（时间窗 ±300s、`sha256=<hex>`、`hmac.Equal`） |
| `health.go` | `LiveHandler`、`ReadyHandler`、`HealthRoutes`；`ProxyReadyCheck`（SQLite、审计队列、60s 失败窗口、去重降级、OTel 失败/丢弃、`degraded`）；`AdminReadyCheck`（SQLite 必需，MySQL 仅 `degraded`）；`WebReadyCheck`（`index.html` 存在） |
| `trace.go` | `InitTracer`/`ShutdownTracer`；`TraceConfigFromEnv`（`ESB_OTEL_ENABLED`/`ENDPOINT`/`SERVICE_NAME`/`SAMPLE_RATE`，本地采样策略）；`TraceMiddleware`（`statusRecorder` 实现 `Unwrap/Flush/Hijack`，≥400 标错误）；`StartServiceSpan`（固定 span 名 `Esb/Service`，受限属性）；`ExtractTraceContext`/`InjectTraceHeaders`（只传播 `traceparent`）；`ExportFailureCount`/`DroppedSpanCount` |
| `metrics.go` | 计数器/摘要的内存实现与 `WritePrometheus` 文本输出；`SetAuditDisabled`；`SetDedupFallbackSource` |

`HandlerConfig.withDefaults()` 的默认值：`MaxBodyBytes=1MiB`、`MaxTimeoutMS=30000`、`ConnectTimeout=3s`、`ResponseHeaderTimeout=5s`、`RateLimitTenants=4096`、`SensitiveHeaders` 10 项（`Authorization`、`Cookie`、`X-Api-Key`、`Set-Cookie`、`Proxy-Authorization`、`X-CSRF-Token`、`X-Auth-Token`、`X-ESB-Signature`、`X-Internal-Token`、`X-Admin-Token`）、`AuditMaskFields` 从 `ESB_AUDIT_MASK_FIELDS` 读取（默认 `password,token,secret,api_key,card_no,id_card,mobile,phone`）、`Logger` 为 JSON slog（`ts` 键替代 `time`）、`DataAuth` 从环境变量读取。

**报文转换（`transform_rule_json`）结构**：

```json
{
  "request_map":  { "orderId": "data.order_id", "channel": "const:OPENESB" },
  "response_map": { "data.order_id": "orderId" }
}
```

- 仅接受 `request_map`、`response_map` 两个键（严格解码，未知字段拒绝）；两者不能同时为空；
- 键为“来源点路径”，值为“目标点路径”或 `const:` 开头的常量；
- 来源路径不得互为前缀（例如 `a` 与 `a.b` 同时出现会被拒绝）；
- 规则在保存/修改服务时校验，非法规则无法入库；未配置时直通，不解析请求体。

### 4.5 `internal/auditstore`（MySQL 审计库）

| 文件 | 职责与关键点 |
|---|---|
| `mysql.go` | `NewMySQL`（ping + 建表 + 迁移）与 `NewLazyMySQL`（仅 `sql.Open`，不 ping，供 admin 使用）；`auditSchema` 建 `esb_call_log`；`requestClaimSchema` 建 `esb_request_claim`；`ensureRequestClaimSystemCode` 通过 `information_schema.COLUMNS` 检测 `system_code` 宽度 <128 时执行 `ALTER TABLE ... MODIFY COLUMN system_code VARCHAR(128) NOT NULL`；`ClaimRequest`、`CompleteRequest`、`ReleaseRequest`、`ReapStaleClaims`、`Ping`、`Close` |
| `insert.go` | 单条 `Insert`：请求头/参数 JSON 序列化（nil 归一为 `{}`/`[]`），`resp_headers_json` 为空时存 NULL，`resp_status` 为 0 时存 NULL，`created_at` 毫秒转 UTC；返回自增 ID |
| `query.go` | `callLogSelect` 19 列（含 `TIMESTAMPDIFF` 把 `DATETIME(3)` 转为毫秒时间戳）；`GetByID`；`ExistsSuccessfulRequest`（`esb_status='OK'`）；`Query`：页码归一（最小 1）、页大小 1–100、`COUNT(*)` + `ORDER BY id DESC LIMIT ? OFFSET ?`；`buildLogWhere` 支持时间/系统/服务/请求标识/状态过滤；`scanCallLog` 解析 JSON 头与参数，响应头允许 `null` |
| `async.go` | `AsyncStore`：`NewAsync`（校验 DSN、`sql.Open` 懒连接、连接池 16/8、启动 `Workers`=2 个 worker 与 reaper 协程）；`Insert` 非阻塞入队，满队列丢弃并计 `dropped`；worker 按 `BatchSize`/`FlushInterval` 批量写，批量失败逐条回退；`flushBatch` 首次调用确保表结构存在；`recordFailuresAt` 60 个 1 秒桶；`RecentFailures(window)`；`ClaimRequest`/`CompleteRequest`/`ReleaseRequest` 200ms 超时 + 失败计数 `dedupFallbacks`；`reapClaimsLoop`（默认每 1 分钟清理 15 分钟前的 `CLAIMED`，单次 5s 超时）；`Close`（cancel → 等待 worker/reaper → 关闭 DB，期间 worker 用独立 context 刷完剩余批次） |

批量写入的坏行隔离：批量 `INSERT` 失败时，按行逐条 `Insert`，成功/失败分别计数（单行失败只计 1），从而避免一条超长或非法数据把整批审计记录毒化丢弃。

### 4.6 `internal/configstore`（SQLite 配置库）

- `sqlite.go`：`NewSQLite` 创建目录（`0700`）、`sql.Open("sqlite", path)`、单连接（`SetMaxOpenConns(1)`/`SetMaxIdleConns(1)`）；初始化 PRAGMA（WAL、`busy_timeout=5000`、外键）；依次执行 `ensureSystemSchema`、`ensureServiceSchema`、`ensureAccountSchema`、`ensureAdminAuditSchema`。
- **系统表迁移（M7）**：旧库存在 `sys_system.system_name` 列时，先 `VACUUM INTO` 备份到 `<db>.pre-migration.bak`（若已存在则附加时间戳，不覆盖），关闭外键后在事务内重建表并把 `system_name` 折叠进 `description`、删除旧列，提交后恢复外键并校验；失败回滚并拒绝启动。
- **服务表增量列**：`ensureServiceSchema` 为旧库补齐 `description`、`pass_through_headers`、`auth_type`、`auth_username`、`auth_header_name`、`auth_credential`、`allow_private_target`。
- 系统/服务的 CRUD 与查询：唯一键冲突映射为 `esb.ErrDuplicate`，不存在映射为 `esb.ErrNotFound`，删除仍有服务的系统返回 `esb.ErrSystemHasServices`（API 层映射为 409 `SYSTEM_HAS_SERVICES`）；写入时填充毫秒时间戳，更新时间由仓储维护。
- 管理审计：`InsertAdminAudit`（`detail` 截断 8192 字节）、`ListAdminAudit`（倒序，默认/上限 100/500）。
- `account.go`：账号与会话 CRUD；`hashSessionToken` 将原始令牌 SHA-256 后以十六进制存 `sys_account_session.token`；`PurgeExpiredSessions` 删除 `expires_at <= now` 的会话。

### 4.7 `internal/admin`（管理 API）

| 文件 | 职责与关键点 |
|---|---|
| `handler.go` | `handler` 字段（cfg、cfgRepo、auditRepo、accountRepo、retryer、sealer、loginLimiter）；`NewHandlerWithAccounts` 初始化 sealer（`secretbox.FromEnv()` 失败只记错误，保存凭据时会失败）；路由分发 `handleAPI`；`handleHealth`（`/healthz` 返回 `status/sqlite/mysql`，任一不可用 503）；`securityHeaders` 中间件与 `SecurityHeaders` 导出；`auditAdmin` 尽力而为写 `sys_admin_audit`（2s 超时，失败仅告警） |
| `auth.go` | `principal`（账号主体或 `staticToken` 超管）；`authenticate`：先 Bearer 会话（哈希查库、过期删除、账号停用删除），再 `X-Admin-Token`/Bearer admin token（常量时间比较）；无凭据一律失败（fail-closed）；`requirePermission` 401/403；`sessionTTL=12h`、`sessionTokenBytes=32` |
| `accounts_api.go` | `/api/auth/login`（限流→查账号→不存在时 `VerifyDummy`→`password.Verify`→签发会话）、`/api/auth/logout`、`/api/auth/session`、`/api/auth/roles`、`/api/accounts` CRUD；`accountInput.Enabled` 为 `*bool`（更新省略继承原值、创建默认 true）；`password` 留空保持原值；密码/角色/停用触发会话撤销；`LAST_ADMIN`、`SELF_ACCOUNT` 保护；`ValidatePasswordStrength`（12–1024 字符、弱口令表、非空/长度校验） |
| `systems_api.go` | `/api/systems` 列表/新增/更新/删除；`validSystem`（1–128 字符；仅 `[A-Za-z0-9._-]`；拒绝 `.`/`..`；描述 ≤4096 且为合法 UTF-8）；`decodeJSON`（`MaxBytesReader` 1MB、`DisallowUnknownFields`、仅允许单个 JSON 值）；`mapRepoError`（重复 409 `DUPLICATE`、系统有服务 409 `SYSTEM_HAS_SERVICES`、不存在 404 `NOT_FOUND`、其他 500 `INTERNAL`） |
| `service_payload.go` | `serviceInput`（入参，含明文 `auth_credential`）与 `serviceView`（出参，仅 `auth_credential_set`/`auth_credential_mask`）；`normalize`（去空白、方法大写、鉴权类型小写、透传头去空/去重大小写不敏感）；`validAuthType`/`validAuthFields`/`validPassThroughHeaders`（拒绝非法头名、`x-esb-*` 与逐跳头）/`validHeaderName` |
| `services_api.go` | `/api/services` 列表（`system_id` 过滤）/新增/更新/删除；`buildService`（`existing` 保留创建时间与旧密文；输入凭据非空时 `sealer.Seal` 加密；加密器未配置返回错误）；`validService`（长度、超时 1–300000、方法集合、鉴权组合、透传头、URL 结构、`netguard.ValidateHost`、转换规则结构与来源前缀冲突）；`POST` 校验失败统一 400 `invalid service` |
| `logs_api.go` | `viewerAllowedLogFields` 白名单；`viewerOnlyLogs` 判断调用方是否仅 viewer；`handleLogs`：列表筛选/分页校验（`page≥1`、`1≤page_size≤100`），`viewer` 输出裁剪；详情；重试：已成功 409 `RETRY_NOT_ALLOWED`、脱敏拒绝 409、其他失败 502 `RETRY_FAILED`（记录详情写日志）、成功 201 返回新记录并写 `log.retry` 管理审计 |
| `http_retryer.go` | 调用 `{ESB_PROXY_URL}/internal/retry`：`X-Internal-Token`、JSON 体、30s 超时、`http.Client.CheckRedirect` 返回 `ErrUseLastResponse`（不跟随重定向，避免泄漏内部令牌）；错误只暴露状态码，不回传响应体；读取响应限制大小 |
| `login_limiter.go` | 进程内登录限流：`(IP, 用户名)` 窗口计数（默认 5 次/60 秒）、用户名跨 IP 上限 20、IP 跨用户名上限 50；成功登录清除该键；`ESB_TRUSTED_PROXIES` 解析（空 = 仅回环；`none` = 不采信 `X-Forwarded-For`；非法值回退回环） |
| `security_policy.go` | `ESB_SECURITY_POLICY`（`warn|fail|off`）；检查项：`weak_admin_password`、`weak_token`（管理员/内部令牌过短或示例值）、`weak_credential_key`（示例/低熵主密钥）、`no_admin_credentials`、`ssrf_relaxed`（`ESB_STRICT_SSRF=false`）；`fail` 返回错误使进程退出 |
| `config.go` | `AdminConfig`（`WebDir`、`APIToken`、`StrictSSRF`、`StrictSSRFSet`、`DisableStatic`）与默认值（`StrictSSRF` 默认 true） |

### 4.8 `pkg/`

| 包 | 实现要点 |
|---|---|
| `pkg/esb` | 领域模型与 JSON 标签（`CallLog.SystemCode` 对应审计列 `system_name`）；`Service.AuthCredential` 标记 `json:"-"`，任何 JSON 序列化都不会泄露密文；`Permission`/`Role` 常量与 `RolePermissions` 映射；`ValidRole`、`RoleHasPermission`；仓库接口与哨兵错误 |
| `pkg/netguard` | `ValidateHost(host, allowPrivateTarget)`：先拒绝被禁主机名（`localhost`、`*.localhost`、云元数据地址等），若是 IP 则要求公网，`allowPrivateTarget` 时放行私网（`ip.IsPrivate()`）；`DNS` 解析后的逐 IP 判定由调用方（proxy 拨号器）完成 |
| `pkg/password` | `Hash`：随机盐 + PBKDF2-HMAC-SHA256，默认迭代次数（`const iterations`），输出 `pbkdf2-sha256$<rounds>$<salt>$<hash>`；`Verify` 校验 rounds 范围（1..10,000,000）、盐长度 8..1024、派生密钥 32 字节，畸形一律 false；`DummyHash`/`VerifyDummy` 提供等价耗时校验 |
| `pkg/secretbox` | `NewKeyring(spec, legacyKey)`：解析 `ESB_CREDENTIAL_KEYS`（`kid:base64key,...`，首个为主密钥；重复 kid 报错），`ESB_CREDENTIAL_KEY` 兼容 v1；密钥必须 Base64 解码为 32 字节；`SealWithKeyID` 有主密钥时输出 `v2:<kid>:<base64>`，AAD=`openesb:v2:<kid>`；`OpenWithKeyID` 按 v2 前缀取 kid 定位密钥并校验 AAD，无前缀走 legacy，兼容旧无 AAD v2 密文；`Box.Seal/Open` 对 nil 接收者返回“未配置”错误；`GenerateMasterKey` 生成 32 字节随机密钥 |

### 4.9 旧版异步基线（不参与主链路）

- `cmd/forwardmq` + `internal/gateway`、`internal/queue`、`internal/dispatcher`、`internal/forwarder`、`internal/retry`（`backoff.go`、`timing_wheel.go`、`dlq.go`）、`internal/observability`、`pkg/contract` 构成 v1 异步转发队列方案，保留为可选基线与回归参照；本轮审计加固未改动其功能（仅 `internal/retry/circuit_breaker.go` 因主链路复用而加固）。
- 默认部署、`scripts/deploy.ps1`、CI 打包产物均以三进程为主；`forwardmq` 仍会被构建，但不写入 `deploy.ps1` 的启动列表。

### 4.10 数据模型

#### 4.10.1 SQLite 配置库（`data/esb_config.db`）

```sql
-- 系统台账
CREATE TABLE IF NOT EXISTS sys_system (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    system_code  TEXT NOT NULL UNIQUE,
    description  TEXT NOT NULL DEFAULT '',
    enabled      INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    created_at   INTEGER NOT NULL,              -- unix ms
    updated_at   INTEGER NOT NULL
);

-- 服务路由台账
CREATE TABLE IF NOT EXISTS sys_service (
    id                   INTEGER PRIMARY KEY AUTOINCREMENT,
    system_id            INTEGER NOT NULL REFERENCES sys_system(id) ON DELETE RESTRICT,
    service_id           TEXT NOT NULL,
    service_name         TEXT NOT NULL DEFAULT '',
    description          TEXT NOT NULL DEFAULT '',
    target_url           TEXT NOT NULL,
    http_method          TEXT NOT NULL DEFAULT 'POST',
    timeout_ms           INTEGER NOT NULL DEFAULT 10000 CHECK (timeout_ms > 0),
    transform_rule_json  TEXT NOT NULL DEFAULT '',
    pass_through_headers TEXT NOT NULL DEFAULT '[]',
    auth_type            TEXT NOT NULL DEFAULT 'none',
    auth_username        TEXT NOT NULL DEFAULT '',
    auth_header_name     TEXT NOT NULL DEFAULT '',
    auth_credential      TEXT NOT NULL DEFAULT '',   -- AES-GCM 密文或 v2:<kid>:... 字符串
    enabled              INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    allow_private_target INTEGER NOT NULL DEFAULT 0 CHECK (allow_private_target IN (0, 1)),
    created_at           INTEGER NOT NULL,
    updated_at           INTEGER NOT NULL,
    UNIQUE (system_id, service_id)
);
CREATE INDEX IF NOT EXISTS idx_sys_service_system_id ON sys_service(system_id);

-- 管理账号
CREATE TABLE IF NOT EXISTS sys_account (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    username      TEXT NOT NULL UNIQUE,
    display_name  TEXT NOT NULL DEFAULT '',
    role          TEXT NOT NULL DEFAULT 'viewer',   -- admin / operator / viewer
    enabled       INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    password_hash TEXT NOT NULL,                    -- pbkdf2-sha256$...
    created_at    INTEGER NOT NULL,
    updated_at    INTEGER NOT NULL
);

-- 登录会话（token 列存 SHA-256 摘要）
CREATE TABLE IF NOT EXISTS sys_account_session (
    token      TEXT PRIMARY KEY,
    account_id INTEGER NOT NULL REFERENCES sys_account(id) ON DELETE CASCADE,
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sys_account_session_account ON sys_account_session(account_id);
CREATE INDEX IF NOT EXISTS idx_sys_account_session_expires ON sys_account_session(expires_at);

-- 管理操作审计
CREATE TABLE IF NOT EXISTS sys_admin_audit (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    actor       TEXT NOT NULL DEFAULT '',
    role        TEXT NOT NULL DEFAULT '',
    action      TEXT NOT NULL,
    target_type TEXT NOT NULL DEFAULT '',
    target_id   TEXT NOT NULL DEFAULT '',
    detail      TEXT NOT NULL DEFAULT '',
    created_at  INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sys_admin_audit_created ON sys_admin_audit(created_at);
```

#### 4.10.2 MySQL 审计库

```sql
CREATE TABLE IF NOT EXISTS esb_call_log (
    id                  BIGINT AUTO_INCREMENT PRIMARY KEY,
    request_id          VARCHAR(128) NOT NULL,
    system_name         VARCHAR(128) NOT NULL,       -- 历史列名，对应 CallLog.SystemCode
    service_id          VARCHAR(128) NOT NULL,
    src_path            VARCHAR(512) NOT NULL,
    target_url          VARCHAR(2048) NOT NULL,
    http_method         VARCHAR(16) NOT NULL,
    req_headers_json    JSON NOT NULL,
    req_params_json     JSON NOT NULL,
    req_body            LONGTEXT,                    -- 文本原样；二进制为 base64:<...>
    resp_headers_json   JSON,
    resp_body           LONGTEXT,
    resp_status         INT,
    esb_status          VARCHAR(32) NOT NULL,         -- OK / REJECTED / UPSTREAM_ERROR / TIMEOUT
    duration_ms         INT NOT NULL DEFAULT 0,
    error_msg           TEXT,
    retry_of_request_id VARCHAR(128) DEFAULT NULL,
    attempt_no          INT NOT NULL DEFAULT 1,
    created_at          DATETIME(3) NOT NULL,
    INDEX idx_request_id (request_id),
    INDEX idx_created_at (created_at),
    INDEX idx_system_service (system_name, service_id),
    INDEX idx_retry_of (retry_of_request_id)
);

CREATE TABLE IF NOT EXISTS esb_request_claim (
    system_code  VARCHAR(128) NOT NULL,
    request_id   VARCHAR(128) NOT NULL,
    claim_status VARCHAR(16) NOT NULL,                -- CLAIMED / OK
    created_at   BIGINT NOT NULL,                     -- unix ms
    updated_at   BIGINT NOT NULL,
    PRIMARY KEY (system_code, request_id),
    INDEX idx_claim_status (claim_status, updated_at)
);
```

### 4.11 前端实现（`web/`）

| 模块 | 实现要点 |
|---|---|
| `api/client.ts` | `API_BASE = VITE_API_BASE`（默认空，同源）；会话令牌存 `localStorage['openesb.session']`；`request()` 统一加 `Authorization: Bearer`，30 秒 `AbortController` 超时；非 2xx 解析 `{code,message}` 抛 `ApiError`（含 `status`）；网络错误/超时 toast 提示 |
| `api/auth.ts` | `restoreSession()` 调 `/api/auth/session` 恢复当前账号；`can(permission)` 判断权限；登录/登出封装 |
| `router/index.ts` | 路由：`/login`（公开）、`/dashboard`（`logs:read`）、`/systems`（`systems:read`）、`/services`（`services:read`）、`/logs`（`logs:read`）、`/accounts`（`accounts:read`）、兜底重定向 `/dashboard`；`beforeEach`：未登录跳 `/login?redirect=...`，已登录访问 `/login` 跳 `/dashboard`，无权限跳 `/dashboard` |
| `views/LoginView.vue` | 用户名/口令登录；错误提示（含 401/429 语义） |
| `views/DashboardView.vue` | 概览（由 `logs:read` 控制）：调用量、成功率、耗时等摘要（基于日志查询聚合） |
| `views/SystemsView.vue` | 系统列表、新增/编辑弹窗（`SystemFormDialog`）、启停、删除；显示统一入口示例 `/Esb/Service/{code}` |
| `views/ServicesView.vue` | 按系统筛选服务；`ServiceFormDialog`：服务编号、名称、描述、目标地址、方法、超时、启用、允许私有网段、转换规则、透传头白名单、下游鉴权（类型/用户名/头名/凭据）；凭据只写不回显，编辑留空保持原值 |
| `views/LogsView.vue` | 筛选：时间范围、系统、服务编号、request_id、状态；分页（page/page_size）；表格；点击打开 `LogDetailDrawer`；失败记录“重试”按钮，成功后跳转按新 `request_id` 筛选并 toast |
| `views/AccountsView.vue` | 账号列表、新增/编辑（用户名、显示名、角色、启用、口令）、删除；角色说明 |
| `components/LogDetailDrawer.vue` | 分栏展示请求头/参数/报文、响应头/报文、状态码、耗时、错误、尝试次数与关联原请求；`JsonViewer` 美化 JSON |
| `App.vue` | 侧边导航按权限显示；顶栏显示当前账号/角色与登出 |

### 4.12 错误码、审计状态与指标

**数据面错误码**

| HTTP | 错误码 | 场景 |
|---|---|---|
| 400 | `ESB_40001` | 缺必填头、简写头、方法不支持（405 同码）、请求体读取失败或超限（413 同码）、内部重试体非法 |
| 401 | `ESB_40101` | 入站签名校验失败；内部重试令牌不匹配 |
| 403 | `ESB_40301` | 系统标识与服务编号归属不匹配 |
| 404 | `ESB_40401` | 路径系统码非法、系统/服务不存在或停用、目标地址非法、服务方法非法 |
| 409 | `ESB_40901` | 请求标识重复（已成功或正在处理） |
| 429 | `ESB_42901` | 触发全局限流或租户限流（附 `Retry-After`） |
| 500 | `ESB_50001` | 配置仓储不可用、占位校验异常、请求/响应转换失败 |
| 502 | `ESB_50201` | 上游不可达、超时、响应体超限截断、读响应失败 |
| 502 | `ESB_50202` | `esb-web` 访问 `esb-admin` 失败 |
| 503 | `ESB_50301` | 服务熔断打开 |
| 503 | `ESB_50302` | 内部重试端点未启用（handler 兜底；正常路由不注册时为 404） |

**管理面错误码**

| HTTP | 错误码 | 场景 |
|---|---|---|
| 400 | `INVALID_PARAM` | 请求体非法、字段校验失败、账号/服务/系统表单不合法 |
| 401 | `UNAUTHORIZED` / `INVALID_CREDENTIALS` | 未认证 / 登录账号或口令错误 |
| 403 | `FORBIDDEN` | 权限不足 |
| 404 | `NOT_FOUND` / `INVALID_PATH` | 记录不存在 / 静态路径非法 |
| 405 | `METHOD_NOT_ALLOWED` | 方法不支持 |
| 409 | `DUPLICATE` / `SYSTEM_HAS_SERVICES` / `RETRY_NOT_ALLOWED` / `LAST_ADMIN` / `SELF_ACCOUNT` | 唯一键冲突 / 删除仍有服务的系统 / 重试已成功或含脱敏字段记录 / 最后管理员保护 / 自身账号保护 |
| 429 | `TOO_MANY_ATTEMPTS` | 登录失败限流（附 `Retry-After`） |
| 500 | `INTERNAL` | 内部错误（不回传内部细节） |
| 502 | `RETRY_FAILED` | 手动重试失败（`message` 固定为 `retry failed`，附 `request_id`） |
| 503 | `ACCOUNTS_UNAVAILABLE` / `REPOSITORY_UNAVAILABLE` / `RETRY_UNAVAILABLE` | 账号仓储不可用 / 配置或审计仓储不可用（含 `/api/logs` 未配置 MySQL 时）/ 重试执行器不可用 |

**审计状态（`esb_status`）**

| 值 | 含义 |
|---|---|
| `OK` | 上游返回 2xx，转发成功 |
| `REJECTED` | 入站校验/鉴权/限流/熔断/占位等拒绝，未发出上游请求 |
| `UPSTREAM_ERROR` | 上游返回非 2xx、网络失败、响应超限、转换失败等 |
| `TIMEOUT` | 上游调用超时 |

**Prometheus 指标（`esb-proxy` `/metrics`）**

| 指标 | 类型 | 说明 |
|---|---|---|
| `esb_forward_total{system,service,status}` | counter | 转发结果计数（按系统、服务、审计状态） |
| `esb_forward_duration_seconds` | summary | 转发耗时（`_sum`/`_count`，按系统/服务维度） |
| `esb_reject_total{code}` | counter | 拒绝计数（按错误码） |
| `esb_audit_error_total` | counter | 审计写入错误（同步路径检测到的失败） |
| `esb_retry_total` | counter | 手动重试次数 |
| `esb_audit_disabled` | gauge | 1 表示审计显式禁用 |
| `esb_otel_export_failure_total` | counter | OTLP 导出失败批次数 |
| `esb_otel_dropped_spans_total` | counter | 因导出失败而丢弃的 span 数 |
| `esb_dedup_fallback_total` | counter | 去重/占位 fail-open 次数（仅在注册了去重来源时输出） |

### 4.13 关键边界与安全约束一览

| 项 | 约束 |
|---|---|
| 必填头长度 | ≤128 字符 |
| 路径系统码 | ≤128 字符，仅单段，非 `.`/`..` |
| 请求/响应报文 | 上限 `ESB_MAX_BODY_BYTES`（默认 1 MiB）；请求超限 413，响应超限按 502 处理且不回传截断内容 |
| 审计 `src_path` | 按 rune 截断 512 |
| `target_url` | ≤2048 字符（按 rune）；仅 http/https，无用户信息 |
| 服务超时 | 1–300000 ms；生效值取 `min(timeout_ms, ESB_REQUEST_TIMEOUT_MS)` |
| 幂等占位 | 200ms 查询超时；fail-open 计数；残留 15 分钟回收，每分钟扫描 |
| 审计队列 | 默认容量 8192、批量 64、刷盘 200ms、2 worker；队列满丢弃并计数 |
| 重试次数 | 单条记录最多重试 5 次（`attempt_no` < 5） |
| 登录限流 | 5 次/60s（IP+用户名）；用户名跨 IP 20；IP 跨用户名 50 |
| 会话 | 12 小时；令牌 32 字节随机；库内 SHA-256；安全相关变更即撤销 |
| 口令 | 12–1024 字符，非弱口令表 |
| 凭据密钥 | Base64 32 字节；v2 密文以 `kid` 为 AAD；轮换需重启 proxy |
| 入站签名 | ±300 秒；HMAC-SHA256(secret, system_code)；覆盖 8 段规范串 |
| 安全响应头 | `nosniff`、`DENY`、`no-referrer`、CSP、HSTS（TLS 下） |
| 凭据透传 | 默认阻断 6 个凭据头；`X-ESB-*`、逐跳头、`baggage` 永不透传 |
| SQLite | WAL；单连接；迁移前 `VACUUM INTO` 备份；迁移事务化 |
| 管理面监听 | 默认回环；无开放模式；无凭据一律 401 |

---

## 5. 项目部署

### 5.1 环境要求

| 组件 | 要求 | 说明 |
|---|---|---|
| Go | 1.22+ | 构建三进程与 v1 基线 |
| Node.js | 18+（CI 使用 22） | 构建 `web/dist` |
| MySQL | 8.0+（实测 8.0.12） | 审计库与幂等占位；账号需 CREATE/ALTER/INDEX 权限（或提前建表） |
| SQLite | 无需安装 | 纯 Go 驱动 `modernc.org/sqlite`，无 CGO |
| 操作系统 | Windows 10+/Server（PowerShell 5.1+）或 Linux/macOS | 脚本 `scripts/deploy.ps1` 仅 Windows；Linux 用手动命令或自建服务单元 |
| 端口 | 8080 / 8081 / 8082（可改） | 8081 默认仅回环；8080、8082 可对外 |

### 5.2 构建

```powershell
# Go 二进制（Windows）
go mod tidy
go build -o bin/esb-proxy.exe ./cmd/esb-proxy
go build -o bin/esb-admin.exe ./cmd/esb-admin
go build -o bin/esb-web.exe   ./cmd/esb-web
go build -o bin/forwardmq.exe ./cmd/forwardmq   # 可选：v1 基线

# 前端（生成 web/dist）
cd web
npm ci
npm run build
cd ..
```

```bash
# Linux / macOS
go build -o bin/esb-proxy ./cmd/esb-proxy
go build -o bin/esb-admin ./cmd/esb-admin
go build -o bin/esb-web ./cmd/esb-web
go build -o bin/forwardmq ./cmd/forwardmq        # 可选
(cd web && npm ci && npm run build)
```

说明：

- 默认留空 `VITE_API_BASE`，浏览器走 `esb-web` 同源 `/api` 反代；只有当 `web/dist` 由其他站点/网关托管且不经过 `esb-web` 时，才在 `npm run build` 前设置 `VITE_API_BASE=http://admin-host:8081`。
- `web/dist/`、`bin/`、`data/`、`logs/`、`run/` 均不纳入版本库。

### 5.3 环境变量总表

#### esb-proxy

| 变量 | 默认值 | 说明 |
|---|---|---|
| `ESB_PROXY_ADDR` | `:8080` | 监听地址 |
| `ESB_SQLITE_PATH` | `./data/esb_config.db` | 配置库路径（三进程共享） |
| `ESB_MYSQL_DSN` | 空（**默认必填**） | 审计库 DSN；为空且未显式 `ESB_ALLOW_NO_AUDIT=true` 时拒绝启动。示例：`user:password@tcp(127.0.0.1:3306)/openesb?parseTime=true&charset=utf8mb4` |
| `ESB_ALLOW_NO_AUDIT` | `false` | 仅当为 `true` 且 DSN 为空时允许以 noop 审计启动（关闭审计与幂等保护，ready 标 `degraded`/`audit_disabled`） |
| `ESB_INTERNAL_TOKEN` | 空 | `/internal/retry` 共享密钥；为空时不注册该路由（404），手动重试不可用 |
| `ESB_METRICS_TOKEN` | 空 | `/metrics` 访问令牌；为空时仅回环可访问 |
| `ESB_STRICT_SSRF` | `true` | 严格 SSRF；设为 `false` 会触发启动期 `ssrf_relaxed` 告警 |
| `ESB_DATA_AUTH_SECRET` | 空 | 入站 HMAC 密钥；非空即默认要求校验（除非 `ESB_DATA_AUTH_REQUIRED=false`） |
| `ESB_DATA_AUTH_REQUIRED` | 按密钥推导 | 显式 `true`/`false` 优先；未设置时按是否配置密钥推导 |
| `ESB_AUDIT_MASK_FIELDS` | `password,token,secret,api_key,card_no,id_card,mobile,phone` | JSON 字段与 Query 参数脱敏字段表（逗号分隔，大小写不敏感子串匹配） |
| `ESB_PROXY_TLS_CERT` / `ESB_PROXY_TLS_KEY` | 空 | 同时设置时启用 TLS（最低 TLS 1.2） |
| `ESB_REQUEST_TIMEOUT_MS` | `10000` | 转发默认/最大超时（上限 300000） |
| `ESB_MAX_BODY_BYTES` | `1048576` | 请求/响应报文上限 |
| `ESB_AUDIT_QUEUE_SIZE` / `ESB_AUDIT_BATCH_SIZE` / `ESB_AUDIT_FLUSH_MS` | `8192` / `64` / `200` | 审计队列容量、批量条数、刷盘间隔 |
| `ESB_GLOBAL_QPS` | `0` | 全局限流（0 关闭） |
| `ESB_TENANT_QPS` | `0` | 单租户限流（0 关闭） |
| `ESB_RATE_LIMIT_TENANTS` | `4096` | 租户限流桶 LRU 容量 |
| `ESB_CIRCUIT_ERROR_RATE` | `0` | 熔断错误率阈值（如 `0.5`；0 关闭） |
| `ESB_CIRCUIT_WINDOW_SEC` / `ESB_CIRCUIT_MIN_SAMPLES` | `10` / `10` | 熔断统计窗口（秒）与最小样本数 |
| `ESB_CIRCUIT_COOLDOWN_SEC` / `ESB_CIRCUIT_PROBES` | `30` / `3` | 熔断冷却时间（秒）与半开探测数 |
| `ESB_READY_MAX_AUDIT_FAILURES` | `0` | 60 秒滑动窗口内审计失败数阈值（超过则 not ready；0 不启用） |
| `ESB_OTEL_ENABLED` / `ESB_OTEL_ENDPOINT` / `ESB_OTEL_SERVICE_NAME` / `ESB_OTEL_SAMPLE_RATE` | `false` / `http://127.0.0.1:4318` / `esb-proxy` / `1.0` | OTel trace 与 OTLP HTTP 导出 |

#### esb-admin

| 变量 | 默认值 | 说明 |
|---|---|---|
| `ESB_ADMIN_ADDR` | `127.0.0.1:8081` | 管理 API 监听地址（默认仅回环） |
| `ESB_SQLITE_PATH` | `./data/esb_config.db` | 与 proxy 共享的配置库 |
| `ESB_MYSQL_DSN` | 空 | 审计读库 DSN（懒连接；为空时日志相关接口不可用、`/healthz` 报 `mysql:false`） |
| `ESB_PROXY_URL` | `http://127.0.0.1:8080` | 手动重试调用的 proxy 地址 |
| `ESB_INTERNAL_TOKEN` | 空 | 需与 proxy 一致；proxy 未启用内部端点时手动重试不可用 |
| `ESB_ADMIN_TOKEN` | 空 | 共享管理令牌，等同超管（绕过 RBAC 与登录限流），仅供受信任自动化 |
| `ESB_ADMIN_TLS_CERT` / `ESB_ADMIN_TLS_KEY` | 空 | 同时设置时启用 TLS（最低 TLS 1.2） |
| `ESB_ADMIN_USERNAME` / `ESB_ADMIN_PASSWORD` | 空 | 空库首次启动时创建初始管理员；口令须满足 12–1024 字符且不在弱口令表 |
| `ESB_ADMIN_DISPLAY_NAME` | `Administrator` | 初始管理员显示名 |
| `ESB_CREDENTIAL_KEY` | 空 | 凭据主密钥（Base64 32 字节，v1 兼容） |
| `ESB_CREDENTIAL_KEYS` | 空 | 密钥环 `kid:base64key,...`；首个用于加密，其余仅解密；与 `ESB_CREDENTIAL_KEY` 并存时优先 v2 输出 |
| `ESB_LOGIN_MAX_FAILURES` / `ESB_LOGIN_WINDOW_SEC` | `5` / `60` | 登录失败限流（IP+用户名）阈值与窗口 |
| `ESB_TRUSTED_PROXIES` | 空（仅信任回环） | 可信代理 CIDR；`none` 关闭 `X-Forwarded-For` 采信 |
| `ESB_SECURITY_POLICY` | `warn` | 启动期安全检查：`warn`/`fail`/`off` |
| `ESB_STRICT_SSRF` | `true` | 服务配置校验使用的 SSRF 策略 |
| `ESB_OTEL_ENABLED` / `ESB_OTEL_ENDPOINT` / `ESB_OTEL_SERVICE_NAME` | `false` / `http://127.0.0.1:4318` / `esb-admin` | 管理面 OTel |

#### esb-web

| 变量 | 默认值 | 说明 |
|---|---|---|
| `ESB_WEB_ADDR` | `:8082` | 监听地址 |
| `ESB_WEB_DIR` | `./web/dist` | 前端构建产物目录 |
| `ESB_ADMIN_UPSTREAM` | `http://127.0.0.1:8081` | `/api/` 反代目标（仅 http/https 根地址）；`off` 关闭反代 |
| `ESB_WEB_TLS_CERT` / `ESB_WEB_TLS_KEY` | 空 | 同时设置时启用 TLS（最低 TLS 1.2） |
| `ESB_OTEL_ENABLED` / `ESB_OTEL_ENDPOINT` / `ESB_OTEL_SERVICE_NAME` | `false` / `http://127.0.0.1:4318` / `esb-web` | 前端服务 OTel |

#### 构建期变量

| 变量 | 默认值 | 说明 |
|---|---|---|
| `VITE_API_BASE` | 空 | 仅外置静态托管时指向 `esb-admin`（如 `http://10.0.0.5:8081`）；默认空走同源反代 |

### 5.4 首次部署流程

1. **准备 MySQL**：建库、建账号并授权（参考 5.9）；确认 `parseTime=true&charset=utf8mb4`。
2. **准备凭据**：
   - 初始管理员口令（≥12 位、非弱口令）；
   - `ESB_INTERNAL_TOKEN`（≥32 位随机串，admin 与 proxy 一致）；
   - 可选 `ESB_ADMIN_TOKEN`（自动化用）；
   - 下游鉴权需要时生成 `ESB_CREDENTIAL_KEY`（Base64 32 字节，生成后固定保存）。
3. **构建**：见 5.2。
4. **启动**：见 5.5（Windows 脚本）或 5.6（手动）。
5. **验证**：`curl http://127.0.0.1:8081/healthz` 返回 `{"mysql":true,"sqlite":true,"status":"ok"}`；`curl http://127.0.0.1:8082/healthz/ready` 返回 `ready`。
6. **登录管理台** `http://<host>:8082/`，新增系统 → 新增服务（勾选私有网段放行如需要）→ 用 `curl` 调 `/Esb/Service/{code}` 验证 → 在“调用日志”查看记录与详情。
7. **可选**：设置 `ESB_DATA_AUTH_SECRET` 开启入站签名；配置反向代理与 TLS；接入 Prometheus 与 OTel Collector。

### 5.5 方式一：Windows 一键部署脚本

`scripts/deploy.ps1` 负责构建、启动、体检、状态、停止，**只从环境变量读取密钥，不写入脚本**。在启动它的 PowerShell 窗口内先设置环境变量，再执行：

```powershell
$env:ESB_INTERNAL_TOKEN = "<32 字节以上强随机串>"
$env:ESB_ADMIN_USERNAME = "admin"
$env:ESB_ADMIN_PASSWORD = "<12 位以上强密码>"
$env:ESB_CREDENTIAL_KEY = "<base64 32 字节>"
$env:ESB_MYSQL_DSN     = "user:password@tcp(127.0.0.1:3306)/openesb?parseTime=true&charset=utf8mb4"

.\scripts\deploy.ps1            # 缺失二进制或 web/dist 时自动构建并启动
.\scripts\deploy.ps1 -Build     # 强制重建后启动
.\scripts\deploy.ps1 -Status    # 查看三进程状态
.\scripts\deploy.ps1 -Stop      # 仅停止本脚本启动的实例
```

脚本行为：

| 项 | 说明 |
|---|---|
| 参数 | `-Build`（强制重建）、`-Status`、`-Stop`、`-HealthTimeoutSec`（默认 30） |
| 自动构建 | 缺少 `bin/esb-*.exe` 或 `web/dist` 时自动 `go build` 与 `npm ci && npm run build`（若 `web/node_modules` 缺失） |
| 默认值 | `ESB_ADMIN_ADDR=127.0.0.1:8081`、`ESB_TRUSTED_PROXIES=127.0.0.1,::1`、`ESB_WEB_ADDR=:8082`、`ESB_PROXY_ADDR=:8080` 等（未显式设置时补默认） |
| 启动前检查 | `ESB_ADMIN_USERNAME`/`ESB_ADMIN_PASSWORD` 必须成对；`ESB_MYSQL_DSN` 为空且 `ESB_ALLOW_NO_AUDIT` 不为 `true` 时直接失败并给出原因；`ESB_INTERNAL_TOKEN`、`ESB_CREDENTIAL_KEY` 为空时给出告警 |
| 进程管理 | 启动后将 PID 与进程启动时间签名写入 `run/<name>.pid`；`-Stop` 只结束签名匹配的实例，绝不按进程名批量杀 |
| 健康体检 | 启动后轮询 `esb-proxy` `/healthz`、`esb-admin` `/healthz`、`esb-web` `/`，默认 30 秒；`esb-admin` 在 MySQL 不可达时返回 503，脚本将其识别为“降级存活”并提示，不判失败 |
| 失败回滚 | 任一进程未通过体检，自动结束本次脚本启动的进程并打印 stderr 日志尾部，然后失败退出 |
| 输出位置 | 二进制 `bin/`、日志 `logs/esb-*.err.log` 与 `.out.log`、PID `run/*.pid` |
| 未覆盖 | 不生成 TLS 证书；不做进程守护（窗口关闭后进程仍运行，但机器重启后需重新启动）；如需服务化请使用 Windows 服务包装器或任务计划 |

### 5.6 方式二：手动三进程启动

```powershell
# 1) 转发引擎（数据面）
$env:ESB_SQLITE_PATH = "./data/esb_config.db"
$env:ESB_MYSQL_DSN = "user:password@tcp(127.0.0.1:3306)/openesb?parseTime=true&charset=utf8mb4"
$env:ESB_INTERNAL_TOKEN = "<32 字节以上强随机串>"
$env:ESB_STRICT_SSRF = "true"
.\bin\esb-proxy.exe

# 2) 管理后端（默认仅监听 127.0.0.1:8081）
$env:ESB_ADMIN_ADDR = "127.0.0.1:8081"
$env:ESB_SQLITE_PATH = "./data/esb_config.db"
$env:ESB_MYSQL_DSN = "user:password@tcp(127.0.0.1:3306)/openesb?parseTime=true&charset=utf8mb4"
$env:ESB_PROXY_URL = "http://127.0.0.1:8080"
$env:ESB_INTERNAL_TOKEN = "<与 proxy 一致>"
$env:ESB_ADMIN_TOKEN = "<自动化用强令牌，可选>"
$env:ESB_ADMIN_USERNAME = "admin"
$env:ESB_ADMIN_PASSWORD = "<12 位以上强密码>"
$env:ESB_CREDENTIAL_KEY = "<base64 32 字节>"
.\bin\esb-admin.exe

# 3) 前端静态站（同源反代 /api 到 esb-admin）
$env:ESB_WEB_ADDR = ":8082"
$env:ESB_WEB_DIR = "./web/dist"
$env:ESB_ADMIN_UPSTREAM = "http://127.0.0.1:8081"
.\bin\esb-web.exe
```

三个进程启动顺序任意，无启动强依赖；建议先启动 `esb-proxy` 与 `esb-admin`，再启动 `esb-web`。

### 5.7 方式三：Linux 参考部署

仓库未内置 systemd 单元或容器编排文件，以下为**参考示例（需按实际路径/账号调整）**：

```ini
# /etc/systemd/system/openesb-proxy.service（参考）
[Unit]
Description=OpenESB data plane (esb-proxy)
After=network-online.target

[Service]
User=openesb
WorkingDirectory=/opt/openesb
EnvironmentFile=/etc/openesb/proxy.env
ExecStart=/opt/openesb/bin/esb-proxy
Restart=on-failure
RestartSec=3
LimitNOFILE=65536

[Install]
WantedBy=multi-user.target
```

- 三个进程各自一个单元（`openesb-proxy`、`openesb-admin`、`openesb-web`），共享同一 `ESB_SQLITE_PATH` 与 `ESB_MYSQL_DSN`；
- 环境变量放入 `EnvironmentFile`，权限设为 600（含管理员口令、密钥、DSN）；
- `/etc/openesb/proxy.env`、`admin.env`、`web.env` 需包含 5.3 中对应进程的变量；
- 发布前先 `systemctl stop` 三进程或滚动重启；SQLite 迁移在进程启动时自动执行（先备份）。

### 5.8 TLS 配置

| 进程 | 变量 | 说明 |
|---|---|---|
| esb-proxy | `ESB_PROXY_TLS_CERT` / `ESB_PROXY_TLS_KEY` | 同时设置启用 HTTPS（最低 TLS 1.2） |
| esb-admin | `ESB_ADMIN_TLS_CERT` / `ESB_ADMIN_TLS_KEY` | 同时设置启用 HTTPS；开启后浏览器经 `esb-web` 反代访问，反代目标需改为 `https://` |
| esb-web | `ESB_WEB_TLS_CERT` / `ESB_WEB_TLS_KEY` | 同时设置启用 HTTPS；静态站与 `/api` 反代均走 TLS |

注意：

- 证书/私钥只支持文件路径；启用 TLS 后，安全响应头会自动追加 `Strict-Transport-Security: max-age=31536000; includeSubDomains`；
- `esb-admin` 默认只监听回环，若需要跨主机访问，建议由 `esb-web` 或反向代理统一对外终止 TLS，而不是直接暴露 admin；
- `esb-proxy` 对外提供服务时建议启用 TLS 或置于内网可信边界；调用方的入站签名（`ESB_DATA_AUTH_SECRET`）与 TLS 可叠加使用。

### 5.9 MySQL 初始化（参考 SQL）

```sql
-- 以 DBA 身份执行；库名、账号、密码按实际情况替换
CREATE DATABASE IF NOT EXISTS openesb DEFAULT CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;
CREATE USER IF NOT EXISTS 'openesb'@'%' IDENTIFIED BY '<强密码>';
GRANT SELECT, INSERT, UPDATE, DELETE, CREATE, ALTER, INDEX ON openesb.* TO 'openesb'@'%';
FLUSH PRIVILEGES;
```

- 表结构由程序首次刷盘时自动创建：`esb_call_log`、`esb_request_claim`；若账号无 `CREATE/ALTER` 权限，请先按第 4.10.2 节手工建表（`system_code VARCHAR(128)` 直接建对，避免后续 `ALTER`）。
- DSN 示例：`openesb:<密码>@tcp(127.0.0.1:3306)/openesb?parseTime=true&charset=utf8mb4&loc=Local`（`parseTime=true` 必须）。
- 审计库的 `esb_call_log.resp_headers_json` 允许 NULL；历史数据请保留，不要随意清空 `esb_request_claim`（除非确认残留）。

### 5.10 升级与迁移

| 变更点 | 影响与操作 |
|---|---|
| **会话一次性失效** | 会话令牌改为 SHA-256 落库且不做明文兼容，升级后所有管理台会话立即失效，需重新登录 |
| **审计库新表/列宽** | 首次刷盘自动创建 `esb_request_claim`（联合主键 `(system_code, request_id)`）；旧表 `system_code` 宽度不足 128 时自动 `ALTER`，账号需 `ALTER` 权限或提前手工迁移 |
| **审计 DSN 必填** | `esb-proxy` 默认要求 `ESB_MYSQL_DSN`；无 MySQL 演示环境需显式 `ESB_ALLOW_NO_AUDIT=true`，并知悉审计与幂等关闭 |
| **管理面监听收敛** | `ESB_ADMIN_ADDR` 默认回环；按需显式配置 |
| **开放模式关闭** | `esb-admin` 必须配置 `ESB_ADMIN_TOKEN` 或至少一个启用的管理员账号，否则所有请求 401 |
| **内部重试端点收敛** | `ESB_INTERNAL_TOKEN` 为空时不注册 `/internal/retry`（404）；重放目标一律取 `service.TargetURL`，忽略提交记录中的 `target_url` |
| **入站 HMAC 规范串变更（不兼容旧签名）** | 规范串为 8 段 `\n` 连接：`method`、`request_id`、`system_code`、`service_id`、`timestamp`、`path`、排序 Query 串、请求体；配置了密钥默认强制校验（`ESB_DATA_AUTH_REQUIRED=false` 可关闭校验） |
| **重试语义变更** | 含脱敏 `***` 的记录拒绝重试（409 `RETRY_NOT_ALLOWED`）；重试生成审计统一脱敏；单条记录最多 5 次；重试受限流与熔断约束 |
| **凭据头默认不透传** | `Authorization`、`Cookie`、`X-Api-Key`、`X-Auth-Token`、`X-CSRF-Token`、`Proxy-Authorization` 默认不转发，需在服务 `pass_through_headers` 显式声明 |
| **审计 Query 脱敏与敏感头扩充** | 新写入记录 Query 参数按 `ESB_AUDIT_MASK_FIELDS` 掩码；默认敏感头新增 `X-ESB-Signature`、`X-Internal-Token`、`X-Admin-Token`；历史记录保持原样 |
| **SQLite 迁移更安全** | 迁移在事务内执行，迁移前 `VACUUM INTO` 备份到 `<配置库>.pre-migration.bak`；失败回滚并拒绝启动 |
| **配置库新增管理审计表** | 自动创建 `sys_admin_audit`；账号、系统、服务的新增/修改/删除与手动重试写入审计记录 |
| **管理台权限与账号行为** | 移除 `dashboard:read`，概览页改由 `logs:read` 控制；`PUT /api/accounts/{id}` 省略 `enabled` 继承原值；仅密码/角色/停用触发会话撤销；最后管理员与自身账号 409 保护；口令策略运行时强制 |
| **登录限流默认值** | `ESB_TRUSTED_PROXIES` 为空时默认信任回环代理；新增用户名跨 IP 20、IP 跨用户名 50 的二级上限；过期会话每小时清理 |
| **`/metrics` 访问收敛** | 仅回环来源或携带 `ESB_METRICS_TOKEN` 的调用方可访问，否则 403 |
| **管理 API 错误文案收敛** | 重试失败统一 502 `RETRY_FAILED`（`message: retry failed`），不回传内部地址/SQL/驱动错误 |
| **响应头与写超时** | `esb-web`/`esb-admin` 输出 CSP 等安全头（TLS 下 HSTS）；写超时 60s；`viewer` 日志详情仅白名单字段 |
| **`deploy.ps1` 默认值** | 默认 `ESB_ADMIN_ADDR=127.0.0.1:8081`、`ESB_TRUSTED_PROXIES=127.0.0.1,::1`；空 DSN 且非 `ESB_ALLOW_NO_AUDIT=true` 直接失败 |
| **旧前端构建** | 旧构建若仍引用 `dashboard:read`，需同步重新构建 `web/dist` 后部署 |

升级步骤建议：备份 `data/esb_config.db` → 备份 MySQL（至少 `esb_call_log` 与 `esb_request_claim`）→ 停三进程 → 替换二进制与 `web/dist` → 启动 → 检查 `/healthz/ready`、`/metrics`、日志接口 → 抽查一次转发与一次手动重试 → 重新登录管理台。

---

## 6. 服务管理

### 6.1 管理台访问与登录

- 地址：`http://<esb-web 主机>:8082/`（浏览器只与 `esb-web` 同源；`/api/*` 由 `esb-web` 反代到 `esb-admin`）。
- 首次登录：使用 `ESB_ADMIN_USERNAME` / `ESB_ADMIN_PASSWORD` 在空库上创建的初始管理员；若已有账号，环境变量不会覆盖口令。
- 忘记口令：可在 `esb-admin` 进程内通过账号管理（需要其他管理员）重置；全部管理员丢失时需按运维流程恢复（见 7.7）。
- 会话：登录成功返回 12 小时有效的会话令牌（浏览器存 `localStorage`，键 `openesb.session`）；可在“账号与权限”中停用账号、改密或改角色使其立即失效。
- 登录失败限流：默认 60 秒内失败 5 次触发 `429 TOO_MANY_ATTEMPTS`（附 `Retry-After`），并带“用户名跨 IP”“IP 跨用户名”全局上限；成功登录清零。
- `viewer` 角色可登录查看，但日志不含报文与敏感字段（见 3.9 白名单）。

### 6.2 角色与权限速览

| 页面 / 操作 | 所需权限 | admin | operator | viewer |
|---|---|---|---|---|
| 概览仪表盘 | `logs:read` | ✅ | ✅ | ✅ |
| 调用日志列表/详情 | `logs:read` | ✅ | ✅ | ✅（裁剪字段） |
| 手动重试 | `logs:retry` | ✅ | ✅ | ❌ |
| 系统管理（查看） | `systems:read` | ✅ | ✅ | ✅ |
| 系统管理（新增/编辑/删除） | `systems:write` | ✅ | ✅ | ❌ |
| 服务配置（查看） | `services:read` | ✅ | ✅ | ✅ |
| 服务配置（新增/编辑/删除） | `services:write` | ✅ | ✅ | ❌ |
| 账号与权限（查看） | `accounts:read` | ✅ | ❌ | ❌ |
| 账号与权限（新增/编辑/删除） | `accounts:write` | ✅ | ❌ | ❌ |

前端路由守卫按同一权限表拦截；后端 `permissionForPath` 逐请求再校验一次，前端隐藏按钮不等于授权。

### 6.3 系统管理

字段与约束：

| 字段 | 必填 | 约束 |
|---|---|---|
| `system_code` | 是 | 1–128 字符；仅字母、数字、`-`、`_`、`.`；禁止 `.` 与 `..`；全局唯一；调用时同时用于路径 `/Esb/Service/{system_code}` 与请求头 `X-ESB-System-Name` |
| `description` | 否 | ≤4096 字符，仅展示 |
| `enabled` | — | 停用后该系统的所有转发返回 `404 ESB_40401` |

操作：新增、编辑、启停、删除。删除仍有服务的系统返回 `409 SYSTEM_HAS_SERVICES`；需先删除或迁移其下服务。系统标识修改后，调用方必须同步更新路径与请求头。

### 6.4 服务配置

字段与含义：

| 字段 | 必填 | 说明 / 校验 |
|---|---|---|
| `system_id` | 是 | 所属系统 ID（≥1）；服务唯一键为 `(system_id, service_id)` |
| `service_id` | 是 | ≤128 字符；调用方通过 `X-ESB-Service-Id` 传入 |
| `service_name` | 否 | ≤255 字符，仅展示 |
| `description` | 否 | ≤4096 字符，仅展示 |
| `target_url` | 是 | ≤2048 字符（按 rune）；必须是 http/https、含主机名、不得带 `user:pass@` 用户信息；严格 SSRF 下主机须为公网，或本服务已授权私有网段 |
| `http_method` | 否 | GET/POST/PUT/DELETE/PATCH（默认 POST）；配置后作为**出站**方法使用（入站方法仍需合法） |
| `timeout_ms` | 否 | 1–300000；未填或超上限时按全局 `ESB_REQUEST_TIMEOUT_MS` 收敛 |
| `transform_rule_json` | 否 | JSON：`{"request_map":{...},"response_map":{...}}`；键为来源点路径，值为目标点路径或 `const:` 常量；仅这两个键；不得为空规则；来源路径不得互为前缀 |
| `pass_through_headers` | 否 | 请求头名数组；只能收窄，不能绕开部署级限制；拒绝非法头名、`X-ESB-*`、逐跳头与 `baggage`；重复项（大小写不敏感）自动去重；为空时按默认透传规则（凭据头默认不传） |
| `auth_type` | 否 | `none`（默认）/`bearer`/`basic`/`api_key`/`custom_header` |
| `auth_username` | 视类型 | `basic` 必填 |
| `auth_header_name` | 视类型 | `api_key`/`custom_header` 必填且为合法 HTTP 头名 |
| `auth_credential` | 视类型 | `bearer`/`basic`/`api_key`/`custom_header` 必填**写入**；**不返回前端**；编辑时留空表示保持原密文；非空时以 `secretbox` 加密入库（需要 `ESB_CREDENTIAL_KEY` 或 `ESB_CREDENTIAL_KEYS` 已正确配置） |
| `enabled` | — | 停用后调用返回 `404 ESB_40401` |
| `allow_private_target` | 否 | 勾选后允许访问 RFC1918 / IPv6 ULA 私网地址；`localhost`、链路本地与元数据地址无论是否勾选都拒绝 |

管理接口出参（`serviceView`）：不返回 `auth_credential`，仅返回 `auth_credential_set`（布尔）与 `auth_credential_mask`（已配置时为 `********`）；`pass_through_headers` 为空时返回 `[]`；`auth_type` 为空时返回 `none`；`pass_through_headers` 去空白并去重。

补充约定：

- **凭据加密依赖**：`esb-admin` 启动时若 `ESB_CREDENTIAL_KEY`/`ESB_CREDENTIAL_KEYS` 解码失败（不是 Base64 32 字节）或未配置，凭据加密器不可用；此时任何携带非空 `auth_credential` 的新增/修改服务都会在加密步骤失败，接口返回 `400 invalid service`（历史上未细分错误码，排查见 7.7）。修复密钥后重启 `esb-admin` 即可；不需要重建数据库。
- **编辑已有服务**：前端不回显密文；不清空则保留原 `auth_credential` 密文；`buildService` 用 `existing` 记录保留 `created_at` 与原密文。清空并重新填写即轮换下游凭据。
- **下游鉴权覆盖调用方同名头**：总线配置的 `Authorization`/自定义头始终覆盖调用方传入值。
- **SSRF 一致性**：保存时校验与运行时校验共用 `pkg/netguard.ValidateHost`；运行时还会在拨号阶段对域名解析出的每个 IP 再做一次校验，并禁用环境代理与重定向。

### 6.5 调用日志

- **列表** `GET /api/logs`：查询参数 `start_time`、`end_time`（Unix 毫秒）、`system_code`、`service_id`、`request_id`、`esb_status`（`OK`/`REJECTED`/`UPSTREAM_ERROR`/`TIMEOUT`）、`page`（≥1，默认 1）、`page_size`（1–100，默认 20）。结果按 `id` 倒序，返回 `{"items":[...],"total":N}`。
- **详情** `GET /api/logs/{id}`：返回完整记录，包括请求/响应头 JSON、Query 参数 JSON、请求/响应报文（文本原样；二进制以 `base64:` 前缀）、`resp_status`、`esb_status`、`duration_ms`、`error_msg`、`attempt_no`、`retry_of_request_id` 等。
- **viewer 裁剪**：`viewer` 角色在列表与详情仅拿到 3.9 所列 11 个白名单字段。
- **前端交互**：日志页支持时间范围、系统、服务编号、Request ID、状态筛选与分页；点击行打开详情抽屉（分栏展示 JSON 与报文）；失败记录显示“重试”按钮。
- **审计写入时机**：拒绝（校验/鉴权/限流/熔断/占位冲突）在返回错误前写入 `REJECTED` 记录；上游成功/失败/超时在响应回传前写入终态记录；异步写入存在最多一个刷盘周期（默认 200ms）的可见延迟，且 MySQL 不可达时可能延后。

### 6.6 手动重试

前置条件：

1. 记录 `esb_status != OK`（成功记录重试返回 `409 RETRY_NOT_ALLOWED`）；
2. `attempt_no < 5`（一条记录最多被重试到第 5 次尝试）；
3. 历史记录未包含脱敏 `***`（请求头值、Query 参数值、命中 `ESB_AUDIT_MASK_FIELDS` 的 JSON 字段为 `***` 时拒绝，返回 `409 RETRY_NOT_ALLOWED`，避免把占位符发给上游）；
4. 原系统与服务仍存在且启用；
5. `esb-admin` 与 `esb-proxy` 同时配置了相同的 `ESB_INTERNAL_TOKEN`，且 proxy 已注册 `/internal/retry`。

执行结果：

- 成功：`201` 返回新 `CallLog`（含新 `request_id`、`retry_of_request_id`、`attempt_no+1`）；前端自动按新 `request_id` 筛选，便于对照；
- 失败：`502 RETRY_FAILED`（固定 `message: retry failed`，附新 `request_id`）；详细原因只写 `esb-admin` 与 `esb-proxy` 的服务端日志；
- 触发限流或熔断：同样返回 `502 RETRY_FAILED`，不会绕过弹性控制；`attempt_no` 已达上限时同样失败；
- 每次重试成功后写管理审计 `log.retry`。

### 6.7 账号管理

- **字段**：`username`（唯一）、`display_name`、`role`（`admin`/`operator`/`viewer`）、`enabled`、`password`。
- **创建**：`POST /api/accounts`；`enabled` 省略默认 `true`；`password` 必须满足口令策略（12–1024 字符且不在弱口令表），否则 `400 INVALID_PARAM`。
- **修改**：`PUT /api/accounts/{id}`；`enabled` 为可选指针：省略继承原值；`password` 留空保持原口令；`username`、`display_name`、`role` 需完整提交（前端表单全量提交）。
- **会话撤销**：仅当密码变化、角色变化或停用账号时，撤销该账号的全部会话；只改显示名等非安全字段不会踢出登录。
- **保护规则**：
  - 不能删除、停用或降级最后一个启用的管理员（`409 LAST_ADMIN`）；
  - 当前登录账号不能删除、停用或降级（`409 SELF_ACCOUNT`）；
  - 登录时对不存在的用户名执行等价耗时校验（`VerifyDummy`），账号停用与非本人口令失败对外均为 `401 INVALID_CREDENTIALS`。
- **角色说明**：`GET /api/auth/roles` 返回内置角色及其权限点，供前端展示；角色不可自定义。
- **共享令牌**：`ESB_ADMIN_TOKEN` 可直接调用全部管理 API（`X-Admin-Token` 或 `Authorization: Bearer`），等同超级管理员、绕过 RBAC 与登录限流；不得下发给只读用户或前端页面。

### 6.8 配置热生效与缓存

| 配置对象 | 生效方式 |
|---|---|
| 系统、服务（含启停、目标地址、超时、转换规则、透传头、SSRF 授权） | `esb-proxy` 每次请求实时查询 SQLite，保存后立即生效，无需重启 |
| 账号、角色、会话 | `esb-admin` 每次请求实时查 SQLite；会话撤销立即生效（已签发但被撤销的令牌下次请求即 401） |
| 下游凭据密文 | 写入后实时读取；proxy 在首次使用凭据时通过 `sync.Once` 读取并缓存密钥环环境变量 → **轮换 `ESB_CREDENTIAL_KEY(S)` 后需重启 proxy** |
| 环境变量类配置（超时上限、队列、限流、熔断、OTel、TLS、安全策略） | 进程启动时读取，修改后需重启对应进程 |
| 管理台前端资源 | 修改源码后需重新 `npm run build` 更新 `web/dist`；浏览器刷新即可 |

### 6.9 管理审计（`sys_admin_audit`）

- 记录动作：`account.create`、`account.update`、`account.delete`、`system.create`、`system.update`、`system.delete`、`service.create`、`service.update`、`service.delete`、`log.retry`。
- 字段：`actor`（操作者用户名，令牌调用为 `api-token`）、`role`、`action`、`target_type`、`target_id`、`detail`（如 `system_id=… service_id=… target_url=… auth_type=… enabled=…`，重试为 `new_request_id=… esb_status=…`）、`created_at`。
- 写入为尽力而为：失败只记 WARN 日志，不阻断管理操作；当前没有查询 API 或管理台界面（已知局限，见 7.9），可用 SQLite 客户端只读查询：`SELECT * FROM sys_admin_audit ORDER BY id DESC LIMIT 50;`。

### 6.10 管理 API 速查

| 方法与路径 | 权限 | 说明 |
|---|---|---|
| `POST /api/auth/login` | 公开（限流） | 登录，返回会话令牌与权限 |
| `POST /api/auth/logout` | 已登录 | 撤销当前会话 |
| `GET /api/auth/session` | 已登录 | 当前账号、角色、权限、令牌到期时间 |
| `GET /api/auth/roles` | 已登录 | 内置角色与权限点 |
| `GET /api/accounts` | `accounts:read` | 账号列表 |
| `POST /api/accounts` | `accounts:write` | 新增账号 |
| `PUT /api/accounts/{id}` | `accounts:write` | 修改账号（省略 `enabled` 继承原值） |
| `DELETE /api/accounts/{id}` | `accounts:write` | 删除账号 |
| `GET /api/systems` | `systems:read` | 系统列表 |
| `POST /api/systems` | `systems:write` | 新增系统 |
| `PUT /api/systems/{id}` | `systems:write` | 修改系统 |
| `DELETE /api/systems/{id}` | `systems:write` | 删除系统（仍有服务时 409） |
| `GET /api/services?system_id=` | `services:read` | 服务列表（可按系统过滤） |
| `POST /api/services` | `services:write` | 新增服务 |
| `PUT /api/services/{id}` | `services:write` | 修改服务 |
| `DELETE /api/services/{id}` | `services:write` | 删除服务 |
| `GET /api/logs` | `logs:read` | 日志分页筛选 |
| `GET /api/logs/{id}` | `logs:read` | 日志详情 |
| `POST /api/logs/{id}/retry` | `logs:retry` | 手动重试 |
| `GET /healthz`、`/healthz/live`、`/healthz/ready` | 无鉴权 | 健康检查（admin 自身） |

### 6.11 进程启停与状态

```powershell
.\scripts\deploy.ps1 -Status    # 查看三进程状态（PID、存活、端口、签名）
.\scripts\deploy.ps1 -Stop      # 仅停止本脚本启动的实例（校验 PID + 启动时间签名）
.\scripts\deploy.ps1 -Build     # 强制重新构建后启动
.\scripts\deploy.ps1            # 缺二进制时构建并启动
```

- `run/esb-*.pid` 记录 PID 与进程启动时间签名；脚本停止前会核对签名，避免 PID 复用后误杀其他进程。
- 手动停止时，请按自己启动的具体 PID 结束进程，不要按进程名批量结束（同一台机器可能存在其他同名程序）。
- 停止顺序不影响数据一致性：`esb-proxy` 的 `Close` 会等待审计 worker 刷完队列；SQLite 使用 WAL，三进程可随时重启。
- 状态判定推荐直接查健康端点：`curl http://127.0.0.1:8080/healthz/ready`、`curl http://127.0.0.1:8081/healthz`、`curl http://127.0.0.1:8082/healthz/ready`。

---

## 7. 运维实施

### 7.1 健康检查与探针

| 进程 | `/healthz/live` | `/healthz/ready` | `/healthz`（兼容） |
|---|---|---|---|
| `esb-proxy` | 恒 200 `{"status":"alive","role":"proxy"}` | `ReadyHandler` + `ProxyReadyCheck` | SQLite 可达 200，否则 503；输出审计队列统计与降级标记 |
| `esb-admin` | 恒 200 | SQLite 必需、MySQL 仅影响 `degraded` | SQLite 与 MySQL 任一不可用即 503 |
| `esb-web` | 恒 200 | `web/dist/index.html` 存在则 200 | 无独立 `/healthz` 兼容端点（使用 live/ready） |

**`esb-proxy` 的 `/healthz/ready` 响应字段**（200 或 503）：

```json
{
  "status": "ready",
  "role": "proxy",
  "sqlite": true,
  "mysql": true,
  "degraded": false,
  "audit_disabled": false,
  "audit_failures_window": 0,
  "audit_async": {"written": 123, "dropped": 0, "failed": 0, "queued": 0},
  "dedup_fallbacks": 0,
  "otel_export_failures": 0,
  "otel_dropped_spans": 0
}
```

判定规则：

- `ready = sqlite 可达`；当 `ESB_READY_MAX_AUDIT_FAILURES > 0` 且 60 秒滑动窗口内 `audit_failures_window > 阈值` 时返回 `503 not_ready`；
- MySQL 配置后不可达本身不会让 proxy `not_ready`（转发不依赖审计同步完成）；
- `degraded=true` 当且仅当以下任一成立：审计队列 `dropped + failed > 0`、`dedup_fallbacks > 0`、OTLP 导出失败或丢弃 span、显式无审计模式；
- `ESB_ALLOW_NO_AUDIT=true` 且无 DSN 时：`degraded=true`、`audit_disabled=true`、`audit_async="disabled"`。

**Kubernetes 探针建议（参考，非仓库内置）**：

```yaml
# esb-proxy（其他进程同理替换端口与路径）
livenessProbe:
  httpGet: { path: /healthz/live, port: 8080 }
  initialDelaySeconds: 3
  periodSeconds: 10
readinessProbe:
  httpGet: { path: /healthz/ready, port: 8080 }
  initialDelaySeconds: 3
  periodSeconds: 10
  failureThreshold: 3
```

> 注意：SQLite 配置库是本地文件，多副本部署需共享存储或改用其他方案（见 7.9）。

**`esb-admin` 的 `/healthz/ready`**：`{"status":"ready","role":"admin","sqlite":true,"mysql":true,"degraded":false}`；`sqlite=false` 时 503；MySQL 不可达时 `ready` 仍为 200 但 `degraded=true`（此时日志接口不可用，部署脚本的 `/healthz` 仍是 503 并识别为降级存活）。

### 7.2 监控指标

- 仅 `esb-proxy` 暴露 `GET /metrics`（Prometheus 文本格式）。
- 访问控制：回环地址直接放行；非回环必须配置 `ESB_METRICS_TOKEN` 并携带 `X-Metrics-Token` 或 `Authorization: Bearer <token>`，否则 `403 FORBIDDEN`。

**抓取配置参考**：

```yaml
scrape_configs:
  - job_name: openesb
    metrics_path: /metrics
    scheme: http
    static_configs:
      - targets: ['127.0.0.1:8080']
    # 跨主机抓取时：
    # authorization:
    #   credentials: <ESB_METRICS_TOKEN>
```

**指标含义与排障用法**：

| 指标 | 看什么 | 典型异常信号 |
|---|---|---|
| `esb_forward_total{system,service,status}` | 各系统/服务成功与失败量 | `status="UPSTREAM_ERROR"`/`TIMEOUT` 占比升高 → 上游异常 |
| `esb_forward_duration_seconds` | 转发耗时分布 | 均值/长尾升高 → 上游慢或网络问题 |
| `esb_reject_total{code}` | 各错误码拒绝量 | `ESB_42901` 限流、`ESB_50301` 熔断、`ESB_40901` 重复提交、`ESB_40101` 签名失败 |
| `esb_audit_error_total` | 同步路径审计写入失败 | 持续增长 → 审计库/队列异常 |
| `esb_retry_total` | 手动重试次数 | 突增 → 上游故障后人工处置 |
| `esb_audit_disabled` | 是否处于无审计降级 | 为 1 表示显式关闭审计（需评估风险） |
| `esb_otel_export_failure_total` / `esb_otel_dropped_spans_total` | OTLP 导出健康 | 增长 → Collector 不可达或超时 |
| `esb_dedup_fallback_total` | 幂等占位 fail-open 次数 | 增长 → MySQL 抖动，重复请求风险窗口 |

**告警规则参考（建议，非仓库内置）**：

```yaml
groups:
  - name: openesb
    rules:
      - alert: OpenESBUpstreamErrors
        expr: sum(rate(esb_forward_total{status=~"UPSTREAM_ERROR|TIMEOUT"}[5m])) / clamp_min(sum(rate(esb_forward_total[5m])), 1) > 0.05
        for: 5m
        labels: { severity: warning }
        annotations: { summary: "OpenESB 上游错误率超过 5%" }
      - alert: OpenESBAuditErrors
        expr: increase(esb_audit_error_total[5m]) > 0
        for: 2m
        labels: { severity: warning }
        annotations: { summary: "OpenESB 审计写入出现错误" }
      - alert: OpenESBDedupFallback
        expr: increase(esb_dedup_fallback_total[5m]) > 0
        for: 2m
        labels: { severity: warning }
        annotations: { summary: "OpenESB 幂等占位 fail-open，请检查 MySQL" }
      - alert: OpenESBProxyNotReady
        expr: up{job="openesb"} == 0
        for: 1m
        labels: { severity: critical }
```

### 7.3 日志与链路追踪

**结构化日志**（`slog` JSON，输出到 stderr；脚本运行时重定向到 `logs/esb-*.err.log`）：

| 场景 | 日志位置 | 关键字段 |
|---|---|---|
| 启动信息 | 各进程 stderr | `msg=esb-proxy listening`（`addr`、`strict_ssrf`、`async_audit`）；`esb-admin listening`（`addr`、`proxy`、`audit_configured`）；`esb-web listening`（`addr`、`dir`、`admin_upstream`） |
| 请求拒绝 | `esb-proxy` | `msg="request rejected"`，`request_id`、`trace_id`、`system_code`、`service_id`、`error` |
| 上游失败 | `esb-proxy` | `msg="upstream request failed"` / `"upstream response read failed"` / `"response transformation failed"`，附 `error` |
| 审计写入失败 | `esb-proxy` | `msg="audit write failed"`；异步丢弃不逐条打日志（避免 stderr 风暴），通过 `dropped` 计数与指标观测 |
| 内部重试失败 | `esb-proxy` | `msg="internal retry failed"`（`request_id`、`system_code`、`service_id`、`error`） |
| 管理面重试失败 | `esb-admin` | `msg="retry failed"`，`log_id`、`request_id`、`error` |
| 启动期安全告警 | `esb-admin` | `msg="security policy finding"`，`check`、`level`、`message` |
| 凭据加密不可用 | `esb-admin` | `ERROR credential encryption unavailable error=...` |
| 管理审计写失败 | `esb-admin` | `msg="admin audit write failed"` |
| 过期会话清理失败 | `esb-admin` | `msg="purge expired sessions failed"` |

关联方式：`request_id` 是业务侧 correlation ID，贯穿请求头、响应头与审计表；启用 OTel 时日志同时带 `trace_id`，可用 `request_id` 在日志中反查 `trace_id`，再在追踪系统中定位 span。审计表本身不存 `trace_id`。

**OpenTelemetry（OTLP HTTP）**：

| 变量 | 默认 | 说明 |
|---|---|---|
| `ESB_OTEL_ENABLED` | `false` | 三进程均可启用；`esb-admin`/`esb-web` 对 HTTP 请求创建 span，`esb-proxy` 额外为数据面创建 `Esb/Service` span |
| `ESB_OTEL_ENDPOINT` | `http://127.0.0.1:4318` | OTLP HTTP Collector 地址 |
| `ESB_OTEL_SERVICE_NAME` | 进程默认名 | 服务名（proxy/admin/web 各有默认） |
| `ESB_OTEL_SAMPLE_RATE` | `1.0` | 本地采样率 `0.0–1.0`，由本地策略决定，不被上游 `sampled` 位放大 |

追踪约定：

- 数据面提取入站 W3C `traceparent` 并创建服务 span（固定名称 `Esb/Service`，仅当系统码符合 `[A-Za-z0-9._-]` 且 ≤128 字符时附加 `esb.system_code`，`request_id`/`service_id` 截断 128 字符，防止高基数）；
- 出站转发注入 `traceparent`；**不传播也不接收 `baggage`**；
- OTLP 导出器按设计不重试、不阻塞转发；导出失败与丢弃 span 计入指标与 ready `degraded` 标注（不会导致 not_ready）。

### 7.4 密钥与安全运维

**密钥清单**

| 密钥/变量 | 用途 | 存放与轮换 |
|---|---|---|
| `ESB_ADMIN_PASSWORD` | 初始管理员口令（仅空库首次创建使用） | 环境变量；≥12 位非弱口令；首次登录后改密并删除环境变量 |
| `ESB_ADMIN_TOKEN` | 自动化超管令牌 | 环境变量；越长越随机；泄漏后立即更换并重启 admin |
| `ESB_INTERNAL_TOKEN` | admin → proxy 内部重试共享密钥 | 两端一致；≥32 位随机串；为空即关闭手动重试 |
| `ESB_CREDENTIAL_KEY` / `ESB_CREDENTIAL_KEYS` | 下游凭据主密钥/密钥环 | 见下方“凭据密钥轮换” |
| `ESB_DATA_AUTH_SECRET` | 数据面入站 HMAC 密钥 | 调用方与总线一致；按系统派生；轮换需协调调用方 |
| `ESB_METRICS_TOKEN` | 非回环抓取 `/metrics` 的令牌 | 可选；更换后重启 proxy |
| TLS 证书/私钥 | 三进程 HTTPS | 文件；按证书有效期更新后重启对应进程 |

**凭据密钥轮换（零停机）**

1. 生成新密钥（32 字节随机、Base64）：把新密钥放到 `ESB_CREDENTIAL_KEYS` 首位（`<newkid>:<base64>`），旧密钥保留在列表中（或继续用 `ESB_CREDENTIAL_KEY` 兼容 v1 密文），重启三个进程（proxy 至少需重启以读取新密钥环）；
2. 备份 `data/esb_config.db` 后，将存量 `v1` 或旧 `kid` 密文重封为 `v2:<新kid>:<base64>` 格式（通过管理台重新保存服务凭据，或按内部工具流程迁移）；
3. 确认无旧密文后，从 `ESB_CREDENTIAL_KEYS` 移除旧密钥并重启。

注意：

- v2 密文以 `kid` 作为 AEAD 附加数据，改标 `kid` 无法解密；升级前写入的无 AAD v2 密文仍可被读取一次（仍按原 `kid` 找密钥），重新密封后带绑定；
- 历史未加密明文凭据不再兼容放行，会解密失败；
- 密文丢失或密钥全部丢失时，只能重新填写每个服务的下游凭据。

**入站 HMAC 签名（供调用方对接）**

- 请求头：`X-ESB-Timestamp: <Unix 秒>`、`X-ESB-Signature: sha256=<hex>`；
- 密钥：`K = HMAC-SHA256(ESB_DATA_AUTH_SECRET, system_code)`；
- 规范串（各段以 `\n` 连接，最后直接接请求体字节）：

```text
METHOD\n
REQUEST_ID\n
SYSTEM_CODE\n
SERVICE_ID\n
TIMESTAMP\n
PATH（如 /Esb/Service/A）\n
CANONICAL_QUERY（r.URL.Query().Encode()，即按键排序并 URL 编码）\n
REQUEST_BODY
```

- 签名：`hex(HMAC-SHA256(K, 规范串))`；时间戳允许 ±300 秒偏差；缺失、格式错误、超窗或签名不匹配均返回 `401 ESB_40101` 并写审计；
- 只要配置了 `ESB_DATA_AUTH_SECRET` 即默认强制校验；`ESB_DATA_AUTH_REQUIRED=false` 可仅配置不校验（不推荐）；`true` 但密钥为空时所有请求都会因校验失败被拒。

**启动期安全策略（`ESB_SECURITY_POLICY`）**

| 检查项 | 触发条件 | 级别 |
|---|---|---|
| `weak_admin_password` | `ESB_ADMIN_PASSWORD` 为空/不足 12 位/超 1024 位/在弱口令表内 | 告警或拒绝启动（`fail`） |
| `weak_token` | `ESB_ADMIN_TOKEN` 或 `ESB_INTERNAL_TOKEN` 长度不足 16 或为示例值 | 同上 |
| `weak_credential_key` | 凭据密钥为示例值或低熵 | 同上 |
| `no_admin_credentials` | 未配置 `ESB_ADMIN_TOKEN` 且账号库为空 | 同上 |
| `ssrf_relaxed` | `ESB_STRICT_SSRF=false` | 同上 |

建议：生产环境将 `ESB_SECURITY_POLICY` 设为 `fail`，先在预发环境确认没有告警后再启用。

**可信代理**：`ESB_TRUSTED_PROXIES` 为空时仅信任回环代理（`127.0.0.1/32`、`::1/128`），同机 `esb-web` 反代下登录限流仍按真实客户端 IP 计数；`none` 关闭 `X-Forwarded-For` 采信；其他非法值回退回环默认。跨机反代（如 Nginx）需把代理 IP/CIDR 加入此变量。

### 7.5 备份与恢复

**SQLite 配置库（`data/esb_config.db`）**

- 在线逻辑备份：`VACUUM INTO`（SQLite 3.27+ 可用）；或停三进程后复制文件（连同 `-wal`/`-shm` 一并复制更稳妥）。
- 自动备份：系统表迁移前自动生成 `<db>.pre-migration.bak`（已存在则加时间戳，不覆盖）；该备份只在迁移时产生，不能替代日常备份。
- 恢复：停止三进程 → 用备份替换 `data/esb_config.db`（并清理残留 `-wal`/`-shm`）→ 启动；`esb-proxy`/`esb-admin` 启动时会自动执行 schema 检查与必要的迁移。
- 备份对象：系统、服务（含加密凭据密文）、账号会话、管理审计。**密钥不在库内**，恢复后仍需相同的 `ESB_CREDENTIAL_KEY(S)` 才能解密下游凭据。

**MySQL 审计库**

- 至少备份 `esb_call_log` 与 `esb_request_claim`（后者可重建，但清空会丢失正在处理中的幂等保护语义，建议停机窗口操作）。
- 示例：`mysqldump --single-transaction --routines=false --triggers=false openesb esb_call_log esb_request_claim > openesb_audit_$(date +%F).sql`（按实际库名/账号替换）。
- 当前系统**没有内置审计归档与保留期**：`esb_call_log` 会持续增长。建议运维侧按业务合规要求定期归档（如按 `created_at` 导出后删除旧数据），或建立分区/清理作业；清理前确认不影响审计追溯与重试（重试依赖被清理前的原记录）。

**密钥备份**：妥善保存 `ESB_CREDENTIAL_KEY(S)`（与数据库分开存放，例如密码管理器或密钥管理系统）。丢失后已存服务凭据不可解密，需要逐个重新填写。

### 7.6 容量与参数调优

| 参数 | 默认 | 调优建议 |
|---|---|---|
| `ESB_AUDIT_QUEUE_SIZE` | 8192 | 按“峰值 QPS × 可容忍审计中断秒数”估算；过小会在 MySQL 抖动时丢弃审计，过大占用内存 |
| `ESB_AUDIT_BATCH_SIZE` / `ESB_AUDIT_FLUSH_MS` | 64 / 200 | MySQL 写入压力大时增大批量或间隔；对审计时效敏感时减小间隔（代价是更多 SQL 往返） |
| `ESB_READY_MAX_AUDIT_FAILURES` | 0（不启用） | 需要自动脱离流量时设为 60 秒窗口可接受的失败数（如 `50`）；恢复后窗口滑过自动恢复 |
| `ESB_GLOBAL_QPS` / `ESB_TENANT_QPS` | 0 | 明确上下游容量后设置；租户阈值按 `system_code/service_id` 生效 |
| `ESB_CIRCUIT_ERROR_RATE` 等 | 0 / 10s / 10 / 30s / 3 | 建议 `0.5` 起步；上游慢且恢复需要时间时适当增大冷却时间 |
| `ESB_REQUEST_TIMEOUT_MS` / `timeout_ms` | 10000 → 10000 | 按下游 P99 与业务 SLA 设定；注意 `WriteTimeout = 超时上限 + 5s` |
| `ESB_MAX_BODY_BYTES` | 1 MiB | 下游报文较大时调大，同时评估 MySQL `max_allowed_packet` 与审计表体积 |
| SQLite 连接 | 单连接/进程 | 适合配置读多写少；管理写操作频繁或需要多副本时见 7.9 局限 |
| MySQL 连接 | proxy 16/8；admin 32/16（懒连接） | 按审计吞吐与数据库连接上限调整（属于代码常量，非环境变量） |

性能备注：500 并发压测基线见 `docs/tests/v2-self-check-v2.1.md`；审计报告记录的“额外开销 ≤5ms（不含下游耗时）”目标尚未达成，属于已知性能差距（7.9）。

### 7.7 故障排查手册

| 现象 | 最可能原因 | 定位与处置 |
|---|---|---|
| 管理台 `/api/logs` 返回 `500 {"code":"INTERNAL","message":"could not query logs"}` | `esb-admin` 连不上 MySQL 审计库或库/表不可用（DSN 指向不存在的库、账号无权限、MySQL 未启动） | 访问 `http://127.0.0.1:8081/healthz`：若 `mysql:false`，核对 `ESB_MYSQL_DSN` 的库名、账号与授权（用同一账号执行 `SHOW DATABASES; SHOW GRANTS;`）；修正 DSN 后重启 `esb-admin`。`/api/logs` 的 500 本身不记录具体错误，先看 healthz |
| 管理台保存服务返回 `400 {"code":"INVALID_PARAM","message":"invalid service"}`，且表单带了 `auth_credential` | ① `ESB_CREDENTIAL_KEY` 不是 Base64 32 字节（或 `ESB_CREDENTIAL_KEY(S)` 解码失败），`esb-admin` 加密器为空，加密步骤报错；② 字段校验失败（Basic 缺用户名/凭据、API Key 缺头名、URL 非 http(s)、严格 SSRF 拦截私网、转换规则非法、超时超界） | 查看 `logs/esb-admin.err.log` 是否有 `credential encryption unavailable`；有则按 7.4 重新生成合法 key 并重启 admin。若日志无此错误，逐项检查字段：内网地址需勾选 `allow_private_target`；报文字段别写错；用管理 API 返回体定位 |
| 转发返回 `401 ESB_40101` | 开启了入站签名但未携带/签名不对；时间戳超 ±300 秒；密钥不一致；服务端时钟漂移 | 核对 `ESB_DATA_AUTH_SECRET`、`X-ESB-Timestamp`/`X-ESB-Signature` 与规范串；注意配置了密钥即默认强制校验；检查服务器时间同步 |
| 转发返回 `409 ESB_40901` | 同一 `(system_code, request_id)` 已成功或仍在处理；进程崩溃残留 `CLAIMED` | 用新 `request_id` 重试；确认确实需要重复使用该 ID 时，等待 reaper（15 分钟）或人工删除该行 `esb_request_claim`；检查是否调用方重试未换 ID |
| 转发返回 `429 ESB_42901` | 触发全局限流或租户限流 | 看响应 `Retry-After`；核对 `ESB_GLOBAL_QPS`/`ESB_TENANT_QPS` 与突发流量；必要时调大或按业务分流 |
| 转发返回 `503 ESB_50301` | 服务熔断打开 | 查看上游 5xx/超时；熔断冷却后自动半开探测；排查上游后等待恢复，勿盲目关闭熔断 |
| 转发返回 `502 ESB_50201` | 上游不可达/超时；响应体超过 `ESB_MAX_BODY_BYTES` 被截断（按失败处理） | 查审计记录 `esb_status`（`TIMEOUT`/`UPSTREAM_ERROR`）与 `error_msg`；确认网络与上游耗时；必要时调大 `timeout_ms` 或 `ESB_MAX_BODY_BYTES` |
| 手动重试按钮报 502 或提示不可用；直接调 `/internal/retry` 返回 404 | `ESB_INTERNAL_TOKEN` 为空（proxy 不注册该路由）或 admin 与 proxy 的 token 不一致；proxy 未启动；`ESB_PROXY_URL` 配错 | 两端设置相同的 `ESB_INTERNAL_TOKEN` 并重启；检查 admin 日志 `proxy retry returned HTTP ...`；用 `curl -X POST http://127.0.0.1:8080/internal/retry -H "X-Internal-Token: ..."` 验证路由存在 |
| 重试返回 `409 RETRY_NOT_ALLOWED` | 原记录已成功；或原记录含脱敏 `***`（请求头、Query 参数或命中掩码字段的报文体）；或记录不存在 | 属预期行为；含敏感字段的请求无法重放，需要业务侧重新发起或用原始数据手工补单 |
| 重试返回 `502 RETRY_FAILED` | 重试次数达 5 次上限；重试触发限流/熔断；上游失败；代理返回其他错误 | 查 `esb-admin` 日志 `msg="retry failed"` 与 proxy 日志的 `error`；确认 `attempt_no` 是否已达 5 |
| 浏览器访问管理台提示 `502 ESB_50202` | `esb-web` 无法连到 `esb-admin`（未启动、`ESB_ADMIN_UPSTREAM` 错误、TLS 协议不匹配） | 启动 admin；核对 `ESB_ADMIN_UPSTREAM`（开启 admin TLS 时需 `https://`）；检查端口 |
| `/api/*` 全部 `401` | 未登录或会话过期；升级后旧会话失效；无任何可用凭据 | 重新登录；管理员通过初始管理员或 `ESB_ADMIN_TOKEN` 处理；确认 admin 已配置 `ESB_ADMIN_TOKEN` 或存在启用账号 |
| 登录返回 `429 TOO_MANY_ATTEMPTS` | 连续失败触发限流（默认 5 次/60 秒，另有全局上限） | 等待窗口（`Retry-After`）；确认密码；反代场景检查 `ESB_TRUSTED_PROXIES` 是否正确（否则所有客户端可能被合并计数） |
| `/healthz/ready` 返回 `503 not_ready` | SQLite 不可达；或 `ESB_READY_MAX_AUDIT_FAILURES>0` 且 60 秒窗口审计失败超阈值 | 检查 SQLite 文件权限/磁盘/路径；查看 `audit_failures_window` 与 MySQL 可用性；阈值调大或修复数据库 |
| `/healthz/ready` 为 200 但 `degraded=true` | 审计 `dropped+failed>0`；去重 fail-open；OTLP 导出失败/丢弃 span；无审计模式 | 按字段定位：MySQL 吞吐/连接问题、Collector 不可达、队列容量过小；修复后对应指标不再增长但 `dropped+failed` 累计值仍在，重启 proxy 清零或按告警判断 |
| `/metrics` 返回 `403 FORBIDDEN` | 非回环访问且未配置/未携带 `ESB_METRICS_TOKEN` | 配置 `ESB_METRICS_TOKEN` 并在抓取端带 `X-Metrics-Token` 或 Bearer；或在回环抓取 |
| `esb-admin` 启动即退出，日志有 `security policy finding` | `ESB_SECURITY_POLICY=fail` 且存在弱口令/弱令牌/弱密钥/无管理凭据/SSRF 放宽 | 按日志 `check` 修复对应环境变量；临时可设 `warn` 定位 |
| `esb-admin` 启动即退出，日志有 `credential encryption unavailable` | `ESB_CREDENTIAL_KEY`/`ESB_CREDENTIAL_KEYS` 解码失败 | 生成 Base64 32 字节密钥并设置正确变量名；见 7.4 |
| SQLite 相关启动失败：`migrate ...` / `disk I/O` / `database is locked` | 迁移备份或事务失败；磁盘满/权限不足；多进程/外部工具长时间持锁 | 查看日志与 `<db>.pre-migration.bak`；确保磁盘与权限；停止持有 SQLite 的外部客户端；迁移失败时进程已回滚并拒绝启动，原库未被破坏 |
| 页面正常但日志/服务列表为空或 404 | 浏览器缓存旧前端、`web/dist` 未重新构建、`esb-admin` 未启动 | 重新构建前端并刷新；检查 `esb-web` 反代目标 |
| 审计记录里看不到报文/头（viewer 登录） | 设计如此：`viewer` 仅返回 11 个白名单字段 | 用 `admin`/`operator` 账号查看完整详情 |

### 7.8 发布与回滚

**发布前检查**

- CI 全绿（gofmt、vet、`go test -race`、前端构建）；
- 备份 `data/esb_config.db` 与 MySQL 关键表；
- 确认环境变量已按变更更新（尤其是升级后必填项，如 `ESB_MYSQL_DSN`、`ESB_INTERNAL_TOKEN`、`ESB_CREDENTIAL_KEY`）；
- 若变更 `ESB_DATA_AUTH_SECRET`、入站签名规范或凭据头透传策略，提前通知调用方；
- 预先在预发环境验证 `/healthz/ready`、`/api/logs`、一次转发、一次手动重试。

**发布步骤（单机/维护窗口）**

1. 停止三进程（`deploy.ps1 -Stop` 或 `systemctl stop` 三单元）；
2. 替换 `bin/*` 与 `web/dist`；
3. 更新环境变量文件；
4. 启动（`deploy.ps1 -Build` 或 `systemctl start`）；
5. 验证健康端点与关键链路；观察日志与指标 10–15 分钟。

**回滚**

1. 停止三进程；
2. 换回上一版二进制与 `web/dist`；
3. 若新版本执行过 SQLite 迁移或写入了不兼容数据：用发布前备份恢复 `data/esb_config.db`（必要时使用自动生成的 `.pre-migration.bak`），MySQL 审计表一般向前/向后兼容，但新表 `esb_request_claim` 可保留；
4. 启动并验证。

> 三进程共享单一 SQLite 文件，不支持无停机蓝绿/滚动升级（新老版本同时写同一配置库有 schema 风险）；需要变更时安排短暂维护窗口。

### 7.9 已知局限与后续规划

以下为当前代码基线的已知边界，排期与优先级另行管理：

| 项 | 说明 |
|---|---|
| SQLite 单机单文件 | 配置库不支持多副本共享；`esb-proxy`/`esb-admin` 需在同一主机或共享本地路径；大规模水平扩展需先解决配置存储共享问题 |
| 前端会话存储 | 令牌存 `localStorage`，已用 CSP 等响应头缓解 XSS 面，但未采用 HttpOnly Cookie 会话 |
| 无容器与部署编排 | 仓库未提供 Dockerfile / docker-compose / Helm；`deploy.ps1` 仅 Windows；Linux 需自建 systemd 或脚本（参考 5.7） |
| 无内置告警与 SLO 模板 | 指标齐备，但告警规则、仪表盘、SLO 文档需运维侧自建（7.2 仅给参考） |
| 审计归档与保留期 | `esb_call_log` 无自动归档/清理；需运维侧定期归档（7.5） |
| 性能目标差距 | “500 并发下额外开销 ≤5ms”设计目标在现有压测中未达成（见 `docs/tests/v2-self-check-v2.1.md`） |
| 限流/登录限流为进程内 | 多实例部署不共享限流计数；登录限流对单账号的分布式尝试有全局上限但与实例数相关 |
| 重试语义限制 | 含脱敏 `***` 的记录不可重试（未实现密文保存原报文重放）；重试不参与 `esb_request_claim` 占位；单条最多 5 次 |
| 脱敏为子串匹配 | `ESB_AUDIT_MASK_FIELDS` 采用大小写不敏感子串匹配，可能过度掩码（如键名 `tokenizer` 也命中 `token`） |
| 管理审计能力有限 | 仅写 `sys_admin_audit`，无查询 API/界面，不记录登录/登出；写入失败不阻断操作 |
| 审计错误不落具体原因 | `/api/logs` 查询失败时管理端只返回通用 `INTERNAL`，需要结合 `/healthz`/日志定位；服务保存失败统一 `invalid service`，凭据加密器未配置与字段错误同为 400 |
| 模块名历史遗留 | `go.mod` 模块路径为 `github.com/openesb/forwardmq`，与项目名 OpenESB 不同 |
| `ESB_ALLOW_NO_AUDIT` 影响面 | 显式关闭审计会同时关闭幂等占位与 `request_id` 拒重放保护，仅建议演示/排障使用 |
| 错误码可观测 | 数据面拒绝与转发指标按错误码维度输出，但管理面 API 失败无统一指标 |
| 覆盖率门槛 | 单测覆盖面广但未在 CI 设置覆盖率阈值；依赖供应链扫描未纳入 CI |

后续规划建议（非承诺）：补齐容器化与 Linux 服务示例、审计归档任务、前端会话改 Cookie 方案、事件/指标统一告警模板、重试加密原始报文方案、配置库多副本方案、性能专项优化。

---

## 8. 附录

### 8.1 相关文档

| 文档 | 说明 |
|---|---|
| [README.md](../../README.md) / [README_EN.md](../../README_EN.md) | 项目快速说明、环境变量、升级与迁移 |
| [requirements-v3.0.md](../requirements/requirements-v3.0.md) | 当前需求文档（取代 `requirements-v2.0.md`） |
| [requirements-v2.0.md](../requirements/requirements-v2.0.md) | 历史需求文档（保留） |
| [audit-fixes-v1.0.md](../tests/audit-fixes-v1.0.md) | 审计 v1.0 修复对照（38 条发现 + S1–S3） |
| [audit 原文 code-audit-v1.0.md](../tests/code-audit-v1.0.md) | 代码审计报告 |
| [e2e-p1-full-regression-v1.0.md](../tests/e2e-p1-full-regression-v1.0.md)、[e2e-p0-full-flow-v1.0.md](../tests/e2e-p0-full-flow-v1.0.md) | 真库端到端回归报告 |
| [v2-self-check-v2.1.md](../tests/v2-self-check-v2.1.md) | 500 并发压测基线与已知缺口 |
| [docs/README.md](../README.md) | 文档索引与版本规范 |

### 8.2 常用命令速查

```bash
# 健康检查
curl -s http://127.0.0.1:8080/healthz/ready
curl -s http://127.0.0.1:8081/healthz
curl -s http://127.0.0.1:8082/healthz/ready
curl -s http://127.0.0.1:8080/metrics

# 登录获取会话令牌（替换账号、口令与主机）
curl -s -X POST http://127.0.0.1:8082/api/auth/login \
  -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"<password>"}'

# 转发调用（不带入站签名时）
curl -i -X POST "http://127.0.0.1:8080/Esb/Service/A?biz=1" \
  -H "X-ESB-System-Name: A" \
  -H "X-ESB-Service-Id: SVC_ORDER_CREATE" \
  -H "X-ESB-Request-Id: req-20261228-0001" \
  -H "Content-Type: application/json" \
  -d '{"order_id":"10001"}'

# 查询日志（Bearer 会话）
curl -s "http://127.0.0.1:8082/api/logs?page=1&page_size=20&request_id=req-20261228-0001" \
  -H "Authorization: Bearer <session-token>"

# 手动重试
curl -s -X POST "http://127.0.0.1:8082/api/logs/1/retry" \
  -H "Authorization: Bearer <session-token>"
```

### 8.3 版本记录

| 版本 | 日期 | 变更 |
|---|---|---|
| v1.0 | 2026-12-28 | 首次发布：完整介绍项目结构、工作原理、代码实现、项目部署、服务管理与运维实施 |

---

English README: [README_EN.md](../../README_EN.md)


