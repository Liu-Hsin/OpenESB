# OpenESB · 配置驱动同步服务总线 · 完整需求文档

| 项目 | 内容 |
|---|---|
| 文档版本 | v2.0（取代 v1.0 异步转发队列方案） |
| 修订日期 | 2026-12-25 |
| 状态 | 需求定稿，可分发开发 |
| 读者 | 项目负责人、Agent A、Agent B、Agent C、测试与运维 |
| 后端语言 | Go 1.22+ |
| 前端框架 | Vue 3 + Vite，构建产物由 Go 服务托管 |
| 关联文档 | `docs/development/agent-a-dev-v2.0.md`、`docs/development/agent-b-dev-v2.0.md`、`docs/development/agent-c-dev-v2.0.md` |

---

## 1. 项目概述

### 1.1 定位

OpenESB 是一套**配置驱动的企业级同步服务转发总线**。运维人员通过前端维护界面登记「系统标识、接口编号/服务名称、目标系统接口地址」，总线为调用方生成统一入口；调用方携带系统标识与服务编号访问入口，总线完成归属校验、路由查表、可选报文转换后，同步调用目标系统并**将目标响应原样回传调用方**。

### 1.2 与 v1.0 的根本差异

| 维度 | v1.0（旧） | v2.0（本版） |
|---|---|---|
| 转发语义 | 异步入队，返回 202，不回传下游响应 | **同步代理，B 的响应原路返回 A** |
| 路由依据 | 按目标 host 哈希分区 | **前端配置台账 + 请求头校验** |
| 配置来源 | 静态 YAML / 环境变量 | **SQLite 配置库 + 前端维护** |
| 审计 | 无 | **MySQL 全量记录头、参数、报文、状态、耗时** |
| 重试 | 指数退避自动重试 + DLQ | **系统不自动重试，运维手动点击重试** |
| 队列 | 主链路核心 | **降级为可选异步模式与调用留痕** |
| 前端 | 无 | **Vue 3 管理界面，由 Go 托管** |

### 1.3 核心目标

1. **零代码接入**：新增 A→B 转发只需前端配置，无需改代码或重启
2. **安全可控**：系统名与服务编号强校验，拒绝越权与错配调用
3. **全程可追溯**：每一次调用的请求头、请求参数、请求报文、响应头、响应报文均落库
4. **故障可恢复**：失败不自动重试，运维在界面上一键重放原始请求

### 1.4 术语表

| 术语 | 定义 |
|---|---|
| 系统（`system_code`） | 接入系统的唯一标识，如 `A`，对应 `/Esb/Service/A`，同时是请求头 `X-ESB-System-Name` 的取值 |
| 系统描述（`description`） | 系统的可选说明文字，不参与路由与校验 |
| 服务编号（`service_id`） | 接口编号或接口服务名称，由请求头传递，作为路由主键之一 |
| 请求标识（`request_id`） | 请求头 `X-ESB-Request-Id` 的值，全链路唯一标识与审计主键 |
| 统一入口 | `/Esb/Service/{system_code}`，A 系统唯一需要知道的地址 |
| 目标地址（`target_url`） | 配置台账中登记的 B 系统接口完整 URL |
| 手动重试 | 运维在前端对失败记录点击「重试」，复用原始请求重放并生成新审计记录 |
| 透传请求头 | 服务级白名单，声明允许原样转发至下游的请求头，只能收窄部署级允许范围 |
| 下游鉴权 | 总线访问 B 系统时使用的凭据，支持 Bearer、Basic、API Key 与自定义请求头，密文存储 |
| 权限点 | 后端定义的最小授权单位，如 `services:write`，由角色批量授予 |
| 预置角色 | admin 管理员、operator 运维、viewer 只读三种内置角色，不可自定义 |

---

## 2. 业务流程

### 2.1 端到端流程

```
A 系统
  │  POST /Esb/Service/A
  │  X-ESB-System-Name: A
  │  X-ESB-Request-Id:  req-20261225-0001
  │  X-ESB-Service-Id:  SVC_ORDER_CREATE
  ▼
OpenESB 同步引擎
  1. 校验必填头，request_id 唯一性检查
  2. 校验 X-ESB-System-Name + X-ESB-Service-Id 在台账中配对且归属正确
  3. 校验路径 system_code 与该系统绑定关系
  4. 查 target_url；若配置了转换规则则执行可选转换
  5. 同步调用 B 系统，透传允许的头部与全部请求参数/报文
  6. 记录完整请求/响应到 MySQL 审计表
  7. 将 B 的响应状态码、响应头、响应体原路返回 A
  ▼
B 系统
```

### 2.2 关键约束

- **同步语义**：主链路不经过 WAL 队列，A 必须等待 B 的响应返回（受总超时约束）
- **不自动重试**：B 返回错误、超时或网络失败时，OpenESB 直接把结果记录并回传 A，不发起二次调用
- **手动重试**：运维在前端点击重试，系统读取原审计记录的请求头/参数/报文，生成新的 `X-ESB-Request-Id`，重新走同步链路，并以 `retry_of_request_id` 关联原记录、递增 `attempt_no`

---

## 3. 请求头契约与校验规则

### 3.1 入站请求头

| 头字段 | 必填 | 说明 |
|---|---|---|
| `X-ESB-System-Name` | 是 | 调用方系统标识；与配置台账 `sys_system.system_code` 匹配 |
| `X-ESB-Request-Id` | 是 | 接口唯一标识，用于全链路追踪与审计主键 |
| `X-ESB-Service-Id` | 是 | 接口编号或服务名称；旧头 `Service-Id` 已弃用，携带时返回 400 并提示正确头名称 |
| `Content-Type` | 视请求体 | 原样透传至 B 系统 |
| 其他自定义头 | 否 | 按白名单/黑名单策略透传，见 3.4 |

请求头只接受上述完整写法。`Service-Id`、`X-Service-Id`、`X-Request-Id`、`Request-Id`、`X-System-Name` 等旧写法或简写形式一律拒绝，并在错误信息中指明应当使用的完整头名称。

### 3.2 校验规则（全部通过才允许转发）

1. `X-ESB-System-Name`、`X-ESB-Service-Id`、`X-ESB-Request-Id` 非空
2. 路径 `/Esb/Service/{system_code}` 中的 `system_code` 在 `sys_system` 中存在且启用
3. `X-ESB-System-Name` 对应的系统与路径 `system_code` 指向同一系统
4. `(system_id, service_id)` 在 `sys_service` 中存在、启用且 `target_url` 非空
5. 若 `X-ESB-Request-Id` 已存在于审计表且状态为成功，拒绝重复提交（防重放；手动重试走独立入口不受此限）

### 3.3 校验失败响应

| 场景 | HTTP 状态码 | 错误码 |
|---|---|---|
| 缺少必填头 | 400 | `ESB_40001` |
| 系统名与服务编号不匹配 / 不属于该系统 | 403 | `ESB_40301` |
| 服务未配置或已停用 | 404 | `ESB_40401` |
| 请求标识重复 | 409 | `ESB_40901` |
| 目标地址不可达 / 超时 | 502 | `ESB_50201` |
| 目标返回非 2xx | 透传 B 的状态码与响应体 | — |

### 3.4 头部透传策略

- 透传：业务自定义头、`Content-Type`、`Accept`、`Authorization`（可配置）
- 不透传：`Host`、`Content-Length`、`Connection`、`Transfer-Encoding`、`X-ESB-*`（由总线重新生成）
- 出站追加：`X-ESB-Request-Id`、`X-ESB-System-Name`、`X-ESB-Service-Id`

---

## 4. 总体架构

| 层 | 归属 | 职责 |
|---|---|---|
| 统一转发入口 | Agent A | `/Esb/Service/{system_code}` 路由、头校验、归属校验、查表 |
| 同步转发引擎 | Agent A | 可选转换 Filter、HTTP 客户端池、同步调用 B、响应回传、审计写入 |
| 配置与审计存储 | Agent B | SQLite 配置库、MySQL 审计库、Repository 接口、管理 REST API |
| Vue 管理界面 | Agent C | 系统配置、服务配置、调用日志查询与详情、手动重试、仪表盘 |
| 静态资源托管 | Agent B / 主程序 | Go 托管 Vue 构建产物，单端口提供 API 与前端 |
| 可选异步与留痕 | 既有基线 | 保留现有 WAL 队列模块，作为可选异步模式与审计缓冲，不参与同步主链路 |

**部署形态（v2.1 三进程拆分）**：按故障域拆为三个独立进程，任一组件故障不拖垮其余进程：

| 进程 | 入口 | 默认端口 | 必需依赖 | 可选/降级依赖 |
|---|---|---|---|---|
| `esb-proxy` | `cmd/esb-proxy` | `:8080` | SQLite 配置库 | MySQL 审计库（有界队列异步写，不可达时仅告警不阻断转发） |
| `esb-admin` | `cmd/esb-admin` | `:8081` | SQLite 配置库 | MySQL 审计读库（懒连接）；proxy（手动重试经内部 HTTP 调用） |
| `esb-web` | `cmd/esb-web` | `:8082` | `web/dist` 静态产物 | 静态托管与 SPA 回退；同源反代 `/api/` 到 `esb-admin`（`ESB_ADMIN_UPSTREAM`，默认 `http://127.0.0.1:8081`） |

SQLite 文件随服务部署，MySQL 独立部署；三个进程共享同一份 SQLite 配置（WAL 模式，配置热生效）。v1 异步基线保留在 `cmd/forwardmq` 独立入口，不再参与 v2 装配。

---

## 5. 数据模型

### 5.1 SQLite · 配置库（`esb_config.db`）

```sql
CREATE TABLE sys_system (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    system_code   TEXT NOT NULL UNIQUE,      -- 系统标识，如 A，用于 /Esb/Service/A 与 X-ESB-System-Name
    description   TEXT NOT NULL DEFAULT '',  -- 系统描述，可选
    enabled       INTEGER NOT NULL DEFAULT 1,
    created_at    INTEGER NOT NULL,          -- unix ms
    updated_at    INTEGER NOT NULL
);

CREATE TABLE sys_service (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    system_id           INTEGER NOT NULL REFERENCES sys_system(id),
    service_id          TEXT NOT NULL,       -- 接口编号/服务名称
    service_name        TEXT NOT NULL DEFAULT '',
    description         TEXT NOT NULL DEFAULT '',  -- 服务描述，可选
    target_url          TEXT NOT NULL,
    http_method         TEXT NOT NULL DEFAULT 'POST',
    timeout_ms          INTEGER NOT NULL DEFAULT 10000,
    transform_rule_json TEXT NOT NULL DEFAULT '',  -- 可选转换规则 JSON，空表示直通
    pass_through_headers TEXT NOT NULL DEFAULT '[]', -- 服务级透传请求头白名单，JSON 数组
    auth_type           TEXT NOT NULL DEFAULT 'none', -- none/bearer/basic/api_key/custom_header
    auth_username       TEXT NOT NULL DEFAULT '',      -- Basic 认证用户名
    auth_header_name    TEXT NOT NULL DEFAULT '',      -- API Key / 自定义头的名称
    auth_credential     TEXT NOT NULL DEFAULT '',      -- AES-GCM 密文，仅后端可解
    enabled             INTEGER NOT NULL DEFAULT 1,
    allow_private_target INTEGER NOT NULL DEFAULT 0, -- 仅此服务可访问 RFC1918 / IPv6 ULA 私有网段
    created_at          INTEGER NOT NULL,
    updated_at          INTEGER NOT NULL,
    UNIQUE(system_id, service_id)
);

CREATE TABLE sys_account (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    username      TEXT NOT NULL UNIQUE,      -- 登录名
    display_name  TEXT NOT NULL DEFAULT '',  -- 展示名称
    role          TEXT NOT NULL DEFAULT 'viewer', -- admin / operator / viewer
    enabled       INTEGER NOT NULL DEFAULT 1,
    password_hash TEXT NOT NULL,             -- PBKDF2-HMAC-SHA256，随机盐
    created_at    INTEGER NOT NULL,
    updated_at    INTEGER NOT NULL
);

CREATE TABLE sys_account_session (
    token      TEXT PRIMARY KEY,              -- 随机会话令牌
    account_id INTEGER NOT NULL REFERENCES sys_account(id) ON DELETE CASCADE,
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL
);
```

### 5.2 MySQL · 审计库（`esb_call_log`）

```sql
CREATE TABLE esb_call_log (
    id                  BIGINT AUTO_INCREMENT PRIMARY KEY,
    request_id          VARCHAR(128) NOT NULL,          -- X-ESB-Request-Id
    system_name         VARCHAR(128) NOT NULL,         -- 系统标识（沿用历史列名）
    service_id          VARCHAR(128) NOT NULL,
    src_path            VARCHAR(512) NOT NULL,
    target_url          VARCHAR(2048) NOT NULL,
    http_method         VARCHAR(16)  NOT NULL,
    req_headers_json    JSON NOT NULL,                  -- 请求头转 JSON
    req_params_json     JSON NOT NULL,                  -- 请求参数转 JSON
    req_body            LONGTEXT,                       -- 请求报文（文本直存/二进制 base64）
    resp_headers_json   JSON,                           -- 响应头转 JSON
    resp_body           LONGTEXT,                       -- 响应报文
    resp_status         INT,                            -- B 系统响应状态码
    esb_status          VARCHAR(32) NOT NULL,           -- OK / REJECTED / UPSTREAM_ERROR / TIMEOUT
    duration_ms         INT NOT NULL DEFAULT 0,
    error_msg           TEXT,
    retry_of_request_id VARCHAR(128) DEFAULT NULL,      -- 手动重试关联原 request_id
    attempt_no          INT NOT NULL DEFAULT 1,
    created_at          DATETIME(3) NOT NULL,
    INDEX idx_request_id (request_id),
    INDEX idx_created_at (created_at),
    INDEX idx_system_service (system_name, service_id),
    INDEX idx_retry_of (retry_of_request_id)
);
```

**约定**：`req_headers_json`、`resp_headers_json`、`req_params_json` 均以 JSON 对象字符串存储；`req_body` / `resp_body` 为 UTF-8 文本时原样保存，二进制内容按 base64 保存并附 `Content-Encoding` 标记。

---

## 6. 功能需求清单

### 6.1 Agent A：同步转发引擎

| 编号 | 优先级 | 需求 | 验收标准 |
|---|---|---|---|
| FR-A1 | P0 | 提供 `ANY /Esb/Service/{system_code}` 统一入口 | 支持 GET/POST/PUT/DELETE/PATCH；提取路径系统标识 |
| FR-A2 | P0 | 必填头与格式校验 | 校验 `X-ESB-System-Name`、`X-ESB-Service-Id`、`X-ESB-Request-Id`；缺失返回 `400 / ESB_40001`；旧头 `Service-Id` 与简写头形式一并拒绝并指明正确名称 |
| FR-A3 | P0 | 归属校验 | 系统标识与服务编号配对且归属路径系统；不匹配返回 `403 / ESB_40301` |
| FR-A4 | P0 | 路由查表 | 从配置 Repository 读取 `target_url`、`timeout_ms`、`http_method`；未配置返回 `404 / ESB_40401` |
| FR-A5 | P0 | 同步转发与响应回传 | 按目标地址调用 B，透传请求参数与报文，B 的响应状态码、响应头、响应体原路返回 A |
| FR-A6 | P0 | 全量审计写入 | 请求头/响应头/请求参数转 JSON，请求响应报文、状态、耗时写入 MySQL；审计写失败不得吞掉 B 的响应，须告警 |
| FR-A7 | P0 | 不自动重试 | 上游失败/超时仅记录并回传，绝不发起第二次自动调用 |
| FR-A8 | P1 | 可选转换 Filter | 按 `transform_rule_json` 执行 JSON 字段映射/模板；未配置时零开销直通 |
| FR-A9 | P1 | 手动重试执行接口 | 供管理 API 调用，读取原审计记录重放同步链路，写新记录并设 `retry_of_request_id`、`attempt_no` |

### 6.2 Agent B：双库存储与管理 API

| 编号 | 优先级 | 需求 | 验收标准 |
|---|---|---|---|
| FR-B1 | P0 | SQLite 配置 Repository | 建表、系统与服务 CRUD、按 `(system_code, service_id)` 联合查询、唯一键冲突处理、配置热生效（不重启） |
| FR-B2 | P0 | MySQL 审计 Repository | 建表、写入调用记录、按时间/系统/服务/request_id/状态分页查询、按 ID 查详情 |
| FR-B3 | P0 | 系统管理 API | `GET/POST/PUT/DELETE /api/systems`，启停系统 |
| FR-B4 | P0 | 服务管理 API | `GET/POST/PUT/DELETE /api/services`，启停服务、配置 `target_url`、透传请求头白名单、下游鉴权与可选转换规则 |
| FR-B5 | P0 | 调用日志 API | `GET /api/logs` 分页筛选；`GET /api/logs/{id}` 返回完整 JSON 头、参数与报文 |
| FR-B6 | P0 | 手动重试 API | `POST /api/logs/{id}/retry`，调用 Agent A 重试执行器，返回新审计记录 ID |
| FR-B7 | P0 | Vue 静态资源托管 | Go 托管 `web/dist`，非 `/api`、`/Esb` 路径回退 `index.html` |
| FR-B8 | P0 | 管理接口鉴权 | 账号登录会话或共享 API-Token；按权限点逐项校验，防止未授权改配置与触发重试 |
| FR-B9 | P0 | 账号与会话 API | 登录、登出、会话查询、角色列表、账号增删改查；密码哈希存储，会话可撤销 |
| FR-B10 | P0 | 凭据加密存储 | 下游鉴权凭据以 AES-GCM 密文存储，主密钥来自环境变量，接口不回显明文 |

### 6.3 Agent C：Vue 管理界面

| 编号 | 优先级 | 需求 | 验收标准 |
|---|---|---|---|
| FR-C1 | P0 | 系统管理页 | 新增/编辑/启停系统，展示系统标识与可选系统描述、自动生成入口示例 `/Esb/Service/{code}` |
| FR-C2 | P0 | 服务配置页 | 按系统维护服务编号、服务名称、可选描述、B 接口地址、超时、启用状态、私有网段访问授权、可选转换规则、透传请求头白名单与下游鉴权配置 |
| FR-C3 | P0 | 调用日志列表 | 按时间、系统标识、服务编号、状态、request_id 筛选与分页 |
| FR-C4 | P0 | 调用详情抽屉 | 分栏展示请求头 JSON、请求参数 JSON、请求报文、响应头 JSON、响应报文、耗时与错误 |
| FR-C5 | P0 | 手动重试按钮 | 失败记录可点击重试，展示重试结果并关联原记录 |
| FR-C6 | P1 | 概览仪表盘 | 调用总量、成功率、平均耗时、失败趋势 |
| FR-C7 | P0 | 登录与账号管理页 | 账号登录登出、账号增删改与启停、角色分配、密码重置 |
| FR-C8 | P0 | 权限化界面 | 侧边导航按权限点显示；路由守卫拦截越权访问 |
| FR-C9 | P0 | 服务凭据安全 | 下游凭据仅写不回显，编辑留空保持原值 |

---

## 7. HTTP 接口规范

### 7.1 转发入口

`ANY /Esb/Service/{system_code}`

- 成功：直接返回 B 的响应状态码、响应头与响应体
- 失败：按 3.3 返回 JSON 错误体 `{"code":"ESB_40301","message":"...","request_id":"..."}`
- 响应头追加 `X-ESB-Request-Id`

### 7.2 管理 API（`/api`）

| 方法 | 路径 | 说明 |
|---|---|---|
| GET/POST | `/api/systems` | 系统列表 / 新增系统 |
| PUT/DELETE | `/api/systems/{id}` | 编辑 / 删除系统 |
| GET/POST | `/api/services` | 服务列表（可按 system_id 筛选）/ 新增服务 |
| PUT/DELETE | `/api/services/{id}` | 编辑 / 删除服务 |
| GET | `/api/logs` | 调用日志分页查询 |
| GET | `/api/logs/{id}` | 调用详情（含全量 JSON 头与报文） |
| POST | `/api/logs/{id}/retry` | 手动重试 |
| GET | `/healthz` | 健康检查（含 SQLite/MySQL 连通性） |

---

## 8. 非功能需求

| 类别 | 要求 |
|---|---|
| 性能 | 同步转发额外开销 ≤ 5ms（不含 B 响应耗时）；支持 ≥ 500 并发在途请求 |
| 可靠性 | 配置热生效；SQLite WAL 模式；MySQL 断线重连；审计经有界队列异步批量落库，MySQL 不可达时静默丢弃计数、不阻断启动与转发；`esb-proxy` 仅强依赖 SQLite，`esb-admin` 懒连接 MySQL，三进程故障隔离 |
| 安全 | 默认严格 SSRF 防护；服务配置可单独授权访问私有网段，localhost、链路本地与元数据地址仍拒绝；管理接口鉴权与 `/internal/retry` 共享密钥；敏感头脱敏配置；审计报文容量上限（默认 1MB） |
| 可观测 | 结构化日志 + `request_id`；指标 `esb_forward_total`、`esb_forward_duration_seconds`、`esb_reject_total`、`esb_retry_total`、`esb_audit_error_total`；proxy `/healthz` 暴露 `audit_async` 队列统计 |
| 可运维 | Vue 静态资源由 `cmd/esb-web` 独立托管；双库连接配置全走环境变量；配置与审计库可独立迁移 |

---

## 9. 里程碑与验收计划

| 阶段 | 内容 | 验收方式 |
|---|---|---|
| M1 契约与双库 | 三个 Agent 确定共享 DTO 与表结构，SQLite/MySQL 建表与 Repository 就绪 | 单测 + 建表脚本可执行 |
| M2 同步闭环 | A 调 `/Esb/Service/A` 带头 → 校验 → 查表 → 转发本地 mock B → 响应回传 → 审计落库 | 端到端测试全绿 |
| M3 管理面 | Vue 配置页、日志页、详情抽屉、手动重试联调 | 前端可完成新增配置→调用→查日志→点重试全流程 |
| M4 验收 | 安全校验、失败语义、转换规则、性能与并发压测 | 按第 6、8 节逐项验收 |
| M5 故障域拆分（v2.1） | 三进程独立装配、异步审计、跨进程内部重试端点 | MySQL 不可达与 admin 宕机下 proxy 仍可启动转发；`go test -race` 与 CI 全绿 |

---

## 10. 风险与范围外

| 风险 | 缓解 |
|---|---|
| 双重库写入一致性 | 审计经有界队列异步批量落 MySQL，故障时静默丢弃并计数告警，不阻塞同步响应；防重放走本地 TTL 缓存 |
| 大报文撑爆 MySQL | 请求/响应体上限 1MB，超限截断并标记 `truncated` |
| 手动重试造成重复业务副作用 | 重试需运维确认，携带 `retry_of_request_id` 与 `attempt_no` 留痕；admin 经内部 token 调用 proxy 重放 |
| 目标地址被配置成内网探测 | 默认严格 SSRF 拦截；仅可在前端对指定服务显式授权私有网段访问，localhost、链路本地与元数据地址始终拒绝 |
| 前端独立部署 API 基址 | `esb-web` 内置 `/api` 同源反代至 `esb-admin`（`ESB_ADMIN_UPSTREAM`，默认 `http://127.0.0.1:8081`，`off` 关闭），默认部署无需 CORS 或 `VITE_API_BASE`；仅外置静态托管时在构建期用 `VITE_API_BASE` 指向 `esb-admin` |

**范围外（本版本不做）**：自动重试与死信队列、集群化与 Raft、多协议适配（gRPC/SOAP/AMQP）、复杂服务编排与 Saga、报文加解密。

---

## 11. 配置参考

| 环境变量 | 默认值 | 说明 |
|---|---|---|
| `ESB_LISTEN_ADDR` | `:8080` | HTTP 监听地址（转发 + 管理 API + Vue） |
| `ESB_SQLITE_PATH` | `./data/esb_config.db` | SQLite 配置库路径 |
| `ESB_MYSQL_DSN` | 必填 | MySQL 审计库 DSN |
| `ESB_WEB_DIR` | `./web/dist` | Vue 构建产物目录 |
| `ESB_ADMIN_TOKEN` | 未设置 | 可选管理 API 密钥；设置后需通过 `X-Admin-Token` 或 Bearer Token 鉴权 |
| `ESB_REQUEST_TIMEOUT_MS` | 10000 | 同步转发默认超时 |
| `ESB_MAX_BODY_BYTES` | 1048576 | 审计报文记录上限 |
| `ESB_STRICT_SSRF` | `true` | 是否启用严格 SSRF 防护；开启时私有网段默认拒绝，可在服务配置中单独授权 |

**v2.1 三进程变量补充**

| 变量 | 适用进程 | 默认值 | 说明 |
|---|---|---|---|
| `ESB_PROXY_ADDR` | esb-proxy | `:8080` | 转发监听地址（兼容原 `ESB_LISTEN_ADDR`） |
| `ESB_ADMIN_ADDR` | esb-admin | `:8081` | 管理 API 监听地址 |
| `ESB_WEB_ADDR` | esb-web | `:8082` | Vue 静态站监听地址 |
| `ESB_ADMIN_UPSTREAM` | esb-web | `http://127.0.0.1:8081` | `/api/` 同源反代目标（仅 http/https 根地址）；`off` 关闭反代，仅托管静态资源 |
| `ESB_PROXY_URL` | esb-admin | `http://127.0.0.1:8080` | 供手动重试调用的内部 proxy 地址 |
| `ESB_INTERNAL_TOKEN` | proxy / admin | 空 | `/internal/retry` 共享密钥（`X-Internal-Token`） |
| `ESB_AUDIT_QUEUE_SIZE` | esb-proxy | `8192` | 异步审计有界队列容量 |
| `ESB_AUDIT_BATCH_SIZE` | esb-proxy | `64` | 审计批量写入条数 |
| `ESB_AUDIT_FLUSH_MS` | esb-proxy | `200` | 审计刷盘间隔 |
| `VITE_API_BASE` | web 构建期 | 空 | 前端 API 基址；默认留空走 `esb-web` 同源 `/api` 反代，仅外置静态托管时指向 `esb-admin` |
