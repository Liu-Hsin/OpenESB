# OpenESB L1 P0 全流程端到端测试报告 v1.0

| 项 | 内容 |
|---|---|
| 文档版本 | v1.0（首版） |
| 测试日期 | 2026-12-26 |
| 代码基线 | 分支 `docs/l1-design`（合并 `feat/l1-agent-a` `caf82c4` + `feat/l1-b-dedup` `7b1582e`，文档同步 `66ac5cf`） |
| 测试类型 | 真实 MySQL 端到端全流程验收（含 A/B 两条新能力线） |
| 总体结论 | **全部通过（11/11）**，测试数据与进程已清理 |

## 1. 测试目标

验证 L1 第一弹 P0 三项能力（限流、熔断、跨实例共享幂等）与既有主链路、审计、手动重试、降级策略在真实 MySQL 下协同工作，且新特性默认关闭时零破坏性。

对应设计文档：`docs/development/l1-roadmap-v1.0.md`、`docs/development/l1-agent-a-dev-v1.0.md`、`docs/development/l1-agent-b-dev-v1.0.md`。

## 2. 测试环境

| 组件 | 配置 |
|---|---|
| 三进程 | `esb-proxy` `:8080`、`esb-admin` `:8081`、`esb-web` `:8082`，由 `scripts/deploy.ps1` 按 PID 签名启停 |
| 二进制 | `go build` 从头重编（含 A/B 合流代码），输出到 `bin/` |
| 配置库 | 系统临时目录独立 SQLite 库 `esb-e2e/esb_e2e_config.db`，**不碰**工作区 `data/esb_config.db` |
| 审计库 | 真实 MySQL 8.0.12 `TestOpenESB`，DSN `TestOpenESB:...@tcp(127.0.0.1:3306)/TestOpenESB?parseTime=true&charset=utf8mb4`，表 `esb_call_log` |
| 下游 mock B | Go 标准库 `ThreadingHTTPServer`，监听 `127.0.0.1:9099`，提供 `/ok`、`/slow`、`/mode?value=ok\|fail`、`/hits`、`/reset` |
| 测试辅助 | 系统临时目录一次性 `dbtool.go`（真库查数/抽样/清理），测试结束后删除 |
| 特殊环境变量 | `ESB_STRICT_SSRF=false`（仅本地测试放行 loopback mock B；生产默认为 `true`）、`ESB_ADMIN_TOKEN=e2e-admin-token`、`ESB_INTERNAL_TOKEN=e2e-internal-token` |

**测试约定**：所有测试请求头 `X-ESB-Request-Id` 统一以 `E2E-` 开头，便于精确清理；审计为异步写入（默认刷盘间隔 200ms），查询审计前预留 ≥1s 等待；进程停止严格按 PID 签名，不按进程名批量杀。

## 3. 测试用例与结果

### 3.1 配置与同源反代
| 编号 | 场景 | 预期 | 实际 | 结果 |
|---|---|---|---|---|
| TC-01 | 经 `esb-web` `/api/systems` 创建系统 `A` | 201，且经同源反代抵达 admin | `201 {"id":1,"system_code":"A",...}`，链接正常 | PASS |
| TC-02 | 经 `esb-web` `/api/services` 创建 `SVC_ORDER_CREATE` → `http://127.0.0.1:9099/ok` | 201 | `201`，`http_method=POST`，`timeout_ms=10000` | PASS |

> `decodeJSON` 启用 `DisallowUnknownFields`，系统创建不接受 `system_name`（见第 6 节偏差记录）。

### 3.2 主链路与契约
| 编号 | 场景 | 预期 | 实际 | 结果 |
|---|---|---|---|---|
| TC-03 | `POST /Esb/Service/A?biz=1` 带 `X-ESB-System-Name`、`X-ESB-Service-Id`、`X-ESB-Request-Id` | 200，B 响应原样回传，响应头带 `X-ESB-Request-Id` | 200，body 含 `"from":"mock-B"`、`"query":"biz=1"`，响应头匹配 | PASS |
| TC-04 | 出站头检查 | B 收到 `X-ESB-Request-Id` 与 `X-ESB-Service-Id` | body 中 `"request_id":"E2E-MAIN-..."`、`"service_id":"SVC_ORDER_CREATE"` | PASS |
| TC-05 | 使用旧头 `Service-Id` 替代 `X-ESB-Service-Id` | `400 / ESB_40001` 并提示正确头名 | `{"code":"ESB_40001","message":"header Service-Id is not supported; use X-ESB-Service-Id instead"}` | PASS |
| TC-06 | 相同 `X-ESB-Request-Id` 重复提交（本地缓存） | `409 / ESB_40901` | `{"code":"ESB_40901","message":"request id has already completed successfully"}` | PASS |

### 3.3 审计、失败与手动重试
| 编号 | 场景 | 预期 | 实际 | 结果 |
|---|---|---|---|---|
| TC-07 | 主链路与拒绝调用全量审计落 MySQL | `esb_call_log` 出现 OK / REJECTED / UPSTREAM_ERROR 记录 | `dbtool count` 共 10 条（8 条 `E2E-` + 2 条重试新 ID），明细含 `E2E-MAIN-001` REJECTED/OK、`E2E-FAIL-002` UPSTREAM_ERROR(500) | PASS |
| TC-08 | mock B 返回 500 | 透传 B 状态码与响应体 | `500 {"error":"mock downstream failure"}` | PASS |
| TC-09 | 对 `E2E-FAIL-003` 失败记录执行 `POST /api/logs/{id}/retry`（B 已恢复 ok） | 201 返 CallLog，新 `request_id`，`retry_of_request_id` 关联原记录且审计落库 | `201`，`esb_status=OK`，`retry_of_request_id=E2E-FAIL-003`，新 ID 审计 1 条 | PASS |

### 3.4 A 线：限流与熔断
| 编号 | 场景 | 环境参数 | 预期 | 实际 | 结果 |
|---|---|---|---|---|---|
| TC-10 | 租户限流突发 | `ESB_TENANT_QPS=2` | 连发 6 次 → 2×200 + 4×429，带 `ESB_42901` + `Retry-After`，429 写审计 | `[200,200,429,429,429,429]`，`Retry-After: 1`，`E2E-RATE-003` 审计 REJECTED | PASS |
| TC-11 | 熔断触发/快速失败/审计/恢复 | `ESB_CIRCUIT_ERROR_RATE=0.5`、`MIN_SAMPLES=2`、`WINDOW_SEC=10`、`COOLDOWN_SEC=5`、`PROBES=1` | 5xx 样本触发后返 `503 / ESB_50301` 且不再调用 B，503 写审计；冷却后半开探测恢复 200 | `[500,500,503,503]`；第 5 次 503 时 mock B `hits=2→2`；审计落库；恢复 ok 等待 6s 后探测 200 | PASS |

### 3.5 B 线：跨实例共享幂等
| 编号 | 场景 | 预期 | 实际 | 结果 |
|---|---|---|---|---|
| TC-12 | 重启 proxy 清空本地 TTL 缓存后，重放已在 MySQL 落 OK 的 `E2E-MAIN-001` | 靠 MySQL 200ms 回查命中，返回 409 | `409 / ESB_40901`，本地缓存为空仍成功拦截 | PASS |

### 3.6 降级策略
| 编号 | 场景 | 预期 | 实际 | 结果 |
|---|---|---|---|---|
| TC-13 | MySQL 使用错误凭据（不可达） | 转发不阻断；健康检查暴露审计失败计数 | `E2E-DEGRADE-001` 转发 200；proxy `/healthz` 返回 `audit_async.failed=1`；admin `/healthz` 503（deploy.ps1 识别降级存活并提示） | PASS |

## 4. 真库审计核对

`dbtool sample` 实测样例（节选）：
```
E2E-FAIL-003 | UPSTREAM_ERROR | 500 | upstream returned HTTP 500
E2E-MAIN-003 | OK             | 200 |
E2E-MAIN-001 | REJECTED       |   0 |
E2E-MAIN-001 | OK             | 200 |
E2E-RATE-003 | REJECTED       |   0 |  (429 限流)
E2E-CB-005   | REJECTED       |   0 |  (503 熔断)
```

结论：请求头、参数、报文、状态码、错误原因均完整落 MySQL；限流与熔断拒绝同样写 `REJECTED` 审计。

## 5. 清理记录

| 项 | 结果 |
|---|---|
| 三进程 | `scripts/deploy.ps1 -Stop` 按 PID + 启动时间签名停止（共 4 轮启动，逐轮清理） |
| mock B | 按记录的唯一 PID `22284` 停止，未批量杀进程 |
| 真库测试记录 | `DELETE FROM esb_call_log WHERE request_id LIKE 'E2E-%' OR retry_of_request_id LIKE 'E2E-%'`，清理 23 条后 `E2E_ROWS=0 TOTAL_ROWS=0` |
| 临时文件 | 系统 Temp `esb-e2e/`（独立 SQLite 配置库、mock B 源码与二进制、dbtool、日志、PID）全部删除 |
| 端口与工作区 | 8080/8081/8082/9099 无 LISTENING；Git 工作区干净 |

## 6. 发现的偏差与注意事项

1. **文档与 API 口径偏差**：`docs/development/agent-c-dev-v2.0.md` 中系统接口描述含 `system_name`，但 `esb.System` 实际字段为 `id / system_code / description / enabled / created_at / updated_at`，且管理 API 使用 `DisallowUnknownFields`，多传字段会返回 `400 INVALID_PARAM`。此为既有文档笔误，本次未改代码。
2. **异步审计可见性**：审计默认批量刷盘间隔 200ms，自动化断言需在请求返回后等待约 1s 再查 `/api/logs`。
3. **HTTP 头大小写**：Go 响应头规范化为 `X-Esb-Request-Id`，Python 客户端应以大小写不敏感方式读取。
4. **本地测试 SSRF**：严格 SSRF 默认拒绝 `127.0.0.1` / `localhost`（含精确 IP 白名单也无法放行 loopback），仅测试环境设置 `ESB_STRICT_SSRF=false`；生产保持默认 `true`。

## 7. 后续待办

- 500 并发压测复测（验证 P0 关闭时额外开销可控、开启时限流削峰有效），另出独立带版本号的性能测试文档。
- L1 第二弹 P1（live/ready 分离、OTel trace、安全加固）与第三弹 P2（容器化、配置版本化、告警 SLO）按 `docs/development/l1-roadmap-v1.0.md` 推进。

---

文档版本：v1.0 · 后续新增测试请新建 `vX.Y` 文件，勿覆盖本报告。
