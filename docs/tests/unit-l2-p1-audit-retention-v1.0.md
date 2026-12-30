# L2-P1 小项 1 单元测试报告：审计保留期归档（v1.0）

- 分支：`feat/l2-p1-audit-retention`（合并回 `l2-p1-governance`）
- 实现文件：
  - `internal/auditstore/retention.go`（新增）
  - `internal/auditstore/retention_test.go`（新增）
  - `cmd/esb-admin/main.go`（装配后台保留期 goroutine，复用进程根 `ctx`）
- 依赖：仅使用仓库既有依赖 `github.com/DATA-DOG/go-sqlmock`（`go.mod` 既有 `v1.5.2`）与 Go 标准库；未新增任何外部依赖，未修改 `go.mod` / `go.sum`。
- 数据库策略：**全程使用 `sqlmock` 与 `t.TempDir()`，不连接真实 MySQL**，不干扰 P2 线临时表验证。

## 1. 设计要点与测试映射

| 验收点 | 实现机制 | 对应测试函数 |
|---|---|---|
| 默认关闭 | `ESB_AUDIT_RETENTION_DAYS` 默认 `0`，`Days<=0` 时 `Run` 与 `RunOnce` 均直接返回，不访问 DB | `TestRetentionDisabledByDefault`（含 `Run` 立即返回超时检测） |
| 环境变量解析与最短间隔 | 解析 5 个环境变量；`Interval<5m` 收敛到 `5m`，`<=0` 回到 `24h` | `TestRetentionConfigFromEnv` |
| 未配归档目录不删除 | `Delete=true` 且 `ArchiveDir=""` 且 `AllowNoArchive=false` 时记 ERROR 并返回 `Refused=true`，零 SQL 执行；`Delete=false` 且无目录同样空闲返回 | `TestRetentionDeleteWithoutArchiveDirRefused` |
| 显式无归档删除开关 | 仅 `AllowNoArchive=true` 且 `Delete=true` 时允许无归档按 id 删除 | `TestRetentionDeleteWithoutArchiveAllowedOnlyWithExplicitOptIn` |
| 默认只归档不删除 + 字段完整 | `Delete=false` 时只写 JSONL 并回读校验，无任何 DELETE；逐行 `json.Unmarshal` 校验全部核心字段、headers/params map | `TestRetentionArchiveOnlyKeepsRowsAndWritesCompleteJSONL` |
| 归档写入失败不删除 | 用同名普通文件阻挡 `ArchiveDir` 创建，真实触发文件系统写失败，断言无 DELETE 且无 archived 计数 | `TestRetentionArchiveWriteFailureNeverDeletes` |
| 回读校验失败不删除 | 注入回读失败回调验证失败即中止删除；并用真实 `verifyArchiveFile` 测试非法 JSON 行、行数不符均报错 | `TestRetentionVerifyFailureNeverDeletes`、`TestVerifyArchiveFileRejectsCorruptOrMismatchedCount` |
| 分批边界 501 行拆 2 批 | `BatchSize=500`：第一批 500 行（校验 `WithArgs` id 1..500），第二批游标 `id>500` 取 1 行并单独 `DELETE IN (?)` | `TestRetentionBatchBoundary501SplitsIntoTwoBatches` |
| 整批耗尽空页终止 | 每批恰好满 500（测试用 2）时不提前停止，而是按游标继续查直到空结果集；空页不产文件 | `TestRetentionExactBatchContinuesUntilEmptyPage` |
| SQL 参数正确 | 所有期望均使用 `sqlmock` `.WithArgs(...)` 精确匹配 `id > ?`、`LIMIT ?` 与 `DELETE ... IN` 的 `id` 列表，`Cleanup` 中统一断言 `ExpectationsWereMet()` | 上述所有 SQL 测试 |
| TryLock 防重入 | `sync.Mutex.TryLock()`，持锁状态下调用 `RunOnce` 返回 `Skipped=true` 且不访问 DB | `TestRetentionTryLockPreventsReentry` |
| context 优雅退出 | 已取消 `ctx` 传入 `Run` 立即返回不执行；运行中批次循环检查 `ctx.Err()` | `TestRetentionContextCancelStopsRun` |
| 装配与空安全 | `NewStoreRetentionJob(nil, ...)` 安全；`main.go` 仅在有 `ESB_MYSQL_DSN` 时持有 `MySQLStore` 指针 | `TestNewStoreRetentionJobHandlesNilAndStore` + `cmd/esb-admin` 既有测试 |

## 2. 实际执行结果

执行环境：Windows amd64，Go 1.27.5。

```text
go test -race -count=1 ./internal/auditstore/ ./cmd/esb-admin/
ok  	github.com/openesb/forwardmq/internal/auditstore	2.697s
ok  	github.com/openesb/forwardmq/cmd/esb-admin	3.367s
```

全量提交闸（合并前于分支 HEAD 执行）：

- `gofmt -l .`：输出为空（pass）
- `go vet ./...`：无输出退出码 0（pass）
- `go build ./...`：退出码 0（pass）
- `go test -race -count=1 ./...`：全部包 pass（结果记录于交付说明与合并提交前终端输出）

## 3. 未覆盖项说明

- 未连接真实 MySQL 验证 `DATETIME(3)` 与 `time.Time` 参数比较、真实 InnoDB 行锁耗时与多实例并发；按任务书约束留给集成环境验证。
- JSONL 恢复 SQL 需按第 4.3 节运维手册在临时库演练时区与 `NULL` 映射，本次未在真实 MySQL 上演练导入。
