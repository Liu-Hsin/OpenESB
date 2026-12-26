# OpenESB L1 P1 真库全流程回归测试报告（v1.0）

> 测试日期：2026-12-27 · 基线分支：`docs/l1-p1-integration`（含 P0 合流与 P1 七个小项）
> 前置报告：`docs/tests/e2e-p0-full-flow-v1.0.md` · 设计图纸：`docs/development/l1-p1-hardening-v1.0.md`
> 结论：**全部通过**，测试数据库与辅助工具已清理还原。

## 1. 测试目标与范围

在真实 MySQL `TestOpenESB` 上回归 P0 的 13 项核心能力，并逐项验收 P1 新增的 G3（可观测性契约）与 G4（安全加固），确认三进程合流后无回退、无冲突。

| 阶段 | 覆盖内容 |
|---|---|
| 阶段 1 | P0 主链路、头契约、本地幂等、真库审计、失败透传与手动重试；P1 live/ready、OTel trace 贯通、会话哈希、登录限流 |
| 阶段 2 | 跨实例幂等（MySQL 回查）、凭据密钥环解密、租户限流 429 |
| 阶段 3 | 按服务熔断 503 快速失败、审计与半开恢复 |
| 阶段 4 | MySQL 不可达时转发与 live/ready 降级 |
| 阶段 5 | 启动期安全策略 `fail` 拒绝弱口令启动 |

## 2. 测试环境

| 组件 | 配置 |
|---|---|
| 三进程 | `esb-proxy` :8080 · `esb-admin` :8081 · `esb-web` :8082，由 `scripts/deploy.ps1` 构建、启动与按 PID 签名停止 |
| 配置库 | 系统 Temp 下独立 SQLite `esb_p1_e2e_config.db`，不触碰 `data/esb_config.db` |
| 审计库 | `TestOpenESB:TestOpenESB@tcp(127.0.0.1:3306)/TestOpenESB?parseTime=true&charset=utf8mb4`（测试前 0 行） |
| mock B | 临时 Go 服务 `:9099`：`/ok` 回传请求头与 traceparent / Authorization，`/hits`、`/mode?value=ok\|fail`、`/reset` |
| OTLP mock | 临时 Go collector `:4318`：接收 `/v1/traces` 并累积保存 protobuf 批次，供 `/spans`、`/body` 查询 |
| 关键开关 | `ESB_OTEL_ENABLED=true`、`ESB_OTEL_ENDPOINT=http://127.0.0.1:4318`、`ESB_SECURITY_POLICY=warn`、`ESB_CREDENTIAL_KEY` 与 `ESB_CREDENTIAL_KEYS`（阶段 2 起）、`ESB_STRICT_SSRF=false` |

## 3. 阶段 1：P0 回归 + P1 可观测/安全

| 用例 | 预期 | 实际 | 判定 |
|---|---|---|---|
| 三进程启动 + 同源 `/api` 反代 | proxy/admin/web 全绿，admin 真库 200 | 三进程 `running`，admin `/healthz` 200 | PASS |
| 登录并签发会话 | 200 + token | 200，`username=admin` | PASS |
| 会话令牌 SHA-256 哈希落库 | DB 存 64 位 hex，与明文 token 不一致 | 长度 64，`sha256(token)` 完全匹配 | PASS |
| 登录失败限流 | 连续 6 次错误密码 → 5×401 + 429 | `[401,401,401,401,401,429]`，`Retry-After: 59` | PASS |
| 三进程 `/healthz/live` 与 `/healthz/ready` | 均 200 且状态字段正确 | proxy/admin/web 全部 `alive` + `ready` | PASS |
| 经 web `/api` 建系统与服务 | 201 | 系统 `id=1`、服务 `id=1` 创建成功 | PASS |
| 主链路同步转发 | 200 原样回传 B 响应、`X-ESB-Request-Id` 响应头、出站 `X-ESB-Service-Id` | 200，`from=mock-B`，`traceparent: 00-6acf9d6e…` | PASS |
| 头契约（旧 `Service-Id`） | 400 / `ESB_40001` 指路 | 400，提示改用 `X-ESB-Service-Id` | PASS |
| 本地幂等 | 重复 `X-ESB-Request-Id` → 409 / `ESB_40901` | 409 | PASS |
| 上游 500 透传 + 审计 | 500 原样回传、写 `UPSTREAM_ERROR` | 500 `mock downstream failure`，`id=36025` | PASS |
| 手动重试 | 201 `CallLog`，`retry_of_request_id` 关联 | 201，`status=OK`，`retry_of=E2E1-FAIL-001` | PASS |
| OTel 导出与 trace 贯通 | OTLP 收到 span，出站 traceparent 与日志/OTLP 的 `trace_id` 一致 | OTLP 收到 5 次导出；`traceparent` trace_id 命中 OTLP protobuf；拒绝日志 `40a97553…` 命中 OTLP | PASS |

**trace 贯通验证细节**：OTLP HTTP exporter 以 protobuf 发送，trace_id 为 16 字节二进制；通过比对出站 `traceparent` 的 32 位 hex、代理 JSON 日志的 `trace_id` 字段与 OTLP 请求体中的字节序列，确认三者一致。正常成功转发不输出错误日志，trace_id 出现在拒绝/错误日志中（设计如此）。

## 4. 阶段 2：跨实例幂等、密钥环与限流

重启三进程（本地缓存清空），启用 `ESB_TENANT_QPS=2` 与 `ESB_CREDENTIAL_KEYS=newkid:…,oldkid:…`（保留 `ESB_CREDENTIAL_KEY` 兼容 v1 密文）。

| 用例 | 预期 | 实际 | 判定 |
|---|---|---|---|
| 跨实例共享幂等 | 重放 `E2E1-MAIN-001` → 409 | 409 / `ESB_40901`，由 MySQL 200ms 回查命中 | PASS |
| 密钥环解密 v1 凭据 | 带凭据服务转发仍注入正确 Authorization | 200，`Authorization: Bearer e2e-secret-token-2026` | PASS |
| 租户限流 | 连发 6 次 → 2×200 + 4×429 | `[200,200,429,429,429,429]` | PASS |
| 429 响应规范 | `ESB_42901` + `Retry-After` + 审计 | `Retry-After: 1`，`E2E1-RATE-003` 写 `REJECTED` | PASS |

## 5. 阶段 3：熔断

启用 `ESB_CIRCUIT_ERROR_RATE=0.5`、`MIN_SAMPLES=2`、`COOLDOWN_SEC=5`、`PROBES=1`，mock B 切 `fail`。

| 用例 | 预期 | 实际 | 判定 |
|---|---|---|---|
| 5xx 样本触发熔断 | 出现 503 | `[500,500,503,503]` | PASS |
| 打开态快速失败 | 503 / `ESB_50301` 且不调用 B | hits 保持 `2→2` | PASS |
| 503 审计 | 写 MySQL | `E2E1-CB-005` 落库 | PASS |
| 半开探测恢复 | 冷却后恢复 200 | mock B 切 `ok` 后 `E2E1-CB-006` 返回 200 | PASS |

## 6. 阶段 4：MySQL 不可达降级

使用错误 MySQL 密码重启三进程。

| 用例 | 预期 | 实际 | 判定 |
|---|---|---|---|
| 转发不阻断 | 200 | 200，`E2E1-DEGRADE-001` 成功 | PASS |
| proxy ready 仍就绪 | `/healthz/ready` 200 | 200，`status=ready`、`degraded=true`、`audit_async.failed=1` | PASS |
| proxy live | `/healthz/live` 200 | 200 `alive` | PASS |
| admin ready 降级 | 200 + `mysql:false` + `degraded:true` | 完全匹配 | PASS |
| `deploy.ps1` 降级提示 | 识别 admin 503 为降级存活 | 输出 `WARN: esb-admin … degraded dependency (MySQL)` | PASS |

## 7. 阶段 5：启动期安全策略

独立启动 `esb-admin.exe`（`:8181`），设置 `ESB_SECURITY_POLICY=fail`、`ESB_ADMIN_PASSWORD=123456`、`ESB_INTERNAL_TOKEN=weak`、`ESB_ADMIN_TOKEN=weak`、`ESB_STRICT_SSRF=false`。

- 结果：日志输出 4 条 `level=fail` 的 security finding（`weak_admin_password`、`weak_token`×2、`ssrf_relaxed`），随后 `esb-admin refused to start by security policy`，端口 8181 未监听 → **PASS**

## 8. 真库审计与清理

- 审计表 `esb_call_log` 共落盘 **22 条**测试记录，覆盖 `OK`、`REJECTED`（400/409/429/503）、`UPSTREAM_ERROR`（500）与手动重试 UUID 记录
- 清理：`deploy.ps1 -Stop` 按 PID 签名停止三进程；mock B 与 OTLP mock 按记录 PID 停止；`esb_call_log` 清空至 **0 行**（`BEFORE=22, DELETED=22` 分两次完成）；临时 SQLite 库、辅助程序、日志与 PID 文件全部删除
- 端口 8080/8081/8082/9099/4318/8181 均无 LISTENING；工作区干净，未推送远程

## 9. 观察与注意事项

1. **成功转发不写错误日志**：`trace_id` 字段出现在拒绝/错误日志中；正常链路的 trace 关联通过出站 `traceparent` 与 OTLP span 验证
2. **OTLP batch 导出延迟**：官方 SDK 默认批量导出约 5 秒，验证 trace 时需等待导出窗口
3. **上游 5xx 属于正常透传**：不产生 `Error` 日志，但会计入熔断失败样本与审计 `UPSTREAM_ERROR`
4. **会话哈希升级成本**：升级后旧明文会话一次性失效，需重新登录；`sys_account_session` 表结构未变
5. **密钥轮换需按方案三步执行**：加新 kid → 重加密存量 v1 密文 → 撤旧 kid；本次仅验证密钥环对新旧密文的兼容解密，未对存量业务密文执行重加密

## 10. 结论

P0 13 项核心能力与 P1 G3/G4 全部通过真库端到端回归，三进程合流后行为一致、降级路径完好。可进入文档同步与后续 PR 合并流程。
