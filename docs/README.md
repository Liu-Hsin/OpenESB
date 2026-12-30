# OpenESB 文档索引

## 目录结构

| 目录 | 用途 |
|---|---|
| `overview/` | 项目介绍与技术白皮书（结构、原理、实现、部署、服务管理、运维实施） |
| `requirements/` | 需求文档（业务目标、契约、功能清单、验收标准） |
| `development/` | 开发文档（架构设计、开发任务书、改造路线图；历史归档） |
| `operations/` | 运维模板与 SLO 文档（服务等级目标、错误预算、降级口径） |
| `tests/` | 测试文档（端到端测试报告、自检报告、单元测试文档、代码审计与漏洞扫描） |

## 文档版本规范

1. **只增不改**：后续新需求、新设计、新测试一律**新建文档**，不直接修改或覆盖已有版本文件，保证历史可追溯。
2. **命名格式**：`<主题>-vX.Y.md`，其中 `vX.Y` 为文档版本号（与代码版本可不同步递增）。
   - 例：`requirements-v2.0.md`、`requirements-v3.0.md`、`e2e-p0-full-flow-v1.0.md`
3. **归类规则**：新需求进 `requirements/`，开发/设计/任务书进 `development/`，运维 SLO 与运行规范进 `operations/`，测试/自检/压测/审计/漏洞扫描进 `tests/`，总览性介绍进 `overview/`。
4. **交叉引用**：文档中引用其他文档时使用相对仓库根路径（如 `docs/requirements/requirements-v3.0.md`），并带版本号。

## 当前文档清单

### 项目总览 `overview/`
- [project-overview-v1.0.md](overview/project-overview-v1.0.md) — **项目介绍与技术白皮书（v1.0）**：项目结构、工作原理、代码实现、项目部署、服务管理、运维实施、已知局限

### 需求文档 `requirements/`
- [requirements-v3.0.md](requirements/requirements-v3.0.md) — **当前完整需求文档（v3.0）**：按能力域组织，纳入 L1 P0/P1、评审修复与审计 v1.0 修复后的现状（取代 v2.0）
- [requirements-v2.0.md](requirements/requirements-v2.0.md) — 历史需求文档（v2.0，保留归档）

### 开发文档 `development/`
- [l2-roadmap-v1.0.md](development/l2-roadmap-v1.0.md) — L2 生产交付与治理路线图（v1.0，P0/P1/P2）
- [l2-p0-delivery-dev-v1.0.md](development/l2-p0-delivery-dev-v1.0.md) — L2-P0 任务书：交付与监控（v1.0）
- [l2-p0-diagnostics-dev-v1.0.md](development/l2-p0-diagnostics-dev-v1.0.md) — L2-P0 任务书：错误可诊断性（v1.0）
- [l2-p1-governance-perf-dev-v1.0.md](development/l2-p1-governance-perf-dev-v1.0.md) — L2-P1 任务书：治理与性能（v1.0）
- [l2-p2-engineering-dev-v1.0.md](development/l2-p2-engineering-dev-v1.0.md) — L2-P2 任务书：工程规范化（v1.0）
- [module-name-assessment-v1.0.md](development/module-name-assessment-v1.0.md) — `go.mod` 模块名改名影响评估（v1.0，推荐方案 A 保持现状）
- [agent-a-dev-v2.0.md](development/agent-a-dev-v2.0.md) — 同步转发引擎开发文档（历史）
- [agent-b-dev-v2.0.md](development/agent-b-dev-v2.0.md) — 双库与管理 API 开发文档（历史）
- [agent-c-dev-v2.0.md](development/agent-c-dev-v2.0.md) — Vue 管理界面开发文档（历史）
- [l1-roadmap-v1.0.md](development/l1-roadmap-v1.0.md) — L1 生产级一流改造路线图（设计稿）
- [l1-agent-a-dev-v1.0.md](development/l1-agent-a-dev-v1.0.md) — L1 任务书（限流 + 熔断，历史）
- [l1-agent-b-dev-v1.0.md](development/l1-agent-b-dev-v1.0.md) — L1 任务书（共享幂等，历史）
- [l1-p1-hardening-v1.0.md](development/l1-p1-hardening-v1.0.md) — L1 P1 加固方案（可观测性与安全）

### 运维文档 `operations/`
- [slo-v1.0.md](operations/slo-v1.0.md) — OpenESB 服务等级目标（SLI、目标值、错误预算、告警对应与降级口径）
- [audit-retention-v1.0.md](operations/audit-retention-v1.0.md) — `esb_call_log` 审计保留期与 JSONL 归档运维手册（v1.0）

### 测试文档 `tests/`
- [e2e-l2-p1-p2-integration-v1.0.md](tests/e2e-l2-p1-p2-integration-v1.0.md) — L2-P1/P2 集成与全量回归测试报告（v1.0）
- [security-scan-l2-p1-p2-v1.0.md](tests/security-scan-l2-p1-p2-v1.0.md) — L2-P1/P2 漏洞与缺陷扫描报告（v1.0，含 `\u` 转义脱敏绕过与建表引擎修复）
- [perf-l2-p1-baseline-v1.0.md](tests/perf-l2-p1-baseline-v1.0.md) — L2-P1 500 并发性能复测、CPU profile 与优化基线（v1.0）
- [unit-l2-p1-audit-retention-v1.0.md](tests/unit-l2-p1-audit-retention-v1.0.md) — 审计保留期归档单元测试文档（v1.0）
- [unit-l2-p1-admin-audit-v1.0.md](tests/unit-l2-p1-admin-audit-v1.0.md) — 管理审计查询、登录/登出事件与界面单元测试文档（v1.0）
- [unit-l2-p2-ci-gates-v1.0.md](tests/unit-l2-p2-ci-gates-v1.0.md) — CI 覆盖率门槛与 govulncheck 步骤验证文档（v1.0）
- [unit-l2-p2-module-assessment-v1.0.md](tests/unit-l2-p2-module-assessment-v1.0.md) — 模块名引用统计与评估核对文档（v1.0）
- [unit-l2-p2-masking-audit-flag-v1.0.md](tests/unit-l2-p2-masking-audit-flag-v1.0.md) — 脱敏边界与 `ESB_ALLOW_NO_AUDIT` 提示单元测试文档（v1.0）
- [l2-p2-mysql-verification-v1.0.md](tests/l2-p2-mysql-verification-v1.0.md) — MySQL 临时表并发唯一约束与字符集非破坏验证报告（v1.0）
- [e2e-l2-p0-integration-v1.0.md](tests/e2e-l2-p0-integration-v1.0.md) — L2-P0 集成与全量回归测试报告（v1.0，含实机验收清单）
- [security-scan-l2-p0-v1.0.md](tests/security-scan-l2-p0-v1.0.md) — L2-P0 漏洞与缺陷扫描报告（v1.0，含 govulncheck 11 条可达漏洞与 4 处集成修复）
- [unit-dependency-upgrade-v1.0.md](tests/unit-dependency-upgrade-v1.0.md) — 依赖漏洞清零与 Go 1.26 基线升级回归报告（v1.0）
- [unit-l2-p0-container-v1.0.md](tests/unit-l2-p0-container-v1.0.md) — L2-P0 容器化静态验证文档
- [unit-l2-p0-linux-deploy-v1.0.md](tests/unit-l2-p0-linux-deploy-v1.0.md) — L2-P0 Linux 交付静态验证文档
- [unit-l2-p0-observability-v1.0.md](tests/unit-l2-p0-observability-v1.0.md) — L2-P0 告警/看板/SLO 静态验证文档
- [unit-l2-p0-logs-diagnostics-v1.0.md](tests/unit-l2-p0-logs-diagnostics-v1.0.md) — `/api/logs` 查询失败诊断单元测试文档
- [unit-l2-p0-service-credential-error-v1.0.md](tests/unit-l2-p0-service-credential-error-v1.0.md) — 服务保存凭据加密器错误细分单元测试文档
- [audit-fixes-v1.0.md](tests/audit-fixes-v1.0.md) — 审计 v1.0 修复对照报告（H1–H4 / M1–M17 / L1–L17 与补充项 S1–S3）
- [code-audit-v1.0.md](tests/code-audit-v1.0.md) — 全项目代码审计报告 v1.0（基线 `8a6babf`，38 条发现）
- [e2e-review-batches123-regression-v1.0.md](tests/e2e-review-batches123-regression-v1.0.md) — 评审修复第一至三批真库回归报告
- [e2e-p1-full-regression-v1.0.md](tests/e2e-p1-full-regression-v1.0.md) — L1 P1 真库全流程回归测试报告
- [e2e-p0-full-flow-v1.0.md](tests/e2e-p0-full-flow-v1.0.md) — L1 P0 真库全流程端到端测试报告
- [review-issues-v2.0.md](tests/review-issues-v2.0.md) — 外部评审待修问题清单 v2.0
- [v2-self-check-v2.1.md](tests/v2-self-check-v2.1.md) — v2 自检、500 并发压测基线与已知缺口
- [unit-fix-v01-internal-retry-v1.0.md](tests/unit-fix-v01-internal-retry-v1.0.md) — V-01 内部重试端点未授权访问与目标地址注入修复单测报告
- [unit-fix-a01-inbound-auth-v1.0.md](tests/unit-fix-a01-inbound-auth-v1.0.md) — 入站 HMAC 认证单元测试文档
- [unit-fix-a02-tls-v1.0.md](tests/unit-fix-a02-tls-v1.0.md) — 三进程可选 TLS 单元测试文档
- [unit-fix-a03-audit-fail-closed-v1.0.md](tests/unit-fix-a03-audit-fail-closed-v1.0.md) — 审计 DSN 必填与降级单元测试文档
- [unit-fix-b01-login-timing-v1.0.md](tests/unit-fix-b01-login-timing-v1.0.md) — 登录计时均衡单元测试文档
- [unit-fix-b02-audit-masking-v1.0.md](tests/unit-fix-b02-audit-masking-v1.0.md) — 审计脱敏与角色裁剪单元测试文档
- [unit-fix-b03-request-claim-v1.0.md](tests/unit-fix-b03-request-claim-v1.0.md) — 原子请求占位单元测试文档
- [unit-fix-b04-truncated-response-v1.0.md](tests/unit-fix-b04-truncated-response-v1.0.md) — 截断响应处理单元测试文档
- [unit-fix-b05-close-open-mode-v1.0.md](tests/unit-fix-b05-close-open-mode-v1.0.md) — 关闭管理面开放模式单元测试文档
- [unit-fix-c01-merge-query-v1.0.md](tests/unit-fix-c01-merge-query-v1.0.md) — Query 合并优先级单元测试文档
- [unit-fix-n01-ready-audit-window-v1.0.md](tests/unit-fix-n01-ready-audit-window-v1.0.md) — 就绪检查审计失败窗口单元测试文档
- [unit-fix-n02-otel-export-visibility-v1.0.md](tests/unit-fix-n02-otel-export-visibility-v1.0.md) — OTel 导出失败可观测单元测试文档
- [unit-fix-n05-sampling-policy-v1.0.md](tests/unit-fix-n05-sampling-policy-v1.0.md) — 本地采样策略单元测试文档
- [unit-fix-n06-baggage-whitelist-v1.0.md](tests/unit-fix-n06-baggage-whitelist-v1.0.md) — baggage 禁止透传单元测试文档
- [unit-p1-a1-health-v1.0.md](tests/unit-p1-a1-health-v1.0.md) — P1 live/ready 健康检查单元测试文档
- [unit-p1-a2-correlation-v1.0.md](tests/unit-p1-a2-correlation-v1.0.md) — request_id/trace 关联单元测试文档
- [unit-p1-a3-otel-v1.0.md](tests/unit-p1-a3-otel-v1.0.md) — OTel trace 单元测试文档
- [unit-p1-b1-session-hash-v1.0.md](tests/unit-p1-b1-session-hash-v1.0.md) — 会话令牌哈希单元测试文档
- [unit-p1-b2-login-limit-v1.0.md](tests/unit-p1-b2-login-limit-v1.0.md) — 登录限流单元测试文档
- [unit-p1-b3-keyring-v1.0.md](tests/unit-p1-b3-keyring-v1.0.md) — 凭据密钥环单元测试文档
- [unit-p1-b4-security-policy-v1.0.md](tests/unit-p1-b4-security-policy-v1.0.md) — 启动期安全策略单元测试文档
- [fix-d04-n09-readme-notes-v1.0.md](tests/fix-d04-n09-readme-notes-v1.0.md) — README 口径与升级说明核对清单
- [agent-a-selfcheck-v1.0.md](tests/agent-a-selfcheck-v1.0.md) — v1 异步队列阶段自检（历史）
- [agent-b-self-check-v1.0.md](tests/agent-b-self-check-v1.0.md) — v1 存储自检（历史）
- [agent-b-esb-v2-self-check-v2.0.md](tests/agent-b-esb-v2-self-check-v2.0.md) — v2 存储与管理 API 自检（历史）

---

English README: [../README_EN.md](../README_EN.md)
