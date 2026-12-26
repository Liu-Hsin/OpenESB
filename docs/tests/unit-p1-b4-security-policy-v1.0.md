# OpenESB L1 P1 B4 启动期安全策略单元测试报告 v1.0

| 项 | 内容 |
|---|---|
| 文档版本 | v1.0（首版） |
| 对应分支 | `feat/p1-b4-security-policy` |
| 设计依据 | `docs/development/l1-p1-hardening-v1.0.md` 第 4.4 节、第 5 节、第 7 节 |
| 测试类型 | Go 单元测试 + `esb-admin` 二进制 fail 模式启动验证 |
| 结论 | **全部通过** |

## 1. 改动范围

- 新增 `internal/admin/security_policy.go`：`ESB_SECURITY_POLICY`（`warn` 默认 / `fail` / `off`）、`SecurityConfig`、`CheckSecurity`、`EnforceSecurityPolicy`、`ApplySecurityPolicy`。检查项：弱管理员口令（<12 或常见弱口令）、弱 token（<16 或示例值）、示例/全零/低熵 `ESB_CREDENTIAL_KEY` 与 `ESB_CREDENTIAL_KEYS`、开放模式（`ESB_ADMIN_TOKEN` 为空且无账号仓库）、`ESB_STRICT_SSRF=false`；非法策略值显式报错。
- 修改 `cmd/esb-admin/main.go`（仅启动策略校验区）：在 `ensureBootstrapAccount` 之后、`http.Server` 创建与监听之前调用 `admin.ApplySecurityPolicy`，`fail` 模式打印 JSON ERROR 并以非零码退出；未触碰 tracer 初始化区。
- 新增 `internal/admin/security_policy_test.go`。

## 2. 验收命令与结果

| 命令 | 结果 |
|---|---|
| `gofmt -l "D:/Development Project/GO/OpenESB-p1-b"` | 无输出（PASS） |
| `go -C "D:/Development Project/GO/OpenESB-p1-b" test -count=1 ./...` | 全包 PASS |
| `go -C "D:/Development Project/GO/OpenESB-p1-b" vet ./...` | PASS |
| `go -C "D:/Development Project/GO/OpenESB-p1-b" build ./...` | PASS |
| `ESB_SECURITY_POLICY=fail` 弱口令启动 `esb-admin` | `exit=1`，日志含 `security policy finding` 与 `refused to start`，未进入监听 |

## 3. 用例矩阵

| 编号 | 用例 | 预期 | 结果 |
|---|---|---|---|
| TC-01 | `TestParseSecurityPolicy` | 空值默认 `warn`，大小写不敏感识别 `warn/fail/off`，非法值报错 | PASS |
| TC-02 | `TestCheckSecurityCleanConfig` | 强口令、强 token、高熵密钥、严格 SSRF、有账号仓库 → 0 条发现；合法密钥环同样 clean | PASS |
| TC-03 | `TestCheckSecurityDetectsAllWeaknesses` | 弱口令、2 条弱 token、3 条弱密钥（旧密钥 + 2 个 kid）、开放模式、SSRF 放宽均被检出 | PASS |
| TC-04 | `TestCheckSecurityShortAndExamplePasswords` | <12 字符与常见弱口令命中；未设置 `ESB_ADMIN_PASSWORD` 视为未配置而非弱口令 | PASS |
| TC-05 | `TestCheckSecurityInvalidAndExampleKeys` | 示例值、非法 base64、短密钥、全零密钥、非法 keyring 条目均被检出 | PASS |
| TC-06 | `TestEnforceSecurityPolicyGrading` | `warn` 逐条输出 JSON WARN 且不阻断；`fail` 返回错误；`off` 静默跳过 | PASS |
| TC-07 | `TestApplySecurityPolicyFromEnv` | 环境变量驱动三档分级与非法值拒绝 | PASS |

## 4. 实施说明

- `ESB_ADMIN_PASSWORD` 为空时视作「未配置引导口令」，不单独报 `weak_admin_password`，避免仅用静态 token 的部署被误判；此时若无 token 且无账号仓库则由 `open_mode` 检出。
- 按设计第 4.4 节，`esb-proxy` 仅检查自身相关项；本分支按分工红线仅接入 `esb-admin`，`esb-proxy` 不在 B 线允许改动范围内。
