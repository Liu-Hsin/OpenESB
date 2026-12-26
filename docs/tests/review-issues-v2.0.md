# OpenESB 待修问题清单 v2.0

> 本文档只界定需要修复/更改的问题，**不含修复方案**。与 v1.0 对照可看出哪些已闭环、哪些仍挂着、哪些是本轮新引入的。

| 项目 | 内容 |
|---|---|
| 评审对象 | `Liu-Hsin/OpenESB` master `452dc6f`（合并 PR #21 `docs/l1-p1-integration`） |
| 上一版基线 | `ea39467`（合并 PR #20），本清单 v1.0 对应于此 |
| 本轮增量 | 17 个提交、37 个文件、+3901 / −337 行 |
| 评审日期 | 2026-12-27 |
| 评审方式 | 全量源码审阅 + 实机 `go vet ./...`、`go test ./...`、`go test -cover ./...` + 逐项核对 v1.0 清单 |
| 基线状态 | `go vet` 零告警；18 个包测试全绿（`pkg/secretbox` 由 0% 提升到 90.6%）；Go 代码 18,579 行（含测试 7,068 行） |
| 问题总数 | **仍待修 18 条 + 新引入 11 条 = 29 条**；本轮关闭 4 条、部分关闭 4 条 |

---

## 1. 本轮变化摘要

### 1.1 新增能力（对应 P1 加固批次）

| 能力 | 落点 | 状态 |
|---|---|---|
| live / ready 健康端点分离（三进程） | `internal/syncproxy/health.go` 等 | 已实现，有单测 |
| 会话令牌 SHA-256 哈希落库 | `internal/configstore/account.go` | 已实现 |
| 登录失败限流 + 可信代理 IP 解析 | `internal/admin/login_limiter.go` | 已实现，有单测 |
| 凭据密钥环（kid 化 v2 密文 + v1 兼容） | `pkg/secretbox/keyring.go` | 已实现，覆盖率 90.6% |
| 启动期弱口令 / 示例令牌 / 低熵主密钥检测 | `internal/admin/security_policy.go` | 已实现（默认 warn） |
| OTel Trace 贯通（W3C traceparent 提取与注入、OTLP HTTP 导出） | `internal/syncproxy/trace.go` | 已实现，有单测 |
| 三进程真库全流程回归 | `docs/tests/e2e-p1-full-regression-v1.0.md` | 5 阶段全部 PASS |

### 1.2 v1.0 清单的关闭情况

| 编号 | v1.0 问题 | 现状 |
|---|---|---|
| D-01 | 凭据密文无版本前缀、无法轮换 | **已关闭**：`v2:kid` 前缀 + keyring，v1 密文兼容解密 |
| B-06 | 真库批量写入、跨进程重试未端到端验证 | **已关闭**：回归报告阶段 1–5 全部 PASS，含跨实例幂等、密钥环解密、熔断恢复 |
| C-04 | 健康检查不聚合 | **部分关闭**：live/ready 已分离并带 degraded 标注；仍无 Docker/compose、无告警与 SLO、admin ready 不含 proxy 可达性 |
| C-03 | 会话与前端安全 | **部分关闭**：服务端已哈希存储；前端 token 仍存 `localStorage`，`esb-web` 仍无任何安全响应头 |
| B-01 | 登录可爆破、可枚举 | **部分关闭**：已加限流；计时侧信道未修（详见 B-01） |
| B-05 | 开放模式兜底分支 | **部分关闭**：已被启动期检测识别为 `open_mode` 发现项，但分支本身仍在，默认 `warn` 不阻断 |
| B-03 | `request_id` 唯一性与并发窗口 | **未动**，设计文档明确列入「不做范围」，留给 P2 |
| A-01 / A-02 / A-03 / B-02 / B-04 / C-01 / C-02 / C-05 / C-06 / D-02 / D-03 | 见 v1.0 | **未动** |

---

## 2. A 级 · 阻断（3 条，全部仍待修）

### A-01 同步入口仍然没有入站身份认证

- **问题**：数据面的身份仍完全由调用方自填的三个头决定；P1 批次的 G4 安全加固只覆盖了管理面（登录限流、会话哈希、密钥环、启动检测），未触及 `/Esb/Service/{code}`。
- **位置**：`internal/syncproxy/handler.go`、`validate.go`（全包无签名/证书/来源校验）。
- **影响**：能连通 8080 的任意调用方可冒充任意系统，调用其全部启用服务并生成看似正常的审计。
- **补充**：本轮新增的 OTel 支持会**信任**入站 `traceparent`，进一步说明数据面对入站内容目前是全盘接受的。

### A-02 仍然全链路明文 HTTP

- **问题**：三个进程仍只调用 `ListenAndServe`，无 TLS 支持；`ESB_ADMIN_ADDR` 默认值仍为 `:8081`（全部网卡）。
- **位置**：`cmd/esb-proxy/main.go`、`cmd/esb-admin/main.go`、`cmd/esb-web/main.go`（全仓库无 `ListenAndServeTLS` / `TLSConfig`）。
- **影响**：管理密码、会话 token、下游 Bearer/Basic 凭据仍在链路上明文传输；管理面暴露面未收敛。

### A-03 不配 MySQL 仍然静默丢审计，且 ready 认为一切正常

- **问题**：`ESB_MYSQL_DSN` 为空时 `auditRepo` 仍是 `noopAuditRepo{}`；`ProxyReadyCheck` 在 `stats == nil` 分支输出 `"audit_async": "disabled"` 且 `"degraded": false`，即**审计全关却报告完全健康**。
- **位置**：`cmd/esb-proxy/main.go`（noop 实现与赋值）、`internal/syncproxy/health.go`（`ProxyReadyCheck` 的 else 分支）。
- **影响**：README 称 MySQL 为「可选审计库」，实际是「不配就没有审计且无任何告警信号」；同时 `request_id` 幂等保护随之失效。

---

## 3. B 级 · 高优

### B-01 登录限流已加，但计时侧信道未修

- **问题**：限流已生效（v1.0 这一半已闭环），但 `account == nil` 时因 `||` 短路仍不会执行 `password.Verify`，12 万轮 PBKDF2 的耗时差依旧存在，账号枚举仍然可行。
- **位置**：`internal/admin/accounts_api.go`（登录分支）、`pkg/password/password.go`。
- **影响**：攻击者可先枚举有效用户名，再针对性地做口令猜测；限流只减缓速度，无法阻止定向爆破。

### B-02 审计仍是报文明文，脱敏范围未变

- **问题**：`auditHeaders` 仍只对 `Authorization`、`Cookie`、`X-Api-Key` 三个头做掩码；报文 body 无字段级脱敏；日志查询接口仍未按角色裁剪字段（`viewer` 可看全部报文）。
- **位置**：`internal/syncproxy/audit.go`、`internal/syncproxy/config.go`、`internal/admin/logs_api.go`。
- **影响**：敏感字段长期明文入库；数据库或查询账号泄露即等于业务报文泄露。

### B-03 `request_id` 去重仍是 check-then-insert，索引仍非唯一

- **问题**：仍是「先查询是否成功、转发后再插入」，`esb_call_log.request_id` 仍是普通 `INDEX`；设计文档把「MySQL 唯一索引前置占位写」明确列为 P2 不做项。
- **位置**：`internal/syncproxy/handler.go`（去重调用）、`internal/auditstore/mysql.go:100`。
- **影响**：并发同 ID 可能双双通过，下游被重复调用；`request_id` 仍全局唯一而非按系统隔离，可被跨系统占用。

### B-04 响应体截断仍以原状态码返回

- **问题**：`readLimited` 判定 `truncated` 后，仍以 `response.StatusCode` 返回截断后的 body，只在审计 `error_msg` 里记录。
- **位置**：`internal/syncproxy/handler.go`（成功路径的 truncation 处理分支，未改动）。
- **影响**：调用方拿到 HTTP 200 与不完整报文，产生静默脏数据。

### B-05 开放模式分支仍在，仅从「未察觉」变为「被检测」

- **问题**：`authenticate()` 中「无 `ESB_ADMIN_TOKEN` 且无账号库 → 返回全权限 principal」的分支未删除；`security_policy.go` 只是把它作为一个 finding 报出，且默认策略为 `warn`，不阻断启动。
- **位置**：`internal/admin/auth.go:97-102`、`internal/admin/security_policy.go`（`open_mode` 检查）。
- **影响**：默认配置下仍可能起一个全开放的管理面，只是日志里多一条 WARN。

### N-01 ready 的审计失败判据用累计计数，开启后会永久不就绪

- **问题**：`ProxyReadyCheck` 用 `(dropped + failed) > maxAuditFailures` 判定不就绪，而 `dropped`/`failed` 是 `atomic.Int64` **累计值**（只增不减）。一旦在任一时刻超过阈值，进程将永久报告 `not_ready`，只有重启才能恢复。
- **位置**：`internal/syncproxy/health.go`（`ProxyReadyCheck`）、`internal/auditstore/async.go:195`（`Stats` 返回累计器）。
- **影响**：该开关默认关闭（阈值 0），一旦运维按 README 打开 `ESB_READY_MAX_AUDIT_FAILURES`，等于埋了一个「运行越久必然不就绪」的定时炸弹，可能导致编排器反复重启或无流量可接入。
- **证据**：回归报告阶段 4 只验证了「MySQL 不可达时仍 ready」，未覆盖「阈值被触发后能否恢复就绪」。

### N-02 OTLP 导出失败完全不可见

- **问题**：`countingExporter.ExportSpans` 吞掉所有错误只累加 `exportFailures`，而 `ExportFailureCount()` 全仓库无调用点——该计数既没进 `/metrics`，也没进 live/ready 响应。
- **位置**：`internal/syncproxy/trace.go:83-95`、`:28-30`。
- **影响**：collector 宕机或端点配错时，trace 静默丢失，外部无任何可观测信号，链路排查会误以为「没有 span 就是没请求」。

---

## 4. C 级 · 改进

### C-01 入站 query 仍直接拼接进下游 URL

- **问题**：`mergeQuery` 仍是字符串拼接，未定义同名参数取舍规则，也无过滤策略。
- **位置**：`internal/syncproxy/forward.go`。
- **影响**：可覆盖下游 URL 自带的固定参数（如 `token`、`page`、`version`）。

### C-02 配置与会话仍在单机 SQLite

- **问题**：系统/服务/账号/会话仍全在本机 SQLite；三进程必须同机，会话不跨实例共享。
- **位置**：`internal/configstore/sqlite.go`、`account.go`。
- **影响**：proxy 无法横向扩展；多副本时「改角色即踢会话」仅本机生效。设计文档将「配置版本化与回滚」列入不做范围，说明该方向短期不推进。

### C-03 前端仍把会话存 localStorage，`esb-web` 仍无安全响应头

- **问题**：服务端已改为哈希存储，但浏览器侧仍是 `localStorage.setItem('openesb.session', token)`；`esb-web` 仍未注入 CSP / X-Frame-Options / X-Content-Type-Options / Referrer-Policy。
- **位置**：`web/src/api/client.ts:30,46`；`cmd/esb-web/`（grep 无任何安全头）。
- **影响**：任一 XSS 即可直接取走会话；无 CSP 缺少纵深防御；无 frame 限制存在点击劫持面。**注意**：哈希存储只解决了「库被读」的风险，未解决「浏览器端被读」的风险，两者不能相互替代。

### C-04 运维交付物仍缺，且健康语义存在两套并存

- **问题**：仍无 Dockerfile / docker-compose；无告警规则与 SLO 模板（设计文档明确推给 P2）；`AdminReadyCheck` 不探测 proxy 可达性，外部仍无单一端点是「整套可用」的判据；同时 `deploy.ps1` 的三进程健康检查仍用 legacy `/healthz`，与新增的 `/healthz/live`、`/healthz/ready` 并存，proxy 内两套健康实现同时维护。
- **位置**：仓库根、`scripts/deploy.ps1:48-49`、`internal/syncproxy/health.go` 与 `cmd/esb-proxy/main.go` 的 legacy `/healthz`。
- **影响**：容器化需自行补齐；健康判据两套并行，后续容易出现语义漂移（例如 ready 判据改了、legacy 没改）。

### C-05 `go.mod` module 路径仍与仓库不一致

- **问题**：仍为 `module github.com/openesb/forwardmq`，与新引入的 `go.opentelemetry.io/*` 依赖并列，路径与仓库 `github.com/Liu-Hsin/OpenESB` 不符。
- **位置**：`go.mod:1`。
- **影响**：无法按仓库路径 `go get`；模块名与项目对外身份继续脱节。

### C-06 `cmd/esb-admin` 仍零测试，CI 仍无覆盖率门槛

- **问题**：`go test -cover` 输出 `cmd/esb-admin coverage: 0.0%`；该包这轮新增了 `ApplySecurityPolicy`、`loginLimiterFromEnv`、`InitTracer` 等启动期调用的装配逻辑，但目录下仍只有 `main.go`。
- **位置**：`cmd/esb-admin/`、`.github/workflows/ci.yml`。
- **影响**：启动期装配（安全策略级别、限流参数、密钥环、trace 初始化顺序）无回归保护；覆盖率整体虽升到约 73%，但无门槛约束仍会回落。

### N-03 `TraceMiddleware` 一律把 span 标成成功

- **问题**：`SetSpanResult(span, "OK", rec.status)` 恒传 `"OK"`，仅把状态码作为属性写入。401/403/500 的请求在追踪系统里都是 `Ok` 状态。
- **位置**：`internal/syncproxy/trace.go`（`TraceMiddleware`）。
- **影响**：追踪面板的错误率恒为 0，与日志、`/metrics` 的统计口径不一致，排障时会产生误导。

### N-04 `statusRecorder` 未实现 `Unwrap`/`Flush`/`Hijack`

- **问题**：`TraceMiddleware` 用 `statusRecorder` 包装 `ResponseWriter`，它只重写了 `WriteHeader`，未提供 `Unwrap()`、`Flush()`、`Hijack()`。`esb-web` 正是用它包裹了 `httputil.ReverseProxy`。
- **位置**：`internal/syncproxy/trace.go`（`statusRecorder`）、`cmd/esb-web/main.go`（`TraceMiddleware` 包裹全站 handler）。
- **影响**：Go 1.22 的 `ReverseProxy` 通过 `http.NewResponseController` 取底层能力，包装层不透传即拿不到；流式/大响应的及时 flush 会退化，未来若要经反代承载 SSE 或 WebSocket 升级会直接失效。当前 admin API 均为小 JSON，问题尚未显性化。

### N-05 采样决定可被上游强制放大

- **问题**：采样器为 `ParentBased(AlwaysSample)`（`ESB_OTEL_SAMPLE_RATE` 默认 1.0），入站 `traceparent` 被无条件信任。外部调用方只要传 `sampled=1`，即可让每个请求都产生全量 span 并触发 OTLP 导出。
- **位置**：`internal/syncproxy/trace.go`（`InitTracer` 与 `ExtractTraceContext`）。
- **影响**：在数据面尚无入站认证的前提下（A-01），构成一个可被外部驱动的成本/带宽放大面。

### N-06 baggage 绕过头部透传白名单，且无长度约束

- **问题**：propagator 组合了 `propagation.Baggage{}`，而 `InjectTraceHeaders` 在出站头部过滤之后执行（代码注释明确这是有意为之），意味着 `baggage` 与 `traceparent` 一样不受服务级 `pass_through_headers` 白名单约束；同时未对 baggage 大小或键集合做限制。
- **位置**：`internal/syncproxy/trace.go`（`InitTracer`、`InjectTraceHeaders`）。
- **影响**：上游可向下游注入任意 baggage 键值，绕过「只能收窄、不能扩大」的透传模型；超长 baggage 会放大出站请求头。

### N-07 登录限流维度不足，可被换用户名绕过

- **问题**：限流键为 `(clientIP, username)` 组合，`recordFailure` 只对该组合累加。因此：同一 IP 不断更换 username 永不触发限流（撞库与账号枚举均不受限）；同一 username 从多个 IP 发起也不受限；单 IP 无总量上限；窗口固定 60s 且无锁定后递增退避，长期速率稳定在 5 次/分钟；`prune()` 每次调用都遍历整条 LRU 链表（上限 4096）并持锁。
- **位置**：`internal/admin/login_limiter.go`（`blocked` / `recordFailure` / `prune`）。
- **影响**：限流能挡住「单 IP 死磕一个账号」，挡不住分布式爆破、撞库与枚举；每次登录的 O(n) 扫描在 4096 规模下虽可接受，但属可优化点。

### N-08 依赖面显著加重，与「极简部署」定位存在张力

- **问题**：为 OTel 引入 `go.opentelemetry.io/otel`、`sdk`、`otlptracehttp`、`trace` 及约 12 个间接依赖（`grpc-gateway`、`genproto`、`x/net`、`x/text` 等），`go.mod` 从 23 行扩到 39 行，构建产物与依赖审计面同步变大。
- **位置**：`go.mod`。
- **影响**：与项目此前「标准库为主、单文件零依赖」的调性不同；引入的 gRPC 生态依赖在只用 HTTP 导出时属于纯负重，也会增加供应链审计成本。

### N-09 升级后全部现有会话失效，但缺升级说明

- **问题**：会话令牌改为哈希存储后不做双读兼容，设计文档写明「旧明文会话在升级后一次性失效」，但 README 的升级/迁移章节未提示该影响。
- **位置**：`docs/development/l1-p1-hardening-v1.0.md` §4.2、`README.md`。
- **影响**：升级后所有管理台登录态失效，运维若不预知会按「故障」处理。

---

## 5. D 级 · 打磨

### D-02 「同步转发额外开销 ≤5ms」仍未复测，也未修订

- **问题**：本轮未提供新的性能数据；上一版实测 P50 额外开销 135.57ms，与需求红线差距仍在。
- **位置**：`docs/tests/v2-self-check-v2.1.md` 第 4 节；`docs/requirements/requirements-v2.0.md` 第 8 节。
- **影响**：长期红项；新增 OTel 后若开启 trace 还会再加一层开销，风险未评估。

### D-03 审计表仍无分区与归档

- **问题**：`esb_call_log` 仍是单表 + `req_body`/`resp_body` 两列大字段，无分区、无保留期、无归档任务。
- **位置**：`internal/auditstore/mysql.go`。
- **影响**：随流量线性膨胀，日志页与去重回查会逐步变慢。

### D-04 README 已大幅更新，但关键偏差仍在

| 位置 | 现状 | 偏差 |
|---|---|---|
| 首段与「全量异步审计」条 | 「请求/响应头、参数与报文**全量**异步落 MySQL 审计」 | 未配 DSN 时审计为 noop，并非「全量」 |
| `ESB_MYSQL_DSN` 说明（proxy 段） | 「异步审计目标，可留空；不可达时仅告警不阻断转发」 | 把「未配置」与「配置后不可达」混为一谈，前者是审计关闭 |
| `ESB_ADMIN_TOKEN` | 沿用原有描述 | 仍未标注「该令牌等同超管、完全绕过角色」 |
| 端口/监听说明 | 管理端仍写 `:8081` | 未提示默认监听全部网卡 |
| 新增变量 | 已补 `ESB_READY_MAX_AUDIT_FAILURES` 等 | 未说明该阈值为累计计数语义（见 N-01） |
| 错误提示 | `errCredentialUnavailable` 文案为「set ESB_CREDENTIAL_KEY on the proxy」 | keyring 已支持 `ESB_CREDENTIAL_KEYS`，提示文案未同步 |

### N-10 部分注释与实现已漂移

- **问题**：`openCredential` 的注释称「从未加密的明文会原样返回」，但实现是直接 `box.Open()`，明文会因 base64/解密失败而报错；`credentialCipher` 用 `sync.Once` 固定首次读取的环境变量，与 keyring 的「运行期可换密钥」语义不一致（需确认是否为有意取舍）。
- **位置**：`internal/syncproxy/credential.go`。
- **影响**：误导后续维护者；历史明文凭据在启用加密后可能直接导致转发失败，而不是「兼容放行」。

---

## 6. 按模块集中视图

| 模块 | 涉及条目 |
|---|---|
| 转发引擎 `internal/syncproxy` | A-01、B-03、B-04、C-01、N-03、N-04、N-05、N-06、N-10 |
| 审计链路 `internal/auditstore` | A-03、B-02、B-03、N-01、D-03 |
| 管理面 `internal/admin` | B-01、B-05、C-06、N-07 |
| 配置库 `internal/configstore` | C-02 |
| 进程入口 `cmd/*` | A-02、A-03、C-04 |
| 前端与静态站 `web/`、`cmd/esb-web` | C-03、N-04 |
| 依赖与工程 | C-05、C-06、N-08、D-02 |
| 文档 | D-04、N-09 |

---

## 7. 建议处理顺序（仅排序）

1. **第一批（当日可清）**：B-04、B-05、C-01、N-01、N-02、N-05、N-06 —— 都是局部改动，且 N-01/N-02 属于「功能一开就出错」的类型。
2. **第二批（安全主线）**：A-01、A-02、B-01（剩余计时部分）、B-02。
3. **第三批（一致性与可验证）**：A-03、B-03、D-04、N-09。
4. **第四批（可运维性）**：C-02、C-03、C-04、C-05、C-06、N-04、N-07、N-08。
5. **长期**：D-02、D-03、N-10。

---

## 8. 说明

- 所有行号以 master `452dc6f` 为准。
- 本轮评审已确认：`go vet` 干净、18 个包测试全绿、覆盖率整体约 73%，与仓库内自检/回归报告一致；上述问题均为「设计与实现层面仍存在的缺口」，非测试失败。
- 本文档不含修复方案；如需逐条改法与验收标准，另见 v1.0 的《OpenESB 修复与改造清单》（A/B/C 条目仍可复用，需按本轮变化更新 N 系列）。
