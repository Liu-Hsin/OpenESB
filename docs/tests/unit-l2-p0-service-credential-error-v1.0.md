# L2-P0 线 B2 · 服务保存凭据加密器错误细分单元测试报告（v1.0）

> 分支：`fix/l2-p0-service-credential-error` · 基线：`l2-p0-diagnostics` @ `7973a27`
> 设计依据：`docs/development/l2-p0-diagnostics-dev-v1.0.md` 第 2 节 B2、`docs/development/l2-roadmap-v1.0.md` 第 2 节 B2
> 对应差距：`docs/requirements/requirements-v3.0.md` GAP-11

## 1. 实现要点

| 项 | 变更 |
|---|---|
| `pkg/secretbox/secretbox.go`、`pkg/secretbox/keyring.go` | 新增导出哨兵 `ErrEncryptionNotConfigured`（文案沿用 `"credential encryption is not configured"`，保持兼容）；`Box.Seal` 与 `Keyring.SealWithKeyID` 的 nil 分支返回该哨兵 |
| `internal/admin/services_api.go` | POST/PUT 先由 `serviceFromInput` 构造候选（含 `existing` ID/CreatedAt/旧密文，且 nil `existing` 安全）并执行 `validService` 字段校验；再经 `buildService` 加密 |
| 错误映射 | `h.sealer == nil` 或 `errors.Is(err, secretbox.ErrEncryptionNotConfigured)` → `503 CREDENTIAL_ENCRYPTION_UNAVAILABLE`，固定文案 `"credential encryption is not configured; set ESB_CREDENTIAL_KEY or ESB_CREDENTIAL_KEYS to a Base64-encoded 32-byte key"`；其他加密失败记录 `slog.Error` 并返回 `500 INTERNAL "could not encrypt credential"`；字段非法仍 `400 INVALID_PARAM "invalid service"` |
| 安全与兼容 | 所有错误响应均不回显密钥原文、明文凭据或密文；2xx 响应与 `serviceView` 结构不变；未引入新外部依赖 |

## 2. 用例清单（`internal/admin/services_api_errors_test.go`）

| 用例 | 覆盖内容 | 结果 |
|---|---|---|
| `TestServiceCredentialEncryptionUnavailable` | `sealer == nil` 且带 `auth_credential` 的 POST / PUT / PUT 记录不存在 → 503 + 码 + 提示文案，且不回显明文凭据或旧密文、仓库未被写入 | PASS |
| `TestServiceWithoutCredentialWorksWhenSealerNil` | `sealer == nil` 且不带凭据 → POST 201、PUT 200（沿用 `existing` 旧密文） | PASS |
| `TestServiceInvalidFieldsReturn400` | 正常 sealer 下 `timeout_ms=0`、SSRF 禁用 URL，以及 sealer=nil + 非法字段 + 凭据 → 均 400 `INVALID_PARAM "invalid service"`（校验先于加密） | PASS |
| `TestServiceCredentialEncryptionSuccessDoesNotEchoPlaintext` | 正常 sealer 下 POST 201 / PUT 200，响应仅含 `auth_credential_set=true` 与 `auth_credential_mask="********"`，不回显明文或密文；仓库中密文可经 `Box.Open` 还原 | PASS |

## 3. 执行命令与实际输出

```
gofmt -l .
# 输出为空（0 个待格式化文件）

go vet ./...
# 无诊断输出，退出码 0

go test -race -count=1 ./internal/admin -run 'TestService(CredentialEncryptionUnavailable|WithoutCredentialWorksWhenSealerNil|InvalidFieldsReturn400|CredentialEncryptionSuccessDoesNotEchoPlaintext)'
# PASS（4 个新增用例与全部子用例），ok github.com/openesb/forwardmq/internal/admin 2.810s

go test -race -count=1 ./...
# 19 个包中 18 个 ok；internal/admin FAIL（仅 1 个既有断言失败，见第 4 节）
# --- FAIL: TestServiceRejectsCredentialWithoutMasterKey (0.00s)
#     service_payload_test.go:277: credential accepted without a master key: 503 body={"code":"CREDENTIAL_ENCRYPTION_UNAVAILABLE","message":"credential encryption is not configured; set ESB_CREDENTIAL_KEY or ESB_CREDENTIAL_KEYS to a Base64-encoded 32-byte key"}

go build ./...
# 无输出，退出码 0
```

## 4. 与既有测试的冲突说明（需集成阶段处理）

`internal/admin/service_payload_test.go:276` 的既有用例 `TestServiceRejectsCredentialWithoutMasterKey` 断言「无主密钥且带凭据 POST」返回 `400`，而本任务明确要求将该场景细分为 `503 CREDENTIAL_ENCRYPTION_UNAVAILABLE`；二者对同一请求互斥。由于本分支边界严禁修改既有测试文件，故保留该断言为 FAIL 并如实记录，未通过改测试或回退 503 掩盖冲突。集成阶段在放开既有测试修改权限后，将该用例期望状态码由 `400` 更新为 `503` 即可全绿；其余全部既有测试与新增测试均 PASS。
