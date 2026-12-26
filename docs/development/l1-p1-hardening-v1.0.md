# OpenESB L1 P1 加固方案（可观测性契约 + 安全加固 · 设计稿）

> 状态：**设计稿，尚未实施**。本文只规划改动，不代表代码已变更。
> 文档版本：v1.0 · 基线：`master` `ea39467`（L1 P0 合流后）
> 母文档：`docs/development/l1-roadmap-v1.0.md` 第 2.2 节 G3/G4、第 3 节、第 8 节
> 前置成果：`docs/tests/e2e-p0-full-flow-v1.0.md`

## 1. 目标与边界

**L1 P1 目标**：清零 G3（可观测性契约）与 G4（管理面安全短板），让 OpenESB 能直接接入企业监控与告警体系，并让审计系统自身不成为安全薄弱环节。

**本弹范围**：
- 可观测性：`/healthz/live` 与 `/healthz/ready` 分离、官方 OpenTelemetry SDK + OTLP HTTP trace、`X-ESB-Request-Id` 与 `trace_id` 贯通日志
- 安全：登录限流、会话令牌哈希存储、`ESB_CREDENTIAL_KEY` 密钥轮换、启动期明文/弱密钥检测

**不做范围**（留给 P2 / L2）：Docker/systemd/K8s、配置版本化与回滚、告警与 SLO 模板、多协议与 EIP 编排、MySQL 唯一索引前置占位写（彻底跨实例强幂等）。

**零破坏性原则**：
1. `/healthz` 原语义与响应结构保持不变，`scripts/deploy.ps1` 现有健康检查与 admin 503 降级容忍继续有效
2. OTel 默认关闭；未配置 `ESB_OTEL_ENDPOINT` 时行为与今日完全一致
3. `pkg/esb.AuditRepo` / `ConfigRepo` 契约与 MySQL 表结构不变；`sys_account_session` 表结构不变，仅改变 token 列的存储形态
4. 启动期安全策略默认为 `warn`，不阻断既有部署

## 2. 现状基线（代码事实核准）

| 模块 | 现状 | 位置 |
|---|---|---|
| proxy 健康检查 | 单一 `/healthz`，仅检查 SQLite Ping，附 `audit_async` 统计；不检查 MySQL | `cmd/esb-proxy/main.go:135-162` |
| admin 健康检查 | 单一 `/healthz`，SQLite 必需；MySQL 不可达时返回 `503`（`deploy.ps1` 已容忍为降级存活） | `internal/admin/handler.go:143-165` |
| web 健康检查 | 无 `/healthz`，`deploy.ps1` 以首页探测存活 | `cmd/esb-web/main.go`、`scripts/deploy.ps1:48` |
| 日志 | JSON `slog`，`syncproxy` 已带 `request_id`、`system_code`、`service_id`；无 `trace_id` | `internal/syncproxy/handler.go:304` |
| 指标 | `/metrics` 统一 expvar → Prometheus 文本，5 类指标；无 trace 关联 | `internal/syncproxy/metrics.go` |
| 登录 | `POST /api/auth/login`，密码 PBKDF2 校验，**无限流**；成功签发 32 字节随机令牌 | `internal/admin/accounts_api.go:66-112`、`internal/admin/auth.go:132` |
| 会话存储 | `sys_account_session.token` 存**明文令牌**；`CreateSession/GetSession/DeleteSession` 直接按 token 查询 | `internal/configstore/account.go:141-187` |
| 凭据加密 | 单密钥 `ESB_CREDENTIAL_KEY`（Base64 32 字节），AES-GCM，输出 `base64(nonce\|\|ciphertext)`；无 key ID，轮换需停服 | `pkg/secretbox/secretbox.go` |
| 依赖 | `go 1.22`，直接依赖仅 3 个（sqlmock、mysql、modernc sqlite） | `go.mod` |

## 3. G3 · 可观测性契约

### 3.1 live / ready 分离

三个进程各自新增 `/healthz/live` 与 `/healthz/ready`，保留 `/healthz` 作为向后兼容别名。

| 端点 | 语义 | 依赖检查 |
|---|---|---|
| `/healthz/live` | 进程存活，供 kubelet / 进程守护判断是否需要重启 | 无 IO，恒定 200（`{"status":"alive","role":"..."}`） |
| `/healthz/ready` | 可承接流量，供负载均衡 / Service 摘挂 | 见下表 |

| 进程 | ready 判定 | 理由 |
|---|---|---|
| `esb-proxy` | SQLite Ping 必须成功；审计队列 `dropped`/`failed` 超过阈值时判未就绪（阈值默认 0 = 不启用该判据） | **MySQL 不可达仍判 ready**，守住「MySQL 挂了照样转发」的核心承诺；响应体保留 `audit_async` 降级明细 |
| `esb-admin` | SQLite Ping 必须成功；MySQL 不可达时仍返回 200 并附 `"degraded": true`（或保留 503 与 `/healthz` 一致，二选一在实施时锁定，推荐 200 + degraded 以符合 Kubernetes ready 语义） | 管理面配置读写不依赖 MySQL，仅审计查询降级 |
| `esb-web` | `web/dist/index.html` 存在；不把 admin 可达性计入 ready | 静态站与反代解耦，admin 故障不应摘掉前端入口 |

**响应体约定**：ready 返回 `{"status":"ready","role":"...","sqlite":true,"mysql":true,"degraded":false}`；未就绪返回 `503` 且 `"status":"not_ready"`。`deploy.ps1` 本弹不改，仍用 `/healthz`；后续可单独切到 `/healthz/live`。

### 3.2 OpenTelemetry Trace（官方 SDK）

**依赖引入**（选取与 Go 1.22 兼容的稳定版，通过 `go get` 拉取并锁定 `go.mod` / `go.sum`）：
- `go.opentelemetry.io/otel`
- `go.opentelemetry.io/otel/sdk`
- `go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp`
- `go.opentelemetry.io/otel/propagation`（或由 `otel` 根包统一提供）

**环境变量（默认关闭）**：
| 变量 | 默认 | 说明 |
|---|---|---|
| `ESB_OTEL_ENABLED` | `false` | 为 `true` 时初始化 TracerProvider 并导出 span |
| `ESB_OTEL_ENDPOINT` | `http://127.0.0.1:4318` | OTLP HTTP Collector 地址 |
| `ESB_OTEL_SERVICE_NAME` | `esb-proxy` / `esb-admin` / `esb-web` | 各进程默认值，可覆盖 |
| `ESB_OTEL_SAMPLE_RATE` | `1.0` | 采样率 `0.0–1.0`，配合 `TraceIDRatioBased` |

**链路注入点**：
1. `esb-proxy` 入口：用 `otel.GetTextMapPropagator().Extract` 从入站头提取 `traceparent`/`tracestate`，新建 span `Esb/Service/{system_code}`；若上游无 trace 上下文则生成新 trace
2. span 属性：`esb.request_id`、`esb.system_code`、`esb.service_id`、`esb.outcome`（`OK` / `REJECTED` / `UPSTREAM_ERROR` / `TRANSFORM_ERROR`）、`http.status_code`
3. 转发到 B：在出站头过滤**之后**注入 `traceparent`/`tracestate`，确保不被 `allowedOutboundHeader` 误删；现有 `X-ESB-*` 清理逻辑保持不变
4. 生命周期：`main()` 退出前调用 `tp.Shutdown(ctx)`（带超时），避免优雅停机时丢失尾部 span；导出失败只安静计数，绝不阻断转发主链路
5. `esb-admin` / `esb-web`：为 `/api` 请求建 server span 并透传至下游；`esb-web` 反代时保留入站 `traceparent`

### 3.3 correlation ID 贯通

- `internal/syncproxy/handler.go` 的 `logFields` 增 `trace_id`：启用 OTel 时取 `trace.SpanFromContext(...).SpanContext().TraceID().String()`，未启用时为空串（避免破坏现有日志字段断言）
- `X-ESB-Request-Id` 继续作为业务侧 correlation ID 原样回传；`trace_id` 作为基础设施侧关联键
- Prometheus 指标标签维持 `system / service / status / code` 不变，避免高基数膨胀；通过日志中的 `trace_id + request_id` 做指标与链路的关联

## 4. G4 · 安全加固

### 4.1 登录限流

**新增** `internal/admin/login_limiter.go`：
- 维度：`(client_ip, username)` 组合键；窗口 60 秒、失败阈值 5 次（可配 `ESB_LOGIN_MAX_FAILURES` / `ESB_LOGIN_WINDOW_SEC`）
- 计数策略：仅统计失败尝试；登录成功立即清零该键；超过阈值返回 `429 / TOO_MANY_ATTEMPTS` 并附 `Retry-After`
- 容量保护：内存 LRU 上限 `4096`，后台惰性清理过期条目，避免被随机用户名打爆内存
- 真实 IP 认定：`ESB_TRUSTED_PROXIES`（逗号分隔 CIDR 列表，默认空）。仅当直接对端 IP 命中可信代理时，从 `X-Forwarded-For` 最右侧向左取第一个非可信地址；否则一律使用 `r.RemoteAddr` 的 host，杜绝伪造绕过
- 接入位置：`handleLogin` 进入后、解析 JSON 之前，与 `requirePermission` 无关（登录接口本就免认证）

### 4.2 会话令牌哈希存储

**改造** `internal/configstore/account.go` 与 `internal/admin/auth.go`：
- `newSessionToken()` 维持 32 字节 `crypto/rand` + `base64.RawURLEncoding`（256 bit 熵）
- 落库前统一 `sha256.Sum256([]byte(token))` 编码为十六进制字符串；`CreateSession` / `GetSession` / `DeleteSession` 全部以哈希为键
- `esb.Session.Token` 在 `CreateSession` 入参与 `handleLogin` 响应中仍是明文令牌；`GetSession` 返回的 `session.Token` 为哈希值（调用方仅用其做 `DeleteSession`，语义一致）
- **迁移策略**：不做双读兼容，旧明文会话在升级后一次性失效，用户重新登录即可；配置库表结构不变
- **单测覆盖**：哈希落库、明文不出现在 DB、按明文令牌查询与登出、过期会话清理

### 4.3 凭据主密钥轮换（Keyring）

**扩展** `pkg/secretbox`：
- 新增 `ESB_CREDENTIAL_KEYS`：逗号分隔的 `kid:base64key` 列表，**首个为主密钥**（用于加密），其余仅用于解密；保留 `ESB_CREDENTIAL_KEY` 作为旧版单密钥兼容入口
- 密文格式：`v2:<kid>:<base64(nonce||ciphertext)>`；无 `v2:` 前缀的存量密文视为 v1，用 `ESB_CREDENTIAL_KEY` 解密
- `Box` 保持现有 `Seal/Open` 签名不变（内部委托给 Keyring），避免改动调用方；新增 `Keyring` 类型与 `SealWithKeyID` / `OpenWithKeyID`
- 解密路径：按 `v2:<kid>:` 中的 kid 精确取密钥；找不到 kid 或有前缀但格式非法时明确报错，不静默回退
- **零停机轮换三步**：
  1. 将新密钥置于 `ESB_CREDENTIAL_KEYS` 首位，旧密钥保留在列表中，重启三个进程
  2. 执行一次重加密（一次性工具或管理端维护命令）扫描 `esb_service.auth_credential`，把 v1 / 旧 kid 密文重封为当前主 kid（操作前备份 `esb_config.db`）
  3. 确认无旧 kid 密文后从 `ESB_CREDENTIAL_KEYS` 移除旧密钥，重启完成轮换

### 4.4 启动期明文/弱密钥检测

**新增** `internal/admin/security_policy.go`（参照 Apache Camel `security-policy` 的 warn/fail 分级）：
- `ESB_SECURITY_POLICY`：`warn`（默认）| `fail` | `off`
- 检查项：
  1. `ESB_ADMIN_PASSWORD` 长度 < 12 或命中常见弱口令
  2. `ESB_INTERNAL_TOKEN` / `ESB_ADMIN_TOKEN` 长度 < 16 或为示例值（`change-me`、`local-verify-token` 等）
  3. `ESB_CREDENTIAL_KEY` / `ESB_CREDENTIAL_KEYS` 为示例值、全零或低熵重复字节
  4. 开放模式（`ESB_ADMIN_TOKEN` 为空且无账号仓库）
  5. `ESB_STRICT_SSRF=false`（放宽 SSRF 防护）
- `warn` 逐条输出 JSON WARN 日志；`fail` 在监听端口**之前**拒绝启动并返回非零退出码；`off` 完全跳过
- `esb-proxy` 仅检查与自身相关的 token / SSRF / 密钥项；`esb-admin` 执行全量检查

## 5. 环境变量总表（本弹新增）

| 变量 | 默认 | 用途 |
|---|---|---|
| `ESB_OTEL_ENABLED` | `false` | 启用 OTel trace |
| `ESB_OTEL_ENDPOINT` | `http://127.0.0.1:4318` | OTLP HTTP Collector 地址 |
| `ESB_OTEL_SERVICE_NAME` | 进程名 | 服务名覆盖 |
| `ESB_OTEL_SAMPLE_RATE` | `1.0` | 采样率 |
| `ESB_READY_MAX_AUDIT_FAILURES` | `0` | proxy ready 的审计失败阈值，0 表示不启用该判据 |
| `ESB_LOGIN_MAX_FAILURES` | `5` | 登录失败限流阈值 |
| `ESB_LOGIN_WINDOW_SEC` | `60` | 登录限流窗口 |
| `ESB_TRUSTED_PROXIES` | 空 | 可信反向代理 CIDR 列表 |
| `ESB_CREDENTIAL_KEYS` | 空 | 密钥环 `kid:base64key,...` |
| `ESB_SECURITY_POLICY` | `warn` | 启动期安全检测分级 `warn\|fail\|off` |

## 6. 拟改动文件清单与双人分工

### A 线 · 可观测性
| 文件 | 动作 |
|---|---|
| `internal/syncproxy/trace.go` + `_test.go` | 新增：OTel 初始化、span 注入/提取、优雅关闭 |
| `internal/syncproxy/health.go` + `_test.go` | 新增：live/ready 处理器 |
| `internal/syncproxy/handler.go` / `config.go` / `metrics.go` | 修改：span 生命周期、出站头注入、`trace_id` 日志字段、ready 阈值配置 |
| `cmd/esb-proxy/main.go` | 修改：health 路由、OTel 初始化与 shutdown |
| `cmd/esb-admin/main.go`（**仅 tracer 初始化区**） | 修改：OTel 初始化与 shutdown |
| `cmd/esb-web/main.go` + `main_test.go` | 修改：live/ready 路由、反代 trace 透传 |
| `go.mod` / `go.sum` | 修改：新增 OTel 依赖 |

### B 线 · 安全
| 文件 | 动作 |
|---|---|
| `internal/admin/login_limiter.go` + `_test.go` | 新增：登录限流与可信代理 IP 解析 |
| `internal/admin/security_policy.go` + `_test.go` | 新增：启动期弱密钥检测 warn/fail |
| `internal/admin/accounts_api.go` | 修改：登录入口接入限流 |
| `internal/admin/handler.go` | 修改：live/ready 路由 |
| `internal/configstore/account.go` + `account_test.go` | 修改：会话令牌 SHA-256 哈希存储 |
| `pkg/secretbox/keyring.go` + `_test.go` | 新增：密钥环与 v2 密文格式 |
| `pkg/secretbox/secretbox.go` | 修改：委托 Keyring，兼容 v1 |
| `cmd/esb-admin/main.go`（**仅启动策略校验区**） | 修改：调用 `security_policy` 检查 |

**冲突面**：仅 `cmd/esb-admin/main.go` 一个文件两处不重叠区域（A 管 tracer 初始化，B 管启动策略校验）；若采用双 worktree 并行，集成窗口按区域合并即可，其余文件集合完全无交集。

**不改**：`pkg/esb` 契约、MySQL 表结构、Vue 前端、`scripts/deploy.ps1`、双语 README（集成阶段统一补新增环境变量与端点说明）。

## 7. 验证与验收标准

1. **单元与静态检查**：`gofmt -l .` 为空、`go test -count=1 ./...`、`go test -race ./...`、`go vet ./...`、`go build ./...` 全绿
2. **新增单测**：
   - live/ready 各进程状态矩阵（SQLite 正常/失败、MySQL 降级、审计队列丢弃）
   - OTel 上下文提取与注入、`traceparent` 透传到 B、未启用时零开销旁路
   - 日志 `trace_id` 字段存在且与 span 一致
   - 登录失败阈值、成功清零、可信代理 IP 解析、伪造 `X-Forwarded-For` 被拒
   - 会话令牌哈希落库、明文不入 DB、登出与过期清理
   - 密钥环 v1/v2 兼容、kid 不存在报错、轮换后新旧密钥解密行为
   - 启动策略 warn / fail / off 分级
3. **真库全流程回归**（`TestOpenESB`）：按 `docs/tests/e2e-p0-full-flow-v1.0.md` 重跑 13 个用例，确认 P0 能力无回退
4. **OTel 集成验证**：启一个本地 OTLP HTTP mock collector，确认收到 `Esb/Service/A` span 且 `trace_id` 与日志/响应头一致
5. **降级验证**：MySQL 不可达时 `/healthz/ready` 仍为 200 且转发成功；OTel endpoint 不可达时转发不受影响
6. **验收门槛**：G3/G4 清零；无新增 panic、goroutine 泄漏或指标分家；双语文档同步；测试数据清零

## 8. 风险与还原

| 风险 | 缓解 |
|---|---|
| OTel 依赖增大二进制体积、引入供应链风险 | 仅官方 `go.opentelemetry.io/otel` 模块，`go.sum` 锁定；默认关闭，导出失败静默计数 |
| 会话令牌哈希导致现有登录态失效 | 属于一次性升级成本，重启后重新登录即可；不兼容明文存储是安全收益 |
| 密钥轮换误删旧密钥导致凭据无法解密 | 严格三步流程；重加密前备份 `esb_config.db`；`Open` 对未知 kid 显式报错而非静默回退 |
| 启动 `fail` 模式误拦现有部署 | 默认 `warn`，只有显式设 `fail` 才拒绝启动；检查项与阈值可在实施时细化 |
| 与 P0 合流代码冲突 | 零文件重叠为主，仅 `cmd/esb-admin/main.go` 分区约定 |

**还原方式**：在独立本地分支（如 `feat/l1-p1-hardening`）实施；删除该分支即完整复原，`master` 不受影响。远程推送、建 PR 与合并均需另行授权。

## 9. 与 P2 的衔接

P1 完成后，G3/G4 清零，P2 可无障碍推进：Docker Compose / systemd / `deploy.sh`、SQLite 配置变更审计与版本回滚、基于现有 Prometheus 指标的告警与 SLO 模板、500 并发压测复测与「额外开销 ≤5ms」正式基线。

---

文档版本：v1.0（设计稿） · 基线：`ea39467` · 待皇上确认后开工。
