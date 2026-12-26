# OpenESB — Configuration-Driven Synchronous Service Bus

[中文](README.md) | [English](README_EN.md)

OpenESB is a lightweight enterprise service bus built with **Go + Vue 3**. System A calls a unified entry `/Esb/Service/{system_code}` with its system name, service ID and request ID. OpenESB verifies ownership, looks up the SQLite configuration catalog, synchronously invokes System B and returns B's response verbatim. Request/response headers, parameters and payloads are asynchronously persisted to MySQL for audit. The bus **never retries automatically**; failures are recorded and retried manually by operators in the admin UI.

> **Status**: `v2.2.0` released; `master` has integrated L1 P0 (rate limiting, circuit breaker, shared dedup) and L1 P1 (live/ready, OTel trace, login rate limiting, hashed session tokens, credential keyring, startup security policy), verified by a full real-MySQL regression suite.
> The v1 asynchronous WAL message queue baseline remains in `cmd/forwardmq`, `internal/gateway`, `internal/queue`, `internal/dispatcher`, `internal/forwarder` and `internal/retry`; it is not part of the synchronous main path.

## Contents

- [Core Capabilities](#core-capabilities)
- [Architecture & Fault Isolation](#architecture--fault-isolation)
- [Build & Run](#build--run)
- [One-Click Deployment Script (Windows / PowerShell)](#one-click-deployment-script-windows--powershell)
- [Environment Variables](#environment-variables)
- [Quick Start](#quick-start)
- [Admin UI & Permissions](#admin-ui--permissions)
- [Downstream Auth, Credentials & Key Rotation](#downstream-auth-credentials--key-rotation)
- [Validation, Error Codes & Resilience](#validation-error-codes--resilience)
- [Observability & Startup Security Policy](#observability--startup-security-policy)
- [Main Endpoints](#main-endpoints)
- [Tests & Documentation](#tests--documentation)
- [License](#license)

## Core Capabilities

| Capability | Description |
|---|---|
| **Unified entry & ownership check** | `ANY /Esb/Service/{system_code}` with required `X-ESB-System-Name`, `X-ESB-Service-Id`, `X-ESB-Request-Id`; strict system/service pairing validation |
| **Synchronous forwarding** | 5 HTTP methods, B's status/headers/body returned verbatim; optional JSON payload transformation |
| **Full async audit** | Request/response headers and parameters stored as JSON, plus payloads, batched to MySQL via a bounded queue; MySQL outages never block forwarding |
| **Inbound resilience (P0)** | Global + per-tenant token buckets (`429 / ESB_42901` + `Retry-After`); per-service circuit breaker (`503 / ESB_50301`); all rejections audited and counted; disabled by default |
| **Cross-instance replay protection (P0)** | Local TTL cache first, then 200ms-timeout lookup on MySQL `esb_status='OK'`; fail-open when DB is unreachable |
| **Observability (P1)** | Split `/healthz/live` and `/healthz/ready`, official OpenTelemetry + OTLP HTTP trace, Prometheus `/metrics`, `trace_id` correlating logs and spans |
| **Security governance (P1)** | Three-role RBAC, login failure rate limiting, SHA-256 hashed session tokens, AES-GCM credential encryption with keyring rotation, startup weak-secret detection, strict SSRF |
| **Operations friendly** | Vue 3 admin UI, same-origin `/api/` reverse proxy (no CORS), manual retry, Windows one-click deployment script |

## Architecture & Fault Isolation

| Process | Entry | Default port | Dependencies | Role |
|---|---|---|---|---|
| `esb-proxy` | `cmd/esb-proxy` | `:8080` | SQLite config (required); MySQL audit (optional, async) | `/Esb/Service/{code}` sync forwarding, validation chain, rate limiting & breaker, OTel trace, internal retry execution |
| `esb-admin` | `cmd/esb-admin` | `:8081` | SQLite + MySQL (lazy) | System/service/log/account management API, RBAC, security policy, manual retry via internal HTTP to proxy |
| `esb-web` | `cmd/esb-web` | `:8082` | `web/dist` static assets | Vue 3 admin UI hosting and SPA fallback; same-origin `/api/` reverse proxy to admin |

| Shared layer | Directory | Description |
|---|---|---|
| Shared contracts | `pkg/esb`, `pkg/secretbox`, `pkg/password` | Models and repository interfaces, AES-GCM keyring, PBKDF2 password hashing |
| Sync proxy engine | `internal/syncproxy` | Validation, forwarding, transformation, audit, retry, rate limiting, breaker, health, OTel trace |
| Config / audit stores | `internal/configstore`, `internal/auditstore` | SQLite catalog and account sessions; `AsyncStore` bounded queue + MySQL batch writer + shared dedup lookup |
| Admin surface | `internal/admin` | Management API, RBAC, login rate limiter, startup security policy |

**Fault isolation**: When MySQL is unreachable, `esb-proxy` still starts and forwards; audits queue asynchronously and `/healthz/ready` remains `ready` with `degraded=true`. When `esb-admin` is unavailable, forwarding is unaffected and the UI still loads while `/api/` returns 502. An `esb-web` failure does not affect backends. All three processes share one SQLite config database (WAL mode), so configuration changes take effect live.

**Same-origin access**: Browsers only talk to `esb-web` (`:8082`) using relative `/api/...` paths, reverse-proxied to `esb-admin` (default `http://127.0.0.1:8081`, overridable via `ESB_ADMIN_UPSTREAM`, or `off` to disable). Default deployment requires **no CORS and no `VITE_API_BASE`**.

## Build & Run

Go 1.22+ and Node.js 18+. SQLite uses the pure-Go driver `modernc.org/sqlite` — no CGO required.

```powershell
go mod tidy
go build -o bin/esb-proxy.exe ./cmd/esb-proxy
go build -o bin/esb-admin.exe ./cmd/esb-admin
go build -o bin/esb-web.exe ./cmd/esb-web
go build -o bin/forwardmq.exe ./cmd/forwardmq   # optional: v1 async baseline
```

`web/dist/` is not committed; build the frontend before running. Leave `VITE_API_BASE` empty by default so `esb-web` reverse-proxies `/api/`; only set it at build time when hosting static assets on another domain without `esb-web`:

```powershell
cd web
npm ci
$env:VITE_API_BASE = ""   # empty for same-origin proxy; set admin URL for external static hosting
npm run build
cd ..
```

Linux / macOS works identically (drop `.exe`):

```bash
go build -o bin/esb-proxy ./cmd/esb-proxy
go build -o bin/esb-admin ./cmd/esb-admin
go build -o bin/esb-web ./cmd/esb-web
(cd web && npm ci && npm run build)
```

Start the three processes in any order (no strict startup dependency):

```powershell
# 1) Forwarding engine: forwards even when MySQL is down
$env:ESB_SQLITE_PATH = "./data/esb_config.db"
$env:ESB_MYSQL_DSN = "user:password@tcp(127.0.0.1:3306)/esb_audit?parseTime=true&charset=utf8mb4"
$env:ESB_INTERNAL_TOKEN = "<32+ byte strong random string>"
$env:ESB_STRICT_SSRF = "true"
.\bin\esb-proxy.exe

# 2) Admin backend
$env:ESB_ADMIN_ADDR = ":8081"
$env:ESB_SQLITE_PATH = "./data/esb_config.db"
$env:ESB_MYSQL_DSN = "user:password@tcp(127.0.0.1:3306)/esb_audit?parseTime=true&charset=utf8mb4"
$env:ESB_PROXY_URL = "http://127.0.0.1:8080"
$env:ESB_INTERNAL_TOKEN = "<same as proxy>"
$env:ESB_ADMIN_TOKEN = "<strong token for automation>"   # optional
$env:ESB_ADMIN_USERNAME = "admin"                        # creates initial admin on empty DB
$env:ESB_ADMIN_PASSWORD = "<12+ char strong password>"
$env:ESB_CREDENTIAL_KEY = "<base64 32-byte key>"         # master key for downstream credentials
.\bin\esb-admin.exe

# 3) Frontend static site (same-origin /api proxy to esb-admin)
$env:ESB_WEB_ADDR = ":8082"
$env:ESB_WEB_DIR = "./web/dist"
$env:ESB_ADMIN_UPSTREAM = "http://127.0.0.1:8081"   # default; set off to disable proxy
.\bin\esb-web.exe
```

After startup:
- Admin UI: `http://localhost:8082/` (page `/api/*` reverse-proxied to `esb-admin`, browser stays same-origin on 8082)
- Forwarding entry: `http://localhost:8080/Esb/Service/{system_code}`
- Admin API direct: `http://localhost:8081/api/...` (or via `http://localhost:8082/api/...`)

## One-Click Deployment Script (Windows / PowerShell)

`scripts/deploy.ps1` manages build, start, stop and status for all three processes. Secrets are read from environment variables only:

```powershell
$env:ESB_INTERNAL_TOKEN = "<32+ byte strong random string>"
$env:ESB_ADMIN_USERNAME = "admin"
$env:ESB_ADMIN_PASSWORD = "<12+ char strong password>"
$env:ESB_CREDENTIAL_KEY = "<base64 32-byte key>"
$env:ESB_MYSQL_DSN = "user:password@tcp(127.0.0.1:3306)/esb_audit?parseTime=true&charset=utf8mb4"
.\scripts\deploy.ps1            # auto-builds when binaries or web/dist are missing

.\scripts\deploy.ps1 -Build     # force rebuild then start
.\scripts\deploy.ps1 -Status    # show process status
.\scripts\deploy.ps1 -Stop      # stop only instances started by this script
```

Binaries go to `bin/`, logs to `logs/`, PIDs with process start-time signatures to `run/*.pid`; `-Stop` only terminates signature-matched instances and never kills by process name. Health endpoints are polled for up to 30 seconds; any failure rolls back only processes started in the current run and prints stderr tails. Without `ESB_MYSQL_DSN`, `esb-admin /healthz` returns 503 (`mysql: false`); the script recognizes this as a degraded-but-alive state with a warning.

## Environment Variables

### esb-proxy

| Variable | Default | Description |
|---|---|---|
| `ESB_PROXY_ADDR` | `:8080` | Forwarding listen address |
| `ESB_SQLITE_PATH` | `./data/esb_config.db` | Config database path (only required dependency) |
| `ESB_MYSQL_DSN` | empty | Async audit target; may be empty; unreachable DB warns without blocking forwarding |
| `ESB_INTERNAL_TOKEN` | empty | Shared secret for internal retry endpoint `X-Internal-Token` |
| `ESB_STRICT_SSRF` | `true` | Strict SSRF; private ranges denied by default, per-service opt-in allows RFC1918 / IPv6 ULA; localhost, link-local and metadata addresses are always denied |
| `ESB_REQUEST_TIMEOUT_MS` | `10000` | Default synchronous forwarding timeout (max 300000) |
| `ESB_MAX_BODY_BYTES` | `1048576` | Request/response body limit |
| `ESB_AUDIT_QUEUE_SIZE` / `ESB_AUDIT_BATCH_SIZE` / `ESB_AUDIT_FLUSH_MS` | `8192` / `64` / `200` | Async audit queue capacity, batch size, flush interval |
| `ESB_GLOBAL_QPS` | `0` | Global requests per second; 0 disables |
| `ESB_TENANT_QPS` | `0` | Per-`(system_code, service_id)` requests per second; 0 disables |
| `ESB_RATE_LIMIT_TENANTS` | `4096` | LRU capacity of tenant rate-limit buckets |
| `ESB_CIRCUIT_ERROR_RATE` | `0` | Per-service breaker error-rate threshold (e.g. `0.5`); >0 enables the breaker |
| `ESB_CIRCUIT_WINDOW_SEC` / `ESB_CIRCUIT_MIN_SAMPLES` | `10` / `10` | Breaker window (seconds) and minimum samples |
| `ESB_CIRCUIT_COOLDOWN_SEC` / `ESB_CIRCUIT_PROBES` | `30` / `3` | Breaker cooldown (seconds) and half-open probes |
| `ESB_READY_MAX_AUDIT_FAILURES` | `0` | Audit failure threshold for readiness; 0 disables this predicate |
| `ESB_OTEL_ENABLED` | `false` | Enable OpenTelemetry tracing and OTLP HTTP export |
| `ESB_OTEL_ENDPOINT` | `http://127.0.0.1:4318` | OTLP HTTP Collector endpoint |
| `ESB_OTEL_SERVICE_NAME` | `esb-proxy` | OTel service name |
| `ESB_OTEL_SAMPLE_RATE` | `1.0` | Sampling rate `0.0–1.0` |

### esb-admin

| Variable | Default | Description |
|---|---|---|
| `ESB_ADMIN_ADDR` | `:8081` | Admin API listen address |
| `ESB_SQLITE_PATH` | `./data/esb_config.db` | Config database shared with proxy |
| `ESB_MYSQL_DSN` | empty | MySQL audit read DB (lazy connection, outages do not block startup) |
| `ESB_PROXY_URL` | `http://127.0.0.1:8080` | Proxy URL used for manual retries |
| `ESB_INTERNAL_TOKEN` | empty | Must match proxy |
| `ESB_ADMIN_TOKEN` | empty | When set, admin API also accepts `X-Admin-Token` or Bearer token with full permissions |
| `ESB_ADMIN_USERNAME` / `ESB_ADMIN_PASSWORD` | empty | Creates initial admin when no accounts exist; password should be ≥12 chars |
| `ESB_ADMIN_DISPLAY_NAME` | `Administrator` | Display name of initial admin |
| `ESB_CREDENTIAL_KEY` | empty | Master key for downstream credentials (Base64 32 bytes); services with credentials cannot be saved without it |
| `ESB_CREDENTIAL_KEYS` | empty | Keyring `kid:base64key,...` (first key encrypts, rest decrypt only); v1 compatible, zero-downtime rotation |
| `ESB_LOGIN_MAX_FAILURES` / `ESB_LOGIN_WINDOW_SEC` | `5` / `60` | Login failure threshold and window (seconds) |
| `ESB_TRUSTED_PROXIES` | empty | Comma-separated CIDR list of trusted reverse proxies for real client IP; `X-Forwarded-For` ignored when empty |
| `ESB_SECURITY_POLICY` | `warn` | Startup weak-secret check level: `warn`, `fail`, or `off` |
| `ESB_STRICT_SSRF` | `true` | SSRF policy for service configuration validation |
| `ESB_OTEL_ENABLED` / `ESB_OTEL_ENDPOINT` / `ESB_OTEL_SERVICE_NAME` | `false` / `http://127.0.0.1:4318` / `esb-admin` | OTel configuration for admin |

### esb-web

| Variable | Default | Description |
|---|---|---|
| `ESB_WEB_ADDR` | `:8082` | Static site listen address |
| `ESB_WEB_DIR` | `./web/dist` | Vue build output directory |
| `ESB_ADMIN_UPSTREAM` | `http://127.0.0.1:8081` | `/api/` reverse proxy target (http/https root URL only, no path/credentials/query); `off` disables proxy |
| `ESB_OTEL_ENABLED` / `ESB_OTEL_ENDPOINT` / `ESB_OTEL_SERVICE_NAME` | `false` / `http://127.0.0.1:4318` / `esb-web` | OTel configuration for web |

## Quick Start

1. Before first startup set `ESB_ADMIN_USERNAME`, `ESB_ADMIN_PASSWORD` and strong `ESB_INTERNAL_TOKEN` / `ESB_ADMIN_TOKEN`; set `ESB_CREDENTIAL_KEY` (Base64 32 bytes, can be generated with `secretbox.GenerateMasterKey`) if downstream auth is needed
2. Open the admin UI → **Log in** with the initial admin account; 5 consecutive failed passwords trigger a 429 login rate limit
3. **Systems**: add system `A` (the unified entry identifier) with an optional description; the UI generates entry `/Esb/Service/A`
4. **Services**: add service `SVC_ORDER_CREATE` with target URL `https://b.example.com/api/order`. For internal B targets (RFC1918 / IPv6 ULA), tick "Allow this service to access private networks"; `localhost`, link-local and metadata addresses are always denied by strict SSRF
5. System A calls `esb-proxy` with three headers:

```bash
curl -X POST "http://localhost:8080/Esb/Service/A?biz=1" \
  -H "X-ESB-System-Name: A" \
  -H "X-ESB-Request-Id: req-20261225-0001" \
  -H "X-ESB-Service-Id: SVC_ORDER_CREATE" \
  -H "Content-Type: application/json" \
  -d '{"order_id":"10001"}'
```

B's status, headers and body are returned verbatim to A; `X-ESB-Request-Id` is echoed in the response header; when OTel is enabled, `traceparent` is injected outbound automatically.

6. **Call logs**: filter by system, service, status or `request_id`; inspect request/response headers (JSON), parameters and payloads. Failed records can be retried manually — `esb-admin` replays the original request via internal HTTP to `esb-proxy`, issuing a new `request_id` linked by `retry_of_request_id`.

## Admin UI & Permissions

Admin accounts use a predefined role model; permissions are maintained server-side and enforced on every request:

| Role | Permissions |
|---|---|
| admin | All permissions including account management |
| operator | System/service configuration, log viewing and retry |
| viewer | Read-only access to systems, services and logs |

- Changing a role or disabling an account immediately revokes its active sessions
- Session tokens are 32 random bytes hashed with SHA-256 before persistence, so a database leak does not expose usable tokens
- Login is rate-limited per `(client IP, username)` (default 60s / 5 failures), cleared on success; exceeding returns `429 / TOO_MANY_ATTEMPTS` with `Retry-After`
- `ESB_ADMIN_TOKEN` shared token remains available for automation, exempt from roles and login rate limits

## Downstream Auth, Credentials & Key Rotation

A service can declare credentials used by the bus to authenticate against System B: Bearer, Basic, API Key, or custom header. Credentials are encrypted with AES-GCM in the config database; the management API only returns a masked placeholder, and leaving the field blank during edits keeps the existing value.

**Zero-downtime key rotation** (`ESB_CREDENTIAL_KEYS`):

1. Generate a new key and put it first in `ESB_CREDENTIAL_KEYS`, keeping the old key in the list (v1 ciphertexts continue to decrypt via `ESB_CREDENTIAL_KEY`); restart all three processes
2. Back up `esb_config.db`, then re-seal existing `v1` or old-`kid` ciphertexts as `v2:<new-kid>:<base64>`
3. Once no old ciphertexts remain, remove the old key from `ESB_CREDENTIAL_KEYS` and restart

Services may also declare an outbound header pass-through whitelist. The whitelist can only narrow deployment-level allowances; `X-ESB-*` and hop-by-hop headers are always denied.

## Validation, Error Codes & Resilience

- Required headers: `X-ESB-System-Name`, `X-ESB-Service-Id`, `X-ESB-Request-Id`
- Only full header spellings are accepted; legacy or abbreviated forms (`Service-Id`, `X-Service-Id`, `X-Request-Id`, `Request-Id`) are rejected with guidance
- Ownership rule: `X-ESB-System-Name` must match the system owning the service ID on the entry path
- Error response: `{"code":"ESB_40301","message":"...","request_id":"..."}`

| Scenario | HTTP | Error code |
|---|---|---|
| Missing required header or abbreviated header | 400 | `ESB_40001` |
| System name and service ID do not match | 403 | `ESB_40301` |
| Service not configured or disabled | 404 | `ESB_40401` |
| Duplicate request ID | 409 | `ESB_40901` |
| Rate limit exceeded | 429 | `ESB_42901` (with `Retry-After`) |
| Downstream circuit open | 503 | `ESB_50301` |
| Target unreachable / timeout | 502 | `ESB_50201` |
| Target returns non-2xx | B's status and body passed through | — |

**The system never retries automatically**; failures are recorded and retried manually in the UI. Payload transformation is configured per service via `transform_rule_json`; when unset, the payload passes through untouched.

**Inbound resilience (P0)**: rate limiting and circuit breaking default to off (zero bypass at threshold 0); rejections are audited as `REJECTED` and counted in `esb_reject_total{code}`. The breaker only counts upstream 5xx, timeouts and network errors — business 4xx is excluded; manual retries bypass both.

**Cross-instance replay protection (P0)**: local TTL cache first, then a 200ms-timeout query on MySQL (`esb_status='OK'` only); fail-open to local cache when MySQL is unreachable or times out, never blocking forwarding.

## Observability & Startup Security Policy

**Health checks** (all three processes):
- `/healthz/live`: process liveness, no IO, always 200
- `/healthz/ready`: traffic readiness. proxy checks SQLite and audit queue drops (MySQL outage still yields `ready` with `degraded=true`); admin requires SQLite and marks MySQL degradation; web checks static assets
- `/healthz`: backward-compatible alias preserving previous behavior (admin returns 503 without MySQL)

**Metrics & tracing**: `GET /metrics` exposes Prometheus text metrics (`esb_forward_total`, `esb_forward_duration_seconds`, `esb_reject_total`, `esb_audit_error_total`, `esb_retry_total`). With OTel enabled, W3C `traceparent` is extracted/injected automatically and error/rejection logs carry `trace_id` correlated with OTLP spans; `X-ESB-Request-Id` remains the business correlation ID across requests, responses and audit logs.

**Startup security policy** (`ESB_SECURITY_POLICY`, default `warn`): checks weak admin passwords, weak shared tokens, example/low-entropy credential keys, open mode and `ESB_STRICT_SSRF=false`. `warn` logs each finding; `fail` refuses to start before binding any port; `off` disables checks.

## Main Endpoints

| Process | Path | Description |
|---|---|---|
| proxy | `ANY /Esb/Service/{system_code}` | Unified synchronous forwarding entry |
| proxy | `POST /internal/retry` | Internal retry endpoint for admin (`X-Internal-Token`) |
| proxy | `GET /healthz/live`, `/healthz/ready`, `/healthz`, `/metrics` | Liveness/readiness/compat health and Prometheus metrics |
| admin | `POST /api/auth/login`, `POST /api/auth/logout` | Issue session, revoke session |
| admin | `GET /api/auth/session`, `GET /api/auth/roles` | Current account & permissions, built-in roles |
| admin | `GET/POST /api/accounts`, `PUT/DELETE /api/accounts/{id}` | Account management (requires `accounts:*`) |
| admin | `GET/POST /api/systems`, `PUT/DELETE /api/systems/{id}` | System catalog |
| admin | `GET/POST /api/services`, `PUT/DELETE /api/services/{id}` | Service configuration |
| admin | `GET /api/logs`, `GET /api/logs/{id}` | Call log pagination and detail |
| admin | `POST /api/logs/{id}/retry` | Manual retry |
| admin | `GET /healthz/live`, `/healthz/ready`, `/healthz` | Liveness/readiness/compat health |
| web | `ANY /api/*` | Same-origin reverse proxy to `ESB_ADMIN_UPSTREAM`; returns 502 `{"code":"ESB_50202","message":"admin upstream unavailable"}` when admin is down |
| web | `GET /healthz/live`, `/healthz/ready` | Static site liveness and readiness |
| web | `GET /*` | Vue static assets and SPA fallback (`index.html`) |
| forwardmq | `POST /v1/messages` etc. | Optional v1 async queue baseline API |

## Tests & Documentation

```powershell
go test ./...
go test -race ./...
go vet ./...
```

Documentation is organized under `requirements/`, `development/` and `tests/`. New requirements and tests always create new versioned files without overwriting older versions; see [docs/README.md](docs/README.md).

- `docs/requirements/requirements-v2.0.md` — Full requirements (v2.0)
- `docs/development/agent-a-dev-v2.0.md`, `agent-b-dev-v2.0.md`, `agent-c-dev-v2.0.md` — v2 Agent development docs
- `docs/development/l1-roadmap-v1.0.md` — L1 production-grade roadmap
- `docs/development/l1-agent-a-dev-v1.0.md`, `l1-agent-b-dev-v1.0.md` — P0 dual-agent task briefs
- `docs/development/l1-p1-hardening-v1.0.md` — P1 hardening design (observability & security)
- `docs/tests/e2e-p0-full-flow-v1.0.md` — P0 real-MySQL end-to-end test report
- `docs/tests/e2e-p1-full-regression-v1.0.md` — P1 real-MySQL full regression report
- `docs/tests/unit-p1-*.md` — Unit test docs for the seven P1 increments
- `docs/tests/v2-self-check-v2.1.md` — v2 self-check, 500-concurrency benchmark baseline and known gaps

## License

OpenESB is licensed under the [Apache License 2.0](LICENSE); see the root `LICENSE` file.

中文版：[README.md](README.md)
