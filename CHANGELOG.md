# Changelog

本项目遵循 [Keep a Changelog](https://keepachangelog.com/zh-CN/1.1.0/) 风格，版本号遵循 SemVer 0.x（核心契约仍在演进，跨版本升级请阅读 README「升级与迁移说明」）。

## [v0.5.0] - 2026-12-31

首个正式打标签的发布。以同步转发主链路（esb-proxy / esb-admin / esb-web）为稳定核心，异步 WAL 队列基线保留于 `cmd/forwardmq`。

### Security & Hardening

- 全量代码审计 v1.0 的 38 条发现修复（H1–H4 / M1–M17 / L1–L17）与补充加固 S1–S3，对照见 `docs/tests/audit-fixes-v1.0.md`。
- 服务级透传白名单与全局白名单取交集；全局白名单经 `ESB_PASS_THROUGH_HEADERS` 接线（PR #32）。
- 审计 `error_msg` 三级截断（赋值点 512 rune + 写入层兜底）；`X-ESB-*` 头拒绝非法 UTF-8、控制字符与四字节 rune（PR #32）。
- 重试脱敏判定与当前 `AuditMaskFields` 配置解耦：任一字段值恰为 `***` 即拒绝重试（PR #32）。
- 登录凭据长度上限（username ≤128 / password ≤1024，进限流器前拒绝）；最后管理员保护改为 SQLite 单事务原子判定（PR #32）。
- 数据面入站 query 表示统一：不可解析 query 一律 400 拒收，HMAC 签名、审计与上游转发共享同一解析结果（PR #33）。
- 幂等降级查询补充系统维度（PR #33）。
- SSRF 基线主机策略（loopback/`.local`/云元数据黑名单与私网 literal IP 校验）恒定生效，不再受 `ESB_STRICT_SSRF` 开关影响（PR #33）。
- 路由目标 `target_url` 与凭据类透传头的设置/变更收归管理员角色；管理审计记录 `target_url` 变更前后值（PR #33）。

### Added

- 管理台 RBAC（管理员/运维/只读）与管理审计 `sys_admin_audit`。
- 下游凭据 AES-GCM 加密存储（secretbox + keyring，支持密钥轮换 `ESB_CREDENTIAL_KEYS`）。
- 数据面入站 HMAC 认证（`ESB_DATA_AUTH_SECRET`，按系统派生密钥）；可选 TLS（proxy/web）。
- 限流、熔断（按 系统/服务 维度）、幂等 claim（`esb_request_claim`）与 claim reaper。
- 可观测性：OpenTelemetry trace、Prometheus `/metrics`（回环或 `ESB_METRICS_TOKEN`）、live/ready 探针、登录限流（可信代理感知）。
- 部署物：PowerShell 一键部署（Windows）、容器 compose、systemd 单元、Linux 部署脚本、Prometheus 告警与 Grafana 面板模板、SLO 模板。
- 审计保留期：`ESB_AUDIT_RETENTION_DAYS`（调用日志）、`ESB_CLAIM_RETENTION_DAYS`（幂等成功行）、`ESB_ADMIN_AUDIT_RETENTION_DAYS`（管理审计），默认全部关闭（PR #34）。

### Changed

- `esb_call_log` 在 schema ensure 阶段自动从 MyISAM 迁移至 InnoDB 并转换为 utf8mb4；幂等执行，失败不阻断启动（PR #34）。大表首次升级会锁表重建，请在低峰执行。
- Go 基线升至 1.26；清理 11 项可达依赖漏洞。

### Compatibility

- `ESB_STRICT_SSRF=false` 不再放行 loopback/元数据目标（有意为之）。
- 运维角色不再能创建服务或变更路由目标 / 凭据透传头（管理员专属）。
- 内部重试仅接受共享内部令牌；目标始终取自服务配置。
