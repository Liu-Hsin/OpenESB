# L2-P2 CI 覆盖率门槛与依赖漏洞扫描验证记录（v1.0）

- 对应小项：`ci/l2-p2-coverage-vuln`（GAP-12 上半）
- 验证日期：2026-12-30
- 验证环境：Windows amd64，Go 1.27.5（`go.mod` 声明 `go 1.26.0`），Git Bash；`govulncheck` 锁定 `@v1.11.0`

---

## 1. 覆盖率基线实测与默认阈值取值

实测命令（输出 profile 放系统临时目录，测完即删，不提交）：

```bash
go test -count=1 -coverprofile="$TEMP/l2p2-coverage.out" ./...
go tool cover -func="$TEMP/l2p2-coverage.out"
```

- 测试退出码：`0`（全部包通过，`-race` 另行在合并闸口验证）。
- `go tool cover -func` 汇总行实测总语句覆盖率：**`72.4%`**（`total: (statements) 72.4%`）。
- 各包覆盖率摘要：`cmd/esb-admin` 25.2%、`cmd/esb-proxy` 63.6%、`cmd/esb-web` 60.3%、`cmd/forwardmq` 56.8%、`internal/admin` 80.5%、`internal/auditstore` 74.4%、`internal/configstore` 71.2%、`internal/dispatcher` 33.8%、`internal/forwarder` 73.4%、`internal/gateway` 69.7%、`internal/observability` 0.0%、`internal/queue` 68.4%、`internal/retry` 75.6%、`internal/syncproxy` 79.6%、`pkg/esb` 0.0%（纯类型无测试文件）、`pkg/netguard` 96.3%、`pkg/password` 98.0%、`pkg/secretbox` 91.1%。

**默认阈值取 `71`**：
- 计算依据：按任务书「实测总覆盖率向下取整再减 1 个百分点」，`floor(72.4) - 1 = 71`。
- 工程理由：向下取整再留 1 个百分点余量，可吸收并行开发与不同操作系统/架构（CI `ubuntu-latest` vs 本地 Windows）下少量语句覆盖波动（如信号/超时分支差异），避免正常 PR 因 0.1% 级抖动被误拦；同时防止后续测试删减或大段未测代码引入导致的覆盖率持续下滑。
- 调整方式：通过环境变量 `COVERAGE_THRESHOLD` 覆盖（如阶段性收紧到 73、75），无需改脚本；后续覆盖率稳定提升后可逐步上调默认值。

---

## 2. 脚本 `scripts/check-coverage.sh` 说明与三种场景实测

脚本约定：
- 参数：`bash scripts/check-coverage.sh [coverage-file]`，默认读取 `coverage.out`。
- 阈值：环境变量 `COVERAGE_THRESHOLD`，默认 `71`。仅接受 `[0, 100]` 内的非负整数或小数（正则不匹配字母、负数、空值等直接报错退出码 `2`；数值越界退出码 `2`）。
- 提取：通过 `go tool cover -func=<file>` 解析 `total:` 行的语句覆盖率百分比；文件不存在、无 `total:` 行或提取失败均明确报错并以退出码 `2` 退出（与覆盖率不达标 `exit 1` 区分，便于 CI 定位是配置/产物错误还是覆盖不足）。
- 比较：用 `awk` 浮点比较，总覆盖率 `>=` 阈值则输出 PASSED 并 `exit 0`，否则输出 FAILED（同时打印总覆盖率与阈值）并 `exit 1`。

`bash -n scripts/check-coverage.sh` 输出为空，退出码 `0`（语法通过）。

### 场景一：默认阈值（应通过）

命令：
```bash
bash scripts/check-coverage.sh "$TEMP/l2p2-coverage.out"
```
实测输出与退出码：
```
Coverage check PASSED: total coverage 72.4% >= threshold 71%
exit=0
```

### 场景二：显式 `COVERAGE_THRESHOLD=99`（应失败退出非 0）

命令：
```bash
COVERAGE_THRESHOLD=99 bash scripts/check-coverage.sh "$TEMP/l2p2-coverage.out"
```
实测输出与退出码：
```
Coverage check FAILED: total coverage 72.4% < threshold 99%
exit=1
```

### 场景三：非法阈值（应报错退出非 0）

实测了四类非法输入，全部非 0 退出（退出码均为 `2`）：
```
$ COVERAGE_THRESHOLD=abc bash scripts/check-coverage.sh "$TEMP/l2p2-coverage.out"
ERROR: invalid COVERAGE_THRESHOLD 'abc': must be a number in [0, 100]
exit=2

$ COVERAGE_THRESHOLD=101 bash scripts/check-coverage.sh "$TEMP/l2p2-coverage.out"
ERROR: COVERAGE_THRESHOLD '101' out of range: must be in [0, 100]
exit=2

$ COVERAGE_THRESHOLD=-5 bash scripts/check-coverage.sh "$TEMP/l2p2-coverage.out"
ERROR: invalid COVERAGE_THRESHOLD '-5': must be a number in [0, 100]
exit=2

$ bash scripts/check-coverage.sh nonexistent.out
ERROR: coverage profile not found: nonexistent.out
exit=2
```

临时文件清理：测试完成后已删除系统临时目录下的 `l2p2-coverage.out`、`l2p2-coverage-test.log`，工作区内从未生成未忽略的 `coverage.out`。

---

## 3. CI 改动（`.github/workflows/ci.yml`）

- `go` job 测试步骤改为 `go test -race -count=1 -coverprofile=coverage.out ./...`（保留 race 检测，同时产出覆盖率）。
- 紧随其后新增 `Check coverage threshold`：`bash scripts/check-coverage.sh coverage.out`。
- 新增 `Vulnerability scan (govulncheck)`：`go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...`。
  - 锁定版本 `@v1.11.0`，避免 `@latest` 漂移导致同一提交前后扫描结果不一致。
  - 工具通过 `go run ...@version` 运行，不写入 `go.mod` / `go.sum`、不引入运行时依赖。
  - 未在 CI 写死国内镜像：使用 runner 默认 `GOPROXY`（`https://proxy.golang.org,direct`）与默认漏洞库源（`vuln.go.dev`）。
- `permissions` 仍为最小 `contents: read`；`Package distribution` job 的 `needs: [go, web]` 与 `if: github.event_name == 'push' && github.ref == 'refs/heads/master'` 完全未改。

### Python YAML 解析校验

命令：
```bash
python -c "import yaml; d=yaml.safe_load(open('.github/workflows/ci.yml',encoding='utf-8')); ..."
```
实测输出（PyYAML 6.0.5）：
```
jobs: ['go', 'web', 'package']
permissions: {'contents': 'read'}
package if: github.event_name == 'push' && github.ref == 'refs/heads/master'
go steps: ['Check formatting', 'Vet', 'Test with race detector and coverage', 'Check coverage threshold', 'Vulnerability scan (govulncheck)', 'Build binaries']
```
YAML 语法解析通过，结构断言符合预期。

### 本地 govulncheck 实测

命令（使用环境默认 `GOPROXY=https://proxy.golang.org,direct`）：
```bash
go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...
```
实测结果：
```
No vulnerabilities found.
```
退出码：`0`（未改动 `go.mod` / `go.sum`）。

---

## 4. 合并闸口记录

本小项合并回 `l2-p2-engineering` 前执行：
- `gofmt -l .`（输出为空）
- `go vet ./...`
- `go test -race -count=1 ./...`
- `go build ./...`
- `bash -n scripts/check-coverage.sh`

未在真实 GitHub Actions runner 上执行（按约束不 push、不建 PR）；CI 中的 shell 步骤与本地 Linux 兼容 bash 脚本一致，Windows 本地已用 Git Bash 验证。
