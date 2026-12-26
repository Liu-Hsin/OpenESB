# OpenESB v2 自检与压测报告

| 项目 | 内容 |
|---|---|
| 报告版本 | v2.1（对应 master `d4672af`，PR #12、#13 合并后） |
| 日期 | 2026-12-25 |
| 范围 | v2.0 同步服务总线 + v2.1 三进程故障域拆分 |
| 关联文档 | `docs/requirements/requirements-v2.0.md`、`docs/development/agent-a-dev-v2.0.md`、`docs/development/agent-b-dev-v2.0.md`、`docs/development/agent-c-dev-v2.0.md` |

---

## 1. 交付清单与自动化验证

| 进程 / 模块 | 入口或目录 | 状态 |
|---|---|---|
| 同步转发引擎 | `internal/syncproxy`、`cmd/esb-proxy` | 完成，含 `/internal/retry` 内部重试端点 |
| 异步审计与双库 | `internal/auditstore`（`AsyncStore` / `NewLazyMySQL`）、`internal/configstore` | 完成 |
| 管理 API | `internal/admin`、`cmd/esb-admin`（含 `HTTPRetryer`） | 完成 |
| Vue 管理界面 | `web/`、`cmd/esb-web` | 完成，产物不入库、CI 构建；`esb-web` 内置 `/api` 同源反代 |
| v1 异步基线 | `cmd/forwardmq` + `internal/{gateway,queue,dispatcher,forwarder,retry}` | 保留为独立可选入口 |

**验证结果**
- `go test -race -count=1 ./...`：16 个包全部通过
- `go vet ./...`、`go build ./...`：通过；`npm ci && npm run build`（含 `vue-tsc -b`）：通过
- GitHub Actions `CI / Build` 最近 5 次运行（含 PR #12 与 master 合并）全部 `success`
- 仓库仅保留 `master` 一条分支，工作区干净

---

## 2. 功能需求覆盖

| 模块 | 需求编号 | 覆盖 |
|---|---|---|
| Agent A 同步转发 | FR-A1 ~ FR-A9 | 9 / 9 |
| Agent B 双库与管理 API | FR-B1 ~ FR-B8 | 8 / 8 |
| Agent C Vue 管理界面 | FR-C1 ~ FR-C6 | 6 / 6 |

共 **23 / 23** 条功能需求落地并有对应单测。

---

## 3. 故障隔离实测

刻意给 `esb-proxy` 配置不可用 MySQL DSN（`bad:bad@tcp(127.0.0.1:3306)/NoSuchDB`），并中途停止 `esb-admin`：

| 场景 | 结果 |
|---|---|
| proxy 带坏 MySQL DSN 启动 | `/healthz` 返回 `{"status":"ok","sqlite":true,"role":"proxy","audit_async":{...}}`，不阻断 |
| admin 通过正常 MySQL 建系统/服务 | `201`，配置写入 SQLite 后立即热生效 |
| MySQL 不可达时转发 | `200 {"ok":true}`，`audit_async.failed` / `dropped` 计数增长，不刷错误日志 |
| 停止 admin 后转发 | `200 {"ok":true}`，proxy 与 web 互不影响 |
| `esb-web` 独立访问 | `200`，SPA 静态托管正常 |
| 经 `esb-web` 的 `/api` 同源反代（PR #13） | `GET/POST :8082/api/systems` 正常命中 `esb-admin`（200/201）；停止 admin 后返回 502 `ESB_50202` JSON，`esb-web` 首页仍 200 |

结论：**一处故障不再导致整个系统启动不了或停止服务**。

---

## 4. 500 并发压测基线

统一条件：500 并发在途 × 每轮 10,000 请求 × 3 轮（稳态：两轮 keep-alive 预热 + 分批起跑），本地回环 mock B，Windows / AMD Ryzen 5800H。

| 方案 | 吞吐 QPS（中位数） | P50 | P95 | P99 | 错误 | 审计 |
|---|---|---|---|---|---|---|
| 直连 mock B（基线） | 66,017.8 | 1.00 ms | 15.79 ms | 25.91 ms | 0 | — |
| 内存审计桩（引擎上限参考） | 23,928.7 | 13.01 ms | 35.81 ms | 54.91 ms | 0 | 100% |
| 真 MySQL 同步审计（拆分前） | 1,281.5 | 297.37 ms | 837.44 ms | 1,194.09 ms | 0 | 100%（每轮 12,000 含预热） |
| 三进程 + 坏 MySQL 异步审计（拆分后） | 3,008.4 | 135.57 ms | 323.74 ms | 441.42 ms | 0 | 降级丢弃计数 |

**对照需求第 8 节**
- ✅ 「支持 ≥ 500 并发在途请求」：通过，30,000 条零失败、零 502
- ❌ 「同步转发额外开销 ≤ 5ms」：未达标；内存桩 P50 额外开销 12.01 ms，异步审计后 P50 135.57 ms

**结论**：拆分前瓶颈是每条请求 2 次同步 MySQL 往返（防重放 `SELECT EXISTS` + 响应前 `INSERT`）；拆分后异步审计把吞吐提升约 2.3 倍、P50 减半，但距离 5ms 红线仍需 CPU profile 专项优化（重点排查本地去重锁、`transportPool` 与 Windows loopback 跨进程开销）。

---

## 5. 已知缺口与下一步

**已解决（PR #13）**
- 前端独立部署 API 基址：`esb-web` 已内置 `/api/` 同源反向代理（`ESB_ADMIN_UPSTREAM`，默认 `http://127.0.0.1:8081`，`off` 可关闭）；默认部署无需 CORS 或 `VITE_API_BASE`，admin 不可达时返回 502 `{"code":"ESB_50202","message":"admin upstream unavailable"}`，静态站不受影响

**仍待处理**

| 优先级 | 缺口 | 建议动作 |
|---|---|---|
| P0 | 真 MySQL 下 `AsyncStore` 批量 `INSERT` 落库尚未端到端验证（已验证坏 DSN 降级路径） | 用测试库跑完整三进程链路，核对审计行数与 JSON 字段 |
| P1 | 跨进程手动重试（`admin → /internal/retry → proxy`）仅单测通过，未做三进程联调 | 补端到端集成测试并纳入 CI |
| P1 | 额外开销 ≤5ms 红线未达标 | CPU profile 定位并优化，或在 Linux 复测后修订为可达成 SLO |
| P2 | 缺 Dockerfile / docker-compose、启动脚本、告警与 SLO 模板；`esb-admin /healthz` 未反映 proxy 状态 | 补容器化与运维交付物 |

---

## 6. 历史记录

- `docs/tests/agent-a-selfcheck-v1.0.md`、`docs/tests/agent-b-self-check-v1.0.md`：v1.0 异步队列阶段自检
- `docs/tests/agent-b-esb-v2-self-check-v2.0.md`：v2.0 存储与管理 API 阶段自检
