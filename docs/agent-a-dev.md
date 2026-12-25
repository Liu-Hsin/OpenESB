# Agent A 开发文档 · 同步转发引擎（Go）

| 项目 | 内容 |
|---|---|
| 文档版本 | v2.0（取代 v1.0 接入与队列存储文档） |
| 目标读者 | Agent A |
| 开发语言 | Go 1.22+ |
| 需求依据 | `docs/requirements.md`（第 2、3、6.1、7、8 节） |
| 职责范围 | 统一入口、必填头与归属校验、配置查表、可选转换 Filter、同步转发与响应回传、全量审计写入、手动重试执行器 |

---

## 1. 任务目标与边界

### 1.1 你要交付什么

一个可被 `cmd/forwardmq/main.go` 装配的同步转发引擎：接收 `ANY /Esb/Service/{system_code}`，校验后同步调用 B 系统并把 B 的响应原路返回 A，同时把完整请求/响应写入 MySQL 审计库；另暴露 `Retry` 方法供运维手动重试。

### 1.2 严格禁止（Do NOT）

- 禁止实现自动重试、延迟队列、死信队列、指数退避（本版系统不主动重试）
- 禁止实现 SQLite/MySQL 的建表与驱动代码（Agent B 负责），只依赖 `pkg/esb` 的 Repository 接口
- 禁止实现管理 API 与 Vue 前端（Agent B / Agent C 负责）
- 禁止修改 `pkg/esb/`（冻结契约）、`internal/configstore/`、`internal/auditstore/`、`internal/admin/`、`web/`、`cmd/`
- 禁止修改 v1.0 异步基线包（`internal/queue/`、`internal/dispatcher/`、`internal/forwarder/`、`internal/retry/`、`pkg/contract/`）
- 禁止无超时的 HTTP 请求、每次请求新建 `http.Client`、无界请求体读取

### 1.3 对外暴露的 API（必须严格一致）

```go
package syncproxy

func NewHandler(cfg HandlerConfig, cfgRepo esb.ConfigRepo, auditRepo esb.AuditRepo) *Handler
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) // 处理 /Esb/Service/{code}

// Retry 供 Agent B 管理 API 调用，replay 一条历史审计记录并写入新记录
func (h *Handler) Retry(ctx context.Context, log *esb.CallLog) (*esb.CallLog, error)
```

---

## 2. 工程结构与文件清单

```
pkg/esb/                       # 冻结契约，由 Agent B 在 M1 落地，其余 Agent 只读
  types.go                     # System / Service / CallLog / LogQuery
  repositories.go              # ConfigRepo / AuditRepo 接口

internal/syncproxy/            # Agent A 负责
  handler.go                   # Handler 结构、ServeHTTP 主流程
  validate.go                  # 必填头、路径系统简称、归属校验
  forward.go                   # 按 host 复用 http.Transport、同步调用 B
  transform.go                 # 可选转换 Filter（JSON 字段映射/模板）
  audit.go                     # 请求/响应头与参数转 JSON、审计记录构造
  retry.go                     # Retry(ctx, log) 手动重试执行器
  config.go                    # HandlerConfig
  metrics.go                   # esb_* 指标
  *_test.go                    # 单元测试与端到端测试
```

---

## 3. 共享契约速查

完整定义见 `docs/requirements.md` 第 5 节，Go 类型由 `pkg/esb` 提供：

- `ConfigRepo.GetSystemByCode(ctx, code)` / `GetSystemByName(ctx, name)` / `GetService(ctx, systemID, serviceID)`
- `AuditRepo.Insert(ctx, *CallLog) (int64, error)` / `ExistsSuccessfulRequest(ctx, requestID) (bool, error)`
- `CallLog` 中 `ReqHeaders`、`RespHeaders`、`ReqParams` 均为 `map[string]string` / `map[string][]string`，落库时序列化为 JSON 字符串

> 依赖倒置原则：Agent A 只接受接口，不 import 任何 SQL 驱动。

---

## 4. 详细设计

### 4.1 主流程（`handler.go`）

```
1. 解析路径 /Esb/Service/{system_code}，仅允许 GET/POST/PUT/DELETE/PATCH
2. 读取必填头：X-ESB-System-Name、Service-Id（兼容 X-ESB-Service-Id）、X-ESB-Request-Id
3. 校验头与路径 → 查 ConfigRepo.GetSystemByCode / GetSystemByName / GetService
4. 检查 request_id 是否已成功调用过（防重放）
5. 构造出站请求：透传头白名单 + 追加 X-ESB-* 头 + 查询参数 + 请求体
6. 若 Service.TransformRuleJSON 非空，执行可选转换
7. 同步调用 B（单次，绝不重试），记录耗时
8. 构造 CallLog（全量头/参数/报文转 JSON），调用 AuditRepo.Insert
9. 将 B 的响应状态码、响应头、响应体原路写回 A；响应头追加 X-ESB-Request-Id
```

**关键顺序**：审计写入应在响应返回前完成；若 `AuditRepo.Insert` 失败，**不得吞掉 B 的响应**，记录 ERROR 日志并上报 `esb_audit_error_total`，继续回传响应（见需求第 10 节）。

### 4.2 校验规则（`validate.go`）

| 顺序 | 检查 | 失败响应 |
|---|---|---|
| 1 | 三个必填头非空、长度合法（≤ 128） | `400 / ESB_40001` |
| 2 | `Service-Id` 与 `X-ESB-Service-Id` 同时存在且不一致 | `400 / ESB_40001` |
| 3 | 路径 `system_code` 在配置中存在且启用 | `404 / ESB_40401` |
| 4 | `X-ESB-System-Name` 与路径系统的 `SystemName` 一致 | `403 / ESB_40301` |
| 5 | `(system.ID, serviceID)` 存在、启用、`target_url` 有效 | `404 / ESB_40401` |
| 6 | `request_id` 未成功调用过 | `409 / ESB_40901` |

校验失败也要写审计记录（`ESBStatus = "REJECTED"`、`error_msg` 写明原因），保证「每一次调用都有据可查」。

### 4.3 同步转发（`forward.go`）

- 按 host 缓存 `*http.Transport`（`sync.RWMutex + map`），配置：
  - `MaxIdleConnsPerHost = 64`、`IdleConnTimeout = 90s`、`MaxConnsPerHost = 128`
  - `DialContext` 连接超时 3s、`ResponseHeaderTimeout` 5s、`TLSHandshakeTimeout` 5s
- 单次请求超时：`min(service.TimeoutMS, cfg.MaxTimeoutMS)`，默认 10s，通过 `context.WithTimeout(r.Context(), ...)` 控制
- **严格单次调用**：转发失败（超时、连接拒绝、非 2xx）直接返回，不得 for 循环重试
- 响应体读取上限 `cfg.MaxBodyBytes`（默认 1MB），超限截断并标记 `truncated`
- **SSRF 防护**：`StrictSSRF` 开启时拒绝非公网目标；仅当服务配置 `AllowPrivateTarget` 为 true 时允许 RFC1918 / IPv6 ULA 私有网段，localhost、链路本地与元数据地址始终拒绝
- 目标返回非 2xx：透传 B 的状态码、响应头、响应体给 A，审计标记 `ESBStatus = "UPSTREAM_ERROR"`

### 4.4 头部与参数记录（`audit.go`）

- `ReqHeaders` / `RespHeaders`：将 `http.Header` 转为 `map[string]string`，多值用 `", "` 拼接；敏感头（如 `Authorization`、`Cookie`）按 `SensitiveHeaders` 配置脱敏为 `***`
- `ReqParams`：将 `r.URL.Query()` 转为 `map[string][]string`
- `ReqBody` / `RespBody`：UTF-8 文本直存；非文本按 base64 编码并加前缀 `base64:`
- 请求体用 `io.LimitReader(r.Body, MaxBodyBytes+1)` 读取一次，再用 `bytes.NewReader` 转发出去

### 4.5 可选转换（`transform.go`）

- `Service.TransformRuleJSON` 为空时直接跳过，零开销直通
- 规则结构（P1）：
  ```json
  {"request_map": {"src.field": "dst.field"}, "response_map": {"b.field": "a.field"}}
  ```
- 仅对 `Content-Type: application/json` 生效；转换失败返回 `500 / ESB_50001` 并写审计
- 转换前原始报文与转换后报文以「最终转发出去/收到的报文」为准记入审计

### 4.6 手动重试执行器（`retry.go`）

```go
func (h *Handler) Retry(ctx context.Context, old *esb.CallLog) (*esb.CallLog, error)
```

1. 从 `old` 还原请求头（JSON 反序列化）、请求参数、请求报文
2. 生成新的 `X-ESB-Request-Id`（UUIDv7），设置 `RetryOfRequestID = old.RequestID`、`AttemptNo = old.AttemptNo + 1`
3. 复用 `forward.go` 同步调用 B 并写新审计记录
4. 返回新 `*esb.CallLog` 给管理 API；失败时返回错误与已写入的审计记录（若已写入）

---

## 5. 配置项

```go
type HandlerConfig struct {
    StrictSSRF        bool          // true
    MaxBodyBytes      int64         // 1 << 20
    MaxTimeoutMS      int           // 30000
    ConnectTimeout    time.Duration // 3s
    ResponseHeaderTimeout time.Duration // 5s
    SensitiveHeaders  []string      // {"Authorization", "Cookie", "X-Api-Key"}
    PassThroughHeaders []string     // 透传头白名单，空表示透传除禁止列表外的全部头
}
```

---

## 6. 可观测与错误响应

- 结构化日志：`log/slog` JSON，必含 `ts`、`level`、`msg`、`request_id`、`system_name`、`service_id`
- 指标：`esb_forward_total{system,service,status}`、`esb_forward_duration_seconds{system,service}`、`esb_reject_total{code}`、`esb_audit_error_total`
- 统一错误体：`{"code":"ESB_40301","message":"...","request_id":"..."}`

---

## 7. 测试计划

| 测试文件 | 用例 |
|---|---|
| `validate_test.go` | 缺头、系统名与服务编号不匹配、路径与系统名不一致、无效服务、重复 request_id |
| `forward_test.go` | `httptest.Server` 模拟 B：200 回传状态码/头/体、500 透传、超时、连接拒绝、严格 SSRF 拦截 |
| `audit_test.go` | 头/参数转 JSON、多值头、敏感头脱敏、二进制 body base64、审计写失败不吞响应 |
| `transform_test.go` | 未配置直通、请求/响应字段映射、非法规则报错 |
| `retry_test.go` | 从历史 CallLog 重放、生成新 request_id、retry_of 关联、attempt_no 递增 |
| `handler_e2e_test.go` | mock ConfigRepo/AuditRepo 跑通完整链路；`go test -race` 全绿 |

---

## 8. 验收标准（Done 定义）

- [ ] `pkg/esb/` 未做任何修改，v1.0 基线包未动
- [ ] `NewHandler` / `ServeHTTP` / `Retry` 签名完全一致
- [ ] 归属校验、错误码、响应回传、全量审计、不自动重试全部通过测试
- [ ] `go test -race ./internal/syncproxy/...` 全绿，`go vet ./...` 通过
- [ ] 自检报告：暴露符号、配置项、已知限制

> 完成后不要修改 `cmd/`、`pkg/esb/` 或其他 Agent 的目录；装配由集成阶段完成。
