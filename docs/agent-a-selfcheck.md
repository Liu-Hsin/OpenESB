# Agent A 自检报告

## 暴露接口

- `queue.NewQueueStore(cfg queue.StoreConfig) (contract.QueueStore, error)`
- `(*queue.QueueStore).Close() error`
- `gateway.NewIngress(cfg gateway.IngressConfig, store contract.QueueStore) *gateway.Ingress`
- `(*gateway.Ingress).Handler() http.Handler`
- `cmd/forwardmq` 可执行入口，负责装配存储、接入、转发并监听 HTTP 服务

`QueueStore` 还提供接入层使用的 `Stats`、`Ready` 与 `PartitionCount` 查询方法。

## 配置与行为

- 分区数默认 16；每分区内存容量默认 100,000 条。
- WAL 段默认 64 MiB，组提交默认 128 条或最多等待 5 ms。
- WAL 目录默认 `./data/wal`；checkpoint 与 WAL 文件均在该目录内。
- 全局/租户限流默认 20,000 / 5,000 QPS；幂等记录默认保留 24 小时、最多 1,000,000 条。
- 接入处理器只提供 `Handler`，不监听端口；监听地址由装配层使用 `IngressConfig.Addr`。
- 完整进程入口支持 `-config` 与 `FMQ_*` 环境变量覆盖，支持优雅终止。
- 消息 body 使用 Base64；目标地址拒绝本机、私网、链路本地与 `.local` 地址。

## 验证

- `go test -count=20 ./...`：通过。
- `go vet ./...`：通过。
- 3 秒并发基准（Windows AMD64、Go 1.22.12、Ryzen 7 5800H）：单分区约 104k enqueue/s、P99 约 9.5 ms；16 分区约 32k enqueue/s、P99 约 18.8 ms。该环境的 16 分区 P99 未达到 10 ms 目标，需在项目目标 Linux/macOS 主机复测和调优。
- `go test -race` 未能在当前环境执行：Windows Go 工具链默认关闭 CGO，且环境未提供 GCC。

## 已知限制

- 幂等表是进程内 LRU；进程重启后幂等键不保留。
- YAML / 环境变量解析与 HTTP 监听由集成装配层负责，本批仅提供配置结构和 HTTP Handler。
- DLQ 已独立持久化并可计数；冻结的 `QueueStore` 契约没有 DLQ Fetch/管理接口。
