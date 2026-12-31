# OpenESB · 配置驱动同步服务总线 · 完整需求文档

| 项目 | 内容 |
|---|---|
| 文档版本 | v3.1（取代 `requirements-v3.0.md`；v3.0 及更早版本保留为历史归档） |
| 修订日期 | 2026-12-31 |
| 状态 | 当前需求基线（描述截至 L2-P0/P1/P2 验收收尾（PR #38/#39）与 v0.5.0 发布后的系统现状） |
| 读者 | 产品/项目负责人、研发、测试、运维、安全与审计人员 |
| 后端语言 | Go 1.22+ |
| 前端框架 | Vue 3 + Vite + TypeScript，构建产物由 Go 进程托管 |
| 关联文档 | [README.md](../../README.md)、[项目介绍与技术白皮书](../overview/project-overview-v1.0.md)、[audit-fixes-v1.0.md](../tests/audit-fixes-v1.0.md)、[code-audit-v1.0.md](../tests/code-audit-v1.0.md) |

> 本版按“能力域/子系统”组织需求，不再按开发分工划分条目；所有“当前已实现”的能力均以仓库代码为准，已识别但未实现的差距在第 13 节集中列出。

---

## 目录

1. [项目概述](#1-项目概述)
2. [使用角色与典型场景](#2-使用角色与典型场景)
3. [总体架构与部署形态](#3-总体架构与部署形态)
4. [端到端流程与状态语义](#4-端到端流程与状态语义)
5. [契约规范](#5-契约规范)
6. [功能需求](#6-功能需求)
7. [数据模型](#7-数据模型)
8. [接口规范](#8-接口规范)
9. [非功能需求](#9-非功能需求)
10. [权限与账号模型](#10-权限与账号模型)
11. [配置参考](#11-配置参考)
12. [验收与测试要求](#12-验收与测试要求)
13. [现状对照、差距与后续迭代](#13-现状对照差距与后续迭代)
14. [范围外与风险](#14-范围外与风险)
15. [附录](#15-附录)

---

## 1. 项目概述

### 1.1 定位

OpenESB 是一套**配置驱动的企业级同步服务转发总线**。运维人员通过管理台登记“系统标识、服务编号、目标系统接口地址”等配置；调用方（A 系统）只需访问统一入口 `/Esb/Service/{system_code}` 并携带三个约定请求头；总线完成归属校验、配置查表、可选报文转换后，**同步调用目标系统（B 系统）并原样回传响应**，同时把请求/响应头、Query 参数与报文脱敏后写入 MySQL 审计；系统**不自动重试**，失败记录由运维在管理台手动重放。

### 1.2 核心目标

1. **零代码接入**：新增 A→B 转发只需配置系统与服务，配置热生效，无需改代码、无需重启。
2. **安全可控**：系统名、服务编号、路径系统码三方归属强校验；可选入站 HMAC 认证；下游凭据加密存储；默认严格 SSRF；RBAC 与管理面最小暴露。
3. **全程可追溯**：每一次成功、拒绝、上游失败、超时均落审计；请求/响应头、参数、报文（脱敏后）可查；管理操作另落 `sys_admin_audit`。
4. **故障可恢复**：不自动重试；运维确认后手动重放原请求，保留 `retry_of_request_id` 与 `attempt_no` 轨迹；重放受次数、限流与熔断约束。
5. **生产可运维**：三进程故障隔离、审计异步化、健康探针、Prometheus 指标、OpenTelemetry 链路、启动期安全策略、可选 TLS、密钥轮换。

### 1.3 与 v2.0 需求文档的差异

| 维度 | v2.0 需求文档 | v3.0 本文档 |
|---|---|---|
| 组织结构 | 按开发分工拆条 | **按能力域/子系统拆条**（数据面、配置存储、审计存储、管理 API、前端、运维支撑） |
| 需求覆盖 | v2.0 初始功能 + 三进程拆分 | 纳入 L1 P0（限流、熔断、共享幂等）、L1 P1（健康探针、OTel、登录限流、会话哈希、密钥环、安全策略）、评审修复第一至三批（入站 HMAC、TLS、登录计时均衡、日志角色裁剪、审计 DSN 必填、原子去重占位、内部重试收敛）以及审计 v1.0 修复（38 条发现 + S1–S3） |
| 弹性与安全 | 仅原则性描述 | 给出具体阈值、默认值、错误码、拒绝语义与约束 |
| 数据模型 | 仅 SQLite `sys_system`/`sys_service`/`sys_account`/`sys_account_session` 与 MySQL `esb_call_log` | 增加 `sys_admin_audit`、`esb_request_claim`，更新会话令牌哈希存储、列宽与索引 |
| 现状透明 | 仅远期风险 | 增加“现状对照、差距与后续迭代”（第 13 节） |
| 部署运维 | 无独立章节 | 增加环境变量全表、验收要求与运维约束 |

### 1.4 术语表

| 术语 | 定义 |
|---|---|
| 系统标识（`system_code`） | 接入系统的唯一标识，如 `A`；同时用于入口路径与 `X-ESB-System-Name` |
| 服务编号（`service_id`） | 接口编号或接口服务名称，由 `X-ESB-Service-Id` 传入，是路由主键之一 |
| 请求标识（`request_id`） | `X-ESB-Request-Id` 的值；业务侧 correlation ID；审计与幂等（按系统隔离）的主键 |
| 统一入口 | `/Esb/Service/{system_code}` |
| 目标地址（`target_url`） | 配置台账中登记的 B 系统接口 URL（http/https） |
| 透传请求头 | 服务级白名单 `pass_through_headers`，只能收窄部署级范围；凭据头默认不透传 |
| 下游鉴权 | 总线访问 B 系统时的凭据：`none`/`bearer`/`basic`/`api_key`/`custom_header` |
| 幂等占位（claim） | 转发前在 MySQL `esb_request_claim` 上原子占用 `(system_code, request_id)` |
| 手动重试 | 运维在管理台对失败记录点击重试，复用原始请求重放并生成新审计记录 |
| 审计状态 | `OK` / `REJECTED` / `UPSTREAM_ERROR` / `TIMEOUT` |
| 三进程 | `esb-proxy`（数据面）、`esb-admin`（管理面）、`esb-web`（管理台静态站与 `/api` 反代） |
| 权限点 | 后端定义的最小授权单位，如 `services:write`，由固定角色批量授予 |

---

## 2. 使用角色与典型场景

### 2.1 角色

| 角色 | 诉求 | 对应系统角色/能力 |
|---|---|---|
| 接入系统（A） | 用一个地址、三个请求头完成调用；可签名接入；拿到原样响应 | 调用方，数据面 |
| 目标系统（B） | 只接受总线发起的、带配置凭据的请求 | 下游 |
| 运维人员 | 配置系统/服务、查日志、失败重放 | `operator`（`admin` 亦可） |
| 系统管理员 | 管理账号与角色、处置安全配置 | `admin` |
| 只读人员/审计 | 查看配置与调用元数据，不接触报文与敏感字段 | `viewer` |
| 自动化系统 | 以共享令牌调用管理 API | `ESB_ADMIN_TOKEN`（等同超管） |

### 2.2 典型用例

| 编号 | 用例 | 参与者 | 主要流程 |
|---|---|---|---|
| UC-01 | 配置新接入 | 运维 | 登录管理台 → 新增系统 → 新增服务（目标地址、方法、超时、透传头、下游鉴权、私有网段授权、可选转换规则）→ 配置立即生效 |
| UC-02 | 正常调用转发 | 调用方 A | 携带三个 `X-ESB-*` 请求头调用统一入口 → 校验 → 查表 → 同步调用 B → 原样回传响应并写审计 |
| UC-03 | 查询与排障 | 运维/只读 | 按时间、系统、服务编号、request_id、状态筛选日志 → 查看详情（头、参数、报文、耗时、错误） |
| UC-04 | 失败重放 | 运维 | 对失败记录点击“重试” → 生成新 request_id → 查看新记录并关联原记录 |
| UC-05 | 保护性拒绝 | 调用方 | 缺头/错头、越权、服务停用、重复提交、签名失败、限流、熔断 → 收到对应错误码并留审计 |
| UC-06 | 账号治理 | 管理员 | 新建/修改/停用账号；改密/改角色即时撤销会话；最后管理员与自身账号受保护 |
| UC-07 | 签名接入 | 调用方 + 管理员 | 管理员配置 `ESB_DATA_AUTH_SECRET`；调用方按规范串签名并带时间戳；未签名/错签返回 401 |
| UC-08 | 凭据密钥轮换 | 管理员 | `ESB_CREDENTIAL_KEYS` 引入新 `kid` 并保留旧密钥 → 重启 → 重封存量密文 → 移除旧密钥 |
| UC-09 | 故障降级 | 运维 | MySQL 不可达时转发继续、审计降级可观测；admin 不可达时转发不受影响 |
| UC-10 | 配置导出/审计数据归档 | 运维 | 按合规要求备份 SQLite 与 MySQL 审计表并归档旧日志（运维侧操作） |

---

## 3. 总体架构与部署形态

### 3.1 逻辑分层

| 层 | 载体 | 职责 |
|---|---|---|
| 统一入口与校验 | `internal/syncproxy` | 路径解析、必填头/简写头校验、归属校验、入站签名、幂等占位、限流熔断、SSRF 校验 |
| 同步转发引擎 | `internal/syncproxy` | 可选报文转换、连接池、透传与下游鉴权、超时控制、响应回传、审计脱敏与入队 |
| 配置存储 | `internal/configstore` | SQLite：系统、服务、账号、会话、管理审计；WAL；迁移备份 |
| 审计存储 | `internal/auditstore` | MySQL：`esb_call_log`、`esb_request_claim`；有界异步队列、批量写、坏行回退、阅读查询、占位与回收 |
| 管理 API 与治理 | `internal/admin` | 登录/会话、RBAC、账号/系统/服务/日志/重试接口、登录限流、安全策略、安全响应头、管理审计 |
| 管理前端 | `web/` | Vue 3 SPA：登录、概览、系统、服务、日志、账号 |
| 静态托管与同源反代 | `cmd/esb-web` | 托管 `web/dist`（SPA 回退）、`/api/*` 反向代理到 admin、安全响应头 |
| 共享库 | `pkg/esb`、`pkg/netguard`、`pkg/password`、`pkg/secretbox` | 领域模型与接口、SSRF 共享策略、口令哈希、凭据加密与密钥环 |
| 既有异步基线 | `cmd/forwardmq`、`internal/gateway`、`internal/queue`、`internal/dispatcher`、`internal/forwarder`、`internal/retry`、`pkg/contract` | v1 异步入队方案，保留但不参与同步主链路（熔断器实现除外） |

### 3.2 三进程与故障隔离

| 进程 | 入口 | 默认监听 | 必需依赖 | 可选/降级依赖 | 故障影响 |
|---|---|---|---|---|---|
| `esb-proxy` | `cmd/esb-proxy` | `:8080` | SQLite 配置库；`ESB_MYSQL_DSN`（未配置需显式 `ESB_ALLOW_NO_AUDIT=true`） | MySQL 审计库（运行期不可达仅降级） | 数据面不可用 |
| `esb-admin` | `cmd/esb-admin` | `127.0.0.1:8081` | SQLite 配置库 | MySQL 审计读库（懒连接）/proxy（手动重试） | 管理 API 不可用；转发不受影响 |
| `esb-web` | `cmd/esb-web` | `:8082` | `web/dist` 静态产物 | `esb-admin`（`/api` 反代；不可达返回 502 `ESB_50202`） | 管理台不可访问；转发不受影响 |

隔离要求：

- MySQL 审计库不可达时，`esb-proxy` 照常启动并转发；审计进入有界队列，队列满丢弃并计数；`/healthz/ready` 仍 ready 但 `degraded=true`。
- `esb-admin` 不可达时，`esb-proxy` 转发照常；管理台可打开但 `/api/*` 返回 `502 ESB_50202`。
- `esb-web` 故障不影响 `esb-proxy` 与 `esb-admin`。
- 三进程共享同一 SQLite 配置库（WAL），配置实时读取、热生效。

### 3.3 部署拓扑与同源访问

- 浏览器只访问 `esb-web`（`:8082`），页面相对路径 `/api/...` 由 `esb-web` 反代到 `esb-admin`；默认部署无需 CORS，也不需要 `VITE_API_BASE`。
- `esb-admin` 默认只监听回环；对外暴露须显式配置地址并启用 TLS 或由反向代理终止。
- 三进程均可选启用 TLS 1.2+（证书/私钥文件路径由环境变量提供）。
- `esb-proxy` 对外监听地址与端口可配置；调用方与总线之间可选叠加 TLS 与入站 HMAC。

### 3.4 与 v1 异步基线的关系

- v1 基线保留在独立入口 `cmd/forwardmq`，其 `POST /v1/messages` 等接口与 WAL/调度/转发/退避/DLQ 逻辑不参与同步主链路；
- 同步主链路仅复用 `internal/retry/circuit_breaker.go`；
- 构建与 CI 仍产出 `forwardmq` 二进制，但默认部署与一键脚本只管理三进程。

---

## 4. 端到端流程与状态语义

### 4.1 转发主流程

```text
A → POST /Esb/Service/{system_code}
    1. 读取请求体（上限 MaxBodyBytes，超限 413）并构建审计草稿（初始 REJECTED）
    2. 方法校验 → 拒绝简写头 → 必填头校验
    3. 解析路径系统码 → 查系统（启用）→ 校验 X-ESB-System-Name 归属
    4. 入站 HMAC 校验（如启用）→ 查服务（启用）
    5. 幂等占位（esb_request_claim；冲突 409）
    6. 目标 URL/SSRF/服务方法校验
    7. 限流 → 熔断
    8. 请求转换（如配置）
    9. 同步转发：Query 合并、头部透传、三个 X-ESB-* 头、下游鉴权、禁止重定向
   10. 读取响应（上限 MaxBodyBytes，超限按失败处理）→ 响应转换（如配置）
   11. 写审计（终态、状态码、耗时、错误）→ 成功时完成占位（OK）
   12. 原样回传 B 的状态码/响应头/响应体，附加 X-ESB-Request-Id
```

### 4.2 审计状态语义

| 值 | 产生条件 |
|---|---|
| `OK` | B 返回 2xx，响应完整（未截断）并已回传 |
| `REJECTED` | 在发起上游调用前即被拒绝：校验失败、归属不符、签名失败、占位冲突、SSRF/方法非法、限流、熔断、请求转换失败 |
| `UPSTREAM_ERROR` | 上游返回非 2xx、网络失败、读响应失败、响应超限截断、响应转换失败、读取响应体失败 |
| `TIMEOUT` | 上游调用超时（经 `context` 截止） |

- 每条记录含 `attempt_no`（默认 1）、`retry_of_request_id`（重试记录非空）、`duration_ms`、`error_msg`、`resp_status`、`resp_headers_json`、`resp_body`。

### 4.3 校验顺序与错误响应

校验顺序固定为：请求体读取/大小 → 方法 → 简写头 → 必填头 → 路径 → 系统存在且启用 → 头系统归属 → 入站签名 → 服务存在且启用 → 幂等占位 → 目标地址/SSRF/服务方法 → 限流 → 熔断 → 请求转换 → 上游调用 → 响应读取 → 响应转换。

错误响应统一为 JSON：`{"code":"ESB_xxxxx","message":"...","request_id":"..."}`，并附带响应头 `X-ESB-Request-Id`。所有拒绝路径都写 `REJECTED` 审计并计入 `esb_reject_total{code}`。

### 4.4 失败、超时与截断语义

- **不自动重试**：任何上游失败、超时、非 2xx 都不会触发自动二次调用。
- **非 2xx 透传**：B 返回非 2xx 时，A 收到 B 的原始状态码与响应体；审计 `esb_status=UPSTREAM_ERROR`。
- **超时/网络失败**：统一返回 `502 ESB_50201`；审计区分 `TIMEOUT` 与 `UPSTREAM_ERROR`。
- **响应截断**：B 响应体超过 `ESB_MAX_BODY_BYTES` 时，不把截断内容作为成功响应回传，返回 `502 ESB_50201`，审计记 `UPSTREAM_ERROR` 并附截断说明。
- **重定向**：不跟随上游 3xx，原样回传。
- **超时取值**：`min(service.timeout_ms, ESB_REQUEST_TIMEOUT_MS)`，`timeout_ms` 未设或非正时回退默认（10000ms），上限由 `ESB_REQUEST_TIMEOUT_MS` 限制（最大 300000ms）。

### 4.5 重试语义

- 仅手动触发；入口为 `POST /api/logs/{id}/retry`（需要 `logs:retry`）。
- 重放前置条件：
  1. 原记录 `esb_status != OK`；
  2. 原记录 `attempt_no < 5`（单条记录最多重试到第 5 次尝试）；
  3. 原记录不含脱敏占位 `***`（请求头值、Query 参数值、命中 `ESB_AUDIT_MASK_FIELDS` 的 JSON 字段为 `***` 时拒绝，返回 `409 RETRY_NOT_ALLOWED`）；
  4. 原系统与服务仍存在且启用。
- 重放规则：
  - 目标地址一律取当前 `service.TargetURL`（忽略提交记录中的 `target_url`）；
  - 生成新的 `request_id`（UUIDv7 风格），`attempt_no = 原 + 1`，`retry_of_request_id = 原 request_id`；
  - 重放请求的请求头（值为 `***` 的头跳过）、Query、报文沿用原记录，并经过与主链路相同的目标校验、SSRF、透传规则、下游鉴权、超时与响应处理；
  - 重试同样受全局限流、租户限流与熔断（同一租户键）约束；
  - 重试生成的新审计记录对请求体、响应体、Query 参数按 `ESB_AUDIT_MASK_FIELDS` 脱敏；
  - 重试不参与 `esb_request_claim` 占位（新 request_id 不占位；幂等语义仅约束主链路）。
- 管理 API 结果：成功 `201` 返回新记录；失败 `502 RETRY_FAILED`（固定 `message: retry failed`，附 `request_id`），内部细节只写服务端日志；脱敏拒绝 `409 RETRY_NOT_ALLOWED`。

### 4.6 幂等语义

- 主链路在转发前通过 `esb_request_claim` 以 `(system_code, request_id)` 联合主键原子占位：
  - 插入成功 → 继续；唯一键冲突 → `409 ESB_40901`；
  - 上游成功（2xx）→ 占位状态置为 `OK`（保留）；
  - 其他任何失败/拒绝 → 释放占位（删除行），允许后续相同 `request_id` 重新提交；
  - 数据库异常 → fail-open（不阻断转发），计入 `dedupFallbacks`；
  - 后台 reaper 每分钟清理超过 15 分钟仍为 `CLAIMED` 的残留行（进程崩溃兜底）。
- 不同系统的相同 `request_id` 互不干扰。
- 无审计降级模式（`ESB_ALLOW_NO_AUDIT=true` 且无 DSN）下，幂等占位与 `request_id` 重放保护关闭。

### 4.7 限流与熔断语义

- **限流**：全局 + 租户（`system_code + "/" + service_id`）双令牌桶；阈值 0 表示关闭；租户桶 LRU 上限 `ESB_RATE_LIMIT_TENANTS`；触发返回 `429 ESB_42901` 与 `Retry-After`。
- **熔断**：按租户键隔离；错误率阈值（默认关闭）；固定时间桶统计（窗口默认 10s，最小样本 10）；冷却 30s；半开需全部 `ESB_CIRCUIT_PROBES`（默认 3）次探测成功才闭合；只统计上游 5xx、超时、网络错误，业务 4xx 记成功；触发返回 `503 ESB_50301`。
- 拒绝（限流/熔断）写 `REJECTED` 审计并计入 `esb_reject_total{code}`。

---

## 5. 契约规范

### 5.1 统一入口与必填请求头

- 入口：`ANY /Esb/Service/{system_code}`；支持 `GET`/`POST`/`PUT`/`DELETE`/`PATCH`；`system_code` 为单段、≤128 字符、非 `.`/`..`。
- 必填请求头（三者均非空且 ≤128 字符）：

| 请求头 | 说明 |
|---|---|
| `X-ESB-System-Name` | 调用方系统标识，须与路径 `system_code` 指向同一系统 |
| `X-ESB-Service-Id` | 服务编号/接口名称 |
| `X-ESB-Request-Id` | 请求唯一标识（响应头回写） |

- 旧写法/简写一律拒绝并在报错中提示正确名称：`X-Request-Id`、`Request-Id`、`X-System-Name`、`System-Name`、`X-Service-Id`、`Service-Id`。

### 5.2 请求头透传与改写

| 规则 | 内容 |
|---|---|
| 始终不透传 | 逐跳头（`Host`、`Content-Length`、`Connection`、`Proxy-Connection`、`Proxy-Authorization`、`Proxy-Authenticate`、`Keep-Alive`、`Transfer-Encoding`、`Upgrade`、`TE`、`Trailer`）、`Baggage`、全部 `X-ESB-*`、以及 `Connection` 头声明的自定义逐跳头 |
| 默认透传（无任何白名单） | 普通业务头透传；6 个凭据头（`Authorization`、`Cookie`、`X-Api-Key`、`X-Auth-Token`、`X-CSRF-Token`、`Proxy-Authorization`）默认**不**透传 |
| 服务白名单 | `pass_through_headers` 非空时，仅白名单内的头可透传；白名单只能收窄，不能绕开部署级限制与上述禁止项 |
| 出站固定头 | `X-ESB-Request-Id`、`X-ESB-System-Name`、`X-ESB-Service-Id`（删除历史 `Service-Id`） |
| 链路头 | 启用 OTel 时注入 W3C `traceparent`；不传播 `baggage` |

### 5.3 入站 HMAC 认证（可选）

- 变量：`ESB_DATA_AUTH_SECRET`（密钥）与 `ESB_DATA_AUTH_REQUIRED`（`true`/`false`；未设置时按是否配置密钥推导，配置即默认强制；`true` 而密钥为空时所有请求因校验失败被拒）。
- 请求头：`X-ESB-Timestamp`（Unix 秒）与 `X-ESB-Signature: sha256=<hex>`；时间窗 ±300 秒。
- 派生密钥：`K = HMAC-SHA256(ESB_DATA_AUTH_SECRET, system_code)`。
- 规范串：`method`、`request_id`、`system_code`、`service_id`、`timestamp`、`path`、排序编码后的 Query 串（`URL.Query().Encode()`）各段以 `\n` 连接，最后直接接原始请求体。
- 校验失败返回 `401 ESB_40101`，写 `REJECTED` 审计；常量时间比较。

### 5.4 下游鉴权与凭据

| `auth_type` | 出站行为 | 必填字段 |
|---|---|---|
| `none`（默认） | 不附加鉴权 | — |
| `bearer` | `Authorization: Bearer <credential>` | `auth_credential` |
| `basic` | `Authorization: Basic base64(username:credential)` | `auth_username`、`auth_credential` |
| `api_key` | 头 `<auth_header_name>: <credential>` | `auth_header_name`（合法头名）、`auth_credential` |
| `custom_header` | 同上（语义区分） | 同上 |

- 凭据以 AES-GCM 密文存 `sys_service.auth_credential`；密钥来自 `ESB_CREDENTIAL_KEY`（Base64 32 字节）或 `ESB_CREDENTIAL_KEYS`（`kid:base64key,...`，首个加密、其余只解密）。
- 密钥环启用时优先输出 `v2:<kid>:<base64(nonce||ciphertext)>`，以 `openesb:v2:<kid>` 作为 AAD；无主密钥时兼容 v1 无前缀密文；兼容旧无 AAD v2 密文（按原 `kid` 解密）。
- 管理 API 不回显凭据（`auth_credential_set`、`auth_credential_mask: "********"`）；编辑留空保持原密文。
- 总线配置的下游凭据始终覆盖调用方同名头。
- 加密器未配置/密钥无效时禁止保存带凭据的服务。

### 5.5 报文转换（可选）

- 配置字段：`transform_rule_json`，空表示直通。
- 结构：`{"request_map": {...}, "response_map": {...}}`，仅允许这两个键（严格解码，未知字段拒绝）；不得同时为空。
- 映射值为目标点路径或 `const:` 前缀常量（如 `"const:OPENESB"`）。
- 来源路径不得互为前缀（`a` 与 `a.b` 同时出现被拒绝）。
- 仅对 JSON 内容执行；输出不做 HTML 转义（`<`/`>`/`&` 原样保留）；未配置时零额外开销。
- 请求转换失败 → `500 ESB_50001`（`REJECTED`）；响应转换失败 → `500 ESB_50001`（`UPSTREAM_ERROR`，不计入熔断统计）。

### 5.6 错误码总表

**数据面（`esb-proxy` 与 `esb-web`）**

| HTTP | 错误码 | 含义 |
|---|---|---|
| 400 | `ESB_40001` | 缺必填头、简写头、请求体读取失败、方法不支持（返回 405 同码）、请求体超限（返回 413 同码）、内部重试请求体非法 |
| 401 | `ESB_40101` | 入站签名校验失败；内部重试令牌不匹配 |
| 403 | `ESB_40301` | `X-ESB-System-Name` 与路径系统不匹配/归属错误 |
| 404 | `ESB_40401` | 路径系统码非法、系统/服务不存在或停用、目标地址非法、服务配置方法非法 |
| 409 | `ESB_40901` | `request_id` 重复或占位冲突 |
| 429 | `ESB_42901` | 全局限流或租户限流（附 `Retry-After`） |
| 500 | `ESB_50001` | 配置查询/占位校验异常、请求/响应转换失败 |
| 502 | `ESB_50201` | 上游不可达、超时、响应截断、读响应失败 |
| 502 | `ESB_50202` | `esb-web` 到 `esb-admin` 的 `/api` 反代失败 |
| 503 | `ESB_50301` | 服务熔断打开 |
| 503 | `ESB_50302` | 内部重试端点未启用（handler 兜底；未注册时为 404） |

**管理面（`esb-admin`）**

| HTTP | 错误码 | 含义 |
|---|---|---|
| 400 | `INVALID_PARAM` | 请求体/字段校验失败、账号或服务或系统表单非法 |
| 401 | `UNAUTHORIZED` / `INVALID_CREDENTIALS` | 未认证 / 用户名或口令错误 |
| 403 | `FORBIDDEN` | 权限不足 |
| 404 | `NOT_FOUND` / `INVALID_PATH` | 记录不存在 / 静态路径非法 |
| 405 | `METHOD_NOT_ALLOWED` | 方法不支持 |
| 409 | `DUPLICATE` | 唯一键冲突 |
| 409 | `SYSTEM_HAS_SERVICES` | 系统下仍有服务，不可删除 |
| 409 | `RETRY_NOT_ALLOWED` | 重试已成功记录，或记录含脱敏 `***` |
| 409 | `LAST_ADMIN` | 不能删除/停用/降级最后一个启用的管理员 |
| 409 | `SELF_ACCOUNT` | 不能删除/停用/降级当前登录账号 |
| 429 | `TOO_MANY_ATTEMPTS` | 登录失败限流（附 `Retry-After`） |
| 500 | `INTERNAL` | 内部错误（文案不包含内部细节） |
| 503 | `ACCOUNTS_UNAVAILABLE` / `REPOSITORY_UNAVAILABLE` / `RETRY_UNAVAILABLE` | 账号仓储 / 配置仓储 / 重试执行器不可用 |
| 503 | `REPOSITORY_UNAVAILABLE` | `/api/logs` 在未配置 MySQL 审计读库时返回 |
| 502 | `RETRY_FAILED` | 手动重试失败（`message: retry failed`，附 `request_id`） |

### 5.7 管理 API 约定

- 认证：`Authorization: Bearer <session-token>`（登录签发，12 小时有效）或 `X-Admin-Token` / `Authorization: Bearer <ESB_ADMIN_TOKEN>`（共享超管令牌）；无凭据/凭据无效返回 `401 UNAUTHORIZED`。
- 请求体：JSON，≤1MB，未知字段拒绝，只允许单个 JSON 值。
- 响应：JSON；错误体 `{"code":"...","message":"..."}`；成功按接口返回资源或 `{"items":[...]}`。
- 所有响应附加安全响应头；TLS 下附加 HSTS。

---

## 6. 功能需求

> 优先级：P0 为上线必需，P1 为生产增强，P2 为运维便利项。

### 6.1 同步转发与数据面（DP）

| 编号 | 优先级 | 需求 | 验收标准 |
|---|---|---|---|
| FR-DP-01 | P0 | 统一入口 `ANY /Esb/Service/{system_code}` | 支持 GET/POST/PUT/DELETE/PATCH；其他方法返回 `405 ESB_40001` 并写审计 |
| FR-DP-02 | P0 | 必填头与简写头校验 | 三头缺失/超 128 字符返回 `400 ESB_40001`；6 种旧写法/简写被拒绝并提示正确头名 |
| FR-DP-03 | P0 | 路径与归属校验 | 路径系统码非法返回 `404 ESB_40401`；系统不存在/停用返回 `404 ESB_40401`；头与路径不一致返回 `403 ESB_40301` |
| FR-DP-04 | P0 | 服务查表与启停 | 服务不存在/停用返回 `404 ESB_40401`；每次请求实时读取配置，修改后立即生效 |
| FR-DP-05 | P0 | 同步转发与响应回传 | 按配置方法、目标 URL 调用 B；透传允许的请求头与全部 Query/报文；B 的状态码、响应头（去除逐跳头）、响应体原样回传；响应头附加 `X-ESB-Request-Id` |
| FR-DP-06 | P0 | 不自动重试 | 上游失败/超时/非 2xx 只记录并回传，不产生额外上游请求 |
| FR-DP-07 | P0 | 请求/响应体限制 | 请求体超过 `ESB_MAX_BODY_BYTES` 返回 `413 ESB_40001`；响应体超过上限返回 `502 ESB_50201`（不返回截断内容），审计记 `UPSTREAM_ERROR` |
| FR-DP-08 | P0 | 查询参数合并 | 目标 URL 自带 Query 与入站 Query 合并；同名参数时下游固定参数优先 |
| FR-DP-09 | P0 | 头部透传与凭据头隔离 | 逐跳头、`baggage`、`X-ESB-*` 永不透传；无白名单时 6 个凭据头默认不透传；服务白名单只能收窄 |
| FR-DP-10 | P0 | SSRF 防护 | 默认严格 SSRF；保存与运行共用 `pkg/netguard`；运行期对解析后的每个 IP 判定；逐服务 `allow_private_target` 放行 RFC1918/IPv6 ULA；`localhost`、链路本地与元数据地址始终拒绝；禁止跟随重定向 |
| FR-DP-11 | P0 | 下游鉴权 | 支持 none/bearer/basic/api_key/custom_header；凭据解密失败/缺失时转发失败；总线凭据覆盖调用方同名头 |
| FR-DP-12 | P0 | 异步审计写入 | 请求/响应头、Query、报文体（脱敏后）入队写 MySQL；队列满丢弃计数不阻塞；批量失败逐条回退 |
| FR-DP-13 | P0 | 审计脱敏 | 敏感头恒掩码 `***`；JSON 字段与 Query 参数按 `ESB_AUDIT_MASK_FIELDS` 掩码；`src_path` 截断 512 字符；二进制报文存 `base64:` 前缀 |
| FR-DP-14 | P0 | 跨实例原子幂等 | 转发前占位 `(system_code, request_id)`；冲突 `409 ESB_40901`；成功置 `OK`；失败释放；异常 fail-open 并计数；残留 15 分钟由后台回收 |
| FR-DP-15 | P1 | 全局限流 | `ESB_GLOBAL_QPS>0` 时启用令牌桶；超限 `429 ESB_42901` + `Retry-After` |
| FR-DP-16 | P1 | 租户限流 | `ESB_TENANT_QPS>0` 时按 `system_code/service_id` 限流；LRU 容量可配；0 时旁路 |
| FR-DP-17 | P1 | 服务熔断 | 按租户隔离；窗口/错误率/最小样本/冷却/探测数可配；仅统计上游 5xx、超时、网络错误；半开需全部探测成功；打开时 `503 ESB_50301` |
| FR-DP-18 | P1 | 手动重试执行 | 重放取配置目标、生成新 `request_id`、`attempt_no+1`、`retry_of_request_id` 关联；上限 5 次；含 `***` 拒绝；受限流与熔断约束；新审计脱敏 |
| FR-DP-19 | P0 | 内部重试端点 | 仅当 `ESB_INTERNAL_TOKEN` 非空时注册 `/internal/retry`；`X-Internal-Token` 常量时间校验；空 token 兜底返回 `503 ESB_50302`；未注册返回 404；失败只回通用文案（`502 ESB_50201`） |
| FR-DP-20 | P1 | 入站 HMAC 认证 | 见 5.3；校验失败 `401 ESB_40101` 并写审计；配置密钥默认强制校验 |
| FR-DP-21 | P1 | 报文转换 | 见 5.5；非法规则不可保存；不 HTML 转义；转换失败错误码正确 |
| FR-DP-22 | P0 | 健康探针 | `/healthz/live` 恒 200；`/healthz/ready` 依据 SQLite、审计失败窗口、去重降级、OTel 失败/丢弃给出 ready 与 `degraded`；`/healthz` 兼容 |
| FR-DP-23 | P1 | 指标 | `/metrics` 输出 4.12 所列指标；仅回环或 `ESB_METRICS_TOKEN` 可访问，否则 `403 FORBIDDEN` |
| FR-DP-24 | P1 | OTel 追踪 | 支持 OTLP HTTP 导出与本地采样；span 名固定 `Esb/Service`；不传播 `baggage`；导出失败/丢弃计入指标与 ready |
| FR-DP-25 | P1 | 可选 TLS | 设置 `ESB_PROXY_TLS_CERT`/`ESB_PROXY_TLS_KEY` 时启用 TLS（最低 1.2） |
| FR-DP-26 | P0 | 审计降级与恢复 | DSN 为空且未显式允许时拒绝启动；`ESB_ALLOW_NO_AUDIT=true` 时 noop 审计、ready 标 `degraded`+`audit_disabled`；MySQL 不可达不阻断转发 |
| FR-DP-27 | P1 | 审计异步可观测 | `/healthz` 与 `/healthz/ready` 暴露 `audit_async` 计数；`/metrics` 输出 `esb_audit_disabled`、`esb_dedup_fallback_total` |

### 6.2 配置与账号存储（CFG）

| 编号 | 优先级 | 需求 | 验收标准 |
|---|---|---|---|
| FR-CFG-01 | P0 | SQLite 配置库 | 建表 `sys_system`、`sys_service`、`sys_account`、`sys_account_session`、`sys_admin_audit`；WAL、`busy_timeout=5000`、外键开启 |
| FR-CFG-02 | P0 | 系统与服务 CRUD | 唯一键冲突、不存在、有服务不可删分别映射 `ErrDuplicate`/`ErrNotFound`/`ErrSystemHasServices` |
| FR-CFG-03 | P0 | 三方共享 | `esb-proxy`/`esb-admin` 共享同一 SQLite 路径；配置修改实时可见 |
| FR-CFG-04 | P0 | 系统表迁移 | 旧库 `system_name` 列迁移：`VACUUM INTO` 备份 `<db>.pre-migration.bak`（不覆盖已有）、事务内迁移、失败回滚并拒绝启动 |
| FR-CFG-05 | P1 | 服务表增量迁移 | 旧库自动补齐 `description`、`pass_through_headers`、`auth_type`、`auth_username`、`auth_header_name`、`auth_credential`、`allow_private_target` |
| FR-CFG-06 | P0 | 账号会话存储 | 会话令牌仅存 SHA-256 摘要；`expires_at` 过期清理；账号删除级联删除会话 |
| FR-CFG-07 | P1 | 管理审计存储 | `sys_admin_audit` 写入与查询；`detail` 截断 8192 字节 |

### 6.3 审计存储（AUD）

| 编号 | 优先级 | 需求 | 验收标准 |
|---|---|---|---|
| FR-AUD-01 | P0 | 建表与迁移 | 自动创建 `esb_call_log` 与 `esb_request_claim`；`esb_request_claim.system_code` 为 `VARCHAR(128)`，旧表宽度不足时自动 `ALTER` |
| FR-AUD-02 | P0 | 单条写入与查询 | `Insert`/`GetByID`/`Query`/`ExistsSuccessfulRequest` 正确；Query 支持时间、系统、服务、request_id、状态与分页（1–100，倒序） |
| FR-AUD-03 | P0 | 异步队列 | 容量、批量、刷盘间隔可配；队列满丢弃计数；优雅关闭前用独立 context 刷完残留批次 |
| FR-AUD-04 | P0 | 坏行隔离 | 批量插入失败逐条回退，按实际成功/失败计数，单行失败只计 1 |
| FR-AUD-05 | P0 | 幂等占位 | `ClaimRequest`/`CompleteRequest`/`ReleaseRequest` 语义正确；异常 fail-open 并计数 `dedupFallbacks` |
| FR-AUD-06 | P1 | 残留回收 | 后台 reaper 默认每 1 分钟删除超过 15 分钟的 `CLAIMED` 行；随进程关闭退出 |
| FR-AUD-07 | P1 | 审计失败窗口 | 60×1s 环形桶统计近期失败；供 ready 判断与恢复自动生效 |
| FR-AUD-08 | P0 | 凭据与连接 | 懒连接；DSN 必需（除显式降级）；`parseTime=true` 的 DSN 正常工作 |

### 6.4 管理 API 与安全治理（ADM）

| 编号 | 优先级 | 需求 | 验收标准 |
|---|---|---|---|
| FR-ADM-01 | P0 | 认证双通道 | Bearer 会话（SHA-256 查库，过期/停用即删）或 `ESB_ADMIN_TOKEN`（`X-Admin-Token`/Bearer，常量时间）；无凭据一律 401，无开放模式 |
| FR-ADM-02 | P0 | RBAC | 三内置角色八权限；后端逐请求校验；越权 `403 FORBIDDEN` |
| FR-ADM-03 | P0 | 登录/登出/会话接口 | 登录签发 12 小时会话；登出撤销；`/api/auth/session` 返回账号、角色、权限、到期时间；`/api/auth/roles` 返回角色说明 |
| FR-ADM-04 | P0 | 登录失败限流 | `(IP,用户名)` 默认 5 次/60 秒；用户名跨 IP 20、IP 跨用户名 50；成功清零；超限 `429 TOO_MANY_ATTEMPTS` + `Retry-After`；不存在账号执行 dummy 校验 |
| FR-ADM-05 | P1 | 可信代理解析 | `ESB_TRUSTED_PROXIES` 空→仅回环；`none`→不采信；非法值回退回环；正确解析客户端 IP |
| FR-ADM-06 | P0 | 账号管理 | 增删改查；`enabled` 省略继承、创建默认 true；`password` 留空保持；安全相关变更撤销会话；`LAST_ADMIN`/`SELF_ACCOUNT` 保护 |
| FR-ADM-07 | P0 | 口令策略 | 12–1024 字符且非弱口令表；创建/改密 API 运行时强制；初始管理员同样校验 |
| FR-ADM-08 | P0 | 系统管理 | 列表/新增/修改/删除；系统码校验 1–128、受限字符、拒绝 `.`/`..`；描述 ≤4096；删除有服务的系统 409 |
| FR-ADM-09 | P0 | 服务管理 | 列表/新增/修改/删除；字段校验（目标地址、方法、超时、下游鉴权、透传头、转换规则、私有网段授权，见 5.4/5.5 与第 4 节）；凭据只写不回显；编辑留空保持；SSRF 与数据面一致 |
| FR-ADM-10 | P0 | 日志查询与角色裁剪 | 列表与详情支持筛选；`viewer` 仅返回 11 个白名单字段；未配置 MySQL 返回 `503 REPOSITORY_UNAVAILABLE` |
| FR-ADM-11 | P0 | 手动重试 API | 已成功 409；脱敏拒绝 409；其他失败 502 `RETRY_FAILED`；成功 201 返回新记录并写管理审计 |
| FR-ADM-12 | P0 | 重试客户端安全 | 调 proxy 带 `X-Internal-Token`、30s 超时、不跟随重定向、错误不回传响应体 |
| FR-ADM-13 | P1 | 凭据加密与密钥环 | `ESB_CREDENTIAL_KEY`（v1）与 `ESB_CREDENTIAL_KEYS`（v2，AAD 绑定 `kid`）；解密兼容旧密文；未配置时禁止保存含凭据服务 |
| FR-ADM-14 | P1 | 启动期安全策略 | `warn`/`fail`/`off`；检查 `weak_admin_password`、`weak_token`、`weak_credential_key`、`no_admin_credentials`、`ssrf_relaxed`；`fail` 在监听前退出 |
| FR-ADM-15 | P1 | 过期会话清理 | 启动即清理一次，此后每小时清理 |
| FR-ADM-16 | P1 | 管理操作审计 | 账号/系统/服务/重试操作写 `sys_admin_audit`；失败仅告警不阻断 |
| FR-ADM-17 | P1 | 安全响应头 | admin 与 web 所有响应（含 `/healthz*`、静态、反代、错误）带 `nosniff`、`DENY`、`no-referrer`、CSP；TLS 下加 HSTS |
| FR-ADM-18 | P1 | 错误文案收敛 | 管理 API 不回传内部地址/SQL/驱动错误；重试失败固定文案 |
| FR-ADM-19 | P1 | 管理面 TLS | 设置 `ESB_ADMIN_TLS_CERT`/`ESB_ADMIN_TLS_KEY` 启用 TLS 1.2+ |
| FR-ADM-20 | P0 | 健康检查 | `/healthz` 输出 `status/sqlite/mysql`，任一不可用 503；`/healthz/live`、`/healthz/ready` 按角色语义返回 |

### 6.5 管理前端（UI）

| 编号 | 优先级 | 需求 | 验收标准 |
|---|---|---|---|
| FR-UI-01 | P0 | 登录页 | 账号口令登录；展示错误（含限流提示）；登录后进入概览 |
| FR-UI-02 | P0 | 权限化导航与守卫 | 导航项按权限显示；无会话跳 `/login`；无权限访问受限路由跳 `/dashboard`；后端仍二次校验 |
| FR-UI-03 | P0 | 系统管理页 | 列表、新增、编辑、启停、删除；展示入口示例 `/Esb/Service/{code}` |
| FR-UI-04 | P0 | 服务配置页 | 按系统筛选；表单覆盖目标地址、方法、超时、启停、私有网段授权、转换规则、透传头、下游鉴权；凭据留空保持原值；保存错误有提示 |
| FR-UI-05 | P0 | 调用日志页 | 时间范围、系统、服务编号、request_id、状态筛选；分页；点击查看详情抽屉；失败记录可重试并跳转到新 request_id |
| FR-UI-06 | P0 | 日志详情 | 展示请求/响应头、参数、报文、状态码、耗时、错误、尝试次数与关联原请求；JSON 美观展示 |
| FR-UI-07 | P1 | 概览页 | 展示调用量/成功/失败/耗时等摘要；由 `logs:read` 控制 |
| FR-UI-08 | P0 | 账号管理页 | 列表、新增、编辑、删除、角色分配、启停、改密；受 `accounts:*` 控制 |
| FR-UI-09 | P1 | 安全存储与超时 | 会话令牌存 `localStorage['openesb.session']`；请求 30 秒超时；统一错误提示 |
| FR-UI-10 | P1 | 交互反馈 | 成功/失败 toast；加载态；空态提示 |

### 6.6 部署与运维支撑（OPS）

| 编号 | 优先级 | 需求 | 验收标准 |
|---|---|---|---|
| FR-OPS-01 | P0 | 一键部署脚本 | `scripts/deploy.ps1` 支持自动/强制构建、启动、健康体检、失败回滚、`-Status`、`-Stop`；仅从环境变量读取密钥；PID 签名匹配停止 |
| FR-OPS-02 | P0 | 脚本默认与 fail-closed | 默认 `ESB_ADMIN_ADDR=127.0.0.1:8081`、`ESB_TRUSTED_PROXIES=127.0.0.1,::1`；无 DSN 且未 `ESB_ALLOW_NO_AUDIT=true` 直接失败；admin 的 MySQL 降级 503 被识别为降级存活 |
| FR-OPS-03 | P0 | 三进程独立启动 | 手动启动命令按 README 可成功；顺序任意；`esb-web` 同源反代可用 |
| FR-OPS-04 | P0 | 构建与 CI | `gofmt -l` 无输出、`go vet` 通过、`go test -race` 通过；前端 `npm ci && npm run build` 通过；master 推送打包 linux-amd64 |
| FR-OPS-05 | P1 | 优雅关闭 | 三进程收到 SIGINT/SIGTERM 后退出；proxy 审计队列刷完；会话/连接关闭在超时内完成 |
| FR-OPS-06 | P1 | 健康探针语义 | live 无 IO、ready 代表可接流量；`/healthz*` 无鉴权；`/metrics` 受控 |
| FR-OPS-07 | P1 | 可观测输出 | JSON 日志含 `request_id`/`trace_id`；指标按 4.12 命名；OTLP HTTP 可配 |
| FR-OPS-08 | P1 | 升级安全 | 升级注意事项（第 11 / 17 条与 README）可执行；SQLite 迁移自动备份 |
| FR-OPS-09 | P1 | 运行目录规范 | `bin/`、`logs/`、`run/`、`data/`、`web/dist` 分离并被 `.gitignore` 忽略 |
| FR-OPS-10 | P1 | 文档体系 | `docs/` 按 `requirements/development/tests/overview` 分类，版本化命名，只增不改；README 可定位到本文档 |

### 6.7 审计数据治理与读路径自愈（GOV，v3.1 新增）

| 编号 | 优先级 | 需求 | 验收标准 |
|---|---|---|---|
| FR-GOV-01 | P1 | 三类审计数据保留期 | `esb_call_log`（`ESB_AUDIT_RETENTION_DAYS`，JSONL 归档校验通过后才删）、`esb_request_claim` 终态行（`ESB_CLAIM_RETENTION_DAYS`）、`sys_admin_audit`（`ESB_ADMIN_AUDIT_RETENTION_DAYS`）三类数据均可配置保留天数；`0` 为永久保留；周期复用 `ESB_AUDIT_RETENTION_INTERVAL` |
| FR-GOV-02 | P1 | 裸跑一致性 | 保留期作业 `RunOnce` 单次执行（手动触发或自定义调度）与周期作业行为一致：call-log 归档/删除、claim 过期清理两类任务独立门控、均被执行；任一禁用不得短路另一类 |
| FR-GOV-03 | P1 | 审计表引擎迁移 | `esb_call_log` 为非 InnoDB 引擎时刷盘初始化自动 `ALTER ENGINE=InnoDB ... utf8mb4`；迁移失败仅 WARN 不阻断启动；幂等可重复执行 |
| FR-GOV-04 | P1 | 连接池预热 | `esb-admin`（懒连接路径）与 `esb-proxy`（`NewAsync`）启动时后台预热连接池（各 2 条），不阻断启动、失败仅 WARN；`/healthz` 的 MySQL ping 仍为可用性最终权威 |
| FR-GOV-05 | P1 | 连接新鲜度 | 审计 MySQL 连接池：`ConnMaxLifetime` ≤ 5 分钟（远低于 MySQL 默认 `wait_timeout`）、`ConnMaxIdleTime` = 60 秒；空闲陈旧连接在复用前被淘汰 |
| FR-GOV-06 | P1 | 读路径自愈 | 管理台调用日志列表（`Query`）与详情（`GetByID`）查询遇驱动级陈旧连接错误（`ErrInvalidConn`，含包装变体）自动重试一次；重试仍失败才进入 `AUDIT_QUERY_FAILED` 诊断路径；其余错误不做重试 |
| FR-GOV-07 | P1 | 可诊断性 | 审计查询失败返回 500 `AUDIT_QUERY_FAILED` 固定安全文案（不回显 DSN/SQL/底层错误）；真实错误经凭据与 SQL 片段脱敏后写入服务端结构化日志（含 `error_type`、`page`、`page_size`）；`viewer` 角色日志详情按白名单字段裁剪 |
| FR-GOV-08 | P2 | 管理台 E2E | 系统管理、服务配置、调用日志、账号与权限四页浏览器端到端巡检通过：SSRF 拦截提示、凭据零泄露与 `***` 脱敏、`SELF_ACCOUNT`/`LAST_ADMIN` 保护提示、viewer 导航与字段裁剪、仪表盘统计与日志列表一致 |

---

## 7. 数据模型

### 7.1 SQLite 配置库（`data/esb_config.db`）

```sql
CREATE TABLE IF NOT EXISTS sys_system (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    system_code  TEXT NOT NULL UNIQUE,
    description  TEXT NOT NULL DEFAULT '',
    enabled      INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    created_at   INTEGER NOT NULL,                -- unix ms
    updated_at   INTEGER NOT NULL
);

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
    auth_credential      TEXT NOT NULL DEFAULT '',
    enabled              INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    allow_private_target INTEGER NOT NULL DEFAULT 0 CHECK (allow_private_target IN (0, 1)),
    created_at           INTEGER NOT NULL,
    updated_at           INTEGER NOT NULL,
    UNIQUE (system_id, service_id)
);
CREATE INDEX IF NOT EXISTS idx_sys_service_system_id ON sys_service(system_id);

CREATE TABLE IF NOT EXISTS sys_account (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    username      TEXT NOT NULL UNIQUE,
    display_name  TEXT NOT NULL DEFAULT '',
    role          TEXT NOT NULL DEFAULT 'viewer',
    enabled       INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    password_hash TEXT NOT NULL,                  -- pbkdf2-sha256$<rounds>$<salt>$<hash>
    created_at    INTEGER NOT NULL,
    updated_at    INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS sys_account_session (
    token      TEXT PRIMARY KEY,                  -- SHA-256 hex（原始令牌不落库）
    account_id INTEGER NOT NULL REFERENCES sys_account(id) ON DELETE CASCADE,
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sys_account_session_account ON sys_account_session(account_id);
CREATE INDEX IF NOT EXISTS idx_sys_account_session_expires ON sys_account_session(expires_at);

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

### 7.2 MySQL 审计库

```sql
CREATE TABLE IF NOT EXISTS esb_call_log (
    id                  BIGINT AUTO_INCREMENT PRIMARY KEY,
    request_id          VARCHAR(128) NOT NULL,
    system_name         VARCHAR(128) NOT NULL,     -- 历史列名，对应系统标识
    service_id          VARCHAR(128) NOT NULL,
    src_path            VARCHAR(512) NOT NULL,
    target_url          VARCHAR(2048) NOT NULL,
    http_method         VARCHAR(16) NOT NULL,
    req_headers_json    JSON NOT NULL,
    req_params_json     JSON NOT NULL,
    req_body            LONGTEXT,
    resp_headers_json   JSON,
    resp_body           LONGTEXT,
    resp_status         INT,
    esb_status          VARCHAR(32) NOT NULL,       -- OK / REJECTED / UPSTREAM_ERROR / TIMEOUT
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
    claim_status VARCHAR(16) NOT NULL,             -- CLAIMED / OK
    created_at   BIGINT NOT NULL,
    updated_at   BIGINT NOT NULL,
    PRIMARY KEY (system_code, request_id),
    INDEX idx_claim_status (claim_status, updated_at)
);
```

数据约定：

- 审计头与 Query 参数以 JSON 对象/数组字符串存储；`req_body`/`resp_body` 为 UTF-8 文本时原样保存，二进制存为 `base64:<编码>`；
- `created_at` 以 UTC 存储；查询时转换为毫秒时间戳随记录返回；
- 审计记录中的 `***` 为脱敏占位符，含占位的记录不可手动重试。

---

## 8. 接口规范

### 8.1 数据面（`esb-proxy`）

| 方法 | 路径 | 说明 |
|---|---|---|
| ANY | `/Esb/Service/{system_code}` | 同步转发入口；成功透传 B 的响应并附 `X-ESB-Request-Id`；失败按 5.6 返回 JSON 错误体 |
| POST | `/internal/retry` | 内部重试入口（`X-Internal-Token`；仅配置 `ESB_INTERNAL_TOKEN` 时注册）；请求体为原 `CallLog` JSON，≤1MB；成功 200 返回新记录 |
| GET | `/healthz/live`、`/healthz/ready`、`/healthz` | 无鉴权健康检查 |
| GET | `/metrics` | Prometheus 文本；回环或 `ESB_METRICS_TOKEN`，否则 403 |

### 8.2 管理 API（`esb-admin`，浏览器经 `esb-web` 访问 `/api/*`）

| 方法与路径 | 权限 | 说明 |
|---|---|---|
| `POST /api/auth/login` | 公开（限流） | 请求 `{"username","password"}`；返回会话令牌、账号、角色、权限、到期时间 |
| `POST /api/auth/logout` | 已登录 | 撤销当前会话 |
| `GET /api/auth/session` | 已登录 | 当前会话信息 |
| `GET /api/auth/roles` | 已登录 | 内置角色与权限点 |
| `GET /api/accounts` | `accounts:read` | 账号列表 |
| `POST /api/accounts` | `accounts:write` | 新增账号（`username`、`display_name`、`role`、`enabled?`、`password`） |
| `PUT /api/accounts/{id}` | `accounts:write` | 修改账号（`enabled` 省略继承原值；`password` 留空保持） |
| `DELETE /api/accounts/{id}` | `accounts:write` | 删除账号 |
| `GET /api/systems` | `systems:read` | 系统列表 `{"items":[...]}` |
| `POST /api/systems` | `systems:write` | 新增系统（`system_code`、`description`、`enabled`） |
| `PUT /api/systems/{id}` | `systems:write` | 修改系统 |
| `DELETE /api/systems/{id}` | `systems:write` | 删除系统（204；仍有服务 409） |
| `GET /api/services?system_id=` | `services:read` | 服务列表 `{"items":[...]}` |
| `POST /api/services` | `services:write` | 新增服务（字段见 5.4/5.5 与 6.4） |
| `PUT /api/services/{id}` | `services:write` | 修改服务 |
| `DELETE /api/services/{id}` | `services:write` | 删除服务 |
| `GET /api/logs` | `logs:read` | 参数 `start_time`、`end_time`、`system_code`、`service_id`、`request_id`、`esb_status`、`page`、`page_size`；返回 `{"items":[...],"total":N}` |
| `GET /api/logs/{id}` | `logs:read` | 日志详情（`viewer` 仅白名单字段） |
| `POST /api/logs/{id}/retry` | `logs:retry` | 手动重试；成功 201 返回新记录；409/502 见 5.6 |
| GET | `/healthz`、`/healthz/live`、`/healthz/ready` | 无鉴权健康检查 |

### 8.3 前端服务（`esb-web`）

| 方法与路径 | 说明 |
|---|---|
| ANY `/api`、`/api/*` | 同源反代到 `ESB_ADMIN_UPSTREAM`；不可达返回 `502 {"code":"ESB_50202","message":"admin upstream unavailable"}`；`ESB_ADMIN_UPSTREAM=off` 时 `/api/*` 走静态回退（不可用） |
| GET `/healthz/live`、`/healthz/ready` | 存活 / 静态资源就绪（`index.html` 存在） |
| GET/HEAD 其他路径 | 静态文件；未命中回退 `index.html`；其他方法 405 |

### 8.4 请求/响应示例

```http
POST /Esb/Service/A?biz=1 HTTP/1.1
Host: 127.0.0.1:8080
X-ESB-System-Name: A
X-ESB-Service-Id: SVC_ORDER_CREATE
X-ESB-Request-Id: req-20261228-0001
Content-Type: application/json

{"order_id":"10001"}
```

成功：`HTTP/1.1 200`，响应头含 `X-ESB-Request-Id: req-20261228-0001`，响应体为 B 的原始响应。

拒绝示例：`HTTP/1.1 403`，`{"code":"ESB_40301","message":"system header does not match path system","request_id":"req-20261228-0001"}`。

---

## 9. 非功能需求

| 类别 | 要求 |
|---|---|
| 性能 | 转发设计目标：额外开销 ≤ 5ms（不含下游耗时，**当前压测未达成，见第 13 节**）；支持 ≥ 500 并发在途请求（基线见 `docs/tests/v2-self-check-v2.1.md`）；连接池复用（每目标最大 128 连接、64 空闲）；限流与熔断热路径无锁/低竞争 |
| 可靠性 | 三进程故障隔离；SQLite WAL + 单连接；MySQL 懒连接、异步批量审计、队列有界、坏行隔离；重试不自动；优雅关闭刷盘；SQLite 迁移备份回滚；幂等占位 + 残留回收；限流/熔断半开保护 |
| 安全 | 默认严格 SSRF（保存与运行一致、拨号期逐 IP 校验、禁重定向/禁环境代理）；入站 HMAC 可选强制；下游凭据 AES-GCM + 密钥环 + AAD；RBAC；会话哈希；口令 PBKDF2 + 强度策略；登录三级限流；管理面默认回环；可选 TLS 1.2+；安全响应头；审计脱敏与 viewer 白名单；凭据头默认不透传；内部端点 token 常量时间比较；错误文案不泄漏内部细节 |
| 可观测 | 结构化 JSON 日志；`request_id` 贯通 + `trace_id`；`/healthz/live`/`ready`/`/healthz`；Prometheus 指标（转发、耗时、拒绝、审计错误、禁用、重试、OTel、去重降级）；OTLP HTTP trace；OTel 失败/丢弃与去重降级反映在 ready |
| 可运维 | 三进程独立部署；一键脚本；配置热生效；密钥轮换；升级迁移说明；版本化文档体系；CI 强制格式化/静态检查/竞态测试/构建 |
| 兼容性 | 兼容 v1 无前缀凭据密文与旧 v2 无 AAD 密文；兼容旧 SQLite `system_name` 迁移；兼容旧 `esb_request_claim` 列宽自动扩宽；管理 API 在 `/api` 命名空间内演进 |
| 可维护性 | 标准库 HTTP、无 CGO、单模块单仓；代码按领域分包；测试与被测代码同目录；文档版本化只增不改 |

---

## 10. 权限与账号模型

### 10.1 角色权限矩阵

| 权限点 | 说明 | admin | operator | viewer |
|---|---|---|---|---|
| `logs:read` | 查看概览与调用日志 | ✅ | ✅ | ✅（仅白名单字段） |
| `logs:retry` | 手动重试 | ✅ | ✅ | ❌ |
| `systems:read` | 查看系统 | ✅ | ✅ | ✅ |
| `systems:write` | 维护系统 | ✅ | ✅ | ❌ |
| `services:read` | 查看服务 | ✅ | ✅ | ✅ |
| `services:write` | 维护服务 | ✅ | ✅ | ❌ |
| `accounts:read` | 查看账号 | ✅ | ❌ | ❌ |
| `accounts:write` | 管理账号 | ✅ | ❌ | ❌ |

### 10.2 账号与会话规则

- 初始管理员：配置库无账号且设置了 `ESB_ADMIN_USERNAME`/`ESB_ADMIN_PASSWORD` 时创建；口令须满足策略。
- 口令哈希：`pbkdf2-sha256$<rounds>$<salt>$<hash>`（PBKDF2-HMAC-SHA256）；校验时检查参数边界，畸形哈希一律失败。
- 会话：32 字节随机令牌（Base64URL），库内存 SHA-256 摘要；有效期 12 小时；过期会话启动即清、此后每小时清；密码/角色/停用变更撤销该账号全部会话。
- 登录保护：`(IP, 用户名)` 5 次/60 秒；用户名跨 IP 20 次/窗口；IP 跨用户名 50 次/窗口；不存在账号执行等价耗时校验。
- 保护规则：最后启用管理员（`LAST_ADMIN`）与当前登录账号（`SELF_ACCOUNT`）不可删除、停用或降级。
- 共享令牌：`ESB_ADMIN_TOKEN` 等同超级管理员，绕过 RBAC 与登录限流；仅限受信任自动化使用。
- `viewer` 日志字段白名单：`id`、`request_id`、`system_code`、`service_id`、`http_method`、`resp_status`、`esb_status`、`duration_ms`、`attempt_no`、`created_at`、`retry_of_request_id`。

---

## 11. 配置参考

### 11.1 esb-proxy

| 变量 | 默认值 | 说明 |
|---|---|---|
| `ESB_PROXY_ADDR` | `:8080` | 监听地址 |
| `ESB_SQLITE_PATH` | `./data/esb_config.db` | 配置库路径 |
| `ESB_MYSQL_DSN` | 空（必填） | 审计库 DSN；为空且未 `ESB_ALLOW_NO_AUDIT=true` 时拒绝启动 |
| `ESB_ALLOW_NO_AUDIT` | `false` | 显式无审计降级（关闭审计与幂等保护） |
| `ESB_INTERNAL_TOKEN` | 空 | `/internal/retry` 共享密钥；为空不注册路由 |
| `ESB_METRICS_TOKEN` | 空 | `/metrics` 访问令牌；空时仅回环 |
| `ESB_STRICT_SSRF` | `true` | 严格 SSRF |
| `ESB_DATA_AUTH_SECRET` | 空 | 入站 HMAC 密钥 |
| `ESB_DATA_AUTH_REQUIRED` | 按密钥推导 | 显式 `true`/`false` 优先 |
| `ESB_AUDIT_MASK_FIELDS` | `password,token,secret,api_key,card_no,id_card,mobile,phone` | JSON 字段与 Query 参数脱敏表 |
| `ESB_PROXY_TLS_CERT` / `ESB_PROXY_TLS_KEY` | 空 | 同时设置启用 TLS 1.2+ |
| `ESB_REQUEST_TIMEOUT_MS` | `10000` | 转发默认/最大超时（上限 300000） |
| `ESB_MAX_BODY_BYTES` | `1048576` | 请求/响应体上限 |
| `ESB_AUDIT_QUEUE_SIZE` / `ESB_AUDIT_BATCH_SIZE` / `ESB_AUDIT_FLUSH_MS` | `8192` / `64` / `200` | 审计队列容量/批量/刷盘间隔 |
| `ESB_GLOBAL_QPS` | `0` | 全局限流阈值（0 关闭） |
| `ESB_TENANT_QPS` | `0` | 租户限流阈值（0 关闭） |
| `ESB_RATE_LIMIT_TENANTS` | `4096` | 租户限流桶 LRU 容量 |
| `ESB_CIRCUIT_ERROR_RATE` | `0` | 熔断错误率阈值（0 关闭） |
| `ESB_CIRCUIT_WINDOW_SEC` / `ESB_CIRCUIT_MIN_SAMPLES` | `10` / `10` | 统计窗口（秒）/最小样本 |
| `ESB_CIRCUIT_COOLDOWN_SEC` / `ESB_CIRCUIT_PROBES` | `30` / `3` | 冷却（秒）/半开探测数 |
| `ESB_READY_MAX_AUDIT_FAILURES` | `0` | 60s 窗口审计失败阈值（0 不启用） |
| `ESB_OTEL_ENABLED` / `ESB_OTEL_ENDPOINT` / `ESB_OTEL_SERVICE_NAME` / `ESB_OTEL_SAMPLE_RATE` | `false` / `http://127.0.0.1:4318` / `esb-proxy` / `1.0` | OTel 配置 |

### 11.2 esb-admin

| 变量 | 默认值 | 说明 |
|---|---|---|
| `ESB_ADMIN_ADDR` | `127.0.0.1:8081` | 管理 API 监听地址 |
| `ESB_SQLITE_PATH` | `./data/esb_config.db` | 配置库路径 |
| `ESB_MYSQL_DSN` | 空 | 审计读库 DSN（懒连接） |
| `ESB_PROXY_URL` | `http://127.0.0.1:8080` | 重试调用的 proxy 地址 |
| `ESB_INTERNAL_TOKEN` | 空 | 与 proxy 一致的内部令牌 |
| `ESB_ADMIN_TOKEN` | 空 | 共享超管令牌 |
| `ESB_ADMIN_TLS_CERT` / `ESB_ADMIN_TLS_KEY` | 空 | TLS 1.2+ |
| `ESB_ADMIN_USERNAME` / `ESB_ADMIN_PASSWORD` | 空 | 空库初始管理员 |
| `ESB_ADMIN_DISPLAY_NAME` | `Administrator` | 初始管理员显示名 |
| `ESB_CREDENTIAL_KEY` | 空 | 凭据主密钥（Base64 32 字节） |
| `ESB_CREDENTIAL_KEYS` | 空 | 密钥环 `kid:base64key,...` |
| `ESB_LOGIN_MAX_FAILURES` / `ESB_LOGIN_WINDOW_SEC` | `5` / `60` | 登录失败限流 |
| `ESB_TRUSTED_PROXIES` | 空（仅回环） | 可信代理/`none` |
| `ESB_SECURITY_POLICY` | `warn` | `warn`/`fail`/`off` |
| `ESB_STRICT_SSRF` | `true` | 服务校验 SSRF 策略 |
| `ESB_OTEL_ENABLED` / `ESB_OTEL_ENDPOINT` / `ESB_OTEL_SERVICE_NAME` | `false` / `http://127.0.0.1:4318` / `esb-admin` | OTel 配置 |

### 11.3 esb-web

| 变量 | 默认值 | 说明 |
|---|---|---|
| `ESB_WEB_ADDR` | `:8082` | 监听地址 |
| `ESB_WEB_DIR` | `./web/dist` | 静态产物目录 |
| `ESB_ADMIN_UPSTREAM` | `http://127.0.0.1:8081` | `/api/` 反代目标；`off` 关闭 |
| `ESB_WEB_TLS_CERT` / `ESB_WEB_TLS_KEY` | 空 | TLS 1.2+ |
| `ESB_OTEL_ENABLED` / `ESB_OTEL_ENDPOINT` / `ESB_OTEL_SERVICE_NAME` | `false` / `http://127.0.0.1:4318` / `esb-web` | OTel 配置 |

### 11.4 构建期

| 变量 | 默认 | 说明 |
|---|---|---|
| `VITE_API_BASE` | 空 | 仅外置静态托管时指向 admin；默认走 `esb-web` 同源反代 |

---

## 12. 验收与测试要求

### 12.1 自动化测试

| 层级 | 要求 |
|---|---|
| 单元测试 | 每个功能域具备对应 `*_test.go`；核心路径（校验链、转发、脱敏、占位、限流、熔断、重试、登录限流、账号保护、迁移、密钥环、口令、SSRF）必须有用例 |
| 竞态检测 | `go test -race -count=1 ./...` 全绿（CI 强制） |
| 静态检查 | `gofmt -l .` 无输出；`go vet ./...` 通过（CI 强制） |
| 冲突回退 | 至少覆盖：占位冲突、坏行隔离、批量失败回退、残留回收、脱敏拒绝重试、attempt 上限、Token 匹配、禁止重定向 |
| 前端构建 | `npm ci && npm run build` 通过（CI 强制） |
| 真库回归 | 使用真实 MySQL + SQLite 执行端到端流程（记录见 `docs/tests/e2e-p0-full-flow-v1.0.md`、`e2e-p1-full-regression-v1.0.md`、`e2e-review-batches123-regression-v1.0.md`） |

### 12.2 端到端验收场景（最低集合）

1. **正常转发**：配置系统与服务 → 调用 → 收到 B 的原始状态/响应体 → 审计落库 `OK`。
2. **拒绝链**：缺头、简写头、路径不符、系统停用、服务停用、非法目标地址、关闭状态服务各自返回正确错误码并留审计。
3. **上游异常**：B 返回 500（透传 500、审计 `UPSTREAM_ERROR`）、B 不可达（502、`UPSTREAM_ERROR`）、超时（502、`TIMEOUT`）、响应超限（502）。
4. **幂等**：同 `(system, request_id)` 二次提交 `409`；失败重提不冲突；不同系统同 request_id 互不影响。
5. **限流/熔断**：超过阈值返回 429/503，指标与审计 `REJECTED` 增加；熔断冷却后半开恢复。
6. **重试**：失败记录重试成功 201 且 `retry_of_request_id`/`attempt_no` 正确；成功记录重试 409；含 `***` 记录重试 409；第 5 次后拒绝；重试期间限流/熔断生效。
7. **审计与查询**：按时间/系统/服务/request_id/状态筛选正确；`viewer` 看不到报文与敏感字段；请求/响应中敏感字段显示 `***`。
8. **安全**：入站签名正确通过、错签/超窗 401；凭据头默认不透传、白名单显式放行；`localhost`/元数据地址被拒；下游 Basic 凭据正确加密存储且不回显。
9. **账号**：登录/登出、限流 429、最后管理员保护、自身账号保护、改密后旧会话失效、弱口令拒绝。
10. **降级**：MySQL 停掉后转发仍成功、ready 标 `degraded`、恢复后审计继续；admin 停掉后转发不受影响；`ESB_ALLOW_NO_AUDIT=true` 时 ready 标 `audit_disabled`。
11. **部署**：`deploy.ps1` 正常启动、`-Status`、`-Stop` 只停本脚本实例；admin MySQL 不可达时脚本降级存活；空 DSN 且未降级时脚本失败。

### 12.3 上线前检查清单

- [ ] CI 全绿，镜像/二进制与 `web/dist` 版本一致
- [ ] `ESB_MYSQL_DSN` 指向的库与账号权限正确，`esb_call_log` / `esb_request_claim` 可访问
- [ ] `ESB_CREDENTIAL_KEY(S)` 为合法 32 字节 Base64 且已安全备份
- [ ] `ESB_INTERNAL_TOKEN` 在 admin 与 proxy 两端一致；`ESB_ADMIN_PASSWORD` 满足策略
- [ ] `ESB_SECURITY_POLICY` 在生产设置为 `fail` 并验证通过
- [ ] `/healthz/ready` 为 ready 且 `degraded=false`
- [ ] 完成一次真实转发、一次失败重试、一次日志筛选
- [ ] 若启用入站签名/TLS：调用方已验证签名与证书
- [ ] 备份策略（SQLite、MySQL、密钥）已落实

---

## 13. 现状对照、差距与后续迭代

### 13.1 已实现能力对照（摘要）

| 能力域 | 现状 |
|---|---|
| 统一入口、校验链、同步转发、原样回传、可选转换 | 已实现 |
| SQLite 配置库、热生效、迁移备份 | 已实现 |
| MySQL 全量审计、异步队列、坏行隔离、脱敏、归属查询 | 已实现 |
| 跨实例原子幂等、残留回收、fail-open 观测 | 已实现 |
| 限流（全局+租户）、服务熔断、手动重试（次数上限、脱敏拒绝、共享弹性） | 已实现 |
| 入站 HMAC、下游鉴权 AES-GCM + 密钥环、RBAC、会话哈希、登录限流、启动安全策略 | 已实现 |
| 健康探针、Prometheus 指标、OTel trace、结构化日志 | 已实现 |
| 三进程隔离、可选 TLS、同源反代、安全响应头 | 已实现 |
| Vue 管理台（概览/系统/服务/日志/账号/详情/重试） | 已实现 |
| 管理操作审计、过期会话清理、内部重试端点收敛 | 已实现 |
| 三类审计数据保留期（call_log/claim/admin_audit）、保留期裸跑一致性、InnoDB+utf8mb4 自动迁移 | 已实现（FR-GOV-01~03） |
| 审计连接池启动预热、空闲连接新鲜度淘汰、管理台读路径陈旧连接自愈、可诊断性文案 | 已实现（FR-GOV-04~07，PR #39） |
| 管理台四页浏览器 E2E（SSRF 提示、凭据脱敏、SELF_ACCOUNT/LAST_ADMIN 保护、viewer 裁剪） | 已实现（FR-GOV-08） |
| Windows 一键部署脚本、CI、文档体系（requirements/development/tests/overview） | 已实现 |

### 13.2 已知局限与差距

| 编号 | 类别 | 现状与差距 | 影响 |
|---|---|---|---|
| GAP-01 | 配置存储 | SQLite 单机单文件，不支持多副本共享 | 无法直接水平扩展 proxy/admin 副本；需先改造配置存储 |
| GAP-02 | 前端安全 | 会话令牌存 `localStorage`；未使用 HttpOnly Cookie | XSS 场景下令牌可被读取；当前以 CSP 等响应头缓解 |
| GAP-03 | 可运维性 | 无 Dockerfile/compose/Helm；仅 Windows 部署脚本 | Linux/K8s 环境需自建服务封装 |
| GAP-04 | 监控 | 无内置告警规则、仪表盘与 SLO 模板 | 需运维自建（文档仅给参考） |
| GAP-06 | 性能 | 500 并发下额外开销 ≤5ms 目标未达成 | 延迟敏感场景需实测评估 |
| GAP-07 | 限流/登录限流 | 计数在进程内存，多实例不共享；无滑动窗口/指数退避 | 多副本下限流精度下降 |
| GAP-08 | 重试能力 | 含脱敏 `***` 的记录不可重放（无加密原文）；重试不参与幂等占位 | 敏感业务失败需业务侧重发或补单 |
| GAP-09 | 脱敏精度 | 字段匹配为大小写不敏感子串匹配 | 可能过度掩码（如 `tokenizer`） |
| GAP-10 | 管理审计 | 仅写 `sys_admin_audit`；查询/展示依赖管理台内部机制；不含登录/登出事件 | 查询 API 与登录事件审计待补 |
| GAP-12 | 工程规范 | `go.mod` 模块名仍为 `github.com/openesb/forwardmq`；CI 未设覆盖率阈值；缺依赖漏洞扫描 | 命名不一致与供应链治理待完善 |
| GAP-13 | 测试 | 审计 v1.0 修复以单元测试覆盖为主；部分修复未做真库前后对照复现 | 真库回归需持续补齐 |
| GAP-14 | 降级开关 | `ESB_ALLOW_NO_AUDIT=true` 会同时关闭审计与幂等重放保护 | 仅适用于演示/应急，误用有重复提交风险 |
| GAP-15 | 部署脚本 | 无进程守护、无证书生成、不管理 Linux | 机器重启/崩溃后需外部守护 |

> 编号说明：GAP-05（审计保留期）已由 PR #34/#38 解决，GAP-11（错误可诊断性）已由 L2-P0 可诊断性批次与 PR #39 解决；编号保留空缺以维持历史引用稳定。另 GAP-08 的"重试不参与幂等占位"已在评审批次修正（重试生成新 `request_id` 并写入审计），剩余部分（脱敏原文不可重放）仍有效。

### 13.3 后续迭代建议（候选）

1. 配置存储演进（支持多副本/外部数据库）与水平扩展能力；
2. 前端会话改为 HttpOnly Cookie 或等价防护；补充 CSRF 策略说明；
3. 容器化交付（Dockerfile/compose/Helm）与 Linux systemd 单元入库；
4. 开箱即用的告警规则、Grafana 仪表盘与 SLO 文档；
5. 重试加密原文方案（可安全重放含敏感字段的请求）；
6. 管理审计查询 API 与登录/登出事件审计；
7. 性能专项（500 并发额外开销目标）与容量压测常态化；
8. 覆盖率门槛、依赖漏洞扫描与模块路径统一；
9. 连接池预热扩展（readTimeout/writeTimeout 等 DSN 超时参数开关化，见 `docs/operations/audit-pool-warmup-v1.0.md`）。

---

## 14. 范围外与风险

### 14.1 范围外（当前版本不做）

- 自动重试与死信队列（系统只手动重试）；
- 集群化/分布式配置一致性与 Raft/Paxos；
- 多协议适配（gRPC、SOAP、AMQP、Kafka 等）；
- 复杂服务编排、Saga、事务补偿；
- 报文加解密（业务载荷加密由上下游自行处理）；
- 多租户隔离（当前按系统/服务维度做归属与限流，无独立租户隔离域）；
- 图形化流程编排、（业务）API 网关插件市场；
- 官方容器镜像与云市场交付件。

### 14.2 风险与缓解

| 风险 | 缓解 |
|---|---|
| 双库一致性 | 审计异步队列 + 坏行回退；幂等走 MySQL 原子占位；MySQL 异常 fail-open 并观测 |
| 大报文撑爆审计库 | 请求/响应上限 1MB；`src_path` 截断 512；`target_url` 校验 2048；批量失败逐条隔离 |
| 手动重试造成重复副作用 | 需要 `logs:retry` 权限 + 人工确认；`retry_of_request_id`/`attempt_no` 留痕；最多 5 次；含敏感占位记录拒绝重放；受限流熔断约束 |
| 内网探测/SSRF | 共享 `netguard` 策略 + 拨号期逐 IP 校验 + 禁重定向/禁环境代理 + localhost/元数据地址不可放行 |
| 凭据泄露 | AES-GCM 加密 + 密钥环 AAD + 管理接口不回显 + 凭据头默认不透传 + 启动期弱密钥检查 |
| 管理面暴露 | 默认回环 + RBAC + 登录限流 + 会话哈希 + 安全响应头 + 可选 TLS + 错误文案收敛 |
| 幂等被绕过 | `(system_code, request_id)` 原子占位 + 失败释放 + 残留回收；无审计降级模式需显式开启 |
| 审计库故障 | 转发不依赖审计同步完成；队列满丢弃计数；ready 标注 `degraded`；可配置窗口阈值脱离流量 |
| SQLite 单点 | WAL + 单连接 + 迁移前备份回滚；限制为单机部署，多副本需求需在后续迭代解决 |
| 升级不兼容 | 升级说明逐项列出不兼容变更（签名规范、凭据头透传、重试语义、会话失效、列宽迁移等） |

---

## 15. 附录

### 15.1 相关文档

| 文档 | 说明 |
|---|---|
| [README.md](../../README.md) / [README_EN.md](../../README_EN.md) | 快速上手、环境变量、升级说明 |
| [docs/overview/project-overview-v1.0.md](../overview/project-overview-v1.0.md) | 项目介绍与技术白皮书（结构、原理、实现、部署、服务管理、运维） |
| [requirements-v3.0.md](requirements-v3.0.md) | 上一版需求文档（历史归档） |
| [requirements-v2.0.md](requirements-v2.0.md) | 历史需求文档（v2.0，保留归档） |
| [audit-pool-warmup-v1.0.md](../operations/audit-pool-warmup-v1.0.md) | 审计连接池预热与陈旧连接自愈方案（v3.1 FR-GOV-04~06 设计依据） |
| [audit-retention-v1.0.md](../operations/audit-retention-v1.0.md) | 审计保留期与 JSONL 归档运维手册（FR-GOV-01~03 运维参考） |
| [audit-fixes-v1.0.md](../tests/audit-fixes-v1.0.md) | 审计 v1.0 修复对照报告（H1–H4 / M1–M17 / L1–L17、S1–S3） |
| [code-audit-v1.0.md](../tests/code-audit-v1.0.md) | 全项目代码审计报告 |
| [e2e-p1-full-regression-v1.0.md](../tests/e2e-p1-full-regression-v1.0.md) | P1 真库全流程回归报告 |
| [e2e-review-batches123-regression-v1.0.md](../tests/e2e-review-batches123-regression-v1.0.md) | 评审修复第一至三批真库回归报告 |
| [v2-self-check-v2.1.md](../tests/v2-self-check-v2.1.md) | 自检、500 并发压测基线与已知缺口 |

### 15.2 版本记录

| 版本 | 日期 | 变更 |
|---|---|---|
| v3.1 | 2026-12-31 | 验收收尾修订：新增 6.7 审计数据治理与读路径自愈（FR-GOV-01~08：三类保留期、RunOnce 裸跑一致性、InnoDB 迁移、连接池预热、新鲜度淘汰、陈旧连接自愈、可诊断性、四页 E2E）；差距清单移除 GAP-05/GAP-11（已解决）并保留编号空缺；更新后续迭代建议与文档索引 |
| v3.0 | 2026-12-28 | 重写需求文档：按能力域重新组织（移除开发分工表述），纳入 L1 P0/P1、评审修复与审计 v1.0 修复后的现状，补充数据模型、接口规范、验收要求与差距清单 |
| v2.0 | 2026-12-25 | 引入三进程拆分、手动重试、权限化账号、下游鉴权与转换规则 |
| v1.0 | 2025-12 | 异步转发队列方案（历史基线） |

---

English README: [README_EN.md](../../README_EN.md)
