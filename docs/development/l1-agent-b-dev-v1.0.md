# L1 开发者 B 任务书：跨实例共享幂等

> 母文档：`docs/development/l1-roadmap-v1.0.md` 第 4.3、5、6 节。
> 状态：**任务书，尚未实施**。基线 `master` `39794fe`（v2.2.0 + Apache-2.0 + 双语 README）。

## 1. 角色与边界

**负责**：让 `AsyncStore.ExistsSuccessfulRequest` 在多副本部署下具备跨实例防重放能力，同时保住「MySQL 不可达仍可正常转发」的核心承诺。

**允许修改的文件**：
- `internal/auditstore/async.go`
- `internal/auditstore/async_test.go`
- 如确需拆分查询辅助函数，可在 `internal/auditstore/` 下新增文件（不得修改 `mysql.go` 的表结构定义）

**严禁触碰**：`internal/syncproxy/*`、`cmd/*`、`pkg/esb/*`、`README.md` / `README_EN.md`、`go.mod`、MySQL 表结构。

> 文件边界由开发者 A 负责限流与熔断（`internal/syncproxy` + `cmd/esb-proxy/main.go`），两条线零文件重叠；文档由集成阶段统一更新。

## 2. 必须遵守的共同契约

| 项 | 约定 |
|---|---|
| 接口签名 | `pkg/esb.AuditRepo.ExistsSuccessfulRequest(ctx context.Context, requestID string) (bool, error)` **不变** |
| 调用方 | `internal/syncproxy/handler.go` 防重放检查点（当前 L124–L128）不做任何修改 |
| 表结构 | `esb_call_log` 已有普通索引 `idx_request_id (request_id)`，**不改表、不加唯一索引** |
| 查询语义 | 仅命中 `esb_status = 'OK'` 的记录才算成功调用，与 `MySQLStore.ExistsSuccessfulRequest` 一致 |
| 降级策略 | **fail-open**：MySQL 不可达 / 查询超时 / 查询出错时，仅依赖本地缓存继续转发，绝不阻断主链路 |
| 延迟预算 | 回查超时上限 200ms；本地缓存命中为快速路径，正常负载零额外 DB 往返 |
| 日志 | 降级不得产生 per-request 日志风暴（沿用 `AsyncStore` 静默计数风格） |

## 3. 详细设计

### 3.1 现状基线

`internal/auditstore/async.go`：
- `AsyncConfig`（L17–L25）：`DSN`、`QueueSize`、`BatchSize`、`FlushInterval`、`DedupTTL`（默认 24h）、`DedupCap`（默认 200000）、`Workers`
- `AsyncStore`（L51–L60）：持有 `mysql *MySQLStore`、本地 `dedup map[string]time.Time` 与 `dedupMu sync.RWMutex`
- `remember(requestID)`（L114–L129）：仅当 `call.ESBStatus == "OK" && call.RequestID != ""` 时登记本地缓存
- `ExistsSuccessfulRequest`（L131–L136）：当前只读本地 map 并判断 `time.Since(seen) <= DedupTTL`

`internal/auditstore/mysql.go`：审计表 `esb_call_log` 含 `request_id VARCHAR(128)`、`esb_status` 与 `INDEX idx_request_id (request_id)`；`MySQLStore.ExistsSuccessfulRequest` 已实现直接查库。

### 3.2 目标行为

`AsyncStore.ExistsSuccessfulRequest(ctx, requestID)` 改为两级查询：

1. **本地快速路径**：查 `s.dedup`，若命中且未超过 `DedupTTL`，直接返回 `(true, nil)`
2. **共享回查**：本地未命中时，若 `s.mysql != nil`，用带 200ms 超时的派生上下文执行：
   ```sql
   SELECT 1 FROM esb_call_log WHERE request_id = ? AND esb_status = 'OK' LIMIT 1
   ```
   - 命中 `sql.ErrNoRows` → 返回 `(false, nil)`（正常未见过）
   - 命中一行 → 调用 `s.remember(requestID)` 回填本地缓存，返回 `(true, nil)`
   - 其他错误（连接失败、超时、表缺失等）→ **fail-open**：静默返回 `(false, nil)`，不返回 error，避免 `handler.go` 走 `ESB_50001` 阻断转发
3. **无 MySQL 时**：`s.mysql == nil` 时退化为原本地缓存逻辑

### 3.3 参数与可测性

- 可在 `AsyncConfig` 增加可选字段 `DedupLookupTimeout time.Duration`（默认 200ms），便于单测缩短等待
- 为便于单测覆盖「MySQL 不可达 / 查询超时」而不依赖真实数据库，建议把回查逻辑抽成包内可注入的小函数或接口（如 `type successLookup func(context.Context, string) (bool, error)`），`AsyncStore` 默认使用 `s.mysql` 实现；测试中可注入 fake / 制造超时

### 3.4 已知边界（不在本弹范围）

两个副本在**同一时刻**收到相同 `request_id` 且该记录尚未落库时，仍可能出现极窄竞态窗口重复转发。彻底解决需要唯一索引 + 前置占位写入，属 L2 一致性增强；须在代码注释中说明该边界，避免误导。

## 4. 单测与验收清单

1. 本地缓存命中直接返回 `true`，不触发 DB 查询
2. 本地未命中、MySQL 命中 `esb_status='OK'` 记录 → 返回 `true` 并回填本地缓存
3. 本地未命中、MySQL 仅有 `esb_status != 'OK'` 记录 → 返回 `false`
4. MySQL 查询返回连接错误 / 超时 → fail-open 返回 `(false, nil)`，不阻断转发
5. `s.mysql == nil` 时行为与现状一致
6. `DedupTTL` 过期后本地缓存不再命中，会触发回查
7. 降级路径无逐请求 stderr 输出
8. `go test -count=1 ./...`、`go vet ./...`、`go build ./...`、`gofmt -l .` 全绿

## 5. 合并检查表（与开发者 A 集成时）

- [ ] 仅提交允许修改的文件，未触碰 `internal/syncproxy` 与 `cmd/*`
- [ ] `pkg/esb.AuditRepo` 签名与 `esb_call_log` 表结构均未改变
- [ ] 合并后跑全量测试与 500 并发压测，确认本地命中路径无显著延迟回退
- [ ] 合并后验证断开 MySQL 时转发与防重放降级均不阻断
- [ ] 集成阶段由一人统一更新 `README.md` 与 `README_EN.md` 的防重放说明
