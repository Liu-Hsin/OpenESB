# B-02 修复单元测试报告（v1.0）

> 对应评审条目：`docs/tests/review-issues-v2.0.md` B-02（审计仍是报文明文，脱敏范围未变）
> 分支：`fix/b02-audit-masking` · 基线：`ea2346b`

## 改动

- `internal/syncproxy/config.go`：默认敏感头扩展为 `Authorization`、`Cookie`、`X-Api-Key`、`Set-Cookie`、`Proxy-Authorization`、`X-CSRF-Token`、`X-Auth-Token`；`HandlerConfig.AuditMaskFields` 支持注入，未注入时读取 `ESB_AUDIT_MASK_FIELDS`（默认 `password,token,secret,api_key,card_no,id_card,mobile,phone`，显式置空关闭字段脱敏）。
- `internal/syncproxy/audit.go`：`auditHeaders` 在 `sensitive == nil` 时使用默认敏感头集合。
- 新增 `internal/syncproxy/masking.go`：对 JSON 请求/响应体递归按字段名（忽略大小写、支持 `access_token` 等复合名）掩码为 `***`；非 JSON、畸形 JSON、无非敏感字段的 JSON 原样返回；对象型敏感字段整体替换。
- `internal/syncproxy/handler.go`：仅在 `base.CallLog` 构建与 `ReqBody`/`RespBody` 赋值处接入 `maskAuditBody`，未触碰 `requestAlreadySucceeded` 去重区。
- `internal/admin/logs_api.go`：`viewer` 角色仅返回元数据（删除 `req_body`/`resp_body`/`req_headers_json`/`resp_headers_json`/`req_params_json` 等载荷字段）；`operator`/`admin` 与 `X-Admin-Token` 超管仍返回全量。

## 单元测试

| 文件 / 用例 | 预期 | 结果 |
|---|---|---|
| `internal/syncproxy/masking_test.go` `TestAuditHeadersMasksExtendedSensitiveHeaders` | 7 个敏感头全部掩码，普通头保留 | PASS |
| `internal/syncproxy/masking_test.go` `TestMaskAuditBodyNestedJSON` | 嵌套对象/数组/复合字段名递归掩码，非敏感字段不变 | PASS |
| `internal/syncproxy/masking_test.go` `TestMaskAuditBodyNonJSONAndConfiguredFields` | 非 JSON、畸形 JSON、无敏感字段原样；自定义字段生效；空列表关闭 | PASS |
| `internal/syncproxy/masking_test.go` `TestMaskFieldsFromEnvAndHandlerInjection` | 默认 8 字段、环境变量覆盖与显式置空 | PASS |
| `internal/syncproxy/masking_test.go` `TestServeHTTPMasksAuditBodyAndHeadersButNotTraffic` | 实际转发与回包不变，审计中 req/resp body 与头被掩码 | PASS |
| `internal/admin/logs_role_test.go` `TestLogsRoleTrimsPayloadForViewerOnly` | `viewer` 列表/详情无载荷字段仅元数据；`operator`、`admin`、`X-Admin-Token` 全量；匿名 401 | PASS |

## 验证命令与结果

```
gofmt -l "D:/Development Project/GO/OpenESB-r2-a"        # 空
go -C "D:/Development Project/GO/OpenESB-r2-a" test -count=1 ./...  # 18 包全绿
go -C "D:/Development Project/GO/OpenESB-r2-a" vet ./...           # 通过
go -C "D:/Development Project/GO/OpenESB-r2-a" build ./...         # 通过
```
