# OpenESB ForwardMQ

Single-process HTTP ingress and at-least-once forwarding queue.

## Build

```powershell
go mod tidy
go build ./cmd/forwardmq
```

## Run

```powershell
$env:FMQ_API_KEY="producer"
$env:FMQ_API_SECRET="replace-with-a-long-secret"
.\forwardmq.exe
```

Optional YAML configuration:

```yaml
fmq_partitions: 16
fmq_queue_capacity: 100000
fmq_wal_dir: ./data/wal
fmq_api_addr: ":8080"
fmq_api_keys:
  producer: replace-with-a-long-secret
fmq_workers: 256
```

Environment variables override YAML values.

## HTTP

- `POST /v1/messages`
- `GET /healthz`
- `GET /readyz`
- `GET /v1/queues`
- `GET /metrics`

Example request signing uses `HMAC-SHA256(secret, timestamp + "." + rawBody)`.

## Test

```powershell
go test ./...
go vet ./...
go test -race ./...
```
