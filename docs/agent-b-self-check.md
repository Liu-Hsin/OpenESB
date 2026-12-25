# Agent B self-check

## Delivered API

- `forwarder.NewForwarder(cfg, store) *Forwarder`
- `(*Forwarder).Run(ctx) error`
- `cmd/forwardmq` 统一装配入口与进程生命周期

The implementation uses only the standard library and the frozen `contract.QueueStore`.
It does not modify `cmd/`, `pkg/contract/`, `internal/gateway/`, or `internal/queue/`.

## Configuration

`ForwarderConfig` defaults to 256 workers, 100-message fetches, 16 partitions, 512
in-flight messages per partition, 32 concurrent requests and 100 QPS per host.
HTTP timeouts default to 3s connect, 5s response headers and 10s total; response
bodies are capped at 1 MiB. Retries default to 1s exponential backoff capped at
60s, with a 10s/50%/10-sample circuit window and 30s cooldown. Shutdown defaults
to 30s. The retry wheel is bounded to `Partitions * PartitionInflight` entries.
When the store implements `PartitionCount() int`, that count overrides the
fallback `Partitions` setting.

## Reliability notes

- Offsets stay uncommitted while a retry is only in memory. A successful delivery
  or a durable DLQ write is required before the ordered committer advances; on
  abrupt restart, the store can therefore replay the original message.
- Graceful shutdown drains scheduled retries to DLQ before returning.
- Retry attempt count and `NextRetryAt` are in-memory mutations, not persisted by
  the frozen store contract. A process crash can reset retry accounting when the
  original WAL message is replayed.
- Forward/retry/DLQ metrics are recorded through the standard-library `expvar`
  registry and exported in Prometheus format by the combined `/metrics` endpoint.
- `go test -race ./...` and `go vet ./...` pass on the integrated committed
  Agent A + Agent B branches; both were rerun after metric integration.
- Windows AMD64, Ryzen 7 5800H: a 2-second single-producer authenticated
  ingress-to-WAL-to-forwarder-to-local-sink benchmark delivered about 165
  messages/s with end-to-end P99 16.7ms. Its test store maps the validated
  public target to a local sink and disables strict SSRF mode for the benchmark.
  This validates the path, not peak throughput. The isolated 16-partition
  enqueue benchmark measured about 84k ops/s with P99 9.6ms. Sustained parallel
  load was inconclusive because the Windows host exhausted local TCP ports; the
  5,000 QPS target still needs a suitable load-test host and concurrency profile.
