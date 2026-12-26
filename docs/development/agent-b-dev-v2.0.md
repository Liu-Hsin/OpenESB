# Agent B 开发文档 · 双库存储与管理 API（Go）

| 项目 | 内容 |
|---|---|
| 文档版本 | v2.1（同步 v2.1 三进程拆分架构） |
| 目标读者 | Agent B |
| 开发语言 | Go 1.22+ |
| 需求依据 | `docs/requirements/requirements-v2.0.md`（第 4、5、6.2、7、8、11 节） |
| 职责范围 | 冻结契约 `pkg/esb`、SQLite 配置库、MySQL 同步/异步/懒连接审计库、管理 REST API、跨进程 `HTTPRetryer`、`cmd/esb-admin` 装配 |

---

## 1. 任务目标与边界

### 1.1 你要交付什么

1. `pkg/esb` 共享契约（三个 Agent 的唯一协作依据，**M1 首先落地**）
2. SQLite 配置 Repository；MySQL 同步、异步批量（`AsyncStore`）与懒连接（`NewLazyMySQL`）审计 Repository
3. 管理 REST API（系统/服务 CRUD、日志查询与详情、手动重试）
4. `HTTPRetryer` 跨进程调用 `esb-proxy` 的 `/internal/retry`，以及 `cmd/esb-admin` 独立装配

### 1.2 严格禁止（Do NOT）

- 禁止实现同步转发逻辑、头校验、HTTP 转发调用（Agent A 负责）
- 禁止编写 Vue 前端源码或托管静态产物（Agent C 与 `cmd/esb-web` 负责；`AdminConfig.DisableStatic` 在 admin 进程置为 true）
- 禁止修改 v1.0 异步基线包（`internal/queue/`、`internal/gateway/`、`internal/forwarder/`、`internal/dispatcher/`、`internal/retry/`、`pkg/contract/`）与 `cmd/forwardmq`
- 禁止修改 `internal/syncproxy/` 与 `web/`
- 禁止在管理 API 中直接 import Agent A 的包：通过 `admin.Retryer` 接口的 HTTP 实现解耦

### 1.3 对外暴露的 API（必须严格一致）

```go
package esb  // 冻结契约，Agent B 落地，A/C 只读

type ConfigRepo interface {
    GetSystemByCode(ctx context.Context, code string) (*System, error)
    GetSystemByName(ctx context.Context, name string) (*System, error)
    GetService(ctx context.Context, systemID int64, serviceID string) (*Service, error)
    ListSystems(ctx context.Context) ([]System, error)
    CreateSystem(ctx context.Context, s *System) error
    UpdateSystem(ctx context.Context, s *System) error
    DeleteSystem(ctx context.Context, id int64) error
    ListServices(ctx context.Context, systemID int64) ([]Service, error)
    CreateService(ctx context.Context, s *Service) error
    UpdateService(ctx context.Context, s *Service) error
    DeleteService(ctx context.Context, id int64) error
}

type AuditRepo interface {
    Insert(ctx context.Context, log *CallLog) (int64, error)
    GetByID(ctx context.Context, id int64) (*CallLog, error)
    ExistsSuccessfulRequest(ctx context.Context, requestID string) (bool, error)
    Query(ctx context.Context, q LogQuery) ([]CallLog, int64, error)
}

package configstore
func NewSQLite(cfg SQLiteConfig) (*SQLiteStore, error)
func (s *SQLiteStore) Close() error   // 实现 esb.ConfigRepo

package auditstore
func NewMySQL(cfg MySQLConfig) (*MySQLStore, error)       // 启动 Ping + 建表，供测试/单进程用
func NewLazyMySQL(cfg MySQLConfig) (*MySQLStore, error)   // 仅 sql.Open，不阻断 esb-admin 启动
func NewAsync(cfg AsyncConfig) (*AsyncStore, error)       // 有界队列 + 后台批量写，供 esb-proxy 用
func (s *AsyncStore) Stats() (written, dropped, failed, queued int64)

package admin
type Retryer interface {
    Retry(ctx context.Context, log *esb.CallLog) (*esb.CallLog, error)
}
func NewHTTPRetryer(baseURL, token string) *HTTPRetryer   // 实现 Retryer，经内部 HTTP 调 esb-proxy
func NewHandler(cfg AdminConfig, cfgRepo esb.ConfigRepo, auditRepo esb.AuditRepo, retryer Retryer) http.Handler
```

---

## 2. 工程结构与文件清单

```
pkg/esb/                       # Agent B 落地，三 Agent 冻结
  types.go                     # System / Service / CallLog / LogQuery
  repositories.go              # ConfigRepo / AuditRepo

internal/configstore/          # Agent B
  sqlite.go                    # SQLite 连接、PRAGMA、建表
  systems.go                   # 系统 CRUD
  services.go                  # 服务 CRUD
  sqlite_test.go

internal/auditstore/           # Agent B
  mysql.go                     # MySQL 连接池、建表、NewLazyMySQL
  insert.go                    # 审计写入（JSON 头/参数）
  query.go                     # 分页筛选与详情
  async.go                     # AsyncStore：有界队列、本地去重、批量 INSERT、Stats
  mysql_test.go / async_test.go

internal/admin/                # Agent B
  handler.go                   # 路由注册（DisableStatic 时剥离静态托管）
  systems_api.go               # /api/systems
  services_api.go              # /api/services
  logs_api.go                  # /api/logs 与 /api/logs/{id}/retry
  http_retryer.go              # HTTPRetryer：带 X-Internal-Token 调 proxy
  auth.go                      # 管理接口鉴权
  config.go                    # AdminConfig（含 DisableStatic）
  *_test.go

cmd/esb-admin/                 # 独立管理进程装配
  main.go
```

---

## 3. 冻结契约 `pkg/esb` 规格

```go
package esb

type System struct {
    ID          int64  `json:"id"`
    SystemCode  string `json:"system_code"`
    SystemName  string `json:"system_name"`
    Description string `json:"description"`
    Enabled     bool   `json:"enabled"`
    CreatedAt   int64  `json:"created_at"`
    UpdatedAt   int64  `json:"updated_at"`
}

type Service struct {
    ID                int64  `json:"id"`
    SystemID          int64  `json:"system_id"`
    ServiceID         string `json:"service_id"`
    ServiceName       string `json:"service_name"`
    TargetURL         string `json:"target_url"`
    HTTPMethod        string `json:"http_method"`
    TimeoutMS         int    `json:"timeout_ms"`
    TransformRuleJSON string `json:"transform_rule_json"`
    Enabled           bool   `json:"enabled"`
    AllowPrivateTarget bool   `json:"allow_private_target"`
    CreatedAt         int64  `json:"created_at"`
    UpdatedAt         int64  `json:"updated_at"`
}

type CallLog struct {
    ID                int64               `json:"id"`
    RequestID         string              `json:"request_id"`
    SystemName        string              `json:"system_name"`
    ServiceID         string              `json:"service_id"`
    SrcPath           string              `json:"src_path"`
    TargetURL         string              `json:"target_url"`
    HTTPMethod        string              `json:"http_method"`
    ReqHeaders        map[string]string   `json:"req_headers_json"`
    ReqParams         map[string][]string `json:"req_params_json"`
    ReqBody           string              `json:"req_body"`
    RespHeaders       map[string]string   `json:"resp_headers_json"`
    RespBody          string              `json:"resp_body"`
    RespStatus        int                 `json:"resp_status"`
    ESBStatus         string              `json:"esb_status"`
    DurationMS        int64               `json:"duration_ms"`
    ErrorMsg          string              `json:"error_msg"`
    RetryOfRequestID  string              `json:"retry_of_request_id"`
    AttemptNo         int                 `json:"attempt_no"`
    CreatedAt         int64               `json:"created_at"`
}

type LogQuery struct {
    StartTime  int64
    EndTime    int64
    SystemName string
    ServiceID  string
    RequestID  string
    ESBStatus  string
    Page       int
    PageSize   int
}
```

> 该契约在 M1 完成后冻结，Agent A、C 只读；任何变更须三方确认。

---

## 4. 详细设计

### 4.1 SQLite 配置库（`configstore`）

- 驱动：`modernc.org/sqlite`（纯 Go，无需 CGO/GCC）
- 连接参数：`PRAGMA journal_mode=WAL`、`PRAGMA busy_timeout=5000`、`PRAGMA foreign_keys=ON`
- 启动自动执行 `CREATE TABLE IF NOT EXISTS`，DDL 见 `docs/requirements/requirements-v2.0.md` 第 5.1 节
- 旧配置库自动迁移新增的 `allow_private_target` 列，既有服务默认关闭私网访问授权
- CRUD 要点：
  - `CreateSystem` / `CreateService` 捕获唯一键冲突，返回 `ErrDuplicate`
  - `GetService` 通过 `JOIN sys_system` 或先用 `systemID` 查询，确保服务归属正确
  - 每次查询直读数据库，**配置热生效，不做进程内缓存**（或缓存带版本号并在写操作后立即失效）
  - `DeleteSystem` 有服务引用时拒绝删除或级联策略需明确（建议：有启用服务时返回 409）

### 4.2 MySQL 审计库（`auditstore`）

- 驱动：`github.com/go-sql-driver/mysql`（纯 Go）
- 三种构造方式：
  - `NewMySQL`：`sql.Open` + `Ping` + 建表，适合单进程/测试
  - `NewLazyMySQL`：仅 `sql.Open`，**不 Ping、不建表**，供 `esb-admin` 在 MySQL 不可达时仍能启动
  - `NewAsync`：供 `esb-proxy` 使用，`sql.Open` 惰性连接 + 有界队列（默认 8192）+ 后台批量 `INSERT`（默认 64 条 / 200ms）；首次 flush 时执行 `CREATE TABLE IF NOT EXISTS`；队列满时静默丢弃并计数（避免日志风暴），MySQL 故障时退避 500ms
- `Insert`：将 `ReqHeaders`、`RespHeaders`、`ReqParams` 用 `json.Marshal` 序列化后写入对应 JSON 列；`CreatedAt` 用 `time.Now()` 写入 `DATETIME(3)`
- `AsyncStore.ExistsSuccessfulRequest`：本地 TTL 内存去重（24h / 20 万条上限），零 MySQL 依赖；`GetByID` / `Query` 委托 MySQL 供管理面读取
- `Query`：动态拼接 WHERE 条件（全部参数化，禁止字符串拼接 SQL），`Page`/`PageSize` 默认值 1 / 20，上限 100；返回记录与总数

### 4.3 管理 REST API（`admin`）

| 方法 | 路径 | 请求/响应 |
|---|---|---|
| GET | `/api/systems` | 返回 `{"items":[...]}` |
| POST | `/api/systems` | body `System`（不含 id），返回新对象 `201`；唯一键冲突 409 |
| PUT | `/api/systems/{id}` | body `System`，返回更新后对象 |
| DELETE | `/api/systems/{id}` | 204；有服务引用返回 409 |
| GET | `/api/services?system_id=` | 返回 `{"items":[...]}` |
| POST | `/api/services` | body `Service`，校验 `target_url` 与 `transform_rule_json` 合法性，返回 201 |
| PUT | `/api/services/{id}` | 更新服务 |
| DELETE | `/api/services/{id}` | 204 |
| GET | `/api/logs?start_time=&end_time=&system_name=&service_id=&request_id=&esb_status=&page=&page_size=` | 返回 `{"items":[...],"total":N}` |
| GET | `/api/logs/{id}` | 返回完整 `CallLog`（含 JSON 头与报文） |
| POST | `/api/logs/{id}/retry` | 查原记录 → 调用 `retryer.Retry(ctx, log)` → 返回新 `CallLog` `201` |

**校验**：`target_url` 必须 http/https 且 Host 非空；`StrictSSRF` 开启时私网仅在服务配置 `allow_private_target=true` 时允许，localhost、链路本地与元数据地址始终拒绝；`transform_rule_json` 非空时须为合法 JSON。

### 4.4 静态托管解耦（`handler.go`）

- v2.1 起 Vue 静态托管由 `cmd/esb-web` 独立进程负责，`esb-admin` 设置 `AdminConfig.DisableStatic = true`，不再注册 `/` 静态回退
- `admin.NewHandler` 保留 `DisableStatic=false` 的老行为以兼容既有单测
- `/healthz` 返回 SQLite/MySQL 连通状态；MySQL 不可达时健康检查报 error，但进程不退出、系统与服务配置 API 仍可用

### 4.5 管理接口鉴权与跨进程重试（`auth.go`、`http_retryer.go`）

- `AdminConfig.APIToken` 非空时，管理 API 要求 `X-Admin-Token` 或 `Authorization: Bearer <token>`，使用 `subtle.ConstantTimeCompare`
- `HTTPRetryer` 实现 `admin.Retryer`：向 `ESB_PROXY_URL + /internal/retry` POST 原 `CallLog` JSON，携带 `X-Internal-Token`（与 proxy 一致），解析返回的新 `CallLog`；非 200 返回错误
- 转发入口 `/Esb/Service/...` 由 `esb-proxy` 独立承载，不受管理鉴权影响

---

## 5. 配置项

```go
type SQLiteConfig struct {
    Path string // ./data/esb_config.db
}

type MySQLConfig struct {
    DSN          string // 必填
    MaxOpenConns int    // 32
    MaxIdleConns int    // 16
}

type AdminConfig struct {
    WebDir        string // ./web/dist（DisableStatic=true 时忽略）
    APIToken      string // 可选，非空时启用管理鉴权
    StrictSSRF    bool   // true
    StrictSSRFSet bool
    DisableStatic bool   // esb-admin 独立进程置 true
}

type AsyncConfig struct {
    DSN           string
    QueueSize     int           // 8192
    BatchSize     int           // 64
    FlushInterval time.Duration // 200ms
    DedupTTL      time.Duration // 24h
    DedupCap      int           // 200000
    Workers       int           // 2
}
```

`cmd/esb-admin` 环境变量：`ESB_ADMIN_ADDR`（`:8081`）、`ESB_SQLITE_PATH`、`ESB_MYSQL_DSN`（懒连接）、`ESB_PROXY_URL`（`http://127.0.0.1:8080`）、`ESB_INTERNAL_TOKEN`、`ESB_ADMIN_TOKEN`、`ESB_STRICT_SSRF`。

---

## 6. 测试计划

| 测试文件 | 用例 |
|---|---|
| `sqlite_test.go` | 建表、系统/服务 CRUD、唯一键冲突、启停、热生效、外键与删除保护 |
| `mysql_test.go` | 建表、Insert 后 JSON 列可解析、ExistsSuccessfulRequest、Query 分页与多条件筛选、SQL 注入参数化 |
| `systems_api_test.go` | 列表、新增、编辑、删除、409 冲突 |
| `services_api_test.go` | 按系统筛选、URL 校验、转换规则 JSON 校验 |
| `logs_api_test.go` | 分页筛选、详情、mock Retryer 验证重试路由 |
| `handler_test.go` | 管理鉴权、`DisableStatic` 路由隔离 |
| `http_retryer_test.go` | 内部 token 头、`/internal/retry` payload、非 200 错误处理 |
| `async_test.go` | 非阻塞入队、满队列计数、本地去重、批量 multi-row INSERT |

> MySQL 相关测试可使用 `sqlmock` 或本地 MySQL 实例；无实例时以 `sqlmock` 保证单元测试可运行。

---

## 7. 验收标准（Done 定义）

- [x] `pkg/esb` 在 M1 落地并保持冻结，三方无异议
- [x] `NewSQLite` / `NewMySQL` / `NewLazyMySQL` / `NewAsync` / `NewHTTPRetryer` / `NewHandler` 签名一致
- [x] SQLite 与 MySQL 建表脚本可执行，Repository 接口全部实现
- [x] 管理 API、异步审计与 HTTP 重试测试全绿，`go test -race ./...`、`go vet ./...` 通过
- [x] MySQL 不可达时 `esb-admin` 可启动、配置 API 可用
- [ ] 真 MySQL 下异步批量落库端到端验证与积压告警待补

> 后续改动不要修改 `internal/syncproxy/`、`web/`、`cmd/esb-proxy/`、`cmd/esb-web/` 或 v1.0 基线包。
