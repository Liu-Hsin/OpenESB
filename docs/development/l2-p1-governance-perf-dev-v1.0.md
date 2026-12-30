# L2-P1 开发任务书：治理与性能（v1.0）

- 对应路线图：`docs/development/l2-roadmap-v1.0.md`（L2-P1）
- 对应需求差距：`docs/requirements/requirements-v3.0.md` GAP-05（审计生命周期）、GAP-06（500 并发额外开销 ≤5ms）、GAP-10（管理审计查询与登录/登出事件）
- 工作线分支：`l2-p1-governance`（工作树独立，基于 `integration/l2-p1-p2`）
- 并行约束：另一线 `l2-p2-engineering` 同时开发，必须严格遵守下方「文件改动白名单」

---

## 1. 文件改动白名单（超出范围一律禁止）

**允许修改/新增**：
- `internal/auditstore/`（新增保留期归档实现与测试；非必要不改 `async.go`/`mysql.go` 既有公开行为）
- `internal/configstore/`（新增管理审计分页/筛选查询方法与测试；不得改变 `ListAdminAudit(ctx, limit)` 既有语义）
- `pkg/esb/`（新增审计查询接口/结构体文件；不得改变现有接口签名；不得新增 `Permission` 常量）
- `internal/admin/`（登录/登出审计埋点、`/api/admin-audit` 查询接口、`cmd/esb-admin/main.go` 装配后台保留期任务、对应测试）
- `internal/syncproxy/`（性能优化允许改非测试源码；新增 benchmark/性能测试文件）
- `web/src/`（管理审计页面、路由、菜单、API client 与类型）
- `docs/development/l2-p1-*-v1.0.md`（可选设计补充）、`docs/tests/unit-l2-p1-*-v1.0.md`、`docs/tests/perf-l2-p1-*-v1.0.md`

**禁止触碰**（归 P2 线或集成层）：
- `.github/`、`Dockerfile`、`docker-compose.yml`、`.env.example`
- `deployments/` 全部文件（环境变量说明写进新文档 `docs/operations/audit-retention-v1.0.md`，不改 `env.example`）
- `cmd/esb-proxy/`、`cmd/esb-web/`、`cmd/forwardmq/`
- `README.md`、`README_EN.md`、`docs/README.md`、任何既有带版本号文档
- `go.mod` / `go.sum`（**禁止新增外部 Go 依赖**；CPU profile 用标准库 `runtime/pprof`）

## 2. 小项拆分（每小项独立分支，从 `l2-p1-governance` 拉出，单测通过后合并回 `l2-p1-governance`）

### 小项 1：`feat/l2-p1-audit-retention` — 审计保留期与归档（GAP-05）

**安全优先设计（默认绝不丢数据）**：
- 环境变量（在 `cmd/esb-admin/main.go` 装配后台定时任务，随进程 context 取消而优雅退出）：
  - `ESB_AUDIT_RETENTION_DAYS`：保留天数，默认 `0`（关闭整个保留期作业）。
  - `ESB_AUDIT_RETENTION_INTERVAL`：执行间隔，默认 `24h`（最短 `5m`）。
  - `ESB_AUDIT_ARCHIVE_DIR`：归档文件目录；设置后先把过期数据导出为 JSONL 文件（文件名含时间范围与序号，如 `esb_call_log-20260101-000001.jsonl`）。
  - `ESB_AUDIT_RETENTION_DELETE`：默认 `"false"`。仅当 `true` **且** 归档目录非空、归档写入与回读校验条数成功后才允许删除过期行；`ARCHIVE_DIR` 为空时即使 DELETE=true 也拒绝删除并打错误日志（除非显式 `ESB_AUDIT_RETENTION_ALLOW_NO_ARCHIVE=true`，默认 false，防止误配清库）。
- 归档与删除必须按 `id` 升序、小批次（如每批 500 行）处理：单批先 `SELECT ... WHERE created_at < ? AND id > ? ORDER BY id LIMIT ?` → 写文件 → 关闭并 fsync/回读行数核对 → 再按已核对的 `id` 列表 `DELETE FROM esb_call_log WHERE id IN (...)`。避免大事务锁表与 `OFFSET` 深分页。
- 作业互斥：进程内 `sync.Mutex.TryLock` 防重入；同一时刻不并发跑两轮。
- 结果日志：`slog` 输出归档文件路径、导出条数、删除条数、耗时；失败记 `ERROR` 并保留数据。
- **测试**：用 `go-sqlmock`（已有依赖）+ 临时目录（`t.TempDir()`）覆盖：默认关闭、未配归档目录不删除、归档内容逐行可解析且字段完整、导出/回读失败不执行 DELETE、分批边界（如 501 行拆 2 批）、正常归档+删除 SQL 参数正确。**不连真实 MySQL**（本机 MySQL 归 P2 临时表验证专用，避免两线互相干扰）。
- 运维文档：新建 `docs/operations/audit-retention-v1.0.md`（变量说明、默认安全语义、推荐部署值、手动/定时恢复方式与注意事项）。
- 测试文档：`docs/tests/unit-l2-p1-audit-retention-v1.0.md`。

### 小项 2：`feat/l2-p1-admin-audit-ui` — 管理审计查询、登录/登出事件与界面（GAP-10）

- **登录/登出事件**：在 `internal/admin/accounts_api.go` 的 `handleLogin`/`handleLogout` 中写入 `sys_admin_audit`（复用 `h.auditAdmin` 或等价安全路径）：
  - 登录成功：`action="auth.login.success"`，`actor`=用户名，`role`=账号角色，`target_type="session"`。
  - 登录失败（口令错误/账号不存在/限流拒绝）：`action="auth.login.failure"`，`detail` 只写原因类别（如 `invalid_credentials` / `rate_limited` / `account_disabled`），**绝不写密码、token、完整哈希**；注意未认证失败时 `role` 可空，确认 `auditAdmin` 或存储层在无 principal 时不 panic（先读 `internal/admin/handler.go` 的 `auditAdmin` 实现）。
  - 登出：`action="auth.logout"`。
  - 注意 `accounts_api.go` 的登录失败路径若因登录限流在 `handleLogin` 内返回，确保对应分支也有审计（但不要改变既有 429 限流响应与状态码）。
- **查询 API**：`GET /api/admin-audit`，在 `permissionForPath` 中要求 `esb.PermissionAccountRead`（仅 `admin` 角色拥有，无需新增权限常量），挂进 `handleAPI` 分发。
  - 参数：`page`（默认 1）、`page_size`（默认 20，上限 100）、`actor`、`action`、`target_type`、`start_time`/`end_time`（支持 RFC3339 或 Unix 毫秒，与 `logs_api.go` 的解析风格保持一致——先读 `logs_api.go` 复用其时间参数约定）、`keyword`（可选模糊匹配 detail/target_id）。
  - 返回 `{"items":[...],"total":N,"page":1,"page_size":20}`（与 `logs_api.go` 返回结构对齐，先读 `handleLogs` 的响应结构保持一致）。
  - `pkg/esb` 新增独立可选接口（如 `AdminAuditQueryRepo`，含 `QueryAdminAudit(ctx, filter) ([]AdminAuditEntry, int64, error)`），不改 `AdminAuditRepo` 旧接口，避免破坏既有 mock；`internal/configstore` 实现该接口（用参数绑定、白名单列排序，防 SQL 注入）；`internal/admin` 中通过类型断言检查 `h.cfgRepo`（或对应 repo 字段）是否实现该接口，未实现时返回 `503` 可读错误码（参照 `/api/logs` 的 `REPOSITORY_UNAVAILABLE` 风格）。
- **前端**：新增 `web/src/views/AdminAuditView.vue`：
  - 表格列：时间、操作人、角色、动作、对象类型/ID、详情（详情较长可展开或查看 JSON，参照 `LogsView.vue`/`JsonViewer.vue` 的既有组件风格）；筛选栏（actor、action、时间范围）+ 分页。
  - 路由 `/admin-audit` 加进 `web/src/router/index.ts`；菜单入口加进 `web/src/App.vue`，仅当当前用户权限含 `accounts:read`（或角色 `admin`）时显示（先读 `App.vue` 与 `auth.ts` 现有的菜单权限判断方式）。
  - API 封装按 `web/src/api/` 既有模块风格添加函数与类型。
- **测试**：后端新增测试覆盖：登录成功/失败/登出产生审计记录且 detail 不含密码；`GET /api/admin-audit` 的 RBAC（admin 200、operator/viewer 403、未认证 401）、分页与 actor/action 筛选、仓储不支持时 503；`internal/configstore` 查询方法单测（用临时 SQLite 文件，验证过滤条件与 SQL 拼接安全）。前端跑 `cd web && npm run build` 通过（若本工作树 `web/node_modules` 不存在，可执行 `npm ci` 或从主仓拷贝，不得修改 `package-lock.json` 依赖版本）。
- 测试文档：`docs/tests/unit-l2-p1-admin-audit-v1.0.md`。

### 小项 3：`perf/l2-p1-forward-baseline` — 500 并发性能复测与专项优化（GAP-06）

- 历史基线（`docs/tests/v2-self-check-v2.1.md` 第 4 节）：500 并发 × 10,000 请求 × 3 轮、本地回环 mock B，内存桩 P50 额外开销 12.01 ms（未达 ≤5ms）。
- **步骤**：
  1. 先写可重复运行的基准测试 `internal/syncproxy/perf_bench_test.go`（用 Go 标准 `testing.B` 或自带 500 并发 worker 的基准辅助函数 + 内存桩 `auditRepo`/`cfgRepo` + `httptest` mock B）：同时测量「不经 proxy 直连 mock B」与「经 `handler.ServeHTTP` 转发」的延迟分布（P50/P95/P99 与吞吐），计算**额外开销**。
  2. 用标准库 `runtime/pprof` 采集 CPU profile（写到 `t.TempDir()` 或系统临时目录，分析完删除，**不要把几十 MB 的 `.prof` 文件提交进 git**；用 `go tool pprof -top` 输出文本摘要放进报告）。
  3. 依据热点做有证据的优化（候选方向：每请求重复 SQLite/仓储查询开销、出站 `http.Transport` 连接复用与空闲连接配置、请求/响应体重复拷贝与 `[]byte` 分配、JSON 序列化分配、header map 大小预分配、锁竞争/全局 mutex 粒度）。**不得改变外部契约、错误码、审计字段、幂等与限流熔断语义**，不得为跑分而关闭既有功能。
  4. 优化后同环境复测，并跑全量 `go test -race ./internal/syncproxy ./internal/...` 确认无回归。
- **如实记录**：Windows 本机回环本身存在系统级开销，若优化后仍未达 ≤5ms，报告必须如实写明优化前后数据、已消除的热点、剩余瓶颈归因，**绝不编造或篡改数字**。
- 测试/性能文档：`docs/tests/perf-l2-p1-baseline-v1.0.md`。

## 3. 提交前必过闸（每个小项合并回 `l2-p1-governance` 前）

```bash
gofmt -l .          # 必须为空
go vet ./...
go test -race -count=1 ./...
go build ./...
cd web && npm run build   # 涉及前端或管理 API 的小项必跑
```

- 严禁 `git push`、严禁创建 PR、严禁修改/删除 `master` 或 `integration/l2-p1-p2`。
- 每个小项合并完成后，最终保持 `l2-p1-governance` 分支 HEAD 为合并后最新提交，工作区干净。
