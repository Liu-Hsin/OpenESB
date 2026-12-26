# OpenESB ForwardMQ

[中文](README.md) | [English](README_EN.md)

A configuration-driven **synchronous service forwarding bus**: System A calls a unified entry point with its system name and service ID. OpenESB validates ownership, looks up System B's target URL in the configuration store, forwards the request synchronously, and returns B's response verbatim. Request/response headers, query parameters, and payloads are fully recorded for audit; failures are never retried automatically — operators trigger retries manually.

> Since v2.1, the bus is split into **three independent processes** by fault domain (forwarding / administration / web UI), so a failure in one component never takes down the others. The v1 asynchronous WAL message-queue baseline remains in `cmd/forwardmq` and `internal/gateway`, `internal/queue`, `internal/dispatcher`, `internal/forwarder`, `internal/retry`, and is not part of the synchronous main path.

## Architecture Overview

| Process | Entry | Default Port | Dependencies | Responsibility |
|---|---|---|---|---|
| `esb-proxy` | `cmd/esb-proxy` | `:8080` | SQLite config store (required); MySQL audit store (optional, async) | `/Esb/Service/{code}` synchronous forwarding, ownership check, optional transformation, internal retry execution |
| `esb-admin` | `cmd/esb-admin` | `:8081` | SQLite + MySQL (lazy connection) | System/service/log management APIs; manual retry calls `esb-proxy` over internal HTTP |
| `esb-web` | `cmd/esb-web` | `:8082` | `web/dist` static assets | Vue 3 admin UI hosting with SPA fallback; same-origin `/api/` reverse proxy to `esb-admin` |

**Fault isolation**: When MySQL is unreachable, `esb-proxy` still starts and forwards traffic — audit entries queue asynchronously in a bounded buffer with warnings. When `esb-admin` is unavailable, forwarding is unaffected; the UI still loads but `/api/` returns 502. A `esb-web` build or startup failure does not affect the backends. All three processes share one SQLite config store (WAL mode), and configuration changes take effect without restart.

**Same-origin access**: Browsers only visit `esb-web` (`:8082`); the UI uses relative `/api/...` paths, which `esb-web` reverse-proxies to `esb-admin` (default `http://127.0.0.1:8081`, override with `ESB_ADMIN_UPSTREAM` or set to `off` to disable). The default deployment therefore requires **no CORS configuration and no `VITE_API_BASE`**.

| Shared Layer | Directory | Description |
|---|---|---|
| Shared contracts | `pkg/esb` | `System`, `Service`, `CallLog`, and `ConfigRepo` / `AuditRepo` |
| Synchronous forwarding engine | `internal/syncproxy` | Validation chain, forwarding, transformation, audit, retry, internal retry endpoint |
| Config store | `internal/configstore` | SQLite system and service ledger |
| Audit store | `internal/auditstore` | `AsyncStore` bounded queue + background batch writes to MySQL; local replay deduplication |

## Build

```powershell
go mod tidy
go build -o esb-proxy.exe ./cmd/esb-proxy
go build -o esb-admin.exe ./cmd/esb-admin
go build -o esb-web.exe ./cmd/esb-web
go build -o forwardmq.exe ./cmd/forwardmq   # optional: v1 async baseline
```

Front-end output `web/dist/` is not tracked in Git and must be built before running. Leave `VITE_API_BASE` empty by default so `esb-web` can reverse-proxy `/api/`; only set it at build time when hosting static assets on another domain or gateway without going through `esb-web`:

```powershell
cd web
npm ci
$env:VITE_API_BASE = ""   # empty for same-origin reverse proxy; set to esb-admin URL for external hosting
npm run build
cd ..
```

## Run

Start the three processes independently (no strict startup order):

```powershell
# 1) Forwarding engine: still forwards when MySQL is down
$env:ESB_SQLITE_PATH = "./data/esb_config.db"
$env:ESB_MYSQL_DSN = "user:password@tcp(127.0.0.1:3306)/esb_audit?parseTime=true&charset=utf8mb4"
$env:ESB_INTERNAL_TOKEN = "change-me-internal-token"
.\esb-proxy.exe

# 2) Administration backend
$env:ESB_ADMIN_ADDR = ":8081"
$env:ESB_SQLITE_PATH = "./data/esb_config.db"
$env:ESB_MYSQL_DSN = "user:password@tcp(127.0.0.1:3306)/esb_audit?parseTime=true&charset=utf8mb4"
$env:ESB_PROXY_URL = "http://127.0.0.1:8080"
$env:ESB_INTERNAL_TOKEN = "change-me-internal-token"
$env:ESB_ADMIN_TOKEN = "change-me-admin-token"   # optional, for automation
$env:ESB_ADMIN_USERNAME = "admin"                # creates initial admin on an empty database
$env:ESB_ADMIN_PASSWORD = "change-me-strong-password"
$env:ESB_CREDENTIAL_KEY = "<base64 32-byte key>" # master key for downstream credentials
.\esb-admin.exe

# 3) Front-end static site (same-origin /api proxy to esb-admin)
$env:ESB_WEB_ADDR = ":8082"
$env:ESB_WEB_DIR = "./web/dist"
$env:ESB_ADMIN_UPSTREAM = "http://127.0.0.1:8081"   # default; set to off to disable
.\esb-web.exe
```

After startup:
- Admin UI: `http://localhost:8082/` (`/api/*` is proxied to `esb-admin`; the browser only talks to port 8082)
- Forwarding entry: `http://localhost:8080/Esb/Service/{system_code}`
- Admin API direct: `http://localhost:8081/api/...` (or via `http://localhost:8082/api/...`)

### One-Click Deployment Script (Windows / PowerShell)

`scripts/deploy.ps1` manages building, starting, stopping, and inspecting all three processes. Secrets are read from environment variables only and never written into the script:

```powershell
$env:ESB_INTERNAL_TOKEN = "change-me-internal-token"
$env:ESB_ADMIN_USERNAME = "admin"
$env:ESB_ADMIN_PASSWORD = "change-me-strong-password"
$env:ESB_CREDENTIAL_KEY = "<base64 32-byte key>"
$env:ESB_MYSQL_DSN = "user:password@tcp(127.0.0.1:3306)/esb_audit?parseTime=true&charset=utf8mb4"
.\scripts\deploy.ps1            # build automatically if binaries or web/dist are missing, then start

.\scripts\deploy.ps1 -Build     # force rebuild, then start
.\scripts\deploy.ps1 -Status    # show process status
.\scripts\deploy.ps1 -Stop      # stop only instances launched by this script
```

Binaries go to `bin/`, logs to `logs/`, and PIDs with a process start-time signature to `run/*.pid`. `-Stop` only terminates signature-matched instances and never kills processes by name. On startup, health endpoints are polled for up to 30 seconds; any failure rolls back processes started by that run and prints stderr tails. When `ESB_MYSQL_DSN` is unset, `esb-admin`'s `/healthz` returns 503 (`mysql: false`); the script recognizes this as a degraded-but-alive state and warns without aborting.

### Environment Variables

**esb-proxy**

| Variable | Default | Description |
|---|---|---|
| `ESB_PROXY_ADDR` | `:8080` | Forwarding listen address |
| `ESB_SQLITE_PATH` | `./data/esb_config.db` | Config store path (the only required dependency) |
| `ESB_MYSQL_DSN` | empty | Async audit target; may be left empty, and unreachable MySQL only warns without blocking forwarding |
| `ESB_INTERNAL_TOKEN` | empty | Shared `X-Internal-Token` secret for the internal retry endpoint |
| `ESB_STRICT_SSRF` | `true` | Strict SSRF; private networks are denied by default, RFC1918 / IPv6 ULA can be authorized per service, while localhost, link-local, and metadata addresses are always denied |
| `ESB_REQUEST_TIMEOUT_MS` | `10000` | Default synchronous forwarding timeout (max 300000) |
| `ESB_MAX_BODY_BYTES` | `1048576` | Request/response body size limit |
| `ESB_AUDIT_QUEUE_SIZE` / `ESB_AUDIT_BATCH_SIZE` / `ESB_AUDIT_FLUSH_MS` | `8192` / `64` / `200` | Async audit queue capacity, batch size, flush interval |
| `ESB_GLOBAL_QPS` | `0` | Global requests-per-second limit; 0 disables rate limiting |
| `ESB_TENANT_QPS` | `0` | Per `(system_code, service_id)` requests-per-second limit; 0 disables |
| `ESB_RATE_LIMIT_TENANTS` | `4096` | LRU capacity of tenant rate-limit buckets |
| `ESB_CIRCUIT_ERROR_RATE` | `0` | Per-service circuit breaker error-rate threshold (e.g. `0.5`); set > 0 to enable |
| `ESB_CIRCUIT_WINDOW_SEC` | `10` | Circuit breaker statistics window (seconds) |
| `ESB_CIRCUIT_MIN_SAMPLES` | `10` | Minimum samples before the breaker can trip |
| `ESB_CIRCUIT_COOLDOWN_SEC` | `30` | Circuit breaker cooldown (seconds) |
| `ESB_CIRCUIT_PROBES` | `3` | Half-open probe requests |

**esb-admin**

| Variable | Default | Description |
|---|---|---|
| `ESB_ADMIN_ADDR` | `:8081` | Admin API listen address |
| `ESB_SQLITE_PATH` | `./data/esb_config.db` | Shared config store |
| `ESB_MYSQL_DSN` | empty | MySQL audit read store (lazy connection; failures do not block startup) |
| `ESB_PROXY_URL` | `http://127.0.0.1:8080` | Proxy address used for manual retries |
| `ESB_INTERNAL_TOKEN` | empty | Must match the proxy setting |
| `ESB_ADMIN_TOKEN` | empty | When set, the admin API also accepts `X-Admin-Token` or Bearer Token with full privileges |
| `ESB_ADMIN_USERNAME` | empty | Creates the initial administrator together with `ESB_ADMIN_PASSWORD` when no account exists |
| `ESB_ADMIN_PASSWORD` | empty | Initial administrator password, read once when creating the account |
| `ESB_ADMIN_DISPLAY_NAME` | `Administrator` | Display name of the initial administrator |
| `ESB_CREDENTIAL_KEY` | empty | Base64-encoded 32-byte master key for downstream credentials; services with credentials cannot be saved without it |
| `ESB_STRICT_SSRF` | `true` | SSRF policy used when validating service configurations |

**esb-web**

| Variable | Default | Description |
|---|---|---|
| `ESB_WEB_ADDR` | `:8082` | Static site listen address |
| `ESB_WEB_DIR` | `./web/dist` | Vue build output directory |
| `ESB_ADMIN_UPSTREAM` | `http://127.0.0.1:8081` | `/api/` reverse-proxy target (http/https root only, no path/credentials/query); set to `off` to serve static assets only |

## Quick Start

1. Before first startup, set `ESB_ADMIN_USERNAME` and `ESB_ADMIN_PASSWORD`; `esb-admin` creates the initial administrator on an empty database. For downstream authentication, also set `ESB_CREDENTIAL_KEY` (Base64-encoded 32-byte key).
2. Open the admin UI and **log in** with the account created above.
3. **Systems**: add a system with code `A` (the unified entry identifier) and an optional description; the entry `/Esb/Service/A` is generated automatically.
4. **Services**: add a service with ID `SVC_ORDER_CREATE` and System B's URL `https://b.example.com/api/order`. If B resides on a private network (RFC1918 / IPv6 ULA), enable "Allow this service to access private networks". `localhost`, link-local, and metadata addresses are always denied by strict SSRF.
5. System A calls `esb-proxy` with three required headers:

```bash
curl -X POST "http://localhost:8080/Esb/Service/A?biz=1" \
  -H "X-ESB-System-Name: A" \
  -H "X-ESB-Request-Id: req-20261225-0001" \
  -H "X-ESB-Service-Id: SVC_ORDER_CREATE" \
  -H "Content-Type: application/json" \
  -d '{"order_id":"10001"}'
```

System B's status code, response headers, and response body are returned verbatim to A; `X-ESB-Request-Id` is also added to the response headers.

6. **Call Logs**: filter by system, service ID, status, or `request_id`; inspect request/response headers (as JSON), parameters, and payloads. Failed calls can be retried manually via the UI: `esb-admin` calls `esb-proxy` over an internal HTTP endpoint to replay the original request with a fresh `request_id`, linked to the original via `retry_of_request_id`.

### Accounts and Roles

The admin console uses a predefined role model; permissions are maintained by the backend and enforced server-side:

| Role | Permissions |
|---|---|
| `admin` | Full access, including account management |
| `operator` | System/service configuration, log viewing, and manual retries |
| `viewer` | Read-only access to systems, services, and logs |

Changing a role or disabling an account immediately revokes its active sessions. The `ESB_ADMIN_TOKEN` shared-token mechanism remains available for automation without role restrictions.

### Downstream Authentication and Pass-Through Headers

A service can declare credentials used by the bus to authenticate against System B: Bearer, Basic, API Key, or custom header. Credentials are stored encrypted with AES-GCM in the config store using `ESB_CREDENTIAL_KEY`; the management API only returns a masked placeholder, and leaving the field blank during edits keeps the existing value.

Services may also declare an allowlist of headers forwarded downstream. That list can only narrow the deployment-wide allowlist and cannot widen it; `X-ESB-*` and hop-by-hop headers are always refused.

### Validation and Error Codes

- Required headers: `X-ESB-System-Name`, `X-ESB-Service-Id`, `X-ESB-Request-Id`
- Only exact header spellings are accepted; legacy or abbreviated forms such as `Service-Id`, `X-Service-Id`, `X-Request-Id`, and `Request-Id` are rejected with guidance on the correct name
- Validation rule: `X-ESB-System-Name` must be the system code and must own the service ID on the requested path
- Error response: `{"code":"ESB_40301","message":"...","request_id":"..."}`

| Scenario | HTTP | Code |
|---|---|---|
| Missing required header or abbreviated header | 400 | `ESB_40001` |
| System name does not match service ID | 403 | `ESB_40301` |
| Service missing or disabled | 404 | `ESB_40401` |
| Duplicate request ID | 409 | `ESB_40901` |
| Rate limit exceeded | 429 | `ESB_42901` (with `Retry-After`) |
| Upstream circuit open | 503 | `ESB_50301` |
| Target unreachable / timeout | 502 | `ESB_50201` |
| Target returns non-2xx | Pass through B's status and body | — |

**The system never retries automatically**; failures are recorded and retried manually by operators. Payload transformation is configured per service via `transform_rule_json`; when unset, the payload passes through untouched.

**Inbound resilience**: Rate limiting and circuit breaking are disabled by default (zero thresholds bypass them completely). When enabled, rejections are audited as `REJECTED` and counted in `esb_reject_total{code}`. The breaker only counts upstream 5xx, timeouts, and network errors — business 4xx responses do not trip it. Manual retries bypass both rate limiting and circuit breaking.

**Cross-instance replay protection**: The local TTL cache is checked first; on a miss, MySQL is queried with a 200ms timeout (only `esb_status='OK'` records count). If MySQL is unreachable or times out, the lookup fails open to the local cache without blocking forwarding.

## Main Endpoints

| Process | Path | Description |
|---|---|---|
| proxy | `ANY /Esb/Service/{system_code}` | Unified synchronous forwarding entry |
| proxy | `POST /internal/retry` | Internal retry endpoint called by admin (`X-Internal-Token`) |
| proxy | `GET /healthz`, `/metrics` | Health check and Prometheus metrics |
| admin | `POST /api/auth/login`, `POST /api/auth/logout` | Issue and revoke sessions |
| admin | `GET /api/auth/session`, `GET /api/auth/roles` | Current account/permissions and built-in role list |
| admin | `GET/POST /api/accounts`, `PUT/DELETE /api/accounts/{id}` | Account management (requires `accounts:*` permissions) |
| admin | `GET/POST /api/systems`, `PUT/DELETE /api/systems/{id}` | System ledger |
| admin | `GET/POST /api/services`, `PUT/DELETE /api/services/{id}` | Service configuration |
| admin | `GET /api/logs`, `GET /api/logs/{id}` | Paginated call logs and details |
| admin | `POST /api/logs/{id}/retry` | Manual retry |
| admin | `GET /healthz` | Administration health status |
| web | `ANY /api/*` | Same-origin reverse proxy to `ESB_ADMIN_UPSTREAM`; returns 502 `{"code":"ESB_50202","message":"admin upstream unavailable"}` when the admin backend is unreachable |
| web | `GET /*` | Vue static assets and SPA fallback (`index.html`) |
| forwardmq | `POST /v1/messages`, etc. | Optional v1 async queue baseline endpoints |

## Tests

```powershell
go test ./...
go vet ./...
go test -race ./...
```

## Documentation

Documents are organized under `requirements/`, `development/`, and `tests/`; new requirements and tests always get a new versioned file instead of overwriting existing ones. See [docs/README.md](docs/README.md).

- `docs/requirements/requirements-v2.0.md` — Full requirements document (v2.0)
- `docs/development/agent-a-dev-v2.0.md` — Synchronous forwarding engine design
- `docs/development/agent-b-dev-v2.0.md` — Dual-store and management API design
- `docs/development/agent-c-dev-v2.0.md` — Vue admin UI design
- `docs/development/l1-roadmap-v1.0.md` — L1 production-grade roadmap and dual-agent briefs index
- `docs/tests/e2e-p0-full-flow-v1.0.md` — L1 P0 end-to-end test report against real MySQL
- `docs/tests/v2-self-check-v2.1.md` — v2 self-check, 500-concurrency benchmark baseline, and known gaps

## License

This project is released under the [Apache License 2.0](LICENSE). See the `LICENSE` file in the repository root for details.

中文版：[README.md](README.md)
