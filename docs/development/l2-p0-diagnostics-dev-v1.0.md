# L2-P0 任务书 · 线 B：错误可诊断性（v1.0）

- 工作基线：`integration/l2-p0`（源自 `master` @ `ff4f085`）
- 改动范围：**仅 `internal/admin` 下 Go 源码与新增测试**，以及 `docs/tests/` 下新增带版本号测试文档
- 对应差距：`docs/requirements/requirements-v3.0.md` GAP-11
- 动机：现场排障中 `/api/logs` 只回 500 `could not query logs` 而无错误日志；`PUT /api/services/1` 因 `ESB_CREDENTIAL_KEY` 长度错误导致 `sealer == nil`，却统一回 400 `invalid service`，把配置问题伪装成字段错误。

---

## 1. 通用约束

1. 不得泄露敏感信息：DSN 中的账号密码、密钥原文、SQL 原文、完整错误堆栈均不得出现在 HTTP 响应中；服务端日志可以记录错误，但日志中同样要避免打印密钥与 DSN 密码。
2. 保持既有成功路径与契约不变：仅细化失败分支的错误码/提示/日志，不改变任何 2xx 响应与既有字段。
3. 不引入新外部依赖；`gofmt`、`go vet`、`go test -race ./...` 全绿。
4. 每个小项独立分支 + 单元测试 + 带版本号测试文档。

---

## 2. 小项与独立分支

### B1 · 日志查询失败诊断（`fix/l2-p0-logs-diagnostics`）

文件：`internal/admin/logs_api.go`、新增 `internal/admin/logs_api_diagnostics_test.go`、新增 `docs/tests/unit-l2-p0-logs-diagnostics-v1.0.md`

要求：
- `handleLogs` 集合查询 `h.auditRepo.Query` 返回错误时，使用 `slog.Default().Error` 记录真实 error（结构化字段建议 `error`、`page`、`page_size`，**不要**记录 DSN 或 SQL 原文；若 error 文本可能含 DSN 密码，可做脱敏后再记录，或只记录错误类型与关键类别）。
- HTTP 响应返回可定位提示，建议码 `AUDIT_QUERY_FAILED`（或保持 `INTERNAL` 但细化 `message`），`message` 用固定安全文案，例如 `"audit log query failed; check ESB_MYSQL_DSN and /healthz"`，不得回显底层 error。状态码保留 `500` 以维持既有契约（若判定更适合 `503`，须在测试文档说明兼容性影响）。
- 单元测试覆盖：注入始终返回错误的 `auditRepo` stub → 断言响应码、错误码与提示文案、且响应体不含底层错误文本/DSN 密码；同时验证 `h.auditRepo == nil` 的既有 `503 REPOSITORY_UNAVAILABLE` 行为不变。

### B2 · 服务保存凭据加密器错误细分（`fix/l2-p0-service-credential-error`）

文件：`internal/admin/services_api.go`、`pkg/secretbox`（仅在确有必要暴露哨兵错误时）、新增 `internal/admin/services_api_errors_test.go`、新增 `docs/tests/unit-l2-p0-service-credential-error-v1.0.md`

要求：
- `POST /api/services` 与 `PUT /api/services/{id}` 在 `buildService` 加密失败时，区分**配置缺失**与**其他内部错误**：
  - 检测 `h.sealer == nil` 或 `errors.Is(err, secretbox.ErrEncryptionNotConfigured)`（若该哨兵不存在，可在 `pkg/secretbox` 新增导出的 `ErrEncryptionNotConfigured` 并让 `Box.Seal` / `Keyring.Seal` 返回它，保持原错误文案兼容）。
  - 返回 `503 CREDENTIAL_ENCRYPTION_UNAVAILABLE`，`message` 给出可定位提示，如 `"credential encryption is not configured; set ESB_CREDENTIAL_KEY or ESB_CREDENTIAL_KEYS to a Base64-encoded 32-byte key"`；**绝不**回显密钥或密文。
- 字段校验失败仍返回 `400 INVALID_PARAM "invalid service"`；建议调整 POST/PUT 的判断顺序，使字段校验先于加密，避免"字段非法 + 加密器未配置"时掩盖字段错误（若调整顺序，须保证不破坏 `existing` 凭据保留逻辑与 `validService` 对 `service` 非 nil 的依赖）。
- 单元测试覆盖：
  1. `h.sealer == nil` 且输入带 `auth_credential` → POST/PUT 均 503 + `CREDENTIAL_ENCRYPTION_UNAVAILABLE` + 提示文案；
  2. `h.sealer == nil` 且输入不带凭据 → 不触发加密错误，走正常字段校验与保存；
  3. 字段非法（如 `timeout_ms=0`、无效 URL）且凭据加密器正常 → 400 `INVALID_PARAM`；
  4. `h.sealer != nil` 正常加密 → 201/200，且响应不回显明文凭据。
- 注意 `h.buildService` 在 PUT 分支可能拿到 `existing == nil`（记录不存在），不要引入 nil 解引用。

---

## 3. 提交与集成

- 每个小项完成单测与文档后各自提交；两条分支合并进 `integration/l2-p0`。
- 文档遵循"只增不改、带版本号"；不修改 `README.md`、`docs/README.md` 或任何既有测试文档（索引由集成阶段统一更新）。
