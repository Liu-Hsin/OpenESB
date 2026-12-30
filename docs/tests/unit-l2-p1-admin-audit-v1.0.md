# L2-P1 小项 2 单元测试报告：管理审计查询、登录/登出事件与界面（v1.0）

- 分支：`feat/l2-p1-admin-audit-ui`（从 `l2-p1-governance` 拉出，单测与构建通过后合并回 `l2-p1-governance`）
- 对应缺口：GAP-10（管理审计查询与登录/登出事件）
- 依赖说明：未新增任何 Go 或 npm 依赖；`go.mod`/`go.sum` 与 `web/package-lock.json` 均未改动。本工作树 `web/node_modules` 通过只读复制主工作树既有 `node_modules` 获得，未修改主工作树任何文件。

## 1. 改动清单

### 后端
- `pkg/esb/admin_audit_query.go`（新增）：
  - `AdminAuditQuery`（`Actor`、`Action`、`TargetType`、`StartTime`/`EndTime` 毫秒闭区间、`Keyword`、`Page`、`PageSize`）
  - 独立可选接口 `AdminAuditQueryRepo`：`QueryAdminAudit(ctx, filter) ([]AdminAuditEntry, int64, error)`。未修改 `AdminAuditRepo` 旧接口与任何签名，未新增 `Permission` 常量。
- `internal/configstore/admin_audit_query.go`（新增）：
  - `(*SQLiteStore).QueryAdminAudit` 实现 `esb.AdminAuditQueryRepo`。
  - 所有过滤值使用 `?` 参数绑定；`actor`/`action`/`target_type` 精确匹配，`start_time`/`end_time` 闭区间，`keyword` 对 `detail`/`target_id` 做转义 `%`/`_` 的字面模糊匹配（`ESCAPE '\'`）。
  - 固定排序列 `ORDER BY id DESC`（不接受外部列名输入，天然免疫排序注入），`LIMIT ? OFFSET ?`，`PageSize` 默认 20、上限 100，含 offset 溢出保护。
  - 既有 `ListAdminAudit(ctx, limit)` 完全未改动。
- `internal/admin/admin_audit_api.go`（新增）：
  - `GET /api/admin-audit`，返回 `{"items":[...],"total":N,"page":P,"page_size":S}`，空结果 `items` 为 `[]` 而非 `null`。
  - 参数校验失败返回 `400 INVALID_PARAM`（`page<1`、`page_size<1` 或 `>100`、非法 `start_time`/`end_time`）；`start_time`/`end_time` 支持 Unix 毫秒整数（与 `logs_api.go` 一致）或 RFC3339。
  - `cfgRepo` 类型断言未实现 `AdminAuditQueryRepo` 时返回 `503 REPOSITORY_UNAVAILABLE`；查询错误记脱敏日志并返回 `500 AUDIT_QUERY_FAILED`；非 GET 返回 `405`。
- `internal/admin/handler.go`（修改）：
  - `permissionForPath` 为 `/api/admin-audit` 返回 `esb.PermissionAccountRead`（仅 `admin` 角色拥有，无需新增权限常量）。
  - 在 `permissionForPath` + `requirePermission` 检查**之后**的 `handleAPI` 分发中挂载 `/api/admin-audit`，保证未认证 401、权限不足 403。
  - 新增 `auditAuth` 辅助函数：显式传入 `actor`/`role`（登录未认证时也能写入尝试用户名，不依赖 principal，不会 panic），固定 `target_type="session"`，复用 2 秒 `context.WithoutCancel` 超时写库，写失败只 `WARN` 不阻断认证流程。
- `internal/admin/accounts_api.go`（修改）：
  - `handleLogin`：限流拦截分支写 `auth.login.failure`（`detail="rate_limited"`）且保持原 429、`Retry-After` 与 `TOO_MANY_ATTEMPTS` 响应不变；口令错误/账号不存在写 `detail="invalid_credentials"`（角色空）；禁用账号写 `detail="account_disabled"`（外部仍返回同一 401 `INVALID_CREDENTIALS`，不改变防枚举行为与 PBKDF2 dummy 校验）；成功写 `auth.login.success`（`actor`=用户名、`role`=账号角色、`target_type="session"`）。`detail` 绝不写密码、token、哈希或底层错误串。
  - `handleLogout`：在删除 session 前先解析 `caller`（避免删 session 后 `authenticate` 查不到导致 actor 丢失），删除后写 `auth.logout`（带 `actor`/`role`），不记录原始 token。

### 前端
- `web/src/api/types.ts`：新增 `AdminAuditEntry`、`AdminAuditQuery`、`AdminAuditPage` 类型。
- `web/src/api/client.ts`：新增 `api.adminAudit(query)`，复用 `request` 与 `URLSearchParams` 封装。
- `web/src/router/index.ts`：新增 `/admin-audit` 路由，`meta.permission = 'accounts:read'`（路由守卫拦截无权限角色跳转 dashboard）。
- `web/src/App.vue`：侧边菜单新增「管理审计」，permission 为 `accounts:read`，复用既有 `can(permission)` 过滤，仅 `admin` 角色（含全权限静态 token）可见。
- `web/src/views/AdminAuditView.vue`（新增）：筛选栏（操作人、动作下拉、对象类型、关键字、flatpickr 中文时间范围与近 1h/24h/今天快捷项）+ 表格（时间、操作人、角色、动作、对象类型/ID、详情摘要）+ 行点击展开完整详情（JSON 自动美化，非 JSON 原文展示）+ 分页与每页 20/50/100 切换。样式复用全局 `panel`/`logs-table`/`status-pill` 等既有类。

## 2. 测试覆盖与实际结果

### 测试用例
| 测试函数 | 位置 | 覆盖内容 |
|---|---|---|
| `TestQueryAdminAuditFiltersAndPagination` | `internal/configstore/admin_audit_query_test.go` | 临时 SQLite 文件库；默认分页、第 2 页 offset、actor/action/target_type、start/end 闭区间、keyword 模糊匹配、字面 `%`/`_` 转义、page_size 上限收敛 |
| `TestQueryAdminAuditSQLInjectionSafe` | 同上 | `' OR 1=1 --`、UNION、DROP TABLE 等注入串在 actor/action/target_type/keyword 中均返回 0 行且无报错；表完好；`ListAdminAudit` 原语义不变 |
| `TestAuthLifecycleWritesAdminAuditWithoutSecrets` | `internal/admin/admin_audit_query_api_test.go` | 登录成功、密码错误、账号不存在、禁用账号、登出全部落库；校验 action/actor/role/target_type/detail 类别；逐条断言审计文本不含明文密码、错误密码、session token、密码哈希 |
| `TestLoginRateLimitedProducesAuditFailure` | 同上 | `ESB_LOGIN_MAX_FAILURES=3` 触发真实 429 限流，断言 `Retry-After` 与 `TOO_MANY_ATTEMPTS` 不变，且产生 `rate_limited` 审计记录 |
| `TestAdminAuditQueryRBACAndFilters` | 同上 | RBAC：未认证 401、admin 200、operator 403、viewer 403；分页 total/page/page_size；actor/action/keyword 过滤；Unix ms 与 RFC3339 时间过滤；`page=0`/`page_size=101`/非法时间 400；POST 405 |
| `TestAdminAuditQueryRepoUnsupportedReturns503` | 同上 | `cfgRepo` 不支持查询接口时返回 503 `REPOSITORY_UNAVAILABLE` |

### 执行结果（实际运行）
- `go test -race -count=1 ./internal/configstore/ ./internal/admin/ -run 'AdminAudit|AuthLifecycle|LoginRateLimited'`：
  - `internal/admin`：pass（含既有 `TestAdminMutationsWriteAdminAudit`）
  - `internal/configstore`：复跑全包 `-race` pass（4.502s）
- `cd web && npm run build`（`vue-tsc -b && vite build`）：**pass**（vite v6.4.6，73 modules transformed，built in 2.98s，类型检查零错误）
- 合并前全量闸口：`gofmt -l .`（空）、`go vet ./...`、`go test -race -count=1 ./...`、`go build ./...`、`cd web && npm run build` 均通过。
