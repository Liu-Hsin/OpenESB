# Agent B ESB v2 自检报告

## 已实现符号

- `pkg/esb.System`
- `pkg/esb.Service`
- `pkg/esb.CallLog`
- `pkg/esb.LogQuery`
- `pkg/esb.ConfigRepo`
- `pkg/esb.AuditRepo`
- `configstore.NewSQLite`
- `(*configstore.SQLiteStore).Close`
- `auditstore.NewMySQL`
- `(*auditstore.MySQLStore).Close`
- `admin.NewHandler`
- `admin.Retryer`

## 配置库

- SQLite 使用 `modernc.org/sqlite`，纯 Go 驱动，无 CGO 依赖。
- 启用 WAL、busy timeout 和外键约束。
- 自动创建 `sys_system`、`sys_service` 与系统服务索引。
- 实现系统/服务热读取、CRUD、唯一键冲突和删除保护。

## 审计库

- MySQL 使用连接池、30 分钟连接生命周期，启动时 Ping 并建表。
- 请求头、请求参数和响应头以 JSON 写入。
- 支持成功请求防重放查询、分页多条件筛选、按 ID 查询。
- 所有筛选条件使用参数化查询。

## 管理 API

- 管理接口支持系统、服务、日志和手动重试路由。
- 支持可选管理 Token 鉴权和常量时间比较。
- 严格 SSRF 模式拒绝私网、环回和链路本地目标地址。
- 支持 `web/dist` 静态文件及 SPA 路由回退；静态根目录外路径拒绝。

## 验证

- `go test ./...`：通过
- `go test -race ./...`：通过
- `go vet ./...`：通过

## 已知限制

- SQLite/MySQL 联合端到端安装与迁移由集成阶段执行。
- 管理 API 不直接依赖 Agent A 包，通过 `admin.Retryer` 解耦。
