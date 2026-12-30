# esb_call_log 审计保留期与归档运维手册（v1.0）

- 适用范围：`esb-admin` 进程内后台保留期作业（`internal/auditstore/retention.go`），作用表为 MySQL 中的 `esb_call_log`。
- 对应缺口：GAP-05（审计生命周期）。
- 默认原则：**默认关闭；默认只归档不删除；归档写入、fsync、关闭与回读条数/JSON 校验全部成功后才删除；任何一步失败都保留数据库行。**

## 1. 环境变量

| 变量 | 默认值 | 说明 |
|---|---|---|
| `ESB_AUDIT_RETENTION_DAYS` | `0` | 保留天数。`<=0` 或非法值时整个保留期作业关闭（goroutine 直接退出，不查库）。过期判定阈值 `cutoff = now(UTC) - Days`，仅处理 `created_at < cutoff` 的行。 |
| `ESB_AUDIT_RETENTION_INTERVAL` | `24h` | 两次执行的间隔，Go `time.Duration` 格式（如 `24h`、`12h30m`）。最短 `5m`，配置更小值会被收敛到 `5m`；`<=0` 恢复默认 `24h`。作业启动后会先执行一轮（若 `ctx` 未取消），随后按 ticker 周期执行。 |
| `ESB_AUDIT_ARCHIVE_DIR` | `""`（空） | JSONL 归档文件目录。为空时默认不归档也不删除。目录权限按 `0700` 创建，归档文件权限 `0600`。 |
| `ESB_AUDIT_RETENTION_DELETE` | `false` | 是否删除已归档的过期行。仅当值为 `true` **且**满足下述安全条件时才会执行 `DELETE`。 |
| `ESB_AUDIT_RETENTION_ALLOW_NO_ARCHIVE` | `false` | 危险选项：仅当 `DELETE=true` 且 `ARCHIVE_DIR` 为空时才考虑生效。显式设为 `true` 表示允许不归档直接删除。默认 `false`。 |

## 2. 默认安全语义与删除门禁

1. **默认关闭**：`ESB_AUDIT_RETENTION_DAYS` 默认 `0`，升级后不做任何配置不会改变现有行为、不会读写 `esb_call_log`。
2. **只归档不删除（推荐默认姿态）**：设置 `ESB_AUDIT_RETENTION_DAYS=90` 与 `ESB_AUDIT_ARCHIVE_DIR=/var/lib/openesb/audit-archive`，保持 `DELETE` 为 `false`（或不设置）。作业每批导出 500 行到 JSONL 文件并回读校验，绝不执行 `DELETE`。
3. **拒绝裸删**：
   - `DELETE=true` 但 `ARCHIVE_DIR` 为空且 `ALLOW_NO_ARCHIVE` 非 `true`：作业记录 `ERROR` 日志（`audit retention refused to delete...`），本轮立即结束，**零 SELECT 零 DELETE**，数据完整保留。
   - `ARCHIVE_DIR` 为空且 `DELETE=false`：记录 `WARN` 空闲日志，不扫描数据。
4. **归档失败绝不删除**：以下任一失败都会记 `ERROR` 并中断本轮（剩余未处理批次留待下一轮），已归档成功的文件保留，失败批次对应的库内行绝不删除：
   - 目录创建失败、文件创建/写入失败、`Flush()` / `fsync` / `Close()` 失败（写入失败的半成品文件会被清理）；
   - 回读校验失败：文件打不开、扫描 IO 错误、任一行不是合法的 `CallLog` JSON、非空行数与导出条数不一致；
   - `SELECT` 批次查询失败、`DELETE` 执行失败或受影响行数少于导出条数（后者会额外记 `WARN`，说明存在并发变更，已核对归档数据不丢）。
5. **小批次与幂等推进**：每批 SQL 为 `WHERE created_at < ? AND id > ? ORDER BY id ASC LIMIT ?`（默认 `LIMIT 500`，代码内 `BatchSize` 上限 5000）。按上一批最大 `id` 游标推进，不使用 `OFFSET` 深分页，不做大事务锁表。删除使用 `DELETE FROM esb_call_log WHERE id IN (?, ?, ...)`，仅删本批已核对过的 `id`。
6. **进程内防重入**：使用 `sync.Mutex.TryLock()`，上一轮未结束时下一轮直接跳过并打 `WARN`（`Skipped=true`），绝不并发跑两轮。多副本部署时各副本防重入仅在各自进程内生效（见第 4 节建议）。
7. **优雅退出**：`esb-admin` 收到 `SIGINT`/`SIGTERM` 取消根 `context` 后，`Run` 在 ticker 等待或批次循环处退出，SQL 查询/删除通过 `ctx` 取消，日志输出 `audit retention job stopped`。
8. **文件名规则**：`esb_call_log-<cutoff日期YYYYMMDD>-<序号6位>.jsonl`，如 `esb_call_log-20261001-000001.jsonl`。文件名用 `O_CREATE|O_EXCL` 独占创建：若同日已有同名文件则顺延序号（`000002`...），**永不覆盖历史归档**。

## 3. 推荐部署值与日志观测

### 3.1 灰度观察（第一步，至少运行 1~2 个周期）

```ini
ESB_AUDIT_RETENTION_DAYS=90
ESB_AUDIT_ARCHIVE_DIR=/var/lib/openesb/audit-archive
ESB_AUDIT_RETENTION_INTERVAL=24h
ESB_AUDIT_RETENTION_DELETE=false
```

确认：
- `esb-admin` 日志出现 `audit retention batch processed` / `audit retention run finished`（包含 `archive_file`、`exported`、`deleted`、`duration_ms`）；
- 归档目录出现 JSONL 文件，抽查 `head -n 1 <file> | jq .` 字段齐全；
- MySQL 中旧行仍在（只归档不删除）。

### 3.2 开启归档后删除（第二步）

确认磁盘空间充足、归档目录已纳入异地备份/对象存储同步后：

```ini
ESB_AUDIT_RETENTION_DAYS=90
ESB_AUDIT_ARCHIVE_DIR=/var/lib/openesb/audit-archive
ESB_AUDIT_RETENTION_INTERVAL=24h
ESB_AUDIT_RETENTION_DELETE=true
# ESB_AUDIT_RETENTION_ALLOW_NO_ARCHIVE 保持默认 false（切勿开启）
```

### 3.3 磁盘与容量规划

- JSONL 单条体积约为原始报文 + headers/params 的开销，建议归档盘可用空间 ≥ 预计单次周期导出量的 3 倍，并为归档目录配置独立的清理/转储生命周期（例如上传对象存储成功后由运维脚本移除本地文件，本作业**不会**删除已生成的归档文件）。
- 多副本部署多个 `esb-admin` 时，`TryLock` 只防同进程重入；不同副本同一时刻可能各自跑一轮。由于 SELECT 游标独立、归档文件名 `O_EXCL` 不重名，最坏情况是重复归档同一批行；**若多副本同时开启 `DELETE=true`，后执行 DELETE 的副本可能遇到 `RowsAffected` 少于导出条数的 `WARN`（不会误删其他行）**。生产建议：多副本时仅在指定的一个副本（或单副本定时 CronJob 环境）开启 `DELETE=true`，其余副本关闭保留期或只做归档到各自隔离目录。

## 4. 手动触发与恢复方式

### 4.1 手动触发一轮

保留期作业由环境变量控制。在容器/主机上调整上述环境变量后重启 `esb-admin`，启动时会立即执行一轮（无需等 24h）。完成后若想停用删除，将 `DELETE` 改回 `false` 并重启即可。本作业不提供 HTTP 手动触发端点，避免管理面暴露批量删除接口。

### 4.2 手动分批归档/删除的等价 SQL（应急参考）

```sql
-- 1. 查询过期批次（按 id 游标推进）
SELECT * FROM esb_call_log WHERE created_at < '2026-10-01 00:00:00' AND id > 0 ORDER BY id ASC LIMIT 500;
-- 2. 导出并核对备份后，仅按已核对 id 删除
DELETE FROM esb_call_log WHERE id IN (1, 2, /* ... */ 500);
```

### 4.3 从 JSONL 归档恢复误删数据

归档文件每行是一个 `esb.CallLog` JSON 对象（字段名见 `pkg/esb/types.go`，`created_at` 为 Unix 毫秒，`system_code` 对应物理列 `system_name`，JSON map 字段对应 `*_json` 列，`req_headers_json`/`req_params_json` 不可为 NULL，空时写 `{}`）。

恢复要点与注意事项：
1. **先恢复演练**：在临时库或测试环境导入并核对条数、主键冲突与 JSON 合法性，确认无误后再操作生产库。
2. **`created_at` 时区**：数据库列是 `DATETIME(3)`（代码读取按 UTC 毫秒换算），恢复插入时请统一按 UTC 时间写入，例如使用 MySQL 表达式 `FROM_UNIXTIME(created_at_ms / 1000.0)` 并确保会话时区为 `+00:00`（`SET time_zone = '+00:00';`），避免恢复后时间偏移 8 小时。
3. **主键冲突**：如果原行未被删除（例如重复恢复），`id` 主键冲突会报错。可用 `INSERT IGNORE` 跳过已存在的 `id`（推荐，幂等），不要直接使用 `REPLACE`（会先删后插，产生不必要锁与 binlog 放大）。
4. **JSON 列非空约束**：`req_headers_json`、`req_params_json` 在 `esb_call_log` 中为 `JSON NOT NULL`，若归档行反序列化后这两个 map 为 `null`，导入时必须替换为 `{}`。`resp_headers_json` 可空。
5. **可选列 NULL 映射**：`resp_status`、`error_msg`、`retry_of_request_id` 在导出 `CallLog` 中零值表现为 `0` / `""` / `""`（`scanCallLog` 将 NULL 归一化为 Go 零值）。恢复为 `0` 的 `resp_status` 若希望与原生写入一致（原生 `Insert` 将 `0` 写为 NULL），可在导入 SQL 中用 `NULLIF(resp_status, 0)`；`error_msg`/`retry_of_request_id` 同理可用 `NULLIF(col, '')`。这不影响业务查询，仅影响存储表示一致性。
6. **恢复脚本示例（Python 标准库 + mysql 客户端/驱动）**：

```python
import json, sys

# 将 JSONL 转为 MySQL 批量 INSERT SQL（按 500 行切分），输出到 stdout 供 mysql 客户端执行
batch, cols = [], (
    "id, request_id, system_name, service_id, src_path, target_url, http_method, "
    "req_headers_json, req_params_json, req_body, resp_headers_json, resp_body, "
    "resp_status, esb_status, duration_ms, error_msg, retry_of_request_id, attempt_no, created_at"
)
# 实际执行时建议用参数化驱动（pymysql / mysql-connector） executemany，避免字符串转义风险：
# INSERT IGNORE INTO esb_call_log (...) VALUES (%s, ...) 并按列映射转换。
```

> 提示：生产恢复推荐使用支持参数绑定的 MySQL 客户端驱动按 `executemany` 分批（500 行/事务）导入，切勿手工拼接未转义字符串 SQL。

## 5. 常见问题排查

| 现象 | 含义与处理 |
|---|---|
| 启动日志没有 `audit retention job started` | `ESB_AUDIT_RETENTION_DAYS` 未设置或 `<=0`，或 `ESB_MYSQL_DSN` 未配置（`mysqlAuditStore` 为 nil，作业直接返回）。 |
| 日志 `audit retention refused to delete...` | 配了 `DELETE=true` 但 `ARCHIVE_DIR` 为空且未开 `ALLOW_NO_ARCHIVE`。配置归档目录即可，数据未被删。 |
| 日志 `archive write failed` 或 `archive verification failed` | 检查归档盘空间、目录写权限、文件系统挂载状态。修复后等待下一轮或重启 `esb-admin`；库内数据未删。 |
| 日志 `request still in progress`（skipped） | 上一轮尚未完成（数据量大或磁盘慢），本轮自动跳过。适当调大 `INTERVAL` 或保持默认即可。 |
