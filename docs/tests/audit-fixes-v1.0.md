# OpenESB 代码审计 v1.0 修复对照报告

> 审计原文：[code-audit-v1.0.md](code-audit-v1.0.md)（基线 `8a6babf`，38 条发现：高危 4 / 中危 17 / 低危 17）。本报告逐条记录发现在 `fix/audit-v1-all` 分支的落地位置（提交、主要文件、测试），并补充审计之外的加固 S1–S3、行为变更与剩余局限。

## 0. 概览

| 项目 | 内容 |
|---|---|
| 审计基线 | `8a6babf`（master，Merge PR #24 `docs/v03-version-alignment`） |
| 修复分支 | `fix/audit-v1-all`，合入 `fix/audit-g1-dataplane`、`fix/audit-g2-retry`、`fix/audit-g3-auditstore`、`fix/audit-g4-adminauth`、`fix/audit-g5-configops` 五组修复（5 个合并提交） |
| 修复提交 | 47 个非合并提交（`git log --no-merges 8a6babf..HEAD`） |
| 覆盖情况 | 38/38 条审计发现与 3 条补充加固 S1–S3 均有对应提交落地，无遗留工作区改动 |
| 验证方式 | 每项修复随提交新增/更新单元测试（见各表“测试”列）；文档定稿时执行 `go test ./internal/... ./pkg/... ./cmd/...`，结果见 §6 |
| 范围说明 | 本次文档提交只包含 `README.md`、`README_EN.md`、`docs/tests/audit-fixes-v1.0.md`、`docs/tests/code-audit-v1.0.md`；业务代码改动均在分支上的修复提交 |

### 汇总

| 类别 | 审计数量 | 已修复 | 修复提交数 | 备注 |
|---|---|---|---|---|
| 高危 H1–H4 | 4 | 4 | 6 | H1、H3 各由两个提交完成 |
| 中危 M1–M17 | 17 | 17 | 18 | M15 为“入站 HMAC 规范串未覆盖方法/路径/Query”，提交前缀写作 `M15`；M12 另有一个补充测试提交 |
| 低危 L1–L17 | 17 | 17 | 20 | L1、L4/L6 各有集成收尾提交；L15 分 web/admin 两个提交；L14 由 `030e993` 落地 |
| 补充 S1–S3 | 3 | 3 | 3 | S1 凭据头默认不透传；S2 配置密钥默认强制入站认证；S3 `deploy.ps1` 对齐与 DSN fail-closed |
| **合计** | **41** | **41** | **47** | 38 条审计发现 + 3 条补充加固 |

## 1. 高危 P0（4/4）

### H1 · 审计批量写入可被外部毒化，导致审计记录静默丢失

- **修复要点**：`systemCodeFromPath` 拒绝超过 128 字符的系统码；`base.SrcPath` 按 rune 截断到 512（`maxSrcPathRunes`）；`validService` 限制 `TargetURL` 不超过 2048 字符（按 rune）；`flushBatch` 批量 INSERT 失败后降级为逐条 `Insert`，隔离坏行并按实际成功/失败计数，单条失败只计 1。
- **提交**：`de41ed5`（长度约束与截断）、`40f1bb9`（逐行回退）
- **主要文件**：`internal/syncproxy/validate.go`、`internal/syncproxy/handler.go`、`internal/admin/services_api.go`、`internal/auditstore/async.go`
- **测试**：`internal/syncproxy/truncation_test.go`（`TestSystemCodeFromPathRejectsOverlongCode`、`TestServeHTTPRejectsOverlongSystemCodeWithAudit`、`TestServeHTTPTruncatesAuditSrcPathTo512Runes`）；`internal/admin/services_validation_test.go`（`TestValidServiceTargetURLRuneLimit`）；`internal/auditstore/async_test.go`（`TestAsyncFlushBatchIsolatesPoisonedRow`、`TestAsyncFlushBatchFallbackSucceedsWhenBatchInsertFails`、`TestAsyncFlushBatchSingleRowFailureCountsOne`）

### H2 · 手动重试会把脱敏后的 `***` 转发给上游，且新审计记录不再脱敏

- **修复要点**：采用审计报告方案 B（保守）：`Retry` 在重放前检查历史记录的请求头值、Query 参数值与 JSON 字段，命中 `***` 即返回 `ErrMaskedRecordRetryRefused`；内部重试端点与管理台重试接口均映射为 409 `RETRY_NOT_ALLOWED`（不再把占位符发给上游）；重试新建审计记录的请求体、响应体统一经 `maskAuditBody` 脱敏，响应头经 `auditHeaders` 处理。
- **提交**：`b0dbf22`（拒绝重试与重试报文体脱敏）、`8bb6536`（重试 Query 参数脱敏与掩码拒绝，见 H3）
- **主要文件**：`internal/syncproxy/retry.go`、`internal/syncproxy/internal_retry.go`、`internal/admin/http_retryer.go`、`internal/admin/logs_api.go`
- **测试**：`internal/syncproxy/retry_test.go`（`TestRetryRefusesMaskedRecords`、`TestRetryMasksAuditBodiesAndParams`）；`internal/syncproxy/internal_retry_test.go`（`TestInternalRetryHandlerMapsMaskedRefusalToConflict`）；`internal/admin/logs_retry_test.go`（`TestLogsRetryMapsMaskedRefusalToConflict`）；`internal/admin/http_retryer_test.go`（`TestHTTPRetryerMapsMaskedRefusal`）

### H3 · 审计记录中 URL Query 参数完全未脱敏

- **修复要点**：新增 `maskAuditParams`，主链路 `ReqParams` 改用按 `AuditMaskFields` 掩码后的 Query；重试路径新增 `maskRetryParams`，新请求 Query 与重试审计记录同样掩码；任一 Query 参数值为 `***` 即拒绝重试（与 H2 共用 `recordContainsMaskedData`）。掩码匹配沿用 `matchesAuditMaskField` 的大小写不敏感子串匹配（过度匹配见 §7）。
- **提交**：`18b1d4b`（主链路 Query 参数脱敏）、`8bb6536`（重试 Query 参数脱敏与拒绝）
- **主要文件**：`internal/syncproxy/masking.go`、`internal/syncproxy/handler.go`、`internal/syncproxy/retry.go`
- **测试**：`internal/syncproxy/masking_test.go`（`TestMaskAuditParamsMasksSensitiveQueryValues`、`TestServeHTTPMasksAuditQueryParams`）；`internal/syncproxy/retry_test.go`（`TestRetryMasksAuditBodiesAndParams`、`TestRetryRefusesMaskedRecords`）

### H4 · `esb_request_claim.system_code` 列宽 64 与系统编码上限 128 不一致

- **修复要点**：建表语句 `system_code VARCHAR(128)`；新增 `ensureRequestClaimSystemCode`，在 schema 初始化时查询 `information_schema.COLUMNS`，宽度小于 128 时执行 `ALTER TABLE esb_request_claim MODIFY COLUMN system_code VARCHAR(128) NOT NULL`；fail-open 计数进 `dedupFallbacks`（见 L6），`/healthz/ready` 暴露 `dedup_fallbacks`。
- **提交**：`b7661df`（列宽与迁移）、`1a9b91b`（L6 可观测性，见 §3）
- **主要文件**：`internal/auditstore/mysql.go`、`internal/auditstore/async.go`、`internal/syncproxy/metrics.go`、`internal/syncproxy/health.go`、`cmd/esb-proxy/main.go`
- **测试**：`internal/auditstore/claim_test.go`（`TestEnsureRequestClaimSystemCodeWidensNarrowColumn`、`TestEnsureRequestClaimSystemCodeSkipsWideColumn`、`TestEnsureRequestClaimSystemCodeToleratesMissingColumnRow`、`TestEnsureRequestClaimSystemCodeSurfacesQueryError`）；`internal/auditstore/async_test.go`（`TestAsyncFlushBatchSchemaInitMigratesClaimTable`、`TestAsyncFlushBatchSchemaInitToleratesMigrationErrors`）

## 2. 中危 P1（17/17）

| 编号 | 原问题 | 修复要点 | 提交 | 主要文件 | 测试 |
|---|---|---|---|---|---|
| M1 | 熔断器按 `serviceID` 单键索引，跨系统串扰 | 新增 `tenantKey(systemCode, serviceID)`（`system_code + "/" + service_id`），主链路熔断器与限流器共用同一租户键（重试路径 `retry.go` 以相同组合构造键） | `c1a54c3` | `internal/syncproxy/breaker.go`、`internal/syncproxy/handler.go`（`retry.go` 使用同一组合） | `internal/syncproxy/breaker_test.go`（`TestServiceBreakerKeysAreScopedByTenant`、`TestCircuitBreakerIsIsolatedPerSystem`） |
| M2 | 幂等占位无过期回收，崩溃后 `request_id` 永久被锁 | `AsyncStore` 启动后台 reaper 协程（默认每 1 分钟，`ClaimStaleAfter` 默认 15 分钟，单次 5s 超时），`ReapStaleClaims` 删除 `claim_status='CLAIMED' AND updated_at < cutoff`；`Close` 等待该协程退出 | `ba2c3d8` | `internal/auditstore/async.go`、`internal/auditstore/mysql.go` | `internal/auditstore/claim_test.go`（`TestReapStaleClaimsDeletesOnlyExpiredClaimedRows`、`TestAsyncReapStaleClaimsUsesConfiguredThreshold`、`TestAsyncReaperLoopReapsUntilContextCanceled`） |
| M3 | 登录限流在 esb-web 反代后退化为按用户名全局限流 | `ESB_TRUSTED_PROXIES` 未设置/为空时默认信任回环代理 `127.0.0.1/32`、`::1/128`；`none` 关闭 `X-Forwarded-For` 采信；非法值回退回环默认；新增按用户名跨 IP 20 次/窗口与按 IP 跨用户名 50 次/窗口二级上限 | `11b3419` | `internal/admin/login_limiter.go` | `internal/admin/login_limiter_test.go`（`TestLoginLimiterFromEnvDefaultsToLoopbackTrustedProxies`、`TestLoginLimiterDefaultLoopbackTrustIsolatesReverseProxyClients`、`TestLoginLimiterGlobalUsernameCapBlocksDistributedSpray`、`TestLoginLimiterPerIPCapBlocksUsernameRotation`） |
| M4 | `PUT /api/accounts/{id}` 全量覆盖，省略 `enabled` 静默禁用 | `accountInput.Enabled` 改为 `*bool`：省略时更新继承原值、创建默认 `true`；`password` 留空保持原口令；仅密码/角色/停用等安全相关变更才撤销会话 | `e278eba` | `internal/admin/accounts_api.go` | `internal/admin/accounts_api_test.go`（`TestAccountUpdateOmittingEnabledKeepsAccountEnabledAndSignedIn`、`TestAccountUpdateExplicitDisableRevokesSessions`、`TestAccountUpdatePasswordChangeRevokesSessions`、`TestAccountCreationDefaultsEnabledWhenOmitted`） |
| M5 | 账号管理缺少“最后一个管理员”保护，可自锁 | PUT/DELETE 前置校验：最后一个启用的 admin 不可删除/停用/降级（409 `LAST_ADMIN`）；当前登录账号不可删除/停用/降级（409 `SELF_ACCOUNT`） | `9c5b9af` | `internal/admin/accounts_api.go` | `internal/admin/accounts_api_test.go`（`TestLastAdminProtectedFromDelete`、`TestLastAdminProtectedFromDisableAndDemotion`、`TestSelfAccountCannotBeDeletedDisabledOrDemoted`、`TestAdminCanDemoteAndDisableOtherAdmins`） |
| M6 | 运行时无口令强度校验；启动期开放模式检查命名失实 | 抽出 `ValidatePasswordStrength`（12–1024 字符、非弱口令表）供启动检查与 `buildAccount` 运行时共用；启动 finding `open_mode` 更名为 `no_admin_credentials` | `b69b183` | `internal/admin/accounts_api.go`、`internal/admin/security_policy.go` | `internal/admin/accounts_api_test.go`（`TestAccountWriteRejectsWeakPasswords`）；`internal/admin/security_policy_test.go`（`TestValidatePasswordStrength`、`TestCheckSecurityFlagsOverlongAdminPassword`） |
| M7 | SQLite 配置库迁移非原子，中途崩溃丢配置 | 迁移语句包进单个事务（`BeginTx`/`Commit`，失败回滚并拒绝启动）；`DROP TABLE IF EXISTS sys_system_migrated`；迁移前 `VACUUM INTO` 备份到 `<db>.pre-migration.bak`（已存在则加时间戳，不覆盖）；内存库/URI 跳过备份；提交后恢复外键并校验 | `91adb43` | `internal/configstore/sqlite.go` | `internal/configstore/sqlite_test.go`（`TestSQLiteSystemMigrationCreatesBackup`、`TestSQLiteSystemMigrationDoesNotOverwriteExistingBackup`、`TestSQLiteSystemMigrationFailureRollsBackAndRefusesStartup`） |
| M8 | `PurgeExpiredSessions` 从未被调用 | `esb-admin` 启动后台 `runSessionPurger`：启动即清理一次，此后每小时（`sessionPurgeInterval = time.Hour`）按 `time.Now().UnixMilli()` 清理，失败记 Warn，随进程上下文退出 | `1e8d58a` | `cmd/esb-admin/main.go` | `cmd/esb-admin/main_test.go`（`TestRunSessionPurgerPurgesAtStartupAndOnInterval`、`TestRunSessionPurgerLogsErrors`、`TestRunSessionPurgerNoOpsWithoutRepoOrInterval`） |
| M9 | `remember` 在热路径持写锁全表扫描，本地 dedup map 冗余且无界增长 | 删除本地 `dedup` map、`remember`、`DedupTTL`/`DedupCap` 配置及 `Insert` 中的写入；`ExistsSuccessfulRequest` 仅保留共享 MySQL 回查（供未实现 `RequestClaimer` 的仓储使用）；幂等完全由 `esb_request_claim` 承担，同时消除本地表内存无界增长 | `c0c02b8` | `internal/auditstore/async.go` | `internal/auditstore/async_test.go`（`TestAsyncExistsSuccessfulRequestSharedHitIsNotCachedLocally`） |
| M10 | `failureTick` 滑动窗口 O(n²)，高频失败内存暴涨 | 改用 60 × 1s 固定时间桶环形数组：`recordFailures` 只更新当前桶，`RecentFailures` 固定扫描 60 桶，记录与聚合均不随失败数增长 | `47ce8ea` | `internal/auditstore/async.go` | `internal/auditstore/async_test.go`（`TestRecentFailuresBucketsAggregateAndExpire`） |
| M11 | 优雅关闭时最后一批审计用已取消 ctx 必失败 | worker 的 `ctx.Done()` 分支 drain 时改用 `context.Background()` 刷盘，`flushBatch` 自带 5s 超时；`Close` 先 `cancel` 再等待 worker 与 reaper 退出 | `5345a93` | `internal/auditstore/async.go` | `internal/auditstore/async_test.go`（`TestAsyncCloseFlushesBufferedRecordsWithLiveContext`） |
| M12 | 内部重试与管理台重试无限流、无熔断、无尝试上限 | `Retry` 按租户键调用 `limiter.allow` 与 `breakers.allow/record`（响应 `<500` 记为成功），并限制 `AttemptNo < 5`（`maxRetryAttempts = 5`）；重试不再绕过弹性控制 | `4e46b64`（修复）、`696130c`（熔断拒绝补充测试） | `internal/syncproxy/retry.go`、`internal/syncproxy/breaker_test.go` | `internal/syncproxy/retry_test.go`（`TestRetryRateLimited`、`TestRetryCircuitBreaker`、`TestRetryCircuitCountsSub500AsSuccess`、`TestRetryAttemptCap`）；`internal/syncproxy/breaker_test.go`（`696130c` 调整的熔断断言） |
| M13 | 重试路径把内部错误原文回传管理台调用方 | 管理台重试失败统一返回 502 `RETRY_FAILED`（`message: retry failed`，附 `request_id`），细节写服务端日志；内部重试端点失败返回 502 `ESB_50201` `retry failed`；`HTTPRetryer` 不再拼接代理响应体，只保留状态码 | `0fb4f6f` | `internal/syncproxy/internal_retry.go`、`internal/admin/http_retryer.go`、`internal/admin/logs_api.go` | `internal/admin/logs_retry_test.go`（`TestLogsRetryHidesInternalErrorDetails`）；`internal/syncproxy/internal_retry_test.go`（`TestInternalRetryHandlerHidesInternalErrors`）；`internal/admin/http_retryer_test.go`（`TestHTTPRetryerErrorOmitsResponseBody`） |
| M14 | viewer 日志裁剪用黑名单，漏 `target_url`/`src_path`/`error_msg` | 改为白名单 `viewerAllowedLogFields`（`id`、`request_id`、`system_code`、`service_id`、`http_method`、`resp_status`、`esb_status`、`duration_ms`、`attempt_no`、`created_at`、`retry_of_request_id`），列表与详情均只返回白名单字段 | `ba86de7` | `internal/admin/logs_api.go` | `internal/admin/logs_role_test.go`（`TestViewerLogPayloadIgnoresTopologyAndErrors`） |
| M15 | 入站 HMAC 签名未覆盖 HTTP 方法、路径与 Query | 规范串改为按 `\n` 依次拼接 `method`、`request_id`、`system_code`、`service_id`、`timestamp`、请求路径、排序编码后的 Query（`r.URL.Query().Encode()`），最后接原始请求体；签名不再能被换方法或附加 Query 重放 | `2c01b1b` | `internal/syncproxy/inbound_auth.go`、`internal/syncproxy/handler.go` | `internal/syncproxy/inbound_auth_test.go`（`TestInboundSignatureBindsMethodPathAndCanonicalQuery`、`TestInboundAuthKeyDerivationAndEnv`） |
| M16 | 数据面 `/metrics` 无鉴权且暴露内部拓扑 | `esb-proxy` 新增 `newMetricsHandler`：回环 `RemoteAddr` 直接放行；否则需 `ESB_METRICS_TOKEN`（`X-Metrics-Token` 或 `Authorization: Bearer`，常量时间比较），否则 403 `FORBIDDEN`；`/healthz*` 保持无鉴权 | `15d66e0` | `cmd/esb-proxy/main.go` | `cmd/esb-proxy/main_test.go`（`TestMetricsAllowsLoopbackWithoutToken`、`TestMetricsRejectsRemoteWithoutToken`、`TestMetricsTokenAuthentication`、`TestMetricsAuthDoesNotAffectHealthEndpoints`、`TestLoadConfigReadsMetricsToken`） |
| M17 | OTel span 名与属性使用未校验输入，基数爆炸 | span 名固定为 `Esb/Service`；`esb.system_code` 仅在 `safeSpanSystemCode` 通过（≤128、仅 `[A-Za-z0-9._-]`）时附加；`request_id`/`service_id` 截断到 128 字符 | `38d81a5` | `internal/syncproxy/trace.go` | `internal/syncproxy/trace_test.go`（`TestSafeSpanSystemCode`、`TestStartServiceSpanUsesFixedNameAndSanitizesAttributes`、`TestServeHTTPSpanIgnoresUnsafePathSystemCode`） |

## 3. 低危 P2（17/17）

| 编号 | 原问题 | 修复要点 | 提交 | 主要文件 | 测试 |
|---|---|---|---|---|---|
| L1 | 全仓库无安全响应头 | `esb-web` 与 `esb-admin` 所有响应统一加 `X-Content-Type-Options: nosniff`、`X-Frame-Options: DENY`、`Referrer-Policy: no-referrer`、`Content-Security-Policy`；`r.TLS != nil` 时加 `Strict-Transport-Security`；`esb-admin` 的健康检查路由同样经 `SecurityHeaders` 包装 | `704bcad`（admin API 与 web）、`0668e19`（admin 健康路由补齐） | `cmd/esb-web/main.go`、`internal/admin/handler.go`、`cmd/esb-admin/main.go` | `cmd/esb-web/main_test.go`（`TestWebSecurityHeadersOnAllResponses`）；`internal/admin/handler_test.go`（`TestAdminSecurityHeadersOnAllResponses`） |
| L2 | `serviceTimeout` 在 `MaxTimeoutMS<=0` 时返回 0 立即超时 | `maxMS <= 0` 回退 30000；`serviceMS <= 0` 回退 10000 后再按上限截断 | `9d817e7` | `internal/syncproxy/handler.go` | `internal/syncproxy/handler_test.go`（`TestServiceTimeoutDefaultsMaxWhenUnset`） |
| L3 | `statusRecorder` 未实现 Flusher/Hijacker 且 4xx/5xx span 仍标 OK | 实现 `Unwrap`/`Flush`/`Hijack`；`TraceMiddleware` 在 `status >= 400` 时以 `HTTP_ERROR` 标记 span 为 Error | `42fe542` | `internal/syncproxy/trace.go` | `internal/syncproxy/trace_test.go`（`TestStatusRecorderSupportsUnwrapFlushAndHijack`、`TestTraceMiddlewareMarksHTTPErrors`） |
| L4 | `countingExporter` 静默丢 span 不可见 | 导出失败时除 `esb_otel_export_failure_total` 外累加丢弃 span 数（`DroppedSpanCount`），经 `esb_otel_dropped_spans_total` 与 `/healthz/ready` 的 `otel_dropped_spans` 暴露并置 `degraded`；导出器仍按设计返回 nil、不重试（见 §7） | `3b82252`（计入丢弃 span）、`2fa0e6e`（指标与 ready 接线） | `internal/syncproxy/trace.go`、`internal/syncproxy/metrics.go`、`internal/syncproxy/health.go` | `internal/syncproxy/trace_test.go`（`TestDroppedSpansAreCountedOnExportFailure`） |
| L5 | `HTTPRetryer` 的 client 未限制重定向，`X-Internal-Token` 可能被带走 | `http.Client.CheckRedirect` 返回 `http.ErrUseLastResponse`，不跟随任何重定向 | `ca6021d` | `internal/admin/http_retryer.go` | `internal/admin/http_retryer_test.go`（`TestHTTPRetryerDoesNotFollowRedirects`） |
| L6 | 幂等 fail-open 缺可观测性 | 新增 `esb_dedup_fallback_total`（仅在注册 `SetDedupFallbackSource` 后输出）；`/healthz/ready` 增加 `dedup_fallbacks`，`>0` 时 `degraded=true` | `1a9b91b`（指标与 ready 字段）、`2fa0e6e`（`esb-proxy` 注册 `asyncStore.DedupFallbacks`） | `internal/syncproxy/metrics.go`、`internal/syncproxy/health.go`、`cmd/esb-proxy/main.go` | `internal/syncproxy/metrics_test.go`（`TestWritePrometheusEmitsDedupFallbackTotalWhenSourceSet`）；`internal/syncproxy/health_test.go`（`TestProxyReadyExposesDedupFallbacksAndDegrades`） |
| L7 | 熔断器 `results` 无界 + HalfOpen 提前闭合 | Closed 统计改为 60 个固定时间桶（按 `Window/60` 分桶），内存与样本数无关；HalfOpen 仅在 `probesDone >= cfg.Probes` 时闭合 | `374e742` | `internal/retry/circuit_breaker.go` | `internal/retry/circuit_breaker_test.go`（`TestCircuitBreakerHalfOpenClosesOnlyAfterAllProbes`、`TestCircuitBreakerHalfOpenProbeDoesNotSkipRemainingProbes`、`TestCircuitBreakerWindowIsTimeBucketedAndBounded`） |
| L8 | `password.Verify` 对畸形哈希返回 true，且 rounds 无上限 | 校验 `rounds` 在 `1..10_000_000`、盐长度在 `8..1024` 字节、派生密钥长度必须为 32 字节，任一不满足返回 false | `9559ff8` | `pkg/password/password.go` | `pkg/password/password_test.go`（`TestVerifyRejectsForgedOrOutOfRangeParameters`） |
| L9 | `validSystem` 允许 `.`/`..` 导致系统永不可调用 | `validSystem` 显式拒绝 `.` 与 `..`（并保持 1–128 字符、受限字符集） | `4419303` | `internal/admin/systems_api.go` | `internal/admin/systems_validation_test.go`（`TestValidSystemRejectsDotPathSegments`） |
| L10 | transform 规则前缀覆盖会静默丢字段 | `validService` 校验阶段拒绝“一个来源路径是另一个来源路径前缀”的规则 | `11308ef` | `internal/admin/services_api.go` | `internal/admin/services_validation_test.go`（`TestValidServiceRejectsTransformSourcePrefixConflicts`） |
| L11 | transform JSON 输出转义 `<`/`>`/`&` | `transformJSON` 改用 `json.Encoder` + `SetEscapeHTML(false)` 输出 | `f157383` | `internal/syncproxy/transform.go` | `internal/syncproxy/transform_test.go`（`TestTransformJSONDoesNotEscapeHTMLCharacters`） |
| L12 | admin 侧 SSRF 校验弱于 proxy 侧 | 新增共享包 `pkg/netguard`（`IsPublicIP`、`ValidateHost`），admin 服务校验与 proxy `validateTarget` 共同复用 | `5fd5d7c` | `pkg/netguard/netguard.go`、`internal/admin/services_api.go`、`internal/syncproxy/validate.go` | `pkg/netguard/netguard_test.go`（`TestIsPublicIP`、`TestValidateHost`）；`internal/admin/services_ssrf_test.go`（`TestValidServiceSSRFMatchesProxyPolicy`） |
| L13 | 默认敏感头不含 `X-ESB-Signature`/`X-Internal-Token` | `defaultSensitiveHeaders` 增补 `X-ESB-Signature`、`X-Internal-Token`、`X-Admin-Token`（审计时掩码为 `***`） | `75b0ded` | `internal/syncproxy/config.go` | `internal/syncproxy/masking_test.go`（`TestDefaultSensitiveHeadersMaskSignatureAndInternalTokens`、`TestServeHTTPMasksSignatureAndInternalTokensInAudit`） |
| L14 | 管理操作无审计留痕 | SQLite 新增 `sys_admin_audit` 表（`actor`、`role`、`action`、`target_type`、`target_id`、`detail`、`created_at`）及索引；`pkg/esb` 新增 `AdminAuditEntry`/`AdminAuditRepo`；管理面 `auditAdmin` 尽力而为记录 `account.*`、`system.*`、`service.*`、`log.retry` | `030e993` | `pkg/esb/admin_audit.go`、`internal/configstore/sqlite.go`、`internal/admin/{handler,accounts_api,systems_api,services_api,logs_api}.go` | `internal/admin/admin_audit_test.go`（`TestAdminMutationsWriteAdminAudit`） |
| L15 | esb-admin / esb-web 无 `WriteTimeout` | `esb-admin` 与 `esb-web` 均设置 `WriteTimeout: 60s`（高于重试路径 30s 客户端超时）；`esb-proxy` 写超时为转发超时 + 5s（既有） | `c44f799`（web）、`880bb7c`（admin） | `cmd/esb-web/main.go`、`cmd/esb-admin/main.go` | `cmd/esb-web/main_test.go`（`TestNewWebServerWriteTimeout`）；`cmd/esb-admin/main_test.go`（`TestAdminServerHasWriteTimeoutAboveRetryTimeout`） |
| L16 | `PermissionDashboardRead` 是死权限 | 从 `pkg/esb` 权限集合、角色权限与前端类型中移除 `dashboard:read`；概览页路由与导航改由 `logs:read` 控制 | `d474767` | `pkg/esb/account.go`、`web/src/App.vue`、`web/src/api/types.ts`、`web/src/router/index.ts` | 无 Go 单测（前端权限常量与路由 meta 调整） |
| L17 | secretbox v2 未用 AAD，密文可被改标 `kid` | v2 封装使用 AAD `openesb:v2:<kid>` 并绑定主密钥 `kid`；打开时按 `kid` 定位密钥并以同一 AAD 校验；兼容旧的无 AAD v2 密文（仍须按原 `kid` 查找，先用 AAD 尝试、失败再无 AAD 解一次） | `399490d` | `pkg/secretbox/keyring.go` | `pkg/secretbox/keyring_test.go`（`TestKeyringV2BindsKeyIDAsAAD`、`TestKeyringV2AcceptsLegacyCiphertextWithoutAAD`） |

## 4. 补充加固 S1–S3

| 编号 | 问题来源 | 修复要点 | 提交 | 主要文件 | 测试 |
|---|---|---|---|---|---|
| S1 | 默认透传把头部的调用方 `Authorization`/`Cookie` 等凭据转发给下游，扩大凭据泄露面 | 新增 `blockedDefaultOutboundHeaders`（`authorization`、`cookie`、`x-api-key`、`x-auth-token`、`x-csrf-token`、`proxy-authorization`）；部署级与服务级白名单均为空时仍透传普通头，但凭据头默认不转发，只有显式列入任一白名单才放行；`X-ESB-*`、逐跳头、`baggage` 仍始终拒绝 | `a5a470f` | `internal/syncproxy/forward.go` | `internal/syncproxy/forward_test.go`（`TestCredentialHeadersAreNotForwardedByDefault`、`TestCredentialsAreWithheldFromUpstreamWithoutAllowlist`、`TestExplicitAllowlistPermitsCredentialHeader`） |
| S2 | 配置了 `ESB_DATA_AUTH_SECRET` 却未设 `ESB_DATA_AUTH_REQUIRED` 时校验被静默关闭 | `DataAuthConfigFromEnv` 用 `parseEnvBool("ESB_DATA_AUTH_REQUIRED", secret != "")`：未设置/为空时按是否配置密钥推导，显式 `true`/`false` 优先 | `125dae4` | `internal/syncproxy/inbound_auth.go` | `internal/syncproxy/inbound_auth_test.go`（`TestDataAuthConfigFromEnvInfersRequiredFromSecret`、`TestInboundAuthKeyDerivationAndEnv`） |
| S3 | `deploy.ps1` 默认 `ESB_ADMIN_ADDR=:8081` 与 0.x 收敛不一致；空 DSN 只告警不失败 | 脚本默认 `ESB_ADMIN_ADDR=127.0.0.1:8081`、`ESB_TRUSTED_PROXIES=127.0.0.1,::1`；`ESB_MYSQL_DSN` 为空且 `ESB_ALLOW_NO_AUDIT` 不为 `true` 时直接失败 | `5f06f76` | `scripts/deploy.ps1` | 无 Go 单测（PowerShell 脚本默认值与失败分支） |

## 5. 行为变更与升级影响

以下变更会改变线上行为，README 的「升级与迁移说明 / Upgrade & Migration Notes」已同步：

1. **入站 HMAC 规范串不兼容旧签名**（M15 + S2）：调用方必须把方法、路径、排序 Query 纳入签名；配置密钥即默认强制校验。
2. **含脱敏 `***` 的记录拒绝重试**（H2 + H3，409 `RETRY_NOT_ALLOWED`）：此前会把占位符写入上游；重试审计记录同步脱敏。
3. **重试计入限流、熔断与 5 次尝试上限**（M12）：不再绕过弹性控制。
4. **调用方凭据头默认不透传**（S1）：需要在服务 `pass_through_headers` 显式声明。
5. **审计 Query 参数脱敏与默认敏感头扩充**（H3 + L13）：新记录生效，历史记录不变。
6. **审计库列宽自动迁移**（H4）：`esb_request_claim.system_code` 扩至 `VARCHAR(128)`，需要 `ALTER` 权限或提前手工迁移。
7. **管理面变更**：移除 `dashboard:read`（L16）；账号 PUT 省略 `enabled` 继承原值、仅安全相关变更撤销会话（M4）；最后管理员/自身账号 409 保护（M5）；运行口令强度 12–1024 且非弱口令（M6）；登录限流默认信任回环代理并新增全局用户名/IP 上限（M3）；过期会话每小时清理（M8）；`sys_admin_audit` 管理审计（L14）。
8. **`/metrics` 访问收敛**（M16）：非回环采集需 `ESB_METRICS_TOKEN`。
9. **错误文案收敛**（M13）：管理 API 不再回传内部细节。
10. **响应头/超时/角色裁剪**（L1、L15、M14）；`viewer` 日志详情仅白名单字段。
11. **SQLite 迁移更安全**（M7）：事务 + `VACUUM INTO` 备份，失败拒绝启动。

## 6. 验证与集成说明

- 单元测试：各修复提交均随附测试，测试文件与用例见 §1–§4；文档定稿时在工作区执行 `go test ./internal/... ./pkg/... ./cmd/...`，结果：全部包通过（`internal/admin`、`internal/auditstore`、`internal/configstore`、`internal/dispatcher`、`internal/forwarder`、`internal/gateway`、`internal/queue`、`internal/retry`、`internal/syncproxy`、`pkg/netguard`、`pkg/password`、`pkg/secretbox`、`cmd/esb-admin`、`cmd/esb-proxy`、`cmd/esb-web`、`cmd/forwardmq` 均为 `ok`；`internal/observability`、`pkg/contract`、`pkg/esb` 无测试文件）。

- 集成收尾提交（文档定稿前合入修复分支，已计入 47 个非合并提交）：
  - `030e993` **L14 管理审计**：新增 `pkg/esb/admin_audit.go`、`internal/admin/admin_audit_test.go`；修改 `internal/admin/{handler,accounts_api,systems_api,services_api,logs_api}.go` 与 `internal/configstore/sqlite.go`（`sys_admin_audit` 建表与读写）。
  - `2fa0e6e` **L4/L6 指标接线**：`cmd/esb-proxy/main.go` 注册 `SetDedupFallbackSource(asyncStore.DedupFallbacks)`；`internal/syncproxy/metrics.go` 输出 `esb_otel_dropped_spans_total`；`internal/syncproxy/health.go` 在 ready 中输出 `otel_dropped_spans` 并参与 `degraded`。
  - `0668e19` **L1 补齐**：`cmd/esb-admin/main.go` 用 `admin.SecurityHeaders` 包装健康检查路由，使 `/healthz*` 也带安全响应头。
  - `696130c` **M12 测试补齐**：原 `TestManualRetryBypassesCircuitBreaker` 改为 `TestManualRetryRespectsCircuitBreaker`，断言熔断打开时手动重试被拒绝。
  - 本次文档提交仅收录 `README.md`、`README_EN.md`、`docs/tests/audit-fixes-v1.0.md`、`docs/tests/code-audit-v1.0.md`。

## 7. 已知局限与未覆盖

- **v1 异步基线未改动**：`cmd/forwardmq`、`internal/gateway`、`internal/queue`、`internal/dispatcher`、`internal/forwarder` 不参与同步主链路，本轮未做功能修改；仅 `internal/retry/circuit_breaker.go` 因被主链路熔断器复用而按 L7 加固。审计报告 §9.3 的“v1 基线仅粗扫”局限仍然成立。
- **L4 只做观测**：`countingExporter.ExportSpans` 仍按设计返回 `nil`、不重试不阻塞转发；新增的只是丢弃 span 计数（`esb_otel_dropped_spans_total` 与 ready `otel_dropped_spans`），未引入重试队列或本地缓冲。
- **M16 范围**：仅 `/metrics` 收敛；`/healthz*` 按设计保持无鉴权；`/metrics` 未对 `system`/`service` 标签做哈希或降采样（审计中的可选项未实施）。
- **H3 过度掩码**：`maskAuditParams`/`maskRetryParams` 复用 `matchesAuditMaskField` 的大小写不敏感子串匹配，`tokenizer` 之类键名会被一并掩码（审计报告已注记，本轮未改为精确匹配）。
- **H2 采用方案 B**：未实现加密保存原始报文的 `req_body_sealed` 方案 A；含敏感字段的记录不可重试，需要重放的业务应依赖上游幂等或调整 `ESB_AUDIT_MASK_FIELDS`。
- **L14 为尽力而为**：管理审计写失败只记 Warn 日志、不阻断管理操作；当前仅写入 SQLite `sys_admin_audit`，未提供查询 API/界面，也未覆盖登录/登出事件。
- **M3 限流为进程内固定窗口**：计数保存在 `esb-admin` 进程内存（默认单实例部署）；多实例部署不共享计数，且未实现滑动窗口或指数退避。
- **M12 重试仍生成新 `request_id`**：本轮补齐限流、熔断与 5 次尝试上限，重试不参与 `esb_request_claim` 幂等的语义未改变。
- **M6/M7 边界**：启动期 `ESB_SECURITY_POLICY` 默认仍为 `warn`（未把弱口令项默认改为 `fail`）；SQLite 备份依赖 `VACUUM INTO`，内存库与 `file:` URI 跳过备份。
- **S1 部署级白名单**：`HandlerConfig.PassThroughHeaders` 暂无环境变量入口，实际部署通过服务 `pass_through_headers` 声明。
- **L1/L16 前端边界**：前端 token 仍存放于 `localStorage`，本轮仅补响应头纵深；`dashboard:read` 移除依赖管理台前端与后端同步升级，旧前端构建可能仍引用该权限字符串。
- **未做真库复现与依赖审计**：本轮以单元测试覆盖修复，未新增真 MySQL 复现场景验证 H1/H2/H4 的修复前后对比；审计报告 §9.3 提到的依赖供应链 CVE 核对仍未执行。

## 8. 变更记录

| 版本 | 日期 | 变更 |
|---|---|---|
| v1.0 | 2026-12-27 | 首次发布：对照审计 v1.0 的 38 条发现与补充加固 S1–S3，记录提交、文件、测试、行为变更与剩余局限 |
