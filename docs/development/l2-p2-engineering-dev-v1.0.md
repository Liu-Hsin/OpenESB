# L2-P2 开发任务书：工程规范化（v1.0）

- 对应路线图：`docs/development/l2-roadmap-v1.0.md`（L2-P2）
- 对应需求差距：`docs/requirements/requirements-v3.0.md` GAP-12（CI 覆盖率门槛、`govulncheck`、模块名评估）、GAP-09（脱敏精度边界）、GAP-14（`ESB_ALLOW_NO_AUDIT` 提示）、GAP-13（真库前后对照验证补齐）
- 工作线分支：`l2-p2-engineering`（工作树独立，基于 `integration/l2-p1-p2`）
- 并行约束：另一线 `l2-p1-governance` 同时开发，必须严格遵守下方「文件改动白名单」

---

## 1. 文件改动白名单（超出范围一律禁止）

**允许修改/新增**：
- `.github/workflows/ci.yml`（或新增 `.github/workflows/*.yml`）
- `scripts/`（新增覆盖率检查脚本 `check-coverage.sh` 与可选 `check-coverage.ps1`）
- `internal/syncproxy/`：**仅允许新增测试文件**（如 `masking_extra_test.go`），**严禁修改该目录任何非测试 `.go` 文件**（`internal/syncproxy` 源码归 P1 性能线独占，防冲突）
- `cmd/esb-proxy/`（`main.go` 的提示文案常量与告警文案，以及对应 `main_test.go` 或新增测试文件）
- `deployments/prometheus/alerts.yml`（仅追加 `esb_audit_disabled` 降级告警规则，其他规则不动）
- `docs/development/module-name-assessment-v1.0.md`、`docs/tests/unit-l2-p2-*-v1.0.md`、`docs/tests/l2-p2-*-v1.0.md`

**禁止触碰**（归 P1 线或集成层）：
- `internal/auditstore/`、`internal/configstore/`、`internal/admin/`、`pkg/`、`web/`
- `Dockerfile`、`docker-compose.yml`、`.env.example`、`deployments/linux/`
- `README.md`、`README_EN.md`、`docs/README.md`、任何既有带版本号文档
- `go.mod` 的 `module` 行（本轮只做改名评估文档，不执行改名）与 `go.sum`（**禁止新增运行时外部 Go 依赖**；`govulncheck` 用 `go run ...@v1.11.0` 方式运行，不写进 `go.mod`）

## 2. 小项拆分（每小项独立分支，从 `l2-p2-engineering` 拉出，单测通过后合并回 `l2-p2-engineering`）

### 小项 1：`ci/l2-p2-coverage-vuln` — CI 覆盖率门槛与依赖漏洞扫描（GAP-12 上半）

- **先实测基线**：运行 `go test -count=1 -coverprofile=coverage.out ./...`（跑完删除 `coverage.out` 或用临时路径，不提交 coverage 文件），用 `go tool cover -func` 得出**总语句覆盖率**实际值。
- **脚本**：新增 `scripts/check-coverage.sh`（bash，可从覆盖率文件或已跑测试提取总覆盖率并与阈值比较）：
  - 支持参数或环境变量 `COVERAGE_THRESHOLD`（默认阈值取**实测总覆盖率向下取整再减 1 个百分点**，确保当前代码稳定通过，又为后续下滑兜底）。
  - 阈值不是数字或在 `[0,100]` 外时明确报错退出非 0。
  - 覆盖率低于阈值时打印总覆盖率、阈值并 `exit 1`；通过时 `exit 0`。
  - 本地实测三种场景并记录输出：默认阈值通过、显式 `COVERAGE_THRESHOLD=99` 失败退出非 0、非法阈值报错退出非 0。测试后清理所有临时 `coverage.out`。
- **CI**：修改 `.github/workflows/ci.yml`：
  - Go 测试步骤改为带 `-coverprofile=coverage.out` 并在之后调用 `bash scripts/check-coverage.sh coverage.out`（路径参数自行约定一致）。
  - 新增 `govulncheck` 步骤：用 `go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...`（锁定版本 `@v1.11.0`，避免 `@latest` 漂移导致 CI 不可复现）。注意 CI runner 访问 `proxy.golang.org` 与 `vuln.go.dev` 默认可达，不要给 CI 写死国内镜像源（除非保留默认代理回退，如 `GOPROXY=https://proxy.golang.org,direct` 默认即可）。
  - `permissions` 保持最小权限；不破坏现有 `Package distribution` job 的触发条件。
- **文档**：`docs/tests/unit-l2-p2-ci-gates-v1.0.md`（实测覆盖率、阈值取值理由、脚本三种场景实测输出、YAML 语法校验结果）。

### 小项 2：`docs/l2-p2-module-name-assessment` — `go.mod` 模块名改名评估（GAP-12 下半）

- 现状：模块名 `github.com/openesb/forwardmq`，实际远程仓库 `https://github.com/Liu-Hsin/OpenESB`。
- 用 `grep`/`rg` 统计引用规模（精确数字写进文档）：`module` 路径在 `.go` 文件 import 中出现次数、非 `.go` 文件（Dockerfile、脚本、文档、配置）引用次数；检查 `cmd/forwardmq` 是否属于历史 v1 基线目录名（区分「目录名 forwardmq」与「module 路径」）。
- 产出 `docs/development/module-name-assessment-v1.0.md`：
  - 方案 A：保持 `github.com/openesb/forwardmq` 不改（兼容既有构建缓存与外部引用成本最低，仓库名与模块名不一致但 Go 完全允许）；方案 B：一次性改为 `github.com/Liu-Hsin/OpenESB`（彻底一致，但所有 import 变动、`go.mod` module 行变更、下游 `replace`/fork 引用失效，需独立迁移版本与说明）；方案 C：双模块/`go.mod` 子模块过渡（复杂度高，评估是否值得）。
  - **给出明确推荐结论与理由**（推荐 A 作为 1.0 前稳妥策略，或推荐 B 并给出独立迁移窗口与机械替换脚本方案；结论必须有工程论证，不能模棱两可）。本轮**只评估不改名**，改名属破坏性变更，须用户单独拍板后在独立分支执行。
- 测试文档：`docs/tests/unit-l2-p2-module-assessment-v1.0.md`（记录引用点统计命令与实际统计数字、核对结论）。

### 小项 3：`test/l2-p2-masking-and-audit-flag` — 脱敏边界、`ESB_ALLOW_NO_AUDIT` 提示与真库非破坏验证（GAP-09/14/13）

**A. 脱敏边界（GAP-09，不改默认行为）**
- 先读 `internal/syncproxy/masking.go` 与 `masking_test.go` 了解现有规则（大小写不敏感子串匹配等）。
- 新增 `internal/syncproxy/masking_extra_test.go`：固定并验证当前行为边界，包括大小写混合 key、子串误伤示例（如配置 `token` 时 `tokenizer` 字段也被掩码——**按当前真实行为断言**，并在测试注释说明这是已知子串语义、精确匹配升级归 L3）、嵌套对象与数组内对象、JSON 字符串值与普通字符串值差异、`ESB_AUDIT_MASK_FIELDS` 多字段/空格/空值解析、敏感 HTTP 头键名（`Authorization`、`Cookie` 等）大小写处理。
- 测试全部通过（若发现真实 panic/泄露 bug，先记录到文档并在回复中报告，不要顺手改 `masking.go`——因为 `masking.go` 若需改属于与 P1 协调的范围，先上报）。

**B. `ESB_ALLOW_NO_AUDIT` 提示文案（GAP-14）**
- 读 `cmd/esb-proxy/main.go`（约 L38–L55）的 `auditDSNRequiredMessage` 与降级分支 `logger.Warn(...)`。
- 将降级告警文案改得更醒目且明确指出**副作用不止审计**：同时失去幂等重放保护/防重复占位（`esb_request_claim` 去重依赖审计库）与手动重试审计记录，存在重复提交风险，仅限演示或应急，生产必须配 `ESB_MYSQL_DSN` 并建议配合告警 `esb_audit_disabled == 1`（英文文案风格与现有 `logger.Warn` 一致，同时更新 `auditDSNRequiredMessage` 使其提示同样明确，注意检查 `cmd/esb-proxy/main_test.go` 是否断言旧文案并同步更新）。
- 在 `deployments/prometheus/alerts.yml` 追加告警 `OpenESBAuditDisabled`（表达式 `esb_audit_disabled == 1`，`severity: warning` 或 `critical` 按现有文件风格，`for: 5m`，带 annotations 说明降级风险；YAML 用 python 解析校验语法通过）。
- 补/更新单测验证新文案与指标行为。

**C. 真库前后对照验证（GAP-13，非破坏原则）**
- 本机 MySQL 8.0.12（phpStudy）：地址 `127.0.0.1:3306`，用户 `OpenESB`，密码 `OpenESB`，库名 `openesb`（客户端路径 `/d/Service/phpstudy_pro/Extensions/MySQL8.0.12/bin/mysql.exe`，用 `MYSQL_PWD` 环境变量传密码，不要在命令行 `-p` 明文导致进程列表暴露，也不要在文档里泄露其他系统密码——`OpenESB/OpenESB` 是本地测试库口令可写明为本地测试环境凭据）。
- **铁律（防破坏与防跨线干扰）**：
  - **只允许创建/删除 `tmp_l2p2_` 前缀的临时表**，完成后必须 `DROP TABLE` 清理干净并验证无残留。
  - **严禁对 `esb_call_log`、`esb_request_claim` 或任何既有业务表执行 `TRUNCATE` / `DELETE` / `DROP` / `ALTER`**；只读 `SELECT` 可以。
  - 不连接/不修改其他数据库（如 `TestOpenESB`）。
- 验证内容（针对**既有已合入**的审计修复做真库复现，不涉及 P1 未合入代码）：
  1. 建 `tmp_l2p2_claim`（结构与 `esb_request_claim` 相同的联合主键 `system_code, request_id`），并发多线程 `INSERT` 同一 `(system_code, request_id)`（用 `go run` 写一次性验证程序放系统临时目录 `os.TempDir()`，跑完删除源码与二进制；用 `go-sql-driver/mysql` 依赖在仓库内临时测试文件或 `go run` 配合模块缓存运行），验证只有 1 个成功、其余 `Duplicate entry`（1062），证明原子占位防重放依赖的数据库约束真实生效；完成后 DROP。
  2. 建 `tmp_l2p2_log`（含 `utf8mb4` JSON 列与 `DATETIME(3)`），插入含中文与特殊字符 `<script>` 的审计 JSON，读回验证编码/JSON 完整性；DROP。
  3. 把真实复现过程、SQL/并发结果、清理确认写入 `docs/tests/l2-p2-mysql-verification-v1.0.md`（GAP-13 对照说明：哪些已有真库证据、本次补了哪些、哪些仍需目标环境验证）。

- 测试文档：`docs/tests/unit-l2-p2-masking-audit-flag-v1.0.md`。

## 3. 提交前必过闸（每个小项合并回 `l2-p2-engineering` 前）

```bash
gofmt -l .          # 必须为空
go vet ./...
go test -race -count=1 ./...
go build ./...
bash -n scripts/check-coverage.sh   # 涉及 shell 脚本的小项
```

- 严禁 `git push`、严禁创建 PR、严禁修改/删除 `master` 或 `integration/l2-p1-p2`。
- 最终保持 `l2-p2-engineering` 分支 HEAD 为合并后最新提交，工作区干净（`git status --short` 无未跟踪临时文件）。
