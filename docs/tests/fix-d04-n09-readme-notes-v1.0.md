# D-04 / N-09 双语 README 集成阶段修订要点（v1.0）

> 对应评审条目：`docs/tests/review-issues-v2.0.md` §5 D-04、§4 N-09（并同步 §5 N-10 文案口径）
> 分支：`fix/d04-n09-readme-notes` · 基线：`139793e`（`fix/b03-request-claim`）
> **本分支不修改 `README.md` / `README_EN.md`**，以下为集成阶段统一更新双语 README 的核对清单；同时本分支修正 `internal/syncproxy/credential.go` 的错误文案与漂移注释，并补充单测。

## 1. 必须同步修订的 README 要点（中英文逐条同步）

| # | 条目 | 位置（当前 README.md / README_EN.md） | 必须修订为 |
|---|---|---|---|
| 1 | **A-03 必填 MySQL DSN** | 首段（L5 / L5）、特性表「全量异步审计」（L32 / L32~33）、部署片段（L94/102/131）、proxy 环境变量 `ESB_MYSQL_DSN`（L150 / L150） | `ESB_MYSQL_DSN` 对 `esb-proxy` 为**必填**；删除「可留空」表述。区分「未配置」与「配置后不可达」：未配置默认拒绝启动并报错 `MySQL audit DSN is required; set ESB_MYSQL_DSN or ESB_ALLOW_NO_AUDIT=true for explicit degradation`；仅 `ESB_ALLOW_NO_AUDIT=true` 可显式降级为 noop 审计（打印 WARN，全量审计与 `request_id` 幂等保护均关闭，`/healthz/ready` 与 legacy `/healthz` 报 `degraded: true`、`audit_disabled: true`，`/metrics` 输出 `esb_audit_disabled 1`）。「全量异步审计」措辞须附加「需配置 `ESB_MYSQL_DSN`」前提；「全量」不再无条件成立。 |
| 2 | **A-02 监听面收敛与 TLS** | 端口/监听说明（L32~44、L100、L172 / L43~44、L100、L172） | `ESB_ADMIN_ADDR` 默认值由 `:8081` 改为 `127.0.0.1:8081`（不再监听全部网卡）；补充可选 TLS 变量：proxy `ESB_PROXY_TLS_CERT` / `ESB_PROXY_TLS_KEY`，admin `ESB_ADMIN_TLS_CERT` / `ESB_ADMIN_TLS_KEY`，web `ESB_WEB_TLS_CERT` / `ESB_WEB_TLS_KEY`。同时把 `esb-admin` / `esb-web` 反向代理默认上游地址口径与 `127.0.0.1:8081` 对齐。 |
| 3 | **A-01 数据面入站认证** | 架构/安全说明与 proxy 环境变量表（L148~165 / L148~165） | 新增 `ESB_DATA_AUTH_SECRET`（入站签名密钥）与 `ESB_DATA_AUTH_REQUIRED`（是否强制校验）；说明入站认证失败返回 `ESB_40101`，并说明未配置密钥/未开启强制时的行为与调用方需携带的签名头口径。 |
| 4 | **B-02 审计脱敏与角色裁剪** | 审计/日志说明与环境变量表（L148~165、日志查询章节 / 同位置） | 新增 `ESB_AUDIT_MASK_FIELDS`（报文 body 字段级脱敏）；说明 `viewer` 角色查询审计日志时按角色裁剪敏感字段，不再可查看全部报文明文；原有头部脱敏范围保持。 |
| 5 | **B-05 关闭管理面开放模式** | 安装/首次启动与权限说明（L199、L231 / L199、L231） | 管理面不再允许「无 `ESB_ADMIN_TOKEN` 且无账号库」的开放模式；必须配置 `ESB_ADMIN_TOKEN` 或创建启用管理员账号（启动期安全策略可设为 `fail` 阻断开放模式）。删除任何「默认全开放/免登录可用」的暗示。 |
| 6 | **N-01 ready 审计失败语义** | `ESB_READY_MAX_AUDIT_FAILURES` 行（L162 / L162） | 明确为 **60s 滑动窗口**内的审计失败数阈值（非累计计数），短暂 MySQL 故障恢复后窗口滑过即可恢复 ready；同时可补充 ready body 的 `audit_failures_window` 字段说明。 |
| 7 | **N-09 升级说明（必加章节）** | 升级/迁移章节（当前缺失，建议置于运维/升级段） | 会话令牌改为 SHA-256 哈希落库且不做明文双读兼容：**升级后旧明文会话一次性全部失效，所有管理台需重新登录**；并说明数据库将新增 `esb_request_claim` 表（主键 `(system_code, request_id)`，用于转发前原子占位去重），升级时需确保审计库账号具备 `CREATE TABLE` 权限或提前执行建表。 |
| 8 | **D-04 `ESB_ADMIN_TOKEN` 权限口径** | `ESB_ADMIN_TOKEN` 行（L177 / L177）、权限说明（L231 / L231） | 明确标注该令牌**等同超级管理员、完全绕过 RBAC 角色与登录限流**，仅供受信任的自动化调用使用，不得下发给只读用户。 |
| 9 | **B-03 / A-03 运维影响补充** | 健康检查与部署脚本说明（L140 / L140） | `deploy.ps1` 轮询 legacy `/healthz`；显式降级（无 MySQL）时 `degraded: true` 会暴露该信号；并发重复 `request_id` 现在按 `system_code` 隔离，唯一键冲突返回 `409 / ESB_40901`，失败方释放占位以便手动重试。 |
| 10 | **D-04 / N-10 凭据错误提示口径** | `ESB_CREDENTIAL_KEY` / `ESB_CREDENTIAL_KEYS` 行（L180~181 / 同位置） | 凭据解密不可用时错误文案提示 `ESB_CREDENTIAL_KEY` 或 `ESB_CREDENTIAL_KEYS`；proxy 首次读取密钥后由 `sync.Once` 缓存，密钥轮换后需重启 proxy 进程；历史未加密明文凭据不再兼容放行，会直接解密失败。 |

## 2. 本分支代码改动与单测

- `internal/syncproxy/credential.go`：
  - `errCredentialUnavailable` 文案同时提示 `ESB_CREDENTIAL_KEY` 与 `ESB_CREDENTIAL_KEYS`。
  - 修正 `credentialCipher` 注释（说明 `sync.Once` 首次读取缓存与重启语义）及 `openCredential` 注释（说明明文不再原样返回，不改加密逻辑与兼容行为）。
- `internal/syncproxy/credential_test.go`：单测覆盖错误文案与未配置密钥时的返回值。

| 用例 | 预期 | 结果 |
|---|---|---|
| `TestCredentialUnavailableMessageMentionsBothKeyEnvVars` | 文案包含两个环境变量名；无密钥时 `openCredential` 返回 `errCredentialUnavailable` | PASS |

## 3. 验证命令与结果

```
gofmt -l "D:/Development Project/GO/OpenESB-r2-b"          # 空
go -C "D:/Development Project/GO/OpenESB-r2-b" test -count=1 ./...  # 全包通过
go -C "D:/Development Project/GO/OpenESB-r2-b" vet ./...          # 通过
go -C "D:/Development Project/GO/OpenESB-r2-b" build ./...        # 通过
```
