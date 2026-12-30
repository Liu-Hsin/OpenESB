# L2-P1 / L2-P2 集成与全量回归测试报告（v1.0）

- 日期：2026-12-30
- 集成分支：`integration/l2-p1-p2`（从 `master` @ `a11848f` 拉出）
- 开发方式：两份任务书（`l2-p1-governance-perf-dev-v1.0.md`、`l2-p2-engineering-dev-v1.0.md`）+ 两座独立工作树 + 两个子智能体并行开发，6 个小项各自独立分支、单测与带版本号测试文档
- 关联扫描报告：`docs/tests/security-scan-l2-p1-p2-v1.0.md`

---

## 1. 需求覆盖总览

| 小项 | 对应 GAP | 分支 | 交付内容 | 测试/验证文档 |
|---|---|---|---|---|
| P1-1 审计保留期归档 | GAP-05 | `feat/l2-p1-audit-retention` | `internal/auditstore/retention.go` + `esb-admin` 后台装配：默认关闭、先归档校验后删除（默认只归档）、`id` 分批、排他文件名、`TryLock` 防重入、优雅停机 | `docs/tests/unit-l2-p1-audit-retention-v1.0.md`；运维手册 `docs/operations/audit-retention-v1.0.md` |
| P1-2 管理审计查询与界面 | GAP-10 | `feat/l2-p1-admin-audit-ui` | 登录成功/失败/限流/登出事件入库；`GET /api/admin-audit`（`PermissionAccountRead`、分页/筛选/关键字）；前端 `AdminAuditView.vue` 与菜单/路由 | `docs/tests/unit-l2-p1-admin-audit-v1.0.md` |
| P1-3 500 并发性能复测与优化 | GAP-06 | `perf/l2-p1-forward-baseline` | 500 worker 精确压测工具 + QPC 计时 + CPU profile；消除 `maskAuditBody` 冗余 JSON Decode 与 `recordForward` 全局锁、合并重复 system 查询、出站连接池扩容 | `docs/tests/perf-l2-p1-baseline-v1.0.md` |
| P2-1 CI 覆盖率与漏洞扫描 | GAP-12（CI 部分） | `ci/l2-p2-coverage-vuln` | `scripts/check-coverage.sh`（默认阈值 71，支持 `COVERAGE_THRESHOLD`）；`ci.yml` 覆盖率输出与门槛步骤 + 锁定 `govulncheck@v1.11.0` 扫描步骤 | `docs/tests/unit-l2-p2-ci-gates-v1.0.md` |
| P2-2 模块名改名评估 | GAP-12（命名部分） | `docs/l2-p2-module-name-assessment` | 引用规模统计（模块路径 146 处引用 / `.go` 136 处 import）与方案 A/B/C 论证，推荐方案 A 保持现状不改名（本轮不改 `module` 行） | `docs/development/module-name-assessment-v1.0.md`、`docs/tests/unit-l2-p2-module-assessment-v1.0.md` |
| P2-3 脱敏边界、降级提示与真库验证 | GAP-09 / GAP-14 / GAP-13 | `test/l2-p2-masking-and-audit-flag` | 脱敏子串边界固定测试（含 L3 精确匹配升级前的语义基线）；`ESB_ALLOW_NO_AUDIT` 提示明确双关闭副作用；MySQL 临时表并发 1062 与 utf8mb4 JSON 验证 | `docs/tests/unit-l2-p2-masking-audit-flag-v1.0.md`、`docs/tests/l2-p2-mysql-verification-v1.0.md` |

## 2. 集成过程与扫描修复

1. 两线合并回 `integration/l2-p1-p2` 均为 **零文本冲突**（严格文件白名单隔离）。
2. 合并后交叉回归发现并修复 2 项缺陷（详见扫描报告）：
   - **SCAN-01**：脱敏子串预过滤的 JSON `\u` 转义键绕过风险 → 含反斜杠报文一律走完整 JSON Decode，并补充 4 个转义键测试用例；交叉测试还当场拦截了一次修复中间态的判断失误。
   - **SCAN-02**：审计与占位表 DDL 未指定存储引擎/字符集导致继承主机默认 MyISAM + utf8mb3 → DDL 显式固定 `ENGINE=InnoDB DEFAULT CHARSET=utf8mb4` 并补测试。
3. **PR #30 首轮 CI 复验与工具链修复**：首次推送后 `Go vet, test and build` 中的单测/覆盖率通过，但新加的 `govulncheck` 检出 Go 1.26.0 标准库 2 条 `net/http` 漏洞（修复于 `go1.26.12`，本机 Go 1.27.5 故本地未扫出）→ `go.mod` `go` 指令抬至 `go 1.26.12`，经 `GOTOOLCHAIN=go1.26.12` 本地复扫 0 漏洞后重推（详见扫描报告 SCAN-03）。

## 3. 全量回归结果（集成修复后实测）

### 3.1 Go 与 CI 门槛

| 命令 | 实测结果 |
|---|---|
| `gofmt -l .` | 输出为空 |
| `go vet ./...` | 通过，0 告警 |
| `go test -race -count=1 -coverprofile=<tmp> ./...` | **16 个含测试包全部 `ok`**，3 个无测试包正常跳过，0 数据竞争 |
| `scripts/check-coverage.sh <tmp>` | `Coverage check PASSED: total coverage 73.6% >= threshold 71%` |
| `go build ./...` | 通过 |
| `govulncheck@v1.11.0 ./...` | `No vulnerabilities found.` |

关键包覆盖率：admin 81.0%、syncproxy 79.9%、auditstore 78.2%、configstore 78.2%、pkg/secretbox 91.1%、pkg/password 98.0%、pkg/netguard 96.3%（总覆盖率被 `cmd/esb-admin` 24.6% 与无测试文件包拉低至 73.6%，门槛 71% 留有合理余量）。

### 3.2 前端、脚本与配置

- `cd web && npm run build`：`vue-tsc -b` 类型检查 + Vite 构建通过（产物 `dist/assets/index-*.js` 227.50 kB）。
- `npm audit --omit=dev`：0 漏洞。
- `bash -n scripts/check-coverage.sh`、YAML（`ci.yml`、`alerts.yml`）解析：全部通过。
- Markdown 本地链接检查：69 份 Markdown 文件 0 缺失链接（新增文档索引后再次校验通过）。

### 3.3 集成后性能基准交叉核对

集成修复后（含 `\` 反斜杠预检）以 `ESB_PERF_BENCH_REQUESTS=10000 go test -run '^$' -bench '^BenchmarkForward500$' -benchtime=1x -count=1 ./internal/syncproxy` 复跑（500 并发，本机单次非交错配对轮）：

| 场景 | QPS | P50 (ms) | P95 (ms) | P99 (ms) | 错误 |
|---|---|---|---|---|---|
| `direct`（直连 mock B） | 69,833 | 1.495 | 20.41 | 29.77 | 0 |
| `inproc`（进程内 proxy） | 49,063 | 7.311 | 22.01 | 32.52 | 0 |
| `proxy_http`（完整 HTTP 两跳 proxy） | 26,118 | 14.02 | 31.99 | 46.95 | 0 |

- 本单轮 `inproc` 相对直连的 P50 差值为 5.82ms（未交错配对，包含 mock B 与直连调度波动）；P1 正式报告采用同 mock B 配对交替 5 轮取中位，测得进程内额外 P50 中位 **3.443ms → 1.669ms**、HTTP 额外 P50 中位 **10.772ms → 9.811ms**（QPS +9.0%）。两组数字趋势一致，`\` 转义预检未对无转义普通报文造成可感知回退。
- 脱敏测试新增 6 个用例在 `-race` 下全部通过。

### 3.4 MySQL 真库非破坏验证摘要（P2 执行）

- 本机 phpStudy MySQL 8.0.12（验证时临时启动 mysqld，结束后停止，3306 恢复关闭）。
- 临时表 `tmp_l2p2_claim`（InnoDB）与 `tmp_l2p2_claim_myisam`（MyISAM）：各 5 轮 × 50 并发同键 INSERT，每轮均 **1 成功 + 49 个 1062 唯一键冲突 + 落库 1 行**。
- 临时表 `tmp_l2p2_log`：中文、`<script>` 字面量、转义字符与 emoji 写入读回完全一致，毫秒时间戳无精度损失。
- 清理核验：临时表残留 0；既有表行数前后不变（`esb_call_log` 43→43、`esb_request_claim` 11→11），临时 Go 程序与日志已删除。

## 4. 未验证项与目标环境验收清单

以下项本机条件不足或未获远程授权，**未执行**，需推 PR 后 CI 或目标主机补齐：

1. **GitHub Actions 实跑**：PR #30 首轮 CI 已验证覆盖率门槛在 runner 上通过、`govulncheck` 能正确检出标准库漏洞；`go 1.26.12` 修复后复跑的 CI 结果以合并前最终检查为准。
2. **保留期归档真实 MySQL 联调与恢复演练**：`retention.go` 单测使用 `sqlmock` 与临时目录，未在真实 MySQL 上对过期行做 JSONL 归档后删除再回导验证。
   - 目标主机步骤：配置 `ESB_AUDIT_RETENTION_DAYS=30`、`ESB_AUDIT_ARCHIVE_DIR=/var/lib/openesb/archive`（先保持 `DELETE=false` 观察一轮日志与文件内容），确认无误后再开 `DELETE=true`；演练时将 JSONL 回导临时表核对行数与关键字段。
3. **管理审计浏览器人工 E2E**：`AdminAuditView.vue` 已通过类型检查与生产构建，后端 API 有 httptest 覆盖；未在浏览器手工点击验证分页/筛选交互。
4. **既有 MyISAM 表引擎迁移**：本次只改新建表 DDL；既有表迁移需停机窗口人工执行并验证。
5. **多副本部署下保留期删除**：`TryLock` 仅防单进程内重入；多副本同开 `DELETE=true` 时任务不互斥（结果幂等但会重复读扫），生产多副本建议仅一个实例开启删除。
