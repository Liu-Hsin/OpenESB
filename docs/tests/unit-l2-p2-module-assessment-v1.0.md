# 模块名评估引用统计核对记录（v1.0）

- 对应小项：`docs/l2-p2-module-name-assessment`（GAP-12 下半）
- 验证日期：2026-12-30
- 统计基线：分支 `docs/l2-p2-module-name-assessment`（从 `l2-p2-engineering` 提交 `0323648` 拉出），**写入本次两份评估文档之前**执行 grep，避免自引用污染计数。
- 排除范围：`.git` 与 `web/node_modules`（命令中统一使用 `--exclude-dir=.git --exclude-dir=node_modules`，排除所有 `node_modules` 目录）。

---

## 1. 统计命令与实际输出

以下命令均在仓库根目录 `D:/Development Project/GO/OpenESB-l2p2` 的 Git Bash 中执行。

### 1.1 全仓库精确字符串总次数（`grep -rIoF` 按匹配次数计）

```bash
grep -rIoF --exclude-dir=.git --exclude-dir=node_modules "github.com/openesb/forwardmq" . | wc -l
```
实际输出：
```
146
```
（与 `grep -rIFn ... | wc -l` 的行数统计结果一致，均为 `146`，说明没有同一行多次出现的情况。）

### 1.2 `.go` 文件中的出现次数

```bash
grep -rIoF --include="*.go" --exclude-dir=.git --exclude-dir=node_modules "github.com/openesb/forwardmq" . | wc -l
```
实际输出：
```
136
```

涉及的不同 `.go` 文件数：
```bash
grep -rIl --include="*.go" --exclude-dir=.git --exclude-dir=node_modules "github.com/openesb/forwardmq" . | wc -l
```
实际输出：
```
92
```

属于 import 引号字符串的行数（含子包路径）：
```bash
grep -rInE --include="*.go" --exclude-dir=.git --exclude-dir=node_modules '"github\.com/openesb/forwardmq(/[^"]*)?"' . | wc -l
```
实际输出：
```
136
```
非 import 行（`.go` 中出现但不带模块路径双引号前缀的行）：
```bash
grep -rInF --include="*.go" "github.com/openesb/forwardmq" . | grep -v '"' | wc -l
```
实际输出：
```
0
```
结论：`.go` 中的 136 次出现 **100% 是 import 路径**，没有字符串常量、注释或测试断言里硬编码的模块路径。

不同被导入包路径数（`sort -u`）：
```bash
grep -rhoE '"github\.com/openesb/forwardmq(/[^"]*)?"' --include="*.go" --exclude-dir=.git --exclude-dir=node_modules . | sort -u | wc -l
```
实际输出：
```
15
```
15 个去重包路径分别为：`internal/{admin,auditstore,configstore,dispatcher,forwarder,gateway,observability,queue,retry,syncproxy}`（10 个）与 `pkg/{contract,esb,netguard,password,secretbox}`（5 个）。

### 1.3 非 `.go` 文件中的出现次数与分布

```bash
grep -rIoF --exclude="*.go" --exclude-dir=.git --exclude-dir=node_modules "github.com/openesb/forwardmq" . | wc -l
```
实际输出：
```
10
```
文件数：
```bash
grep -rIlF --exclude="*.go" --exclude-dir=.git --exclude-dir=node_modules "github.com/openesb/forwardmq" . | wc -l
```
实际输出：
```
7
```
逐文件计数命令与输出：
```bash
for f in $(grep -rIlF --exclude="*.go" --exclude-dir=.git --exclude-dir=node_modules "github.com/openesb/forwardmq" .); do
  echo "$f: $(grep -cF 'github.com/openesb/forwardmq' "$f")"
done
```
```
./docs/development/l2-p2-engineering-dev-v1.0.md: 2
./docs/overview/project-overview-v1.0.md: 3
./docs/requirements/requirements-v3.0.md: 1
./docs/tests/code-audit-v1.0.md: 1
./docs/tests/review-issues-v2.0.md: 1
./docs/tests/unit-l2-p0-service-credential-error-v1.0.md: 1
./go.mod: 1
```

排除 `docs` 目录后非 `.go` 引用（验证 Dockerfile/CI/scripts/配置是否引用模块路径）：
```bash
grep -rInF --exclude="*.go" --exclude-dir=.git --exclude-dir=node_modules --exclude-dir=docs "github.com/openesb/forwardmq" .
```
实际输出：
```
./go.mod:1:module github.com/openesb/forwardmq
```
即非文档、非 `.go` 的配置/构建文件中仅 `go.mod` 的 `module` 行 1 处引用；`Dockerfile`、`docker-compose.yml`、`.github/workflows/ci.yml` 均 **0** 处引用模块路径。

### 1.4 目录名 `cmd/forwardmq` 与 v1 基线核对

命令：
```bash
grep -rInF --exclude="*.go" --exclude-dir=.git --exclude-dir=node_modules "cmd/forwardmq" . | grep -E "README|Dockerfile|ci.yml"
ls cmd/forwardmq
```
关键输出摘录：
```
./.github/workflows/ci.yml:51:          go build -o bin/forwardmq ./cmd/forwardmq
./Dockerfile:19: && CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/forwardmq ./cmd/forwardmq
./README.md:10:> v1.0 的异步 WAL 消息队列基线保留在 `cmd/forwardmq` 与 `internal/gateway`、...
./README.md:71:go build -o bin/forwardmq.exe ./cmd/forwardmq   # 可选：v1 异步基线
env.go
main.go
main_test.go
metrics.go
metrics_test.go
```
核对结论：`cmd/forwardmq` 确认为历史 v1 异步基线入口目录名；产物名 `forwardmq` 由 `go build -o` 参数指定，与 `go.mod` 模块路径无耦合。

### 1.5 模块与远程仓库核对

```bash
find . -name go.mod -not -path "./.git/*" -not -path "*/node_modules/*"
git remote -v
```
输出：
```
./go.mod
origin	https://github.com/Liu-Hsin/OpenESB.git (fetch)
origin	https://github.com/Liu-Hsin/OpenESB.git (push)
```
`go.mod` 第 1 行保持 `module github.com/openesb/forwardmq`（本轮未改）。

---

## 2. 核对结论与合并闸口

- 文档 `docs/development/module-name-assessment-v1.0.md` 中的全部统计数字（146 / 136 / 92 / 15 / 10 / 7）与上述实测命令输出一致。
- 本轮只产出评估与测试两份新文档，未修改 `go.mod`（含 `module` 行）、`go.sum` 或任何 `.go` 文件。
- 合并回 `l2-p2-engineering` 前执行闸口：`gofmt -l .`（输出为空）、`go vet ./...`、`go test -race -count=1 ./...`、`go build ./...`，均通过。
