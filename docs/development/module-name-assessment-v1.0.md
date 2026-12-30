# go.mod 模块名与仓库名不一致评估报告（v1.0）

- 对应需求差距：`docs/requirements/requirements-v3.0.md` GAP-12（下半）
- 对应小项：`docs/l2-p2-module-name-assessment`
- 评估日期：2026-12-30
- 评估基线：`l2-p2-engineering` 合入小项 1 后的提交 `0323648`
- 本轮结论：**只评估、不改名**（未修改 `go.mod` 的 `module` 行、任何 `.go` import 或 `go.sum`）

---

## 1. 现状与引用规模实测

### 1.1 基本事实

- `go.mod` 第 1 行：`module github.com/openesb/forwardmq`（仓库内唯一的 `go.mod`，无子模块）。
- 本地 git 远程地址：`origin  https://github.com/Liu-Hsin/OpenESB.git`。
- 两者不一致：模块路径仍保留项目早期名称 `openesb/forwardmq`，而代码托管仓库已迁到 `Liu-Hsin/OpenESB`。

### 1.2 精确引用统计（排除 `.git` 与 `web/node_modules`）

| 统计口径 | 实测数值 |
|---|---|
| `github.com/openesb/forwardmq` 全仓库精确出现次数（`grep -rIoF`） | **146** 次（共 146 行，无单行重复出现） |
| `.go` 文件中出现次数（`--include="*.go"`） | **136** 次 |
| 其中属于 import 字符串（带双引号）的次数/行数 | **136** 次 / **136** 行（非 import 出现 = **0** 次） |
| 涉及的不同 `.go` 文件数 | **92** 个 |
| 涉及的不同被导入包路径数（去重后含子包） | **15** 个（`internal/admin`、`internal/auditstore`、`internal/configstore`、`internal/dispatcher`、`internal/forwarder`、`internal/gateway`、`internal/observability`、`internal/queue`、`internal/retry`、`internal/syncproxy`、`pkg/contract`、`pkg/esb`、`pkg/netguard`、`pkg/password`、`pkg/secretbox`） |
| 非 `.go` 文件中出现次数 | **10** 次，分布在 **7** 个文件 |
| 非 `.go` 中非文档、非 `go.mod` 引用（Dockerfile、compose、CI、scripts、web 等） | **0** 次 |

非 `.go` 的 10 次分布明细：
- `go.mod`：1 次（`module` 声明行）。
- 既有带版本号文档共 6 个文件 9 次：`docs/development/l2-p2-engineering-dev-v1.0.md`（2）、`docs/overview/project-overview-v1.0.md`（3）、`docs/requirements/requirements-v3.0.md`（1）、`docs/tests/code-audit-v1.0.md`（1）、`docs/tests/review-issues-v2.0.md`（1）、`docs/tests/unit-l2-p0-service-credential-error-v1.0.md`（1）。
- `Dockerfile`、`.github/workflows/ci.yml`、`docker-compose.yml`、`scripts/`、`deployments/`、`web/`（除 `node_modules` 外源码中也无）均 **0** 次引用模块路径。

### 1.3 目录名 `cmd/forwardmq` 与模块路径的区分

- `cmd/forwardmq/` 是**历史 v1 异步 WAL 消息队列基线的独立进程入口目录**（含 `main.go`、`env.go`、`metrics.go` 及测试）。`README.md:10`、`docs/overview/project-overview-v1.0.md:88` 等明确说明它属于保留的 v1 异步基线，不参与 v2 同步主链路（主链路入口为 `cmd/esb-proxy`、`cmd/esb-admin`、`cmd/esb-web`）。
- 产物二进制名 `forwardmq`（`Dockerfile` 的 `-o /out/forwardmq`、CI 的 `go build -o bin/forwardmq ./cmd/forwardmq`）来自构建参数与目录名，**与 `go.mod` 的 `module` 路径完全解耦**。
- 因此：执行模块改名（方案 B）**不需要、也不应该**顺带重命名 `cmd/forwardmq` 目录或二进制；反过来，保持模块名不改（方案 A）也不妨碍项目对外使用 OpenESB 品牌。

---

## 2. 候选方案对比

### 方案 A：保持 `github.com/openesb/forwardmq` 不改

**做法**：`go.mod` 的 `module` 行保持现状，不改动任何 import。对外发布继续走 GitHub Release 二进制包 / Docker 镜像 / 源码归档构建。

- **优点**：
  1. **Go 语义完全合法**：`module` 路径对 Go 编译器而言只是一个字符串前缀标识符，本地构建、`go build ./...`、Docker 多阶段构建都不校验它是否与 git remote URL 同名。
  2. **零改动、零并行冲突**：不触碰 92 个 `.go` 文件和 `go.mod`，在 L2-P1（治理/性能线）并行开发期间不会制造大面积 import 冲突，也不污染构建缓存与 `go.sum`。
  3. **无下游破坏面**：若已有 fork、内网镜像仓库或外部 `replace github.com/openesb/forwardmq => ...` 引用，全部继续可用。
- **缺点**：
  1. 模块路径中的组织/仓库名与实际 GitHub 地址不一致，新贡献者初次阅读可能疑惑。
  2. 外部用户无法直接用 `go install github.com/Liu-Hsin/OpenESB/cmd/esb-proxy@latest` 安装（`go install` 远程包模式要求模块声明路径与实际拉取路径匹配；若用旧路径 `go install github.com/openesb/forwardmq/...` 则依赖 `openesb` 组织下存在对应仓库，当前实际仓库在 `Liu-Hsin/OpenESB`，这一点对「源码 clone 后本地构建 / 二进制发行」模式无影响，仅影响远程 `go install` 模式）。

### 方案 B：一次性改为 `github.com/Liu-Hsin/OpenESB`

**做法**：修改 `go.mod` 第 1 行为 `module github.com/Liu-Hsin/OpenESB`，并机械替换全部 `.go` 文件中的 136 处 import 前缀；在独立迁移版本与说明中公告。

- **优点**：
  1. 模块路径与远程仓库 `https://github.com/Liu-Hsin/OpenESB` 完全一致，消除认知歧义。
  2. 支持标准的 `go install github.com/Liu-Hsin/OpenESB/cmd/...` 远程安装与外部模块正常 `require`（无需手写 `replace`）。
- **缺点**：
  1. 一次性 diff 面大：至少 92 个 `.go` 文件（136 行 import）+ `go.mod` 变更；若清理既有版本化文档还会额外触碰一批文档（但按文档规范，既有带版本号文档通常不改，只在新文档说明即可）。
  2. **破坏性变更**：所有下游 `require github.com/openesb/forwardmq ...`、`replace` 指令、fork 分支需要同步改名；否则 `go get` / `go build` 报模块路径不匹配或拉取不存在的 `openesb/forwardmq`。
  3. **并行窗口风险**：若不在代码冻结窗口执行，会与并行开发分支产生大量 import 级冲突。

### 方案 C：双模块 / 子模块 / 兼容转发层过渡

**做法**：保留根 `go.mod` 旧路径，同时新增子目录 `go.mod`（或另建兼容模块 + `replace`）尝试让新旧两个模块路径同时可导入。

- **缺点（评估后认为不值得，不推荐）**：
  1. **Go 没有单模块双路径别名机制**：要让同一包以两个模块路径被导入，必须建第二个模块，而 Go 的类型身份绑定「包路径」，两个路径导入的包类型互不兼容（如旧路径的 `esb.CallLog` 与新路径的 `esb.CallLog` 不是同一类型，接口也无法直接互通），极易引发隐蔽编译/运行错误。
  2. 子模块切分还会割裂 `internal/` 可见性语义与版本标签管理（子模块需要 `sub/dir/vX.Y.Z` 形式的 tag），并迫使下游配置多个 `replace` 才能本地联调，复杂度远超收益。
  3. 对当前「自研自部署、二进制/Docker 交付」的项目形态而言，双模块过渡解决的不是真实痛点，却引入真实的依赖与版本管理负担。

---

## 3. 明确推荐结论

**明确推荐方案 A：本轮及 1.0 前保持 `github.com/openesb/forwardmq` 不改名。**

理由汇总：
1. **投入产出比最优**：项目以源码 clone 构建、Docker 镜像和 Release 二进制包交付为主，模块路径与仓库名不一致不影响任何现有构建、部署、CI 与测试链路（当前 CI、Dockerfile、compose 已实测全部正常工作）。
2. **保护并行开发稳定性**：L2 阶段存在 P1/P2 并行工作线，改名会一次性触碰 92 个 Go 文件，带来无谓冲突与审查噪音。
3. **方案 C 明确排除**：Go 类型系统不支持同包双模块路径共存，伪过渡方案只会制造复杂度和类型不一致风险。
4. **方案 B 留作可选项、由用户单独拍板**：若未来有明确的外部 Go 库/CLI 分发诉求（需要 `go install` 或外部模块 `require`），建议在 **1.0 大版本发布前的独立代码冻结窗口**执行方案 B（利用语义化大版本或 1.0 前的窗口一次性切换，附带迁移说明），并避开所有并行功能分支活跃期。本轮绝不顺手改名。

---

## 4. 若未来拍板执行方案 B：机械迁移步骤清单（本次不执行）

前提：用户明确批准破坏性模块改名；P1/P2 等所有并行分支已合入主干或暂停拉新分支，处于干净的工作树与独立迁移分支（如 `refactor/module-rename-openesb`）中。

1. **基线确认**：`git status --short` 干净；记录基线提交；确认 `go.mod` / `go.sum` 无未提交改动；备份或打临时本地标记 tag（仅本地，不 push）。
2. **全量替换 `.go` import 前缀**（精确带引号前缀替换，避免误伤文档或非模块字符串；`cmd/forwardmq` 目录名保持不变）：
   - Git Bash（Linux/macOS CI 亦可）：
     ```bash
     # 先 dry-run 确认命中 92 个文件、136 行
     grep -rl '"github\.com/openesb/forwardmq' --include="*.go" . | xargs grep -c '"github\.com/openesb/forwardmq'
     # 执行替换（macOS 自带 sed 需 -i ''，Linux 用 -i）
     grep -rl '"github\.com/openesb/forwardmq' --include="*.go" . | while read -r f; do
       sed -i 's|"github\.com/openesb/forwardmq|"github.com/Liu-Hsin/OpenESB|g' "$f"
     done
     ```
3. **修改模块声明**：将 `go.mod` 第 1 行改为 `module github.com/Liu-Hsin/OpenESB`（可用 `go mod edit -module=github.com/Liu-Hsin/OpenESB`，该命令只改 `module` 行；核对 diff 确认未改动其他 require 与 `go.sum`）。`go.sum` 只记录外部依赖哈希，通常无需变动；若变动须逐项审查。
4. **残留核查**：确认全仓库 `.go` 文件与 `go.mod` 中旧路径残留为 0：
   `grep -rnF "github.com/openesb/forwardmq" --include="*.go" . go.mod`（预期无输出）。
   既有带版本号文档中的历史记录保留不改，在新版本迁移说明文档中记录映射关系。
5. **格式化与静态/测试/构建闸口**：
   `gofmt -l .`、`go vet ./...`、`go test -race -count=1 ./...`、`go build ./...` 全过；必要时跑 `go mod tidy` 前先对比 diff（无新外部依赖时通常无需 tidy）。
6. **构建产物与容器验证**：验证 `docker compose build`（或 `Dockerfile` 构建）与 `scripts/check-coverage.sh` 所在 CI 的 `go build` 步骤；确认二进制名 `esb-proxy` / `esb-admin` / `esb-web` / `forwardmq` 不变。
7. **提交与下游通知**：独立提交（commit message 如 `refactor: rename go module to github.com/Liu-Hsin/OpenESB`），合并后发布迁移说明：告知所有 fork/下游将 `require`/`replace` 中的 `github.com/openesb/forwardmq` 替换为 `github.com/Liu-Hsin/OpenESB`。
