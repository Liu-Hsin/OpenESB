# L1 P1 A1 · live/ready 健康检查单元测试报告

> 分支：`feat/p1-a1-health` · 基线：`58f212a` · 文档版本：v1.0
> 设计依据：`docs/development/l1-p1-hardening-v1.0.md` 第 3.1、5、6、7 节

## 1. 实现要点

| 进程 | `/healthz/live` | `/healthz/ready` | `/healthz` 兼容性 |
|---|---|---|---|
| `esb-proxy` | 恒定 200 `{"status":"alive","role":"proxy"}` | SQLite Ping 必须成功；`audit_async` 的 `dropped+failed` 超阈值判 503；**不探测 MySQL**，MySQL 不可达仍 200 + `degraded:true` + `audit_async` 统计 | 原语义与 `status/sqlite/role/audit_async` 响应结构不变 |
| `esb-admin` | 恒定 200 `{"status":"alive","role":"admin"}` | SQLite Ping 必须成功；MySQL Ping 失败时 200 + `"degraded":true` | 保留原 `internal/admin/handler.go` 的 503 行为不动 |
| `esb-web` | 恒定 200 `{"status":"alive","role":"web"}` | `index.html` 存在且非目录；不把 admin 可达性计入 ready | 原静态站与 `/api` 反代不变 |

- 新增环境变量 `ESB_READY_MAX_AUDIT_FAILURES`（默认 `0` = 不启用审计失败判据）。
- 共享健康组件放在 `internal/syncproxy/health.go`，admin 侧通过 `syncproxy.HealthRoutes` 在 `cmd/esb-admin/main.go` 中挂载，避免触碰 B 线负责的 `internal/admin/handler.go`。
- proxy ready 的 `mysql` 字段表示异步 MySQL 审计通道是否配置；`degraded` 反映 `dropped+failed > 0`。proxy 依设计不在就绪检查中探测 MySQL，以守住「MySQL 挂了照样转发」。

## 2. 用例清单

### `internal/syncproxy/health_test.go`
| 用例 | 覆盖矩阵 |
|---|---|
| `TestLiveHandlerAlwaysOK` | GET/HEAD/POST 恒定 200，body `status=alive`、`role=proxy` |
| `TestProxyReadyStateMatrix` | SQLite 正常/失败 × 无 MySQL / MySQL 不可达（`dropped=3,failed=4`） × 阈值 0 / 阈值内（5 <= 5）/ 超阈值（6 > 5）/ SQLite 失败覆盖审计判据；校验 `audit_async`/`degraded`/`mysql`/`status`/`role` |
| `TestAdminReadyStateMatrix` | 全健康 200；MySQL 不可达 200 + `degraded:true`；SQLite 失败 503；两者均失败 503 |
| `TestWebReadyStateMatrix` | 缺 `index.html` 503；文件存在 200；`index.html` 为目录 503 |
| `TestHealthRoutesDelegatesLegacyPath` | `/healthz/live`、`/healthz/ready` 精确挂载，`/healthz` 原样透传给下游 |

### `cmd/esb-proxy/main_test.go`
| 用例 | 覆盖内容 |
|---|---|
| `TestProxyHealthDoesNotRequireMySQL` | 原 `/healthz` 返回 200、`status=ok`、`sqlite=true`、`role=proxy` |
| `TestProxyLiveAndReadyEndpoints` | 真实 SQLite 下 `/healthz/live` 与 `/healthz/ready` 的 200 与完整 body |
| `TestProxyReadyThresholdConfigDefaultZero` | `ESB_READY_MAX_AUDIT_FAILURES` 默认 0、配置 7、nil asyncStore 的类型安全转换 |

### `cmd/esb-web/main_test.go`
| 用例 | 覆盖内容 |
|---|---|
| `TestWebLiveAndReadyEndpoints` | 含 admin 上游已关闭场景下 `/healthz/live` 200、`/healthz/ready` 200；缺 `index.html` 时 503 + `status=not_ready` |

## 3. 执行命令与结果

```
gofmt -l "D:/Development Project/GO/OpenESB-p1-a"
# 输出为空（0 个待格式化文件）

go -C "D:/Development Project/GO/OpenESB-p1-a" test -count=1 ./...
# 全部 14 个包 ok，0 FAIL
# cmd/esb-proxy   0.437s
# cmd/esb-web     1.464s
# internal/syncproxy 4.060s（含 5 个新增 health 用例及全部子矩阵）

go -C "D:/Development Project/GO/OpenESB-p1-a" vet ./...
# 无诊断输出，退出码 0

go -C "D:/Development Project/GO/OpenESB-p1-a" build ./...
# 无输出，退出码 0
```

结论：A1 健康检查拆分与状态矩阵单测全绿，`/healthz` 向后兼容语义未变。
