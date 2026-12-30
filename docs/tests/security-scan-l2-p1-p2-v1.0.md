# L2-P1 / L2-P2 漏洞与缺陷扫描报告（v1.0）

- 日期：2026-12-30
- 集成分支：`integration/l2-p1-p2`（基线 `master` @ `a11848f`，任务书提交 `44487f3`）
- 合并输入：
  - 线 P1 `l2-p1-governance` @ `d2f8be3`（合并提交 `5ec0356`）
  - 线 P2 `l2-p2-engineering` @ `c3810e7`（合并提交 `75c3174`）

---

## 1. 扫描范围与方法

1. **改动边界扫描**：`git diff --name-only` 核对两线是否触碰对方白名单或禁改文件（`go.mod`/`go.sum`/`README*`/既有版本化文档）。
2. **代码安全审查**：人工逐段审阅 `masking.go` 性能预过滤、`metrics.go` `sync.Map` 缓存、`handler.go` 查询复用与脱敏跳过、`retention.go` 归档与删除、`accounts_api.go` 认证审计埋点、`admin_audit_api.go` 与 `configstore/admin_audit_query.go` 查询参数绑定、`scripts/check-coverage.sh` 与 `.github/workflows/ci.yml`。
3. **工具扫描**：`gofmt -l .`、`go vet ./...`、`go test -race`、`govulncheck@v1.11.0`、`npm audit --omit=dev`、`bash -n`、PyYAML/JSON 解析、Markdown 本地链接检查。
4. **交叉回归**：P2 新增的脱敏边界测试与 P1 的性能优化合并后在同一测试进程执行。

## 2. 发现并修复的缺陷

### SCAN-01（高危 · 安全）：脱敏子串预过滤可被 JSON `\uXXXX` 键名转义绕过

- **位置**：`internal/syncproxy/masking.go` 的 `maskAuditBody`（P1 小项 3 性能优化新增）。
- **现象**：优化在完整 JSON Decode 前增加了小写子串预检：若原始报文小写文本不含任何脱敏字段名则直接返回原文。攻击者/调用方若把敏感键写成 JSON unicode 转义形式（如 `{"\u0070assword":"s3cr3t"}`），原始字节中不含 `"password"`，预检直接放行；而旧逻辑 JSON 解码后键名还原为 `"password"` 会被掩码为 `***`。
- **风险**：审计库记录未脱敏的密码/令牌/密钥明文（信息泄露）。
- **修复**：仅当报文**不含反斜杠 `\`（JSON 转义符）且不含候选字段子串**时才走快速直通路径；凡含 `\` 的报文一律进入完整 JSON Decode 脱敏路径。同时对 `field` 做 `strings.ToLower` 防御性处理，兼容直接传非小写字段的调用方。无转义普通报文的性能优化收益保持不变。
- **回归测试**：`internal/syncproxy/masking_extra_test.go` 新增 `TestMaskUnicodeEscapedSensitiveKeys`（4 个转义键用例）与 `TestMaskFastPathPreservesCleanBytes`（干净报文字节零改动验证），全部通过。
- **过程记录（如实说明）**：首次修复时分支判断写错（含 `\` 时未执行循环导致 `hasCandidate` 仍为 false 而直接返回），当场被 P2 编写的交叉测试 `TestMaskExtraJSONStringValuesVsPlainStrings` 捕获（含转义字符串值的报文未脱敏）。该测试在 P1、P2 各自独立开发阶段都无法暴露此问题，证明「跨线合并后交叉回归」这道闸的价值；修正分支逻辑后相关测试全部通过。

### SCAN-02（中危 · 存储可靠性）：审计与占位表 DDL 未显式指定 InnoDB / utf8mb4

- **来源**：P2 GAP-13 真库非破坏验证发现本机既有 `esb_call_log` / `esb_request_claim` 实际为 **MyISAM + utf8(utf8mb3)**，继承了 phpStudy `my.ini` 的默认表选项。
- **风险**：
  1. MyISAM 不支持行级锁与事务，仅依赖表级锁，崩溃后易损；审计写入与幂等占位属于高并发核心路径。
  2. 若运维只把默认字符集改为 `utf8mb4` 而保留 MyISAM 默认引擎，P2 实测 `(system_code VARCHAR(128), request_id VARCHAR(128))` 联合主键会因 1024 字节超过 MyISAM 1000 字节索引上限而报 `Error 1071` 建表失败。
- **修复**：`internal/auditstore/mysql.go` 的 `auditSchema` 与 `requestClaimSchema` 末尾显式追加 `ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`。InnoDB 3072 字节索引上限可容纳 1024 字节联合主键。新增 `internal/auditstore/schema_engine_test.go` 断言两条 DDL 均固定引擎与字符集；既有 sqlmock 测试（`regexp.QuoteMeta(auditSchema)`）同步通过。
- **边界说明**：`CREATE TABLE IF NOT EXISTS` **只对新部署建表生效**，不会自动迁移既有表（避免隐式锁表）；既有 MyISAM 表如需迁移，应在维护窗口手工执行 `ALTER TABLE ... ENGINE=InnoDB`（utf8mb3 表迁移前建议先评估 `CONVERT TO CHARACTER SET utf8mb4` 对既有索引的影响），本版本未对任何既有表执行 ALTER。

### SCAN-03（中危 · 构建工具链标准库）：首轮 GitHub Actions CI 检出 Go 1.26.0 标准库 2 条漏洞

- **现象**：PR #30 首次 CI（run `52698756819`）中，Go 单测 `-race` 与覆盖率门槛全部通过，但新增的 `govulncheck@v1.11.0` 步骤失败：检出 `GO-2026-7052`（`net/http/httputil` ReverseProxy 大量 trailers CPU 耗尽）与 `GO-2026-7051`（`net/http` IDNA 处理 CPU 消耗），均来自标准库 `net/http@go1.26`，修复版本为 `net/http@go1.26.12`。
- **根因**：CI 的 `actions/setup-go` 配置为 `go-version-file: go.mod`，而 `go.mod` 写的是 `go 1.26.0`，因此 runner 安装了初始补丁版 `go1.26.0`；开发本机安装的是 `go1.27.5`（已含修复），导致本地 `govulncheck` 扫描结果为 0、与 CI 结果不一致。这也说明「CI 实跑」这道闸不可省略。
- **修复**：`go.mod` 的 `go` 指令改为 `go 1.26.12`（当前 1.26 系列最新补丁版），同步 README 与 Linux 部署说明的最低 Go 版本为 `1.26.12+`；`Dockerfile` 使用 `golang:1.26-bookworm`（浮动最新 1.26 补丁）不受影响。
- **验证**：本地用 `GOTOOLCHAIN=go1.26.12` 强制下载并切换至 `go1.26.12` 工具链实测：`go build ./...` 通过，`govulncheck@v1.11.0 ./...` 输出 `No vulnerabilities found.`，随后推送触发 CI 复跑。

## 3. 其他审查结论（确认无问题或留档边界）

| 检查点 | 结论 |
|---|---|
| 两线文件白名单隔离 | P1 未触碰 P2 独占文件，P2 未修改任何 `internal/syncproxy` 非测试源码；`go.mod`/`go.sum` 零改动、无新增依赖 |
| 归档覆盖风险 | `writeArchive` 使用 `O_CREATE\|O_EXCL` 排他创建 + 冲突递增序号，不会覆盖同日历史归档文件；权限 `0o600`，目录 `0o700` |
| 先归档后删除 | 写入 + `buf.Flush` + `file.Sync` 后重开逐行解析 JSONL 并核对行数，成功才执行 `DELETE ... WHERE id IN (...)`；未配归档目录且未显式 `ALLOW_NO_ARCHIVE=true` 时拒绝删除 |
| 管理审计查询安全 | 仅 `GET`；权限 `PermissionAccountRead`（仅 admin 拥有）；全部过滤值参数绑定；`LIKE` 通配符 `%`/`_`/`\` 转义；列名白名单固定 `ORDER BY id DESC`；`OFFSET` 溢出检查；`page_size` 上限 100 |
| 认证审计不泄密 | `auditAuth` 仅写原因类别（`invalid_credentials`/`account_disabled`/`rate_limited`），不落密码、session token 或哈希；无 principal 时使用显式 `actor/role` 不 panic |
| `recordForward` 缓存一致 | `initMetrics` 由 `metricOnce` 单次初始化，底层 `expvar.Map` 不重建；`sync.Map` 缓存与 map 内 `*expvar.Int`/`*expvar.Float` 指针一致；有并发精度测试覆盖 |
| 查询与脱敏去重 | `systemName == pathCode` 时复用已查得的启用 system，等价于二次查询；未做 transform 时 `base.ReqBody` 与 `outboundBody` 字节相同，跳过重复脱敏不改变结果 |

## 4. 工具扫描结果（集成后实测）

| 工具 / 命令 | 结果 |
|---|---|
| `gofmt -l .` | 空 |
| `go vet ./...` | 0 问题 |
| `go test -race -count=1 -coverprofile=... ./...` | 全部包 `ok`（0 失败，0 数据竞争） |
| 总语句覆盖率 | **73.6%**，`scripts/check-coverage.sh` 门槛 `71%` **PASSED** |
| `go build ./...` | 0 错误 |
| `go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...` | **`No vulnerabilities found.`**（0 可达、0 不可达） |
| `cd web && npm run build`（含 `vue-tsc`） | 通过（2.36s） |
| `npm audit --omit=dev` | 0 漏洞 |
| `bash -n scripts/check-coverage.sh`、`bash -n deployments/linux/deploy.sh` | 通过 |
| PyYAML（`ci.yml`、`alerts.yml`）与 Grafana JSON 解析 | 全部通过 |

## 5. 遗留已知边界（非本轮回归引入）

- **全 HTTP 额外开销 ≤5ms 未达成**：P1 报告进程内口径额外 P50 已降至 1.669ms（达标），完整两跳 HTTP 口径额外 P50 约 9.811ms（未达标），Windows 回环内核开销与双跳排队的量化归因见 `docs/tests/perf-l2-p1-baseline-v1.0.md`。
- **脱敏精度**：保持子串匹配（精确匹配模式在 L3）；非敏感字符串值内的秘密、form 表单 body 不掩码、显式设空 `ESB_AUDIT_MASK_FIELDS=""` 会关闭报文字段掩码（header 掩码独立保留），已在 `unit-l2-p2-masking-audit-flag-v1.0.md` 记录。
- **`alerts.yml` 未新增规则**：文件中已存在 `OpenESBAuditDisabled`（`esb_audit_disabled == 1`，`for: 1m`），避免同名重复告警故未重复追加。
- **模块名**：`github.com/openesb/forwardmq` 本轮不改名，评估结论见 `docs/development/module-name-assessment-v1.0.md`。
