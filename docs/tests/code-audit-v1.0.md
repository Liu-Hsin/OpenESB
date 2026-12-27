# OpenESB 全项目代码审计报告 v1.0

> 本文档为**全量代码审计**报告，与 `docs/tests/review-issues-v2.0.md`（待修问题清单）互补：那份只界定问题、不含方案；本份给出**位置 / 成因 / 影响范围 / 严重程度 / 可执行修复建议**四要素完整闭环。

| 项目 | 内容 |
|---|---|
| 审计对象 | `Liu-Hsin/OpenESB` master `8a6babf`（Merge PR #24 `docs/v03-version-alignment`） |
| 上一版评审基线 | `452dc6f`（对应 `docs/tests/review-issues-v2.0.md`） |
| 基线增量 | 修复批次 1–3（A-03 审计 fail-closed、B-01 登录计时、B-02 审计脱敏、B-03 原子去重、V-01 内部重试收敛）+ 文档对齐 |
| 审计日期 | 2026-12-27 |
| 审计方式 | 全量源码静态审阅（140 个 Go 文件 + `web/src`）+ `go vet ./...` + 关键路径人工推演；**未运行** `go test`、未做动态验证 |
| 代码规模 | Go 21,270 行（其中非测试 12,345 行），18 个包；前端 11 个 `.vue` + 8 个 `.ts` |
| 静态检查 | `go vet ./...` **零告警** |
| 发现总数 | **38 条**：高危 4 / 中危 17 / 低危 17 |
| 审计性质 | **只读**，未修改任何业务代码 |

---

## 0. 阅读指引

- **第 1–3 章**是必须处理的：4 条高危均为「外部可触发」或「静默失效」，其中 H1、H4 属于约束不一致类问题，修复成本低、收益高。
- **第 6 章**列出已核对确认安全的部分，避免重复排查。
- **第 7 章**给出与 `review-issues-v2.0.md` 的交叉对照，区分「已知未修」「本轮新发现」「v2.0 已闭环」。
- 编号规则：`H#` 高危（P0）、`M#` 中危（P1）、`L#` 低危（P2）。

### 严重度定义

| 级别 | 判定标准 |
|---|---|
| **高危 P0** | 外部可触发导致数据丢失/审计失效；或核心功能在特定配置下必然错误；或敏感数据明文落库 |
| **中危 P1** | 需要一定前置条件（特定配置、并发规模、运维误操作）才造成安全或可用性影响 |
| **低危 P2** | 防御纵深缺失、可观测性失真、健壮性边界、代码一致性 |

---

## 1. 结论摘要

整体架构**做过认真的安全设计**，以下几项实现质量良好：

- SSRF 防护在 `StrictSSRF` 下采用「先解析 → 逐 IP 校验 → 直连已校验 IP」，可防 DNS rebinding，且不跟随重定向；
- 出站头 allowlist **只能收窄不能放宽**，hop-by-hop 与 `x-esb-*` 命名空间强制拒绝；
- 下游凭据永远覆盖调用方同名头，防伪造下游身份；
- PBKDF2 登录路径对未知账号执行等量计算，**未用 `||` 短路**，时序侧信道已闭合；
- 会话令牌只存 SHA-256，凭据 AES-GCM + kid 化密钥环，内部 token 常量时间比较；
- SQL 全部参数化，未发现注入点。

问题集中在三类：

1. **旁路未同步打磨**——主链路做过多轮加固，但「手动重试」「审计落库」「运维清理」这几条旁路没有同步，导致 H2、M11、M12、M8 等。
2. **长度约束不一致**——同一概念在不同层有不同上限（`system_code` 64 vs 128、`src_path` 512 vs 无上限），错误又被 fail-open 吞掉，导致 H1、H4 这类「静默降级」。
3. **防御纵深缺口**——无安全响应头、`/metrics` 无鉴权、管理操作无审计留痕。

---

## 2. 高危 P0（4 条）

### H1 · 审计批量写入可被外部毒化，导致审计记录静默丢失

| 要素 | 内容 |
|---|---|
| **位置** | `internal/syncproxy/handler.go:60`（`SrcPath: r.URL.RequestURI()`）<br>`internal/syncproxy/validate.go:67-77`（`systemCodeFromPath` 无长度限制）<br>`internal/auditstore/mysql.go:93`（`src_path VARCHAR(512)`）<br>`internal/auditstore/async.go:359-376`（`flushBatch` 多行拼接） |
| **严重程度** | **高危** — 外部可触发、造成审计数据丢失与审计规避 |

**成因**

三处约束不一致叠加：

1. `systemCodeFromPath` 只校验「非空 / 不含 `/` / 不是 `.` 或 `..`」，**不限制长度**；
2. `base.SrcPath` 直接取未截断的 `r.URL.RequestURI()`；
3. `esb_call_log.src_path` 只有 `VARCHAR(512)`，MySQL 严格模式（5.7+ 默认 `STRICT_TRANS_TABLES`）下超长直接报 1406；
4. `flushBatch` 把 `BatchSize=64` 条记录拼成**一条**多行 INSERT，任一行失败即整批失败；`worker` 捕获错误后只累加 `failed` 计数并**丢弃整批**（`async.go:310-319`）。

**影响范围**

- 任何能访问 `/Esb/Service/*` 的调用方，**无需有效的系统/服务配置**（404 拒绝同样会写审计，见 `handler.go:340-345`），只要发送 URI 超过 512 字符的请求，即可让同批次 64 条审计记录全部丢失；
- 这构成**审计规避**通道：攻击者可在真实业务流量中混入长 URI 请求，使同一批次内的其他正常调用记录一并消失；
- `target_url VARCHAR(2048)`（`mysql.go:94`）同理：`validService`（`internal/admin/services_api.go:133-201`）**未限制 `TargetURL` 长度**，管理员一旦写入超长 URL，该服务的所有审计都会持续毒化所在批次。

**修复建议**

1. `systemCodeFromPath` 增加长度拒绝（与 `esb_call_log.system_name VARCHAR(128)` 对齐）：
   ```go
   if code == "" || len(code) > 128 || strings.Contains(code, "/") || code == "." || code == ".." {
       return "", errors.New("invalid system code")
   }
   ```
2. `handler.go` 构造 `base` 时对 `SrcPath` / `TargetURL` 按列宽截断，并在 `ErrorMsg` 标注 `truncated`；
3. `validService` 增加 `len(service.TargetURL) <= 2048` 校验；
4. `flushBatch` 失败时**降级为逐条插入**，隔离坏行而非丢弃整批；同时把「因单行超长导致的失败」单独计数，便于发现。

---

### H2 · 手动重试会把脱敏后的 `***` 转发给上游，且新审计记录不再脱敏

| 要素 | 内容 |
|---|---|
| **位置** | `internal/syncproxy/retry.go:50-56`、`:92`、`:106`、`:120`、`:131`、`:139`<br>对照：`internal/syncproxy/handler.go:219`、`:303` |
| **严重程度** | **高危** — 功能性错误 + 敏感信息泄露 |

**成因**

主链路在写审计前对报文做 `maskAuditBody`（`handler.go:219` / `:303`），因此 **DB 里存的就是脱敏后的 `***`**。重试路径把这份审计副本当作原始报文取回：

```go
// retry.go:50-56
requestBody, err := decodeBody(old.ReqBody)   // old.ReqBody 已是 "***"
call.ReqBody = encodeBody(requestBody)        // 未重新脱敏，也未还原
// retry.go:92 —— 直接把 requestBody 转发给上游
```

同时重试路径的响应体落库完全绕过脱敏：

```go
// retry.go:106 / 120 / 131 / 139
call.RespBody = encodeBody(body)              // 没有 maskAuditBody
```

**影响范围**

- **功能性错误**：任何请求体含 `password` / `token` / `secret` / `api_key` / `card_no` / `id_card` / `mobile` / `phone`（`masking.go:12` 默认清单）字段的调用，重试时上游收到的是 `"***"` 而非真实值——业务必然失败，或**把占位符写进业务系统造成数据损坏**；
- 附带影响：被 `auditHeaders` 掩码的请求头（`Authorization`、`Cookie` 等）在重试时被整条跳过（`retry.go:78-80`），导致重试请求丢失鉴权上下文；
- **敏感信息泄露**：重试产生的新审计记录把上游响应原文（未脱敏）写入 MySQL，`logs:read` 权限即可读取。

**修复建议**

这是**语义缺陷**，需要产品决策二选一：

- **方案 A（推荐）**：为需要重试的记录另存一份 `secretbox` 加密的原始报文（新列 `req_body_sealed`），重试时解密取用；审计展示仍用脱敏版本。
- **方案 B（保守）**：检测到 `old.ReqBody` / `old.ReqHeaders` 含 `***` 时直接返回 409 `RETRY_NOT_ALLOWED`，提示「该记录含已脱敏字段，无法安全重试」。

无论选哪个，都必须同时修：

- `Retry` 的 `call.ReqBody` / `call.RespBody` 统一走 `maskAuditBody(...)` + `auditHeaders(...)`；
- `Retry` 的请求头重建逻辑要区分「被掩码」与「原本就是 `***` 字面量」，避免误跳。

---

### H3 · 审计记录中 URL Query 参数完全未脱敏

| 要素 | 内容 |
|---|---|
| **位置** | `internal/syncproxy/handler.go:62`（`ReqParams: cloneValues(r.URL.Query())`）<br>`internal/syncproxy/retry.go:67-70` |
| **严重程度** | **高危** — 敏感数据明文落库 |

**成因**

脱敏能力分成两个函数，只覆盖了 header 与 JSON body：

- `auditHeaders`（`audit.go:10-26`）→ 掩码 header；
- `maskAuditBody`（`masking.go:47-77`）→ 掩码 JSON body 字段；

`ReqParams` 走的是 `cloneValues`（`handler.go:396-402`），**没有任何脱敏**，原样进入 `esb_call_log.req_params_json`。

**影响范围**

`?token=xxx&password=yyy&id_card=...&mobile=...` 这类参数（业务系统里极为常见）明文长期保存在 MySQL 审计表中：

- 任何持 `logs:read` 权限的账号（**包括 viewer 角色**——`viewerHiddenLogFields` 虽然裁掉了 `req_params_json`，但 operator/admin 可见）可读取；
- 审计库备份、DBA 导出、慢查询日志同样会带出。

**修复建议**

新增参数脱敏函数并在两处调用：

```go
// masking.go
func maskAuditParams(values url.Values, fields []string) url.Values {
    out := make(url.Values, len(values))
    for key, list := range values {
        if matchesAuditMaskField(key, fields) {
            out[key] = []string{auditMaskValue}
            continue
        }
        out[key] = append([]string(nil), list...)
    }
    return out
}
```

调用点：`handler.go:62` 改为 `ReqParams: maskAuditParams(r.URL.Query(), h.cfg.AuditMaskFields)`；`retry.go:67` 同样处理。

> 注：`matchesAuditMaskField` 用的是 `strings.Contains` 子串匹配（`masking.go:115-123`），会过度匹配（如 `token` 命中 `tokenizer`）。对 body 而言这是保守可接受的，但对 query 建议改为精确匹配或保留前缀匹配但记录在案。

---

### H4 · `esb_request_claim.system_code` 列宽 64 与系统编码上限 128 不一致 → 幂等保护永久静默失效

| 要素 | 内容 |
|---|---|
| **位置** | `internal/auditstore/mysql.go:117`（`system_code VARCHAR(64)`）<br>`internal/admin/systems_api.go:74`（`len(code) > 128` 才拒绝）<br>`internal/auditstore/mysql.go:90`（`system_name VARCHAR(128)`）<br>`internal/auditstore/async.go:201-213`（fail-open） |
| **严重程度** | **高危** — 核心防重放机制静默关闭 |

**成因**

同一概念在三处有不同上限：

| 位置 | 上限 |
|---|---|
| 管理台校验 `validSystem` | 128 |
| 审计表 `esb_call_log.system_name` | 128 |
| 幂等表 `esb_request_claim.system_code` | **64** |

65–128 字符的 `system_code` 能通过管理台校验、能正常转发、能正常写审计，但 `ClaimRequest` 的 INSERT 会因 1406（Data too long）失败。而 `AsyncStore.ClaimRequest` 对**任何** DB 错误都 fail-open：

```go
// async.go:207-211
claimed, err := s.mysql.ClaimRequest(lookupCtx, systemCode, requestID)
if err != nil {
    s.dedupFallback.Add(1)   // 只加一个内部计数
    return true, nil          // 放行
}
```

**影响范围**

- 这类系统的**跨实例幂等 / 防重放保护永久静默关闭**，重复 `request_id` 会被重复转发；对支付、下单、开户类接口即**重复执行副作用**；
- `dedupFallback` 计数既不进 `/metrics`（`metrics.go:138-222` 无该指标）也不进 `/healthz/ready`（`health.go:103-149` 无该字段），运维**完全无法察觉**；
- 叠加 M2（占位无回收）：即使列宽修好，崩溃残留的 `CLAIMED` 行也会永久 409。

**修复建议**

1. 列扩宽并写迁移：`ALTER TABLE esb_request_claim MODIFY system_code VARCHAR(128) NOT NULL;`（注意该表有复合主键，MySQL 需重建索引）；
2. `validSystem` 的上限与**所有**相关列宽对齐，建议抽一个 `const maxSystemCodeLen = 128` 供 `systems_api.go` / `validate.go` / schema 迁移共用；
3. fail-open 必须可观测：新增 `esb_dedup_fallback_total` 指标，并在 `ProxyReadyCheck` 中把 `DedupFallbacks() > 0` 映射为 `degraded=true`；
4. 长期建议：fail-open 改为「连续 N 次失败后 fail-closed」，避免审计库长期不可用时防重放完全失效。

---

## 3. 中危 P1（17 条）

### M1 · 熔断器按 `serviceID` 单键索引，跨系统串扰

- **位置**：`internal/syncproxy/breaker.go:26-43`；调用点 `handler.go:201`、`:224`
- **成因**：`serviceBreakers` 用 `serviceID` 做 map key，但 `GetService(ctx, system.ID, serviceID)`（`configstore/sqlite.go:252`）与表约束 `UNIQUE (system_id, service_id)`（`sqlite.go:159`）都表明 **serviceID 只在 system 内唯一**。限流器用的是 `system.SystemCode+"/"+serviceID`（`handler.go:195`），两者**不一致**。
- **影响**：A 系统的 `S001` 上游故障会打开 B 系统同名 `S001` 的熔断器，B 的正常流量被 503 拒绝；反之 A 的熔断也会被 B 的成功请求"治愈"。属于跨租户可用性影响。
- **修复**：`serviceBreakers` 的 key 改为 `system.SystemCode + "/" + serviceID`，`allow` / `record` 传参同步修改；建议与限流器共用一个 `tenantKey()` 辅助函数避免再次漂移。

### M2 · 幂等占位无过期回收，进程崩溃后 `request_id` 永久被锁

- **位置**：`internal/auditstore/mysql.go:116-124`（建了 `idx_claim_status (claim_status, updated_at)` 但无清理逻辑）；`internal/auditstore/async.go:225-233`（`ReleaseRequest` 2s 超时，失败即泄漏）
- **成因**：`ClaimRequest` 插入 `CLAIMED` 行后，只有 `CompleteRequest` / `ReleaseRequest` 会改/删。进程在 claim 之后、release 之前被杀，或 release 的 2s 超时内 DB 抖动，该行永久停留。索引存在说明 reaper 是**设计过但未实现**。
- **影响**：该 `(system_code, request_id)` 之后所有重放都被 409 拒绝，调用方无法用原 ID 重试——对「失败后原 ID 重试」策略的调用方是**永久故障**；表也单调增长。
- **修复**：① 增加后台 reaper，按 `updated_at` 清理超过 `N` 分钟仍为 `CLAIMED` 的行（`N` 取 `MaxTimeoutMS` 的 3–5 倍）；② 或在 `ClaimRequest` 里用 `INSERT ... ON DUPLICATE KEY UPDATE`，对陈旧 `CLAIMED` 行做接管；③ `ReleaseRequest` 失败时进重试队列而非直接丢弃。

### M3 · 登录限流在 esb-web 反代后退化为「按用户名的全局限流」

- **位置**：`internal/admin/login_limiter.go:156-181`（`clientIP`）；`cmd/esb-web/proxy.go:89-92`（`pr.SetXForwarded()`）；`cmd/esb-admin/main.go`（未设置 `ESB_TRUSTED_PROXIES`）
- **成因**：默认 `ESB_TRUSTED_PROXIES` 为空 → `clientIP` 只用 `RemoteAddr`，即 **esb-web 的地址**。所有浏览器用户共享同一个 IP，限流键 `ip|username`（`login_limiter.go:183-185`）于是退化为 `username`。
- **影响**：
  - **账号锁定型 DoS**：攻击者对 `admin` 连续 5 次失败登录（默认 `ESB_LOGIN_MAX_FAILURES=5` / 60s）即可让真实管理员在窗口内被 429 拒绝；
  - 分布式爆破不受 IP 维度限制（每个 IP 独立计数，攻击者换 IP 即可继续）。
- **修复**：
  1. 部署文档**强制**配置 `ESB_TRUSTED_PROXIES=<esb-web 地址>/32`。`SetXForwarded` 会把真实客户端 IP 追加到 XFF **最右**，`clientIP` 取「最右非受信地址」的逻辑本身是**正确**的，只是默认值过于保守；
  2. 增加「按用户名的全局失败计数」作为第二道防线，避免换 IP 绕过；
  3. `recordFailure` 的窗口是固定窗口（`expiresAt` 只在首次失败时设置），建议改为滑动窗口或对持续失败做指数退避。

### M4 · `PUT /api/accounts/{id}` 是全量覆盖，省略 `enabled` 会静默禁用账号

- **位置**：`internal/admin/accounts_api.go:288-294`（`Enabled: input.Enabled`）、`:236-263`
- **成因**：`accountInput.Enabled` 是非指针 `bool`，JSON 省略字段与显式 `false` **无法区分**；`buildAccount` 只从 `existing` 继承 `ID` / `CreatedAt` / `PasswordHash`，不继承 `Enabled`。
- **影响**：前端或脚本做「只改角色」的 PUT 时，账号被静默禁用，且 `DeleteSessionsForAccount`（`:266`）会清空该账号所有会话。属于易发的运维事故。
- **修复**：`Enabled *bool`（`json:"enabled"`），`buildAccount` 在 `nil` 时继承 `existing.Enabled`；`Username` / `DisplayName` / `Role` 同理改指针，或在 API 契约中明确「PUT 为全量替换」并在 `decodeJSON` 层强制必填。

### M5 · 账号管理缺少「最后一个管理员」保护，可自锁

- **位置**：`internal/admin/accounts_api.go:236-280`（PUT 可降级/禁用自己，DELETE 无保护）
- **成因**：无「至少保留一个启用的 admin」校验，也不阻止操作当前登录账号。
- **影响**：唯一管理员误操作（或被越权账号利用）后，管理台再也无法登录，只能改库恢复。
- **修复**：PUT/DELETE 前校验：目标若是最后一个启用的 admin 则返回 409；禁止删除/禁用当前调用者自身。

### M6 · 运行时无口令强度校验，与启动期策略不一致

- **位置**：`internal/admin/accounts_api.go:309-315`（只判非空）；`internal/admin/security_policy.go:94-98`（仅启动时检查 `ESB_ADMIN_PASSWORD`，默认 `warn`）；`cmd/esb-admin/main.go:94`（`ensureBootstrapAccount` 在策略检查**之前**执行）
- **成因**：`minAdminPasswordLength=12` 与 `weakPasswords` 黑名单只在进程启动时对环境变量生效；通过 API 创建/改密的账号**完全绕过**。
- **影响**：管理员可以把口令设成 `1`；弱口令账号可被在线爆破（限流仅 5 次/60s，且见 M3 的退化问题）。
- **修复**：把 `CheckSecurity` 的口令规则抽成独立函数 `ValidatePasswordStrength(secret string) error`，在 `buildAccount` 与 `ensureBootstrapAccount` 中**强制**调用；`ESB_SECURITY_POLICY` 对弱口令项默认改为 `fail`。

### M7 · SQLite 配置库迁移非原子，中途崩溃会丢光系统配置

- **位置**：`internal/configstore/sqlite.go:107-132`
- **成因**：`PRAGMA foreign_keys=OFF` → `CREATE TABLE sys_system_migrated` → `INSERT ... SELECT` → `DROP TABLE sys_system` → `ALTER TABLE ... RENAME`，四条语句**各自 `ExecContext`，没有事务**。且 `sys_system_migrated` 缺 `IF NOT EXISTS`。
- **影响**：若在 `DROP TABLE sys_system` 之后、`RENAME` 之前进程被杀（升级期断电 / OOM / 容器驱逐），则 `sys_system` 不存在、`sys_system_migrated` 残留；下次启动 `ensureSystemSchema` 因 `CREATE TABLE IF NOT EXISTS sys_system` 重建**空表** → **所有系统配置丢失**，路由全灭。残留的 `sys_system_migrated` 还会让迁移直接报错。
- **修复**：① 整段包进 `tx, _ := s.db.BeginTx(ctx, nil)`；② `sys_system_migrated` 加 `IF NOT EXISTS` 或先 `DROP TABLE IF EXISTS`；③ 迁移前自动 `VACUUM INTO 'esb_config.pre-migration.db'` 留一份备份；④ 迁移失败时**拒绝启动**而非静默继续。

### M8 · `PurgeExpiredSessions` 从未被调用 → 会话表无限增长

- **位置**：`internal/configstore/account.go:199`（实现）；`pkg/esb/repositories.go:59`（接口）
- **成因**：清理逻辑已实现且有单测，但**全仓库无生产调用点**（仅 `account_test.go` 调用）。
- **影响**：`sys_account_session` 单调增长（每次登录一行），SQLite 文件持续膨胀、查询变慢；过期令牌虽在运行时被拒（`auth.go:76-79`），但仍长期留在库里（只存 SHA-256，泄露风险有限）。
- **修复**：esb-admin 启动一个 `time.Ticker`（如每小时）调用 `PurgeExpiredSessions(ctx, time.Now().UnixMilli())`，或登录时顺带清理。

### M9 · `remember` 在转发热路径持写锁做 20 万次全表扫描

- **位置**：`internal/auditstore/async.go:131-146`（`remember`）、`:118-120`（`Insert` 同步调用）
- **成因**：`dedup` map 达到 `DedupCap=200000` 后，每次 `remember` 都在**持有写锁**的情况下 `for id, seen := range s.dedup` 全量扫描找过期项；TTL 是 24h，所以 24h 内基本扫不到可删项。`:142` 的 `delete(s.dedup, requestID)` 紧接着又被 `:145` 赋值覆盖，是**无效操作**。
- **影响**：
  - 高 QPS 下每个成功请求都触发一次 20 万次迭代 + 全局写锁 → 转发延迟尖刺；
  - 更关键的是：`AsyncStore` 实现 `RequestClaimer` 后，`handler` 不再走 `requestAlreadySucceeded`（`handler.go:147-183` 的 else 分支），因此 `dedup` map **已无读取方**——纯属白烧 CPU 与内存（约 20 万条 map 项）。
- **修复**：直接删除 `dedup` map、`remember` 与 `ExistsSuccessfulRequest` 中的本地缓存分支（幂等已由 `esb_request_claim` 承担）；若保留，必须改为 O(1) 淘汰（环形缓冲 / 时间分桶）且移出热路径。

### M10 · `failureTick` 滑动窗口是 O(n²)，高频失败时内存暴涨

- **位置**：`internal/auditstore/async.go:243-281`
- **成因**：`recordFailures` 每次 append 后调用 `pruneFailuresLocked`，后者用 `append([]failureTick(nil), s.window[i:]...)` **整体重分配**。MySQL 不可达时每个请求都 `recordFailures(1)`（`async.go:126`），10 分钟窗口内可累积数十万 tick，每次失败都 O(n) 拷贝 → 整体 O(n²)。
- **影响**：MySQL 故障期间（正是最需要可观测性的时刻）proxy 的 CPU 被审计失败统计吃掉；`/healthz/ready` 探测也会遍历全部 tick（`RecentFailures`）。
- **修复**：改为固定时间桶（如 60 个 10s 桶的环形数组），记录与聚合均为 O(1)。

### M11 · 优雅关闭时最后一批审计必然写失败并丢失

- **位置**：`internal/auditstore/async.go:322-336`（`ctx.Done()` 分支 drain 后 `flush()`）、`:348-354`（`flushBatch(ctx, ...)`）
- **成因**：`worker` 的 ctx 在 `Close()` 时已被 `cancel()`（`async.go:296`），drain 出来的记录用**同一个已取消的 ctx** 去 `ExecContext`，必然 `context canceled`。
- **影响**：每次正常停机都会丢掉队列里的最后若干条审计（最多 `QueueSize=8192` 条），且计入 `failed`。停机窗口恰好是最需要审计的时刻。
- **修复**：drain 阶段改用独立 ctx：`flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)`。

### M12 · 内部重试端点与管理台重试无速率限制、无熔断、无幂等占位

- **位置**：`internal/syncproxy/retry.go:16-158`（`Retry` 全程不调用 `h.limiter.allow` / `h.breakers.allow` / `ClaimRequest`）
- **成因**：重试走独立入口（`/internal/retry`），绕过了主链路的全部弹性与防重机制。
- **影响**：
  - 有 `logs:retry` 权限的账号可对同一失败记录**无限次**重试，对上游形成放大攻击；
  - 上游正在故障时重试不受熔断保护；
  - 重试生成新 `requestID`（`retry.go:32`），不参与幂等——若上游实际已成功，会**重复执行副作用**。
- **修复**：`Retry` 里补 `h.limiter.allow` 与 `h.breakers.allow/record`；管理台侧对同一 log id 加冷却或次数上限（`AttemptNo` 已有，可加阈值如 `AttemptNo >= 5` 拒绝）。

### M13 · 重试路径把内部错误原文回传管理台调用方

- **位置**：`internal/admin/logs_api.go:135`（`writeError(w, 502, "RETRY_FAILED", err.Error())`）；`internal/admin/http_retryer.go:54`（`proxy retry returned HTTP %d: %s` 拼上代理响应体）；`internal/syncproxy/internal_retry.go:46`（`err.Error()`）
- **成因**：三层都把原始 error 字符串透传到 API 响应体。
- **影响**：上游 URL、内部主机名、SQL / 驱动错误、文件路径等内部细节泄露给任何持 `logs:retry` 的账号（operator 角色）。属于信息泄露。
- **修复**：对外统一返回 `"重试执行失败"` + `request_id`，细节只写服务端日志；`HTTPRetryer` 只保留状态码，不透传响应体。

### M14 · viewer 角色的日志裁剪漏掉 `target_url` / `src_path` / `error_msg`

- **位置**：`internal/admin/logs_api.go:15-18`（`viewerHiddenLogFields`）、`:28-41`（`viewerLogPayload`）
- **成因**：采用**黑名单**裁剪，只列了报文类字段。
- **影响**：只读账号仍能看到内部上游地址（**拓扑泄露**）与上游错误原文。
- **修复**：改为**白名单**，只保留 `id` / `request_id` / `system_code` / `service_id` / `http_method` / `resp_status` / `esb_status` / `duration_ms` / `attempt_no` / `created_at` / `retry_of_request_id`。黑名单在字段新增时必然遗漏。

### M15 · 入站 HMAC 签名未覆盖 HTTP 方法、路径与 Query

- **位置**：`internal/syncproxy/inbound_auth.go:62-75`（`inboundSignaturePayload` 只含 `request_id` + `system_code` + `service_id` + `timestamp` + `body`）
- **成因**：签名规范串缺少 method、path、query。
- **影响**：拿到一个合法签名后（例如通过日志、网关、或被攻陷的调用方），攻击者可在同一 system + service 下把同一 body 用**不同 HTTP 方法**重放，或附加任意 query 参数（`mergeQuery` 只保护 target 自带参数，不保护调用方新增参数）。签名未绑定完整请求语义。
- **修复**：规范串加入 `method` 与规范化后的 `path + "?" + sortedQuery`；或在文档中明确「签名仅绑定 body 与三元组」，并明确依赖幂等占位兜底（注意 H4 会让兜底失效）。

### M16 · 数据面 `/metrics`、`/healthz*` 无鉴权且暴露内部拓扑

- **位置**：`cmd/esb-proxy/main.go:207-210`（`/metrics`）、`:174-206`（`/healthz*`）；`internal/syncproxy/metrics.go:163-188`（标签含 `system` / `service`）
- **成因**：三个端点挂在公网监听端口 `:8080` 上，无任何认证。
- **影响**：未认证调用方可枚举**全部 `system_code` / `service_id`**、各服务的调用量与错误率、审计队列状态、SQLite 健康度。侦察价值很高，且与 M15 结合可辅助定向重放。
- **修复**：把 `/metrics` 与 `/healthz*` 移到独立的管理监听地址（仅回环 / 内网），或加共享 token；至少对 `system` / `service` 标签做哈希或降采样。

### M17 · OTel span 名与属性使用未校验的攻击者输入 → 基数爆炸

- **位置**：`internal/syncproxy/handler.go:42-47`（`StartServiceSpan` 在**任何校验之前**调用，`traceSystem = pathCode`）；`internal/syncproxy/trace.go:172-182`（span name = `"Esb/Service/"+systemCode`，属性含 `request_id` / `service_id`）
- **成因**：`systemCodeFromPath` 不限长度也不限字符集；`requestID` / `serviceID` 只限 128 字符但不限字符集。
- **影响**：攻击者用随机的超长 path code 请求 `/Esb/Service/<random>`，每个请求都在 tracing 后端产生一个**唯一的 span 名与属性组合** → 后端索引 / 内存被打爆（成本与带宽放大）。`trace.go:136-138` 的注释已经为「采样放大」做了防护，但**没防基数**。
- **修复**：span 名固定为 `"Esb/Service"`（或仅在 path code 校验通过后拼入已校验的 system_code）；把未校验的原始值放进 `esb.raw_path` 并截断到 128 字节；path code 超 128 直接 400（与 H1 修复合并）。

---

## 4. 低危 P2（17 条）

| # | 问题 | 位置 | 修复建议 |
|---|---|---|---|
| L1 | 全仓库**无任何安全响应头**（CSP / `X-Content-Type-Options` / `X-Frame-Options` / HSTS / `Referrer-Policy`）。前端 token 存 `localStorage`（`web/src/api/client.ts:37-47`），一旦出现 XSS 即被窃取 | `cmd/esb-web/main.go`、`internal/admin/handler.go` | esb-web 统一加 CSP + `X-Frame-Options: DENY` + `nosniff` + `Referrer-Policy: no-referrer`（防点击劫持）；有 TLS 时加 HSTS |
| L2 | `serviceTimeout` 在 `MaxTimeoutMS <= 0` 时返回 0 → `context.WithTimeout(ctx, 0)` 立即超时（`withDefaults` 已兜底，仅直接构造 `HandlerConfig` 时可触发） | `handler.go:386-394` | 函数内加 `if maxMS <= 0 { maxMS = 30000 }` 防御 |
| L3 | `statusRecorder` 未实现 `http.Flusher` / `Hijacker` / `io.ReaderFrom`，被包装的 admin/web handler 失去流式与 flush 能力；且 `SetSpanResult(span, "OK", rec.status)` **无条件**标 OK，4xx/5xx 也被记为成功 span，观测失真 | `trace.go:231-245` | 实现 `Unwrap` / `Flush` / `Hijack`；`SetSpanResult` 按 `rec.status >= 400` 区分 |
| L4 | `countingExporter.ExportSpans` 恒返回 `nil`，BatchSpanProcessor 认为导出成功、不再重试，span **静默丢弃** | `trace.go:85-90` | 意图明确（不阻塞转发），但应记为「丢 span」指标而非「导出失败」，避免误导 |
| L5 | `HTTPRetryer` 的 `http.Client` 未限制重定向；若代理返回 30x，`X-Internal-Token` 会被带到重定向目标 | `http_retryer.go:27` | `CheckRedirect: func(...) error { return http.ErrUseLastResponse }` |
| L6 | 幂等 fail-open 缺可观测性：`dedupFallback` 既不进 `/metrics` 也不进 `/healthz/ready` | `async.go:201-213` | 加 `esb_dedup_fallback_total` 指标，ready 里置 `degraded`（与 H4 修复合并） |
| L7 | 熔断器 `results` 在窗口内无界 + `Record` 每次 O(n) 扫描（10s 窗口 × 高 QPS 会累积十万级样本）；HalfOpen 阶段 `probesDone == probesUsed` 会在只有 1 个探针在飞时提前闭合，未真正等满 `Probes` 个 | `internal/retry/circuit_breaker.go:80-98`、`:49-58` | 改环形缓冲或时间分桶；HalfOpen 闭合条件改为 `probesDone >= cfg.Probes` |
| L8 | `password.Verify` 对畸形哈希返回 **true**：`parts[3]` 为空串时 `expected` 为空切片，`pbkdf2(..., 0)` 也返回空，`subtle.ConstantTimeCompare` 对两个空切片返回 1 → 任意口令通过（需 DB 写权限）。另 `rounds` 无上限，可被投毒造成 CPU DoS | `pkg/password/password.go:57-76` | 加 `len(expected) < 16 → return false` 与 `rounds > 10_000_000 → return false` |
| L9 | `validSystem` 允许 `system_code` 为 `.` / `..`（字符集含 `.`），但 `systemCodeFromPath` 拒绝 `.` / `..` → 该系统永远无法被调用 | `systems_api.go:78-83` vs `validate.go:73` | `validSystem` 显式拒绝 `.` 与 `..` |
| L10 | `transformJSON` 路径前缀覆盖会静默丢字段：规则同时含 `{"a":"x","a.b":"y"}` 时，按 key 排序后先取 `a`（整棵子树）并 `deletePath(object,"a")`，随后 `getPath(object,"a.b")` 必然失败，`a.b` 的映射被**静默忽略** | `transform.go:72-86` | 在 `validService` 校验阶段拒绝「一个 source 是另一个 source 的前缀」的规则 |
| L11 | `transformJSON` 用 `json.Marshal`，会把 `<` / `>` / `&` 转成 `\u003c` 等，转发给上游的报文与原始语义不完全一致（`masking.go:72` 用了 `SetEscapeHTML(false)`，这里没用）。若上游做严格签名校验会失败 | `transform.go:87` | 统一用 `Encoder` + `SetEscapeHTML(false)` |
| L12 | admin 侧 SSRF 校验比 proxy 侧弱：只用 `IsPrivate` / `IsLoopback` / `IsLinkLocal`，不拦 `100.64.0.0/10`、`192.0.0.0/24`、`198.18.0.0/15`、`::ffff:0:0/96` 等（proxy 的 `isPublicIP` 会拦）。结果：管理员能保存「合法」但运行时必被 404 拒绝的 target | `services_api.go:159-177` vs `validate.go:122-154` | 把 `isPublicIP` / `validatePublicHost` 抽到共享包（如 `pkg/esb`），两侧复用 |
| L13 | 默认敏感头不含 `X-ESB-Signature` / `X-Internal-Token`。HMAC 签名在 300s 窗口内可重放（幂等占位能挡大部分，但见 H4）；内部 token 若被误发到数据面会明文入库 | `syncproxy/config.go:14-17` | 加入 `defaultSensitiveHeaders` |
| L14 | **管理操作无审计留痕**：账号增删改、系统 / 服务增删改、重试操作都没有写审计日志，只有数据面调用被审计。合规缺口（谁在什么时候改了路由配置无法追溯） | `internal/admin/*.go` | 新建 `sys_admin_audit` 表（或复用 `esb_call_log`），在 `handleAccounts` / `handleSystems` / `handleServices` / `handleLogs(retry)` 成功后记录操作者、动作、目标、前后值 |
| L15 | esb-admin / esb-web 均**无 `WriteTimeout`**，只有 `ReadHeaderTimeout` + `ReadTimeout` + `IdleTimeout`，慢查询可长期占住连接 | `cmd/esb-admin/main.go:176-182`、`cmd/esb-web/main.go:85-90` | 加 `WriteTimeout: 30 * time.Second`（注意与重试路径的 30s 上限协调） |
| L16 | `PermissionDashboardRead` 定义了但**无任何端点消费**，死权限容易误导前端做权限判断 | `pkg/esb/account.go:9` | 要么补一个 `/api/dashboard` 端点，要么移除该权限 |
| L17 | `secretbox` 的 AES-GCM 未使用 AAD，密文未绑定 service / kid，DB 内凭据可被互换（需 DB 写权限） | `pkg/secretbox/keyring.go:105-112` | `Seal` 时把 `kid`（及 service id）作为 AAD 传入，`Open` 时校验 |

---

## 5. 按模块集中视图

| 模块 | 高危 | 中危 | 低危 | 合计 |
|---|---|---|---|---|
| `internal/syncproxy` | H1 H2 H3 | M1 M9 M10 M11 M12 M15 M17 | L2 L3 L4 L6 L7 L10 L11 L13 | 18 |
| `internal/auditstore` | H1 H4 | M2 M9 M10 M11 | L6 | 7 |
| `internal/admin` | — | M3 M4 M5 M6 M13 M14 | L1 L12 L14 L16 | 10 |
| `internal/configstore` | — | M7 M8 | — | 2 |
| `cmd/*` | — | M16 | L1 L15 | 3 |
| `pkg/*` | — | — | L8 L9 L17 | 3 |
| `web/src` | — | — | L1 | 1 |

> 说明：H1 同时归属 `syncproxy`（未截断）与 `auditstore`（列宽 + 无容错），H4 同时归属 `auditstore` 与 `admin`，故合计数大于 38。

---

## 6. 已核对确认安全（避免重复排查）

| 领域 | 核对结论 |
|---|---|
| **SQL 注入** | `buildLogWhere`（`auditstore/query.go:81-112`）、`Query` / `GetByID`（`:21-79`）、`configstore` 全部使用 `?` 占位符；`hasColumn`（`sqlite.go:200`）的表名是硬编码字面量；`flushBatch`（`async.go:359-376`）虽拼接 SQL 但值全走 `args`。**未发现注入点** |
| **路径穿越** | `admin/handler.go:169-196` 与 `cmd/esb-web/main.go:24-52` 的 `filepath.Clean` + `filepath.Rel` 双重校验；Windows 反斜杠与 `..` 组合均被 `Rel` 兜住（`relative == ".."` 或前缀 `..` + 分隔符即拒绝）。**未发现穿越** |
| **前端 XSS** | `web/src/components/JsonViewer.vue:21-37` 的 `v-html` 对非 token 片段**与** token 本身都过了 `escapeHtml`（`& < > " '`），安全；全仓库无其他 `v-html` / `innerHTML` / `dangerouslySetInnerHTML` |
| **密码学** | PBKDF2-HMAC-SHA256 120,000 轮 + 16 字节 `crypto/rand` 盐 + `subtle.ConstantTimeCompare`；`VerifyDummy` 时序均衡且**未用 `||` 短路**（`accounts_api.go:100-113`，这点实现正确）；会话令牌 32 字节 `crypto/rand` 且只存 SHA-256（`configstore/account.go:20-23`）；`newRequestID` 用 `crypto/rand`；凭据 AES-GCM + kid 化密钥环；内部 token `subtle.ConstantTimeCompare`。**无明显密码学误用** |
| **SSRF** | `StrictSSRF` 下 `DialContext`（`forward.go:56-85`）先 `LookupIPAddr` → 逐 IP 校验 → **直连已校验的 IP**，可防 DNS rebinding；`CheckRedirect` 返回 `http.ErrUseLastResponse` 不跟随重定向；`validateTarget`（`validate.go:88-104`）拒绝 userinfo / opaque / 非 http(s)。`isPublicIP`（`:122-154`）的黑名单覆盖 RFC1918 / CGNAT / link-local / 多播 / IPv6 映射等。**实现质量良好** |
| **出站头过滤** | `allowedOutboundHeader`（`forward.go:147-163`）强制拒绝 hop-by-hop 与 `x-esb-*` 命名空间，服务级 allowlist **只能收窄不能放宽**；`applyDownstreamAuth`（`:180-220`）让配置凭据永远覆盖调用方同名头，防伪造下游身份；`validPassThroughHeaders`（`service_payload.go:172-193`）在管理台侧同样拒绝保留头 |
| **响应头回传** | `copyResponse`（`forward.go:245-259`）正确剥离 `Connection` 指定头、hop-by-hop 与 `Content-Length` |
| **登录时序** | `accounts_api.go:100-113` 对未知 / 禁用 / 读取失败的账号也跑完整 PBKDF2，未短路 |
| **敏感配置未进日志** | DSN / token / 口令 / 凭据主密钥均未出现在任何 `logger.*` 调用中（已全量 grep 核对） |
| **静态检查** | `go vet ./...` **零告警** |
| **响应体截断** | `handler.go:304-315` 截断时改返 502 而非原状态码，避免调用方把不完整数据当成功（v2.0 的 B-04 已闭环） |
| **OTel 采样与 baggage** | `trace.go:139-150` 用 `ParentBased` + `WithRemoteParentSampled(sampler)` 阻止上游强制放大采样；仅传播 `propagation.TraceContext{}`，baggage 已被排除（v2.0 的 N-05 / N-06 已闭环） |

---

## 7. 与 `review-issues-v2.0.md` 的交叉对照

### 7.1 v2.0 已闭环（本轮确认）

| v2.0 编号 | 问题 | 当前状态 |
|---|---|---|
| A-01 | 同步入口无入站身份认证 | **已闭环**：`inbound_auth.go` 实现 HMAC-SHA256 + 时间戳窗口 + 按 system_code 派生密钥（但见本报告 M15 的覆盖范围缺口） |
| A-02 | 全链路明文 HTTP | **已闭环**：`cmd/esb-proxy/tls.go`、`cmd/esb-admin/main.go:189`、`cmd/esb-web/main.go:99` 支持可选 TLS 1.2+（但**默认仍为明文**，需部署时显式开启） |
| A-03 | 不配 MySQL 静默丢审计 | **已闭环**：`resolveAuditRepo`（`cmd/esb-proxy/main.go:41-61`）默认 fail-closed，仅 `ESB_ALLOW_NO_AUDIT=true` 可显式降级 |
| B-01 | 登录计时侧信道 | **已闭环**：`password.VerifyDummy` + `accounts_api.go:104-109` 无短路 |
| B-02 | 审计报文明文 | **部分闭环**：body / header 已脱敏，但 **query 参数仍未脱敏（本报告 H3）** |
| B-03 | `request_id` check-then-insert | **已闭环**：`esb_request_claim` 复合主键原子占位（但见本报告 H4、M2） |
| B-04 | 响应体截断以原状态码返回 | **已闭环**：`handler.go:304-315` 改返 502 |
| B-05 | 开放模式兜底分支 | **已闭环**：`authenticate`（`auth.go:97-99`）fail-closed |
| N-01 | ready 审计失败用累计计数 | **已闭环**：`RecentFailures` 滑动窗口（但见本报告 M10 的 O(n²)） |
| N-02 | OTLP 导出失败不可见 | **已闭环**：`countingExporter` + `esb_otel_export_failure_total` + ready 字段 |
| N-05 | 采样可被上游强制放大 | **已闭环**：`ParentBased` + `WithRemoteParentSampled(sampler)` |
| N-06 | baggage 绕过头部白名单 | **已闭环**：仅 `propagation.TraceContext{}` |
| C-01 | 入站 query 直接拼接下游 URL | **已闭环**：`mergeQuery`（`forward.go:227-243`）target 参数优先 + 畸形 query 丢弃 |
| C-06 | `cmd/esb-admin` 零测试 | **部分闭环**：`cmd/esb-admin/main_test.go` 已存在 |

### 7.2 v2.0 仍开放（本报告确认未修）

| v2.0 编号 | 问题 | 本报告对应 |
|---|---|---|
| C-03 | 前端 token 存 `localStorage`，`esb-web` 无安全响应头 | **L1** |
| N-03 | `TraceMiddleware` 一律把 span 标成成功 | **L3** |
| N-04 | `statusRecorder` 未实现 `Unwrap` / `Flush` / `Hijack` | **L3** |
| N-07 | 登录限流维度不足，可被换用户名绕过 | **M3**（本报告补充了新角度：反代后 IP 塌缩导致账号锁定型 DoS） |
| C-02 | 配置与会话仍在单机 SQLite | 架构选择，本报告不重复列出 |
| C-05 | `go.mod` module 路径与仓库不一致（`github.com/openesb/forwardmq` vs 仓库 `Liu-Hsin/OpenESB`） | 本报告未列为缺陷，仅提示 |
| D-02 / D-03 / D-04 / N-08 / N-09 / N-10 | 压测复测、审计表分区归档、README 偏差、依赖面、升级说明、注释漂移 | 非安全类，本报告未覆盖 |

### 7.3 本轮新发现（v2.0 未记录）

**高危**：H1（审计批量毒化）、H2（重试转发 `***`）、H3（query 未脱敏）、H4（`system_code` 列宽不一致致幂等失效）

**中危**：M1（熔断器跨系统串扰）、M2（占位无回收）、M4（PUT 静默禁用）、M5（无最后管理员保护）、M6（运行时无口令校验）、M7（迁移非原子）、M8（`PurgeExpiredSessions` 未调用）、M9（`remember` 热路径全表扫描）、M10（failureTick O(n²)）、M11（关闭丢审计）、M12（重试绕过弹性）、M13（错误原文透传）、M14（viewer 裁剪漏字段）、M16（`/metrics` 无鉴权）、M17（OTel 基数爆炸）

**低危**：L2 L4 L5 L6 L7 L8 L9 L10 L11 L12 L13 L14 L15 L16 L17

---

## 8. 建议修复顺序

### 第一梯队（外部可触发 / 静默失效，改动小）

1. **H1 + H4**——长度约束统一 + 批量写入容错。两者都是「约束不一致 + 错误被吞」，且修复集中在 `validate.go`、`handler.go`、`mysql.go` schema、`flushBatch` 四处。
2. **H3**——补 `maskAuditParams`，复用现有 `AuditMaskFields`，约 20 行。
3. **M17**——span 名与 path code 长度限制，可与 H1 合并做。

### 第二梯队（需要产品/架构决策）

4. **H2**——重试语义需决策：加密存原文（方案 A）还是禁止重试含脱敏字段的记录（方案 B）。**在此之前建议先临时关闭管理台重试按钮**，避免把 `***` 写进业务系统。
5. **M3**——登录限流：先补部署文档强制 `ESB_TRUSTED_PROXIES`（零代码改动即可显著改善），再补按用户名的全局计数。
6. **M12 + M13**——重试路径补弹性与错误收敛。

### 第三梯队（结构性修复，可随迭代排期）

7. **M7**（迁移加事务 + 备份）、**M2**（占位 reaper）、**M1**（熔断器 key 修正）、**M8**（会话清理调度）
8. **M9 + M10 + M11**（审计层性能与关闭语义）
9. **M4 + M5 + M6**（账号管理健壮性）
10. **M16 + L1 + L14**（可观测性与合规纵深）

---

## 9. 审计范围与方法说明

### 9.1 覆盖范围

- `cmd/`（4 个进程入口 + `forwardmq` v1 基线）
- `internal/syncproxy`、`internal/admin`、`internal/auditstore`、`internal/configstore`（主链路与数据层）
- `pkg/esb`、`pkg/password`、`pkg/secretbox`（共享契约与基础件）
- `web/src`（11 个 `.vue` + 8 个 `.ts`，重点为 token 存储与 XSS 汇点）
- `internal/gateway`、`internal/queue`、`internal/dispatcher`、`internal/forwarder`、`internal/retry`（v1 异步基线，**仅做粗扫**：本报告的发现集中在同步主链路，v1 基线未逐行审计）

### 9.2 方法

1. **地形测绘**：按文件大小与调用关系定位攻击面，优先精读主链路与数据层；
2. **分层下钻**：转发引擎（校验链 / 认证 / 脱敏 / 弹性 / 转发）→ 管理面（认证 / RBAC / 各 API）→ 数据层（SQL / 队列 / 迁移）→ 基础件（密码 / 加密 / 模型）；
3. **交叉验证**：对每条发现追溯「写入方」与「读取方」，确认约束是否一致、错误是否被吞；
4. **已排除项记录**：对安全但需要确认的点（SQL 注入、路径穿越、XSS、密码学）逐项核对并记录结论，避免重复排查。

### 9.3 局限（请注意）

- **未运行 `go test`**：所有结论基于静态审阅与逻辑推演，未经动态验证。标注的行号基于 `8a6babf`，后续提交可能偏移。
- **未做动态验证**：H1（批量毒化）、H2（重试转发 `***`）、H4（幂等失效）三条高危建议在修复前**先写复现用例**（可用 `go-sqlmock` 或真库），确认现象后再改。
- **v1 异步基线未逐行审计**：`cmd/forwardmq` + `internal/gateway` / `queue` / `dispatcher` / `forwarder` 约 6,000 行仅粗扫，若该基线仍会部署，需单独审计。
- **未评估依赖供应链**：`go.sum` 中 `golang.org/x/net v0.30.0`、`google.golang.org/grpc v1.67.1` 等未做 CVE 核对。
- **未做性能压测**：M9 / M10 / L7 的性能结论基于复杂度分析，未经实测。
- **未覆盖部署面**：`scripts/deploy.ps1`、Docker / compose、操作系统权限、SQLite 与 MySQL 的文件权限未审计。

---

## 10. 变更记录

| 版本 | 日期 | 变更 |
|---|---|---|
| v1.0 | 2026-12-27 | 首次全量代码审计，基于 `8a6babf`；38 条发现（高危 4 / 中危 17 / 低危 17） |
