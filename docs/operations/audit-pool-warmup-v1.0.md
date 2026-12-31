# L2-OBS-1 连接池冷启动与陈旧连接自愈方案（v1.0）

- 状态：Proposal（待评审）
- 日期：2026-12-31
- 关联问题：管理台调用日志页 / 概览仪表盘**首次查询**偶发 `500 AUDIT_QUERY_FAILED`，重试即恢复
- 影响面：`esb-admin`（读路径 `handleLogs` / 仪表盘统计），不涉及数据面转发正确性

---

## 1. 现象与根因

### 1.1 现场证据（logs/esb-admin.err.log）

```
[mysql] 2026/12/31 17:03:51 connection.go:49: read tcp 127.0.0.1:60359->127.0.0.1:3306:
        wsarecv: An established connection was aborted by the software in your host machine.
2026/12/31 17:03:51 ERROR audit log query failed error="count call logs: invalid connection"
        error_type=*fmt.wrapError page=1 page_size=20
```

同型错误出现 3 次（16:58 / 17:03 / 17:10），均为**空闲一段时间后的首次查询**，重试立即恢复；期间 `/healthz` 始终 `mysql:true`。

### 1.2 根因链

1. `auditstore.NewAsync`（esb-admin 实际使用的初始化路径，`internal/auditstore/async.go:100`）采用**懒连接**设计：`sql.Open` 不建任何真实连接，服务启动后连接池为空。
2. 首批连接在首次写入/查询时建立；之后如果没有流量，池中 8 条空闲连接静置。
3. Windows 本机回环 TCP 在进程/服务空闲期可能被系统单方面回收（`wsarecv: connection aborted`），或 MySQL 端 `wait_timeout` 到期断开——**池中的"尸体连接"由此产生**。
4. 首次查询走 prepare→execute 两步。database/sql 对 `driver.ErrBadConn` 会重试（maxBadConnRetries=2），但 go-sql-driver 在部分错误路径返回包装后的 `ErrInvalidConn`，**不落入 database/sql 的重试范围**，于是直接冒泡为 `count call logs: invalid connection`。
5. 该次失败后坏连接被池剔除，用户重试时新建连接 → 成功。这就是"首查必挂、重试必活"的完整解释。

### 1.3 判定

- 不是冷启动独有，而是**空闲连接腐坏 + 首查无兜底**的组合问题；"启动预热"只解决其中"启动后池为空"这一半。
- 方案必须同时覆盖：启动期预热、运行期保活、查询期自愈三层。

---

## 2. 方案设计（三层防线）

### 层 1：启动预热（不阻断、失败不致命）

**位置**：`internal/auditstore/async.go` `NewAsync` 尾部新增。

```go
// Warmup primes the pool in the background so the first admin query
// never hits a cold or half-dead pool. Non-blocking, best-effort.
func (s *AsyncStore) Warmup() {
    s.wg.Add(1)
    go func() {
        defer s.wg.Done()
        ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
        defer cancel()
        for i := 0; i < 2; i++ { // prime 2 connections
            conn, err := s.mysql.db.Conn(ctx)
            if err != nil {
                slog.Default().Warn("audit pool warmup failed",
                    "error", err, "attempt", i+1)
                return
            }
            if err := conn.PingContext(ctx); err != nil {
                _ = conn.Close()
                slog.Default().Warn("audit pool warmup ping failed", "error", err)
                return
            }
            _ = conn.Close() // 归还池中（Idle≥2 即保留）
        }
        slog.Default().Info("audit pool warmed up")
    }()
}
```

要点：
- **goroutine + wg 跟踪**：不阻断进程启动（保持"懒连接不挡 startup"的原设计承诺），`Close()` 时随 wg 一起回收。
- 失败仅 WARN，**不置服务不可用**——healthz 的 mysql ping 仍是最终权威。
- 预热 2 条即可覆盖 admin 读路径的并发水位（首查 1 条 + count 1 条）。

**调用点**：`cmd/esb-admin` 组装完 `AsyncStore` 后 `store.Warmup()` 一行。

### 层 2：运行期保活与连接新鲜度

`NewAsync` 现有参数基础上调整 + 新增 keepalive：

```go
db.SetMaxOpenConns(16)
db.SetMaxIdleConns(8)
db.SetConnMaxLifetime(5 * time.Minute)   // 30min → 5min：腐坏窗口大幅缩短
db.SetConnMaxIdleTime(60 * time.Second)  // 新增：空闲超 60s 的连接归还即报废
```

- `ConnMaxLifetime 5min`：远小于 MySQL `wait_timeout`（默认 28800s），彻底避开服务端断连；本地 Windows 的回环回收窗口也基本覆盖。
- `ConnMaxIdleTime 60s`：**这是本方案的关键一击**——偶发失败全部发生在"空闲若干分钟后首查"，空闲连接 60s 后自动淘汰，首查几乎必然拿到新建连接，腐坏连接从池里根本进不了下一次查询。
- 代价：低流量期每次查询多一次 TCP 握手（本地回环 <1ms），可忽略；有流量时池保持热连接，无额外开销。

可选加固（默认开启，可用 DSN 参数关闭）：DSN 追加
`timeout=3s&readTimeout=10s&writeTimeout=10s`，让任何层面的死连接**快速失败**而非挂住 30s（顺带给 `/healthz` 和管理读路径兜底超时语义）。

不引入独立 keepalive ticker：`ConnMaxIdleTime` 已在语义上实现"池内保活"（宁断不腐），避免再养一个后台 goroutine。

### 层 3：查询期自愈（最后一道保险）

**位置**：`internal/admin/logs_api.go` `handleLogs` 的 repo 调用处（或封装到 admin 的 repo 包装层）。

```go
items, err := h.auditRepo.Query(ctx, filter)
if isInvalidConn(err) { // errors.Is(err, mysql.ErrInvalidConn) 或字符串判定
    items, err = h.auditRepo.Query(ctx, filter) // 立即重试一次
}
```

- 仅对 `invalid connection` 类错误**重试一次**（幂等 SELECT，安全）；其余错误原样冒泡走 PR #27 诊断文案。
- 该层即使层 1/2 全部失效（如 MySQL 服务重启瞬间），也能把用户可见失败压缩为"自动恢复"而非 500。
- 仪表盘统计走同一 `Query/Count` 路径，自动受益；若仪表盘有独立聚合查询，同样包一层。
- **不**对写入路径（Insert）做重试——写入有 async 队列自身的失败桶与降级机制，职责不同。

---

## 3. 不做什么（明确出界）

| 不做 | 原因 |
|---|---|
| 阻塞式启动 ping（像 `NewMySQL` 那样 fail-fast） | 违背 `NewAsync` "lazy: missing MySQL never blocks startup" 的既有契约；降级模式下 admin 仍应可起 |
| 前端自动重试 | 掩盖后端问题；且 PR #27 明确要求后端诊断责任 |
| 全局 HTTP 重试中间件 | 过宽：非幂等请求（POST 重试）有重复写入风险，仅 SELECT 场景值得开 |
| 独立保活 ticker goroutine | `ConnMaxIdleTime` 已覆盖其目的，少一个组件少一份状态 |

---

## 4. 测试计划

1. **单元**：`NewAsync` 后 `Warmup()` 用 sqlmock 断言发起过 ping/conn（不阻断、错误仅 WARN）；`ConnMaxIdleTime` 生效值断言。
2. **单元**：`isInvalidConn` 判定器——包装 `driver.ErrBadConn`、字符串 `invalid connection`、普通错误三分支。
3. **实弹**（本地真库）：起 admin → 空闲 2 分钟（可用防火墙规则或手动挂起 mysqld 网络模拟）→ 首查应成功或自动恢复，`esb-admin.err.log` 中不再出现面向用户的 `AUDIT_QUERY_FAILED`。
4. **回归**：`go build && go vet && go test -count=1 ./...` 全绿 + 三进程冒烟（登录/日志查询/仪表盘/写入路径）。
5. **观测验证**：清理演练后检查日志——预期 `audit pool warmed up` INFO 出现一次，无新增 `invalid connection`。

## 5. 实施与回滚

- 触点文件：`internal/auditstore/async.go`（+Warmup、池参数）、`cmd/esb-admin`（+1 行调用）、`internal/admin/logs_api.go`（+自愈重试）、`internal/auditstore/async_test.go` / 新增 `warmup_test.go`。
- 均为局部增量，无 schema/配置变更，无 DSN 破坏性改动；`readTimeout` 等参数可通过环境变量后缀开关保留逃生门。
- 回滚 = revert 单个 PR；运行期行为完全向后兼容。
- 建议走 worktree 流程（fix/audit-warmup-v1）合并，纳入 L2 观测项收尾。
