# L2-P1 小项 3 性能复测与专项优化报告（v1.0）

- 分支：`perf/l2-p1-forward-baseline`（合并回 `l2-p1-governance`）
- 对应缺口：GAP-06（500 并发同步转发额外开销 ≤5ms）
- 基线压测代码：`internal/syncproxy/perf_bench_test.go`（提交 `c09a8cd` 起，前后对比均使用完全相同的压测脚本与负载生成器）
- **所有数据均为本机实测，无任何编造或修图**；未达 ≤5ms 的路径如实给出原始数字与根因归因。

---

## 1. 环境、口径与测量陷阱说明

- 机器：AMD Ryzen 7 5800H（8 物理核 / 16 逻辑核），物理内存约 13.9 GiB，Windows amd64，Go 1.27.5。
- 拓扑：进程内 500 个固定 worker goroutine；mock B 为 `httptest.NewServer`（本地回环 `127.0.0.1`，HTTP/1.1 keep-alive，返回 26B JSON）；`auditRepo` 为互斥保护的内存桩（`Insert` 100% 记录，三轮 10,000 请求增量严格等于 10,000），`cfgRepo` 为内存桩。
- `StrictSSRF=false` 的原因：代理 SSRF 连接过滤器放行的是公网 IP 或 RFC1918 私网（`IsPrivate()`），而 `127.0.0.1` 属 loopback 非 `IsPrivate()`，`StrictSSRF=true` 会拒绝拨号 `127.0.0.1`。`StrictSSRF=false` 是既有合法配置项，不是为跑分临时新增开关；限流与熔断保留默认配置（`GlobalQPS=0`/`TenantQPS=0`/`CircuitEnabled=false` 与 `NewHandler` 默认行为一致），鉴权、脱敏、审计、去重检查全部正常执行。
- 压测模式：性能计时**不开 `-race`**（race 检测器会数倍放大锁/内存开销）；回归验证全部跑 `-race`。
- **本机两个关键测量陷阱（均已规避）**：
  1. **Windows `time.Now()` 粒度量化**：实测本机 `time.Now()`/`time.Since()` 以约 **0.536ms** 步长跳动，串行直连请求大量测出 `0.000ms` 或 `0.536ms` 整倍数，导致 P50 严重失真。为此在测试中用标准库 `syscall` 调用 `kernel32.QueryPerformanceCounter`（`perf_clock_windows_test.go`，无新增依赖；非 Windows 平台回退 `time.Now`）测量每请求延迟。
  2. **`testing.B.SetParallelism(500)` 陷阱与冷启动 SYN 风暴**：`SetParallelism(500)` 在 16 核机器上会起 500×16=8,000 个并发 goroutine（直连 mock B 也触发过线程耗尽）。最终基准改为**精确 500 个 worker**；预热阶段采用两轮 200µs/人错峰起跑建立 keep-alive 连接池，正式计时轮不再错峰。
  3. **直连自身冷轮毛刺**：每个场景独立 harness 连跑时，直连第 1 轮偶发出现 P50≈29~31ms、P99≈880ms 的主机级毛刺（直连根本没经过代理也出现）。因此报告同时给出：**固定 500×10,000×3 原始表**、**`testing.B` 固定负载 3 轮中位数**、以及**同一进程内直连与代理紧挨交替的配对轮（共享同一 mock B）中位额外开销**——配对差值能消除主机背景负载漂移，是最可靠的额外开销判据。

复现命令（在仓库根目录）：

```bash
# 固定负载 testing.B 基准（3 轮，每轮 30,000 请求）
go test -run '^$' -bench=BenchmarkForward500 -benchtime=1x -count=3 ./internal/syncproxy

# 500 并发完整压测（默认 500x10000x3；以下示例跑配对 5x20000）
ESB_PERF_FULL=1 ESB_PERF_REQUESTS=20000 ESB_PERF_WARMUP=10000 ESB_PERF_ROUNDS=5 ESB_PERF_LABEL=run1 \
  go test -count=1 -run TestPerfBaseline500 ./internal/syncproxy -v

# 采集 CPU profile（profile 文件写到系统临时目录，不入库）
ESB_PERF_PROFILE="$TEMP/esb_cpu.prof" ESB_PERF_PROFILE_MODE=inproc ESB_PERF_PROFILE_REQUESTS=200000 \
  go test -count=1 -run TestPerfForwardCPUProfile ./internal/syncproxy -v
```

---

## 2. 优化项与证据（只改非测试 `internal/syncproxy` 源码）

| # | 改动文件 | 优化内容 | 优化前证据 | 契约保持说明 |
|---|---|---|---|---|
| 1 | `forward.go` | 出站 `http.Transport` 连接池参数：`MaxIdleConnsPerHost` 64→512，`MaxConnsPerHost` 128→1024，补 `MaxIdleConns: 2048`；`mergeQuery` 双空查询串快路径 | 优化前 500 并发下 `MaxConnsPerHost=128` 强制 372 个请求在出站侧排队；`MaxIdleConnsPerHost=64` 导致每波多于 64 的 keep-alive 连接被关闭。压测中观察到每万请求新建连接抖动，极端冷爆发触发 `connectex: actively refused` 与 >10,000 OS 线程卡死在 Winsock `Closesocket`/`net.socket` 失败清理栈（见第 4 节） | 仅调连接池容量上限，不改超时、SSRF 拨号校验、`Proxy`、`CheckRedirect`、熔断/限流逻辑 |
| 2 | `handler.go` | 当请求头 `X-ESB-System-Name` 与路径 system code 相同时复用已查到的 `system`，省掉第 2 次 `cfgRepo.GetSystemByCode`（原来每请求 2 次仓储查询） | `ServeHTTP` 第 109 与 120 行原先固定调两次同一 code 的查询；真实部署为两次 SQLite/MySQL 查询 | `systemName == pathCode` 时已验证启用状态与 ID 一致，结果等价；`systemName != pathCode` 仍照常查询并按原分支返回 403 `ESB_40301` 或 500 `ESB_50001`（有单测覆盖） |
| 3 | `handler.go` + `masking.go` | 请求体脱敏只在 transform 改写后重算（无 transform 时不再重复脱敏同一字节）；`maskAuditBody` 增加小写子串预检，不含任何候选敏感字段子串的 JSON 直接返回原字节，跳过 `json.Decoder` 全量解析与对象树分配 | CPU profile `maskAuditBody` 累计 **6.25s（占 8.71%）**，其中 `encoding/json.(*Decoder).Decode` **4.99s（6.96%）**，并制造大量 map/slice 分配触发 GC | 字段名 `matchesAuditMaskField` 匹配的前提是 `strings.ToLower(key)` 包含 `field`，故 body 不含小写 `field` 子串时 `changed` 必为 false，原函数同样原样返回 `body`；transform 后报文仍走原完整脱敏流程，审计字段与值逐字节不变（有单测覆盖大小写混排与空格保留） |
| 4 | `metrics.go` | `recordForward` 用 `sync.Map` 缓存系列 `*expvar.Int`/`*expvar.Float` 指针，热路径直接原子 `Add`，消除每请求两次 `json.Marshal` 键编码和全局 `metricMu` 竞争 | 原实现每请求 `metricKey`（`json.Marshal` 两次标签）累计 0.74s + 全局 `Mutex.Lock/Unlock` 0.24s，`recordForward` 总累计 **1.15s（1.60%）** | 缓存 miss 时在 `metricMu` 下创建并写入完全相同的 JSON 数组键到原 `expvar.Map`；`WritePrometheus` 输出格式与值完全不变（既有 `metrics_test.go` 原样通过，新增 40 并发 × 250 次精确计数测试） |

未触碰：外部请求/响应契约、状态码、错误码（`ESB_4xxxx/5xxxx`）、审计字段与写入时机、幂等去重/Claim、限流与熔断状态机、追踪行为。

---

## 3. 实测性能数据（优化前 vs 优化后）

### 3.1 标准 `testing.B` 固定 30,000 请求 × 500 worker × 3 轮（中位数）

命令：`go test -run '^$' -bench=BenchmarkForward500 -benchtime=1x -count=3 ./internal/syncproxy`（3 轮全部 0 错误）。

| 路径 | 指标 | 优化前中位 | 优化后中位 | 变化 |
|---|---|---|---|---|
| 直连 mock B（`direct`） | QPS | 65,780 | 73,891 | +12.3%（含主机波动） |
| | P50 / P95 / P99 (ms) | 1.084 / 24.90 / 40.01 | 1.615 / 23.34 / 39.57 | — |
| 经代理完整 HTTP（`proxy_http`） | QPS | 24,864 | 26,458 | **+6.4%** |
| | P50 / P95 / P99 (ms) | 15.95 / 40.10 / 52.11 | 15.41 / 37.54 / 63.64 | P50 −3.4%，P95 −6.4% |
| 进程内直调 `ServeHTTP`（`inproc`） | QPS | 46,115 | 46,693 | +1.3% |
| | P50 / P95 / P99 (ms) | 8.877 / 23.98 / 41.31 | 6.006 / 24.66 / 40.29 | **P50 −32.3%** |
| 额外开销（`proxy - direct` 中位相减） | HTTP P50 额外 / inproc P50 额外 | 14.87 ms / 7.79 ms | 13.80 ms / 4.39 ms | 均下降 |

### 3.2 任务书口径 500 并发 × 10,000 请求 × 3 轮（QPC 计时，2×5,000 预热）

`TestPerfBaseline500` 实测原始行（每轮 `errs` 均为 0；预热阶段的偶发冷连接 `connectex` 拒绝已记录在第 4 节）：

**优化前**（`RESULT` 原值）：
- `direct`：QPS `11,062.0 / 58,539.7 / 79,683.3`，P50 `30.449 / 0.795 / 0.837 ms`（第 1 轮直连自身冷启动毛刺），中位 P50 `0.837ms`。
- `proxy_inprocess`：QPS `45,393.6 / 43,268.9 / 45,985.4`（中位 45,393.6），P50 `8.708 / 8.842 / 8.514 ms`（中位 `8.708ms`），P95 中位约 `21.39ms`，P99 中位约 `27.60ms`。审计增量每轮精确 10,000。
- `proxy_http`：QPS `26,084.3 / 24,588.6 / 25,735.1`（中位 25,735.1），P50 `16.104 / 16.026 / 15.545 ms`（中位 `16.026ms`），P95 `40.855 / 39.179 / 39.713 ms`，P99 `52.225 / 61.406 / 62.038 ms`。
- 按中位相减：inproc 额外 P50 = **+7.871ms**，HTTP 额外 P50 = **+15.188ms**。

**优化后**（同命令同参数）：
- `direct`：QPS `10,801.6 / 58,378.5 / 58,977.5`（中位 58,378.5），P50 `29.074 / 5.453 / 2.288 ms`（本轮直连自身 P50 整体漂高，说明跨进程 `direct` 相减易受主机波动干扰）。
- `proxy_inprocess`：QPS `45,573.2 / 48,201.4 / 48,584.6`（中位 **48,201.4**，较优化前 +6.2%），P50 `8.352 / 8.290 / 8.349 ms`（中位 **8.349ms**，较优化前 −4.1%），P95 `22.267 / 23.241 / 26.501 ms`，P99 `31.817 / 33.325 / 31.524 ms`。
- `proxy_http`：QPS `28,048.0 / 25,817.9 / 29,299.5`（中位 **28,048.0**，较优化前 **+9.0%**），P50 `13.102 / 15.890 / 14.593 ms`（中位 **14.593ms**，较优化前 **−8.95%**），P95 `44.792 / 40.722 / 39.661 ms`，P99 `82.251 / 48.375 / 57.773 ms`。
- 优化后三轮全部请求 **0 错误**、审计 100% 落桩；出站 mock B 新建连接数在稳态轮趋近于 0（多轮 `mock_new_conns_delta=0`）。

### 3.3 同进程配对交替轮（推荐额外开销口径，消除主机漂移）

同一 mock B、同一进程内每轮紧挨着跑直连 → `inproc` → `proxy_http`，500 并发 × 20,000 请求/轮 × 5 轮，预热 2×10,000（200µs 错峰），计时轮全部 0 错误：

| 配对轮 | 优化前 inproc 额外 P50 | 优化后 inproc 额外 P50 | 优化前 HTTP 额外 P50 | 优化后 HTTP 额外 P50 |
|---|---|---|---|---|
| Round 1 | +4.012 ms | +1.579 ms | +12.008 ms | +9.554 ms |
| Round 2 | +3.226 ms | +3.236 ms | +10.056 ms | +9.811 ms |
| Round 3 | +2.392 ms | −1.601 ms | +10.772 ms | +6.148 ms |
| Round 4 | +3.443 ms | +6.543 ms | +11.047 ms | +11.862 ms |
| Round 5 | +3.776 ms | +1.669 ms | +10.243 ms | +10.084 ms |
| **中位数** | **+3.443 ms** | **+1.669 ms** | **+10.772 ms** | **+9.811 ms** |

吞吐比值中位数（代理 QPS / 直连 QPS）：
- 优化前：`inproc/direct = 0.510`，`http/direct = 0.315`（直连 QPS 中位 82,011）。
- 优化后：`inproc/direct = 0.776`（相对 +52.2%），`http/direct = 0.471`（相对 +49.5%）；inproc 额外 P50 从 **3.443ms 降到 1.669ms（−51.5%，该路径已达 ≤5ms）**，HTTP 全链路额外 P50 从 **10.772ms 降到 9.811ms（−8.9%）**。

CPU profile 负载窗口（`TestPerfForwardCPUProfile` inproc 模式 200,000 请求，独立进程同脚本）：QPS 从 **39,788.9 → 48,269.6（+21.3%）**，P50 从 **9.368ms → 8.062ms（−13.9%）**，0 错误。

---

## 4. CPU Profile 热点摘要（`go tool pprof` 实测）

采集方式：`runtime/pprof.StartCPUProfile` 作用于 200,000 次 `ServeHTTP`（inproc）500 并发负载，输出 `.prof` 到系统临时目录，测试二进制用 `go test -c` 构建后执行 `go tool pprof -top`。**分析完成后已删除所有 `.prof` 与测试二进制临时文件，未提交任何 profile 二进制。**

### 4.1 优化前 `go tool pprof -top`（Duration 5.06s，Total samples 71.74s）

```text
File: perf_before_final.test.exe
Type: cpu
Duration: 5.06s, Total samples = 71.74s (1418.99%)
      flat  flat%   sum%        cum   cum%
    21.45s 29.90% 29.90%     21.78s 30.36%  runtime.cgocall
        3s  4.18% 34.08%         3s  4.18%  runtime.semasleep
     1.66s  2.31% 36.40%      3.81s  5.31%  runtime.tryDeferToSpanScan
     1.64s  2.29% 38.68%      1.64s  2.29%  runtime.spanClass.sizeclass (inline)
     1.42s  1.98% 40.66%      3.61s  5.03%  runtime.scanObjectsSmall
     0.77s  1.07% 41.73%      0.77s  1.07%  runtime.memmove
     0.76s  1.06% 42.79%      0.76s  1.06%  runtime.memclrNoHeapPointers
     0.61s  0.85% 43.64%      0.61s  0.85%  internal/runtime/maps.memHashAES
     0.59s  0.82% 44.47%      0.59s  0.82%  runtime.osyield.func1
     0.56s  0.78% 45.25%      1.85s  2.58%  runtime.selectgo
     0.51s  0.71% 45.96%      6.09s  8.49%  runtime.mallocgc
```

`ServeHTTP` 内部业务调用树（`pprof -peek`，累计占比 29.69%）：
- `forward`：6.59s（9.19%）
- `maskAuditBody`：6.25s（8.71%，其中 JSON Decode 4.99s）
- `recordForward`：1.15s（1.60%，其中 `metricKey` JSON 编码 0.74s + 锁约 0.24s）
- `auditHeaders`（前次采样 0.93s）、`copyResponse`、GC `gcDrain` 5.01s（6.98%）。

### 4.2 优化后 `go tool pprof -top`（Duration 4.17s，Total samples 60.22s）

```text
File: perf_after_final.test.exe
Type: cpu
Duration: 4.17s, Total samples = 60.22s (1443.68%)
      flat  flat%   sum%        cum   cum%
    18.89s 31.37% 31.37%     19.22s 31.92%  runtime.cgocall
     2.38s  3.95% 35.32%      2.38s  3.95%  runtime.semasleep
     1.31s  2.18% 37.50%      1.31s  2.18%  runtime.spanClass.sizeclass (inline)
     1.19s  1.98% 39.47%      2.91s  4.83%  runtime.tryDeferToSpanScan
     1.02s  1.69% 41.17%      2.84s  4.72%  runtime.scanObjectsSmall
     0.66s  1.10% 42.26%      0.66s  1.10%  runtime.memmove
     0.62s  1.03% 43.29%      0.68s  1.13%  runtime.netpoll
     0.61s  1.01% 44.30%      1.83s  3.04%  runtime.selectgo
     0.55s  0.91% 45.22%     14.12s 23.45%  github.com/openesb/forwardmq/internal/syncproxy.(*Handler).ServeHTTP
     0.52s  0.86% 46.08%      0.52s  0.86%  internal/runtime/maps.memHashAES
     0.50s  0.83% 46.91%      0.50s  0.83%  runtime.osyield.func1
     0.49s  0.81% 47.73%      0.49s  0.81%  runtime.memclrNoHeapPointers
     0.43s  0.71% 48.44%      0.43s  0.71%  indexbytebody
     0.40s  0.66% 49.10%      6.02s 10.00%  runtime.mallocgc
```

已消除热点核对（`pprof -peek`）：
- `maskAuditBody`：累计 **6.25s → 0.42s**（8.71% → 0.70%，下降 **93.3%**），剩余仅为 `strings.ToLower` + `strings.Contains` 预检，不再进入 `json.Decoder.Decode`。
- `recordForward`：累计 **1.15s → 0.12s**（1.60% → 0.20%，下降 **89.6%**），剩余仅为 `sync.Map.Load` + 原子加，零 `json.Marshal`、零全局锁。
- `ServeHTTP` 累计：21.30s（29.69%）→ 14.12s（23.45%）；`gcDrain` 退出前列（GC 压力缓解）。

### 4.3 全 HTTP 链路未达 ≤5ms 的真实原因与剩余瓶颈归因

1. **Windows 内核套接字与网络过滤开销占绝对主导**：优化后 profile 中 `runtime.cgocall` flat 18.89s（31.37%）、`internal/poll.(*FD).execIO` 累计 20.83s（34.59%）、`WSASend` 累计 16.45s（27.32%）——CPU 时间主要消耗在 Windows 套接字系统调用而非 Go 转发逻辑。`proxy_http` 比直连多一整个入站 HTTP 服务器 hop（监听 Accept、每连接读写循环、header 解析、响应回写，连接栈累计 `net/http.(*conn).serve` 17.0s），而直连只有一跳。
2. **小并发与 500 并发的吞吐天花板**：固定 500 并发在途时，由 Little's Law `L ≈ N / X`，系统吞吐一旦触顶（本机回环 inproc 约 4.5~4.8 万 QPS，全 HTTP 约 2.8~2.9 万 QPS），排队时延自然把 P50 推到约 `500/48000 ≈ 8~10ms`。在 50 并发低负载下（本报告冒烟轮），inproc 额外 P50 只有 ~0.4ms。因此「≤5ms」的达成瓶颈在单机 Windows 回环 TCP 吞吐上限，而非代理业务代码计算。
3. **Windows 冷启动连接风暴的客观限制**：压测中直连 mock B（不经过代理）在冷爆发阶段同样观测到 76~398 次 `connectex: No connection could be made because the target machine actively refused it`，预热第 1 轮出现 P99 ~850ms 毛刺；优化前未调连接池时，极端压测还触发过 `runtime: program exceeds 10000-thread limit`，崩溃栈统计显示约 9,991 个线程阻塞在 `syscall` 内（`net.socket` 失败清理的 `Closesocket` 与监听器 `AcceptEx`）。调大空闲/最大连接池后稳态轮出站新建连接降为 0，计时轮 0 错误，但首次冷 SYN 风暴属 OS 内核行为，应用层代码无法消除。
4. **结论**：在进程内 `ServeHTTP` 口径配对中位额外 P50 已降至 **1.669ms（≤5ms 达标）**；在完整两跳 HTTP 回环口径下额外 P50 中位为 **9.811ms**，**未达 ≤5ms 目标**，核心原因是 Windows 回环双跳 HTTP 内核开销与吞吐天花板。建议 GAP-06 验收补充 Linux 环境同机基准或按 `ServeHTTP` 引擎处理开销口径评估。

---

## 5. 回归测试验证

- 新增单测（位于 `internal/syncproxy/perf_bench_test.go`）：
  - `TestOptimizationSkipsDuplicateSystemLookupOnlyWhenCodesMatch`：同码只查 1 次库且 200；异码头 2 次查询并返回原 403 `ESB_40301`。
  - `TestMaskAuditBodyPrefilterPreservesBytesAndCaseInsensitiveMatch`：非敏感 JSON 原始字节不变、大小写混排敏感字段仍被正确打码。
  - `TestRecordForwardCachedSeriesConcurrentAccurate`：40 goroutine 并发计数后 `WritePrometheus` 输出精确计数。
- 非 `-race` 压测基准 3 轮 `BenchmarkForward500` 与 `TestPerfBaseline500` 全部零请求错误、审计 100% 落桩。
- 合并前提交闸：`gofmt -l .`（空）、`go vet ./...`、`go build ./...`、`go test -race -count=1 ./...` 全部通过（具体运行记录见交付汇报）。
