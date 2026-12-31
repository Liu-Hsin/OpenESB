# OpenESB — Configuration-Driven Synchronous Service Bus

[中文](README.md) | [English](README_EN.md)

OpenESB is a lightweight enterprise service bus built with **Go + Vue 3**. System A calls a unified entry `/Esb/Service/{system_code}` with its system name, service ID and request ID. OpenESB verifies ownership, looks up the SQLite configuration catalog, synchronously invokes System B and returns B's response verbatim. With `ESB_MYSQL_DSN` configured, request/response headers, parameters and payloads are masked and asynchronously persisted to MySQL for audit. The bus **never retries automatically**; failures are recorded and retried manually by operators in the admin UI.

> **Project documentation**: for a complete picture of the project layout, internals, code implementation, deployment, service management and operations, read the [Project Overview & Technical Whitepaper](docs/overview/project-overview-v1.0.md); the current requirements baseline is [Requirements v3.1](docs/requirements/requirements-v3.1.md).

> **Status**: latest release `v0.5.0` (SemVer 0.x: core contracts are still evolving — read "Upgrade & Migration Notes" and [CHANGELOG.md](CHANGELOG.md) before upgrading); `master` has integrated all L1 milestones, the full v1.0 code-audit remediation (H/M/L/S), two residual hardening batches (PR #32/#33: allowlist intersection, audit truncation, config-independent masked-retry refusal, login length caps, transactional last-admin guard, query signature consistency, always-on SSRF baseline policy, admin-only routing target changes), the ops-hardening batch (PR #34: retention for call logs / request claims / admin audit, automatic InnoDB+utf8mb4 migration of `esb_call_log`) and the acceptance-close-out batch (PR #38: bare `RunOnce` retention passes now also prune expired claims; PR #39: audit MySQL pool startup warm-up + 60s idle-connection freshness retirement + single self-heal retry on stale pooled connections for admin reads, eliminating the "first query after idle returns 500" issue), verified by real-MySQL retention drills, admin-audit and four-page admin UI browser E2E patrols, and real-MySQL three-process smoke regressions. Release artifacts are produced automatically by tag-triggered CI (linux amd64/arm64, darwin arm64, windows amd64).
> The v1 asynchronous WAL message queue baseline remains in `cmd/forwardmq`, `internal/gateway`, `internal/queue`, `internal/dispatcher`, `internal/forwarder` and `internal/retry`; it is not part of the synchronous main path.

## Contents

- [Core Capabilities](#core-capabilities)
- [Architecture & Fault Isolation](#architecture--fault-isolation)
- [Build & Run](#build--run)
- [One-Click Deployment Script (Windows / PowerShell)](#one-click-deployment-script-windows--powershell)
- [Container & Linux Deployment](#container--linux-deployment)
- [Environment Variables](#environment-variables)
- [Quick Start](#quick-start)
- [Admin UI & Permissions](#admin-ui--permissions)
- [Downstream Auth, Credentials & Key Rotation](#downstream-auth-credentials--key-rotation)
- [Validation, Error Codes & Resilience](#validation-error-codes--resilience)
- [Observability & Startup Security Policy](#observability--startup-security-policy)
- [Main Endpoints](#main-endpoints)
- [Upgrade & Migration Notes](#upgrade--migration-notes)
- [Tests & Documentation](#tests--documentation)
- [License](#license)

## Core Capabilities

| Capability | Description |
|---|---|
| **Unified entry & ownership check** | `ANY /Esb/Service/{system_code}` with required `X-ESB-System-Name`, `X-ESB-Service-Id`, `X-ESB-Request-Id`; strict system/service pairing validation |
| **Synchronous forwarding** | 5 HTTP methods, B's status/headers/body returned verbatim; optional JSON payload transformation |
| **Full async audit** | Requires `ESB_MYSQL_DSN`: headers, query parameters and payloads are stored as JSON, with sensitive fields and parameter values masked as `***` and batched to MySQL via a bounded queue; a failed batch falls back to per-row inserts to isolate poisoned rows; configured MySQL outages never block forwarding. Missing DSN refuses startup unless `ESB_ALLOW_NO_AUDIT=true` explicitly opts into degradation |
| **Inbound resilience (P0)** | Global + per-tenant token buckets (`429 / ESB_42901` + `Retry-After`); circuit breaker isolated per `system_code + "/" + service_id` (`503 / ESB_50301`) with fixed time buckets and half-open closing only after all probes succeed; all rejections audited and counted; disabled by default; manual retries share rate limits, breaker and a 5-attempt cap |
| **Cross-instance atomic dedup (P0/batch 3)** | Atomic claim on `(system_code, request_id)` in MySQL `esb_request_claim` before forwarding (`409 / ESB_40901`), released on failure; `system_code` is 128 chars wide to match the code limit (older tables are widened automatically) and a background reaper clears `CLAIMED` rows older than 15 minutes; DB unreachable fails open and is counted in `esb_dedup_fallback_total` and the readiness `dedup_fallbacks` field |
| **Observability (P1)** | Split `/healthz/live` and `/healthz/ready`, official OpenTelemetry + OTLP HTTP trace, Prometheus `/metrics` (loopback or `ESB_METRICS_TOKEN` only), `trace_id` correlating logs and spans; OTLP export failures, dropped spans, disabled audit and dedup fallbacks are observable |
| **Security governance (P1/batch 2/audit v1)** | Optional data-plane HMAC-SHA256 inbound auth (`401 / ESB_40101`; signature binds method, path, canonical query and body; a configured secret enforces verification by default), optional TLS 1.2+ on all three processes, admin bound to loopback by default, three-role RBAC with `viewer` allow-list trimming, login rate limiting (per `(IP, username)` plus global per-username/per-IP caps), sensitive header/JSON field/query parameter masking, caller credential headers withheld by default, SHA-256 hashed session tokens, AES-GCM credential keyring (v2 bound to `kid` via AAD), runtime password strength validation, last-admin and self-account protection, admin mutations recorded in `sys_admin_audit`, security response headers on admin and web, strict SSRF (shared `pkg/netguard` policy) |
| **Operations friendly** | Vue 3 admin UI, same-origin `/api/` reverse proxy (no CORS), controlled manual retry (records with masked fields are refused), audit pool startup warm-up with idle-connection freshness retirement and single self-heal retry on admin reads, three-tier audit retention governance, Windows one-click deployment script |

## Architecture & Fault Isolation

| Process | Entry | Default port | Dependencies | Role |
|---|---|---|---|---|
| `esb-proxy` | `cmd/esb-proxy` | `:8080` | SQLite config (required); MySQL audit (required by default, async) | `/Esb/Service/{code}` sync forwarding, validation chain, inbound HMAC auth (binds method/path/query), rate limiting & breaker, atomic request claiming with stale-claim reaping, OTel trace, internal retry execution |
| `esb-admin` | `cmd/esb-admin` | `127.0.0.1:8081` | SQLite + MySQL (lazy) | System/service/log/account management API, RBAC, security policy & response headers, login rate limiting & expired-session purge, admin operation audit (`sys_admin_audit`), manual retry via internal HTTP to proxy |
| `esb-web` | `cmd/esb-web` | `:8082` | `web/dist` static assets | Vue 3 admin UI hosting and SPA fallback; same-origin `/api/` reverse proxy to admin |

| Shared layer | Directory | Description |
|---|---|---|
| Shared contracts | `pkg/esb`, `pkg/secretbox`, `pkg/password`, `pkg/netguard` | Models and repository interfaces, AES-GCM keyring, PBKDF2 password hashing, SSRF host/IP policy shared by admin and data plane |
| Sync proxy engine | `internal/syncproxy` | Validation, forwarding, transformation, audit, retry, rate limiting, breaker, health, OTel trace |
| Config / audit stores | `internal/configstore`, `internal/auditstore` | SQLite catalog and account sessions; `AsyncStore` bounded queue + MySQL batch writer + shared dedup lookup |
| Admin surface | `internal/admin` | Management API, RBAC, login rate limiter, startup security policy |

**Fault isolation**: `ESB_MYSQL_DSN` is required for `esb-proxy` (startup fails without it). **Once configured**, when MySQL is unreachable `esb-proxy` still starts and forwards; audits queue asynchronously and `/healthz/ready` remains `ready` with `degraded=true`. When `esb-admin` is unavailable, forwarding is unaffected and the UI still loads while `/api/` returns 502. An `esb-web` failure does not affect backends. All three processes share one SQLite config database (WAL mode), so configuration changes take effect live.

**Same-origin access**: Browsers only talk to `esb-web` (`:8082`) using relative `/api/...` paths, reverse-proxied to `esb-admin` (default `http://127.0.0.1:8081`, overridable via `ESB_ADMIN_UPSTREAM`, or `off` to disable). Default deployment requires **no CORS and no `VITE_API_BASE`**.

## Build & Run

Go 1.26.12+ and Node.js 18+. SQLite uses the pure-Go driver `modernc.org/sqlite` — no CGO required.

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
# 1) Forwarding engine: ESB_MYSQL_DSN is required; forwards once configured even if MySQL is down
$env:ESB_SQLITE_PATH = "./data/esb_config.db"
$env:ESB_MYSQL_DSN = "user:password@tcp(127.0.0.1:3306)/esb_audit?parseTime=true&charset=utf8mb4"
$env:ESB_INTERNAL_TOKEN = "<32+ byte strong random string>"
$env:ESB_STRICT_SSRF = "true"
.\bin\esb-proxy.exe

# 2) Admin backend (defaults to loopback 127.0.0.1:8081)
$env:ESB_ADMIN_ADDR = "127.0.0.1:8081"
$env:ESB_SQLITE_PATH = "./data/esb_config.db"
$env:ESB_MYSQL_DSN = "user:password@tcp(127.0.0.1:3306)/esb_audit?parseTime=true&charset=utf8mb4"
$env:ESB_PROXY_URL = "http://127.0.0.1:8080"
$env:ESB_INTERNAL_TOKEN = "<same as proxy>"
$env:ESB_ADMIN_TOKEN = "<strong token for automation>"   # optional, super-admin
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

Binaries go to `bin/`, logs to `logs/`, PIDs with process start-time signatures to `run/*.pid`; `-Stop` only terminates signature-matched instances and never kills by process name. Health endpoints are polled for up to 30 seconds; any failure rolls back only processes started in the current run and prints stderr tails. The script defaults `ESB_ADMIN_ADDR` to `127.0.0.1:8081` and `ESB_TRUSTED_PROXIES` to `127.0.0.1,::1`; when `ESB_MYSQL_DSN` is empty and `ESB_ALLOW_NO_AUDIT` is not `true`, it fails immediately instead of starting; if configured MySQL is unreachable, `esb-admin /healthz` returns 503 (`mysql: false`) and the script recognizes this as a degraded-but-alive state with a warning.

## Container & Linux Deployment

L2-P0 adds container and Linux delivery templates (all passwords and keys are placeholders and must be replaced before deployment):

- **Docker Compose**: `Dockerfile` (multi-stage build, non-root runtime) + `docker-compose.yml` (MySQL 8.0 and all three processes, health checks, named volumes). Copy `.env.example` to `.env`, fill in the required variables, then run `docker compose up -d --build`; `esb-admin` is not published to the host and is only reached via the `esb-web` same-origin reverse proxy.
- **Linux / systemd**: `deployments/systemd/openesb-{proxy,admin,web}.service`, `deployments/linux/deploy.sh` (`start|stop|restart|status|check`, systemd-unit-only management, never kills by process name) and `deployments/linux/env.example` (three `EnvironmentFile` templates, permission must be `600`); see `deployments/linux/README.md`.
- **Turnkey observability**: `deployments/prometheus/alerts.yml` (15 alert rules), `deployments/grafana/dashboard.json` (10 panels) and the [SLO document](docs/operations/slo-v1.0.md).
- **Critical consistency**: `esb-admin` seals downstream credentials and `esb-proxy` opens them, so both must share the same `ESB_CREDENTIAL_KEY` / `ESB_CREDENTIAL_KEYS`; the database in `ESB_MYSQL_DSN` must match the granted MySQL database and include `parseTime=true`.

## Environment Variables

### esb-proxy

| Variable | Default | Description |
|---|---|---|
| `ESB_PROXY_ADDR` | `:8080` | Forwarding listen address |
| `ESB_SQLITE_PATH` | `./data/esb_config.db` | Config database path |
| `ESB_MYSQL_DSN` | empty (**required by default**) | Async audit target; empty DSN refuses startup with `MySQL audit DSN is required...`. Configured but unreachable DB warns without blocking forwarding |
| `ESB_ALLOW_NO_AUDIT` | `false` | Only when set to `true` with an empty `ESB_MYSQL_DSN` allows noop-audit startup (WARN; full auditing and `request_id` idempotency OFF; `/healthz/ready` reports `degraded: true`, `audit_disabled: true`; `/metrics` exposes `esb_audit_disabled 1`) |
| `ESB_INTERNAL_TOKEN` | empty | Shared secret for internal retry endpoint `X-Internal-Token`; **when empty `/internal/retry` is not registered (404) and manual retry is unavailable** (directly constructed handlers fail closed with `503 / ESB_50302`) |
| `ESB_METRICS_TOKEN` | empty | `/metrics` access token; when empty only loopback callers are allowed; when set, non-loopback callers must present it via `X-Metrics-Token` or `Authorization: Bearer <token>` (constant-time comparison), otherwise 403 `FORBIDDEN` |
| `ESB_STRICT_SSRF` | `true` | Strict SSRF; private ranges denied by default, per-service opt-in allows RFC1918 / IPv6 ULA; localhost, link-local and metadata addresses are always denied |
| `ESB_DATA_AUTH_SECRET` | empty | Data-plane inbound HMAC-SHA256 secret (derived per system); callers send `X-ESB-Timestamp` (±300s window) and `X-ESB-Signature: sha256=<hex>`; the canonical string joins `method`, `request_id`, `system_code`, `service_id`, `timestamp`, request path and the key-sorted encoded query with newlines, followed by the request body |
| `ESB_DATA_AUTH_REQUIRED` | empty (derived from secret) | When unset or empty, enforcement is derived from whether `ESB_DATA_AUTH_SECRET` is configured (a configured secret enforces verification by default so it is never silently ignored); explicit `true`/`false` always wins. Required with no secret rejects requests; failures return `401 / ESB_40101` and are audited |
| `ESB_AUDIT_MASK_FIELDS` | `password,token,secret,api_key,card_no,id_card,mobile,phone` | Field names masked in audit JSON bodies and URL query parameters (comma-separated, case-insensitive substring match, values replaced with `***`); applies to the main path, retry requests and retry audit records; sensitive header masking is always on |
| `ESB_AUDIT_RETENTION_DAYS` / `ESB_AUDIT_RETENTION_INTERVAL` | `0` / `24h` | `esb-admin` `esb_call_log` retention job: runs only when days `> 0`; interval default 24h (min 5m). See [audit retention runbook](docs/operations/audit-retention-v1.0.md) |
| `ESB_AUDIT_ARCHIVE_DIR` | empty | Expired audit JSONL archive directory; rows are exported and count-verified before any deletion; empty dir blocks deletion by default |
| `ESB_AUDIT_RETENTION_DELETE` / `ESB_AUDIT_RETENTION_ALLOW_NO_ARCHIVE` | `false` / `false` | Deletion opt-ins: rows are deleted in batches only with `DELETE=true` after verified archive (or explicit `ALLOW_NO_ARCHIVE=true`); archive-only by default |
| `ESB_PROXY_TLS_CERT` / `ESB_PROXY_TLS_KEY` | empty | Enable TLS (minimum TLS 1.2) when both are set; plain HTTP otherwise |
| `ESB_REQUEST_TIMEOUT_MS` | `10000` | Default synchronous forwarding timeout (max 300000) |
| `ESB_MAX_BODY_BYTES` | `1048576` | Request/response body limit |
| `ESB_AUDIT_QUEUE_SIZE` / `ESB_AUDIT_BATCH_SIZE` / `ESB_AUDIT_FLUSH_MS` | `8192` / `64` / `200` | Async audit queue capacity, batch size, flush interval |
| `ESB_GLOBAL_QPS` | `0` | Global requests per second; 0 disables |
| `ESB_TENANT_QPS` | `0` | Per-`(system_code, service_id)` requests per second; 0 disables |
| `ESB_RATE_LIMIT_TENANTS` | `4096` | LRU capacity of tenant rate-limit buckets |
| `ESB_CIRCUIT_ERROR_RATE` | `0` | Per-service breaker error-rate threshold (e.g. `0.5`); >0 enables the breaker |
| `ESB_CIRCUIT_WINDOW_SEC` / `ESB_CIRCUIT_MIN_SAMPLES` | `10` / `10` | Breaker window (seconds) and minimum samples |
| `ESB_CIRCUIT_COOLDOWN_SEC` / `ESB_CIRCUIT_PROBES` | `30` / `3` | Breaker cooldown (seconds) and half-open probes |
| `ESB_READY_MAX_AUDIT_FAILURES` | `0` | Audit failure threshold in a **60s sliding window** (not cumulative); recovers automatically once the window slides; 0 disables this predicate |
| `ESB_OTEL_ENABLED` | `false` | Enable OpenTelemetry tracing and OTLP HTTP export |
| `ESB_OTEL_ENDPOINT` | `http://127.0.0.1:4318` | OTLP HTTP Collector endpoint |
| `ESB_OTEL_SERVICE_NAME` | `esb-proxy` | OTel service name |
| `ESB_OTEL_SAMPLE_RATE` | `1.0` | Sampling rate `0.0–1.0` (enforced locally, never amplified by upstream `sampled` flag) |

### esb-admin

| Variable | Default | Description |
|---|---|---|
| `ESB_ADMIN_ADDR` | `127.0.0.1:8081` | Admin API listen address (loopback only by default) |
| `ESB_SQLITE_PATH` | `./data/esb_config.db` | Config database shared with proxy |
| `ESB_MYSQL_DSN` | empty | MySQL audit read DB (lazy connection, outages do not block startup) |
| `ESB_PROXY_URL` | `http://127.0.0.1:8080` | Proxy URL used for manual retries |
| `ESB_INTERNAL_TOKEN` | empty | Must match proxy; internal retry is disabled and manual retry unavailable when the proxy has no token |
| `ESB_ADMIN_TOKEN` | empty | When set, admin API also accepts `X-Admin-Token` or Bearer token; **equivalent to super-admin, bypasses RBAC and login rate limiting entirely** — trusted automation only, never distribute to read-only users |
| `ESB_ADMIN_TLS_CERT` / `ESB_ADMIN_TLS_KEY` | empty | Enable TLS (minimum TLS 1.2) when both are set |
| `ESB_ADMIN_USERNAME` / `ESB_ADMIN_PASSWORD` | empty | Creates initial admin when no accounts exist; password must be 12–1024 characters and not in the common weak-password list — the same rule is enforced at runtime by the account create/update API |
| `ESB_ADMIN_DISPLAY_NAME` | `Administrator` | Display name of initial admin |
| `ESB_CREDENTIAL_KEY` | empty | Master key for downstream credentials (Base64 32 bytes); services with credentials cannot be saved without it |
| `ESB_CREDENTIAL_KEYS` | empty | Keyring `kid:base64key,...` (first key encrypts, rest decrypt only); compatible with v1 and legacy v2 ciphertexts, zero-downtime rotation |
| `ESB_LOGIN_MAX_FAILURES` / `ESB_LOGIN_WINDOW_SEC` | `5` / `60` | Login failure threshold and window (seconds) per `(client IP, username)`; within the same window a global per-username cap of 20 and a per-IP cap of 50 also apply |
| `ESB_TRUSTED_PROXIES` | empty (loopback only) | Comma-separated CIDR list of trusted reverse proxies for the real client IP; when empty only loopback proxies `127.0.0.1/32` and `::1/128` are trusted (a same-host `esb-web` reverse proxy works out of the box, other sources' `X-Forwarded-For` is ignored); `none` disables `X-Forwarded-For` entirely; invalid values fall back to loopback |
| `ESB_SECURITY_POLICY` | `warn` | Startup weak-secret check level: `warn`, `fail`, or `off`; checks weak admin passwords, weak shared tokens, example/low-entropy credential keys, missing admin credentials (`no_admin_credentials`) and relaxed SSRF |
| `ESB_STRICT_SSRF` | `true` | SSRF policy for service configuration validation |
| `ESB_OTEL_ENABLED` / `ESB_OTEL_ENDPOINT` / `ESB_OTEL_SERVICE_NAME` | `false` / `http://127.0.0.1:4318` / `esb-admin` | OTel configuration for admin |

### esb-web

| Variable | Default | Description |
|---|---|---|
| `ESB_WEB_ADDR` | `:8082` | Static site listen address |
| `ESB_WEB_DIR` | `./web/dist` | Vue build output directory |
| `ESB_ADMIN_UPSTREAM` | `http://127.0.0.1:8081` | `/api/` reverse proxy target (http/https root URL only, no path/credentials/query); `off` disables proxy |
| `ESB_WEB_TLS_CERT` / `ESB_WEB_TLS_KEY` | empty | Enable TLS (minimum TLS 1.2) when both are set |
| `ESB_OTEL_ENABLED` / `ESB_OTEL_ENDPOINT` / `ESB_OTEL_SERVICE_NAME` | `false` / `http://127.0.0.1:4318` / `esb-web` | OTel configuration for web |

## Quick Start

1. Before first startup set `ESB_MYSQL_DSN` (required by `esb-proxy`), `ESB_ADMIN_USERNAME`, `ESB_ADMIN_PASSWORD` and strong `ESB_INTERNAL_TOKEN` / `ESB_ADMIN_TOKEN`; set `ESB_CREDENTIAL_KEY` (Base64 32 bytes, can be generated with `secretbox.GenerateMasterKey`) if downstream auth is needed. The admin surface no longer allows an open mode with neither token nor accounts — at least one must be configured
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

6. **Call logs**: filter by system, service, status or `request_id`; inspect request/response headers (JSON), parameters and payloads. Failed records can be retried manually — `esb-admin` replays the original request via internal HTTP to `esb-proxy`, issuing a new `request_id` linked by `retry_of_request_id`. Retries obey global rate limits, the circuit breaker and a 5-attempt cap; a record containing masked `***` (headers, query parameters or JSON fields) is refused with 409 `RETRY_NOT_ALLOWED` instead of forwarding placeholders upstream.

## Admin UI & Permissions

Admin accounts use a predefined role model; permissions are maintained server-side and enforced on every request:

| Role | Permissions |
|---|---|
| admin | All permissions including account management |
| operator | System/service configuration, log viewing and retry |
| viewer | Read-only access to systems, services and log metadata; log lists/details return only allow-listed fields (`id`/`request_id`/`system_code`/`service_id`/`http_method`/`resp_status`/`esb_status`/`duration_ms`/`attempt_no`/`created_at`/`retry_of_request_id`), omitting payloads, headers/parameters, `target_url`/`src_path`/`error_msg` |

- Changing an account password or role, or disabling an account, immediately revokes its active sessions; cosmetic edits such as `display_name` no longer sign the account out
- In `PUT /api/accounts/{id}`, `enabled` may be omitted: omitted inherits the stored value (defaults to `true` on create) and only an explicit `false` disables the account; an empty `password` keeps the existing one; username, display name and role must still be submitted in full
- The account password policy is enforced at runtime: 12–1024 characters and not in the common weak-password list, shared with the startup check
- The last enabled administrator cannot be deleted, disabled or demoted (409 `LAST_ADMIN`); the account used by the current session cannot be deleted, disabled or demoted (409 `SELF_ACCOUNT`)
- Session tokens are 32 random bytes hashed with SHA-256 before persistence, so a database leak does not expose usable tokens; expired sessions are purged once at startup and then hourly by `esb-admin`
- Login is rate-limited per `(client IP, username)` (default 60s / 5 failures), cleared on success; exceeding returns `429 / TOO_MANY_ATTEMPTS` with `Retry-After`; within the same window a global per-username cap (20) and a per-IP cap (50) defend against distributed spraying and account-lockout DoS; unknown usernames still run an equivalent password verification to eliminate timing side channels
- With `ESB_TRUSTED_PROXIES` empty only loopback proxies (`127.0.0.1/32`, `::1/128`) are trusted, so a same-host `esb-web` reverse proxy still keys the limiter by the real client IP; set `none` to ignore `X-Forwarded-For` entirely
- Account, system and service create/update/delete operations plus manual retries are recorded in the SQLite `sys_admin_audit` table (actor, role, action, target type/ID, summary)
- Admin APIs no longer leak internal error details: retry failures return 502 `RETRY_FAILED` (message fixed to `retry failed` plus `request_id`); details stay in server logs
- The unused `dashboard:read` permission has been removed; the overview dashboard is now gated by `logs:read` (held by all three built-in roles)
- `ESB_ADMIN_TOKEN` shared token remains available for automation, **equivalent to super-admin and exempt from RBAC and login rate limits**

## Downstream Auth, Credentials & Key Rotation

A service can declare credentials used by the bus to authenticate against System B: Bearer, Basic, API Key, or custom header. Credentials are encrypted with AES-GCM in the config database; the management API only returns a masked placeholder, and leaving the field blank during edits keeps the existing value.

**Zero-downtime key rotation** (`ESB_CREDENTIAL_KEYS`):

1. Generate a new key and put it first in `ESB_CREDENTIAL_KEYS`, keeping the old key in the list (v1 ciphertexts continue to decrypt via `ESB_CREDENTIAL_KEY`); restart all three processes
2. Back up `esb_config.db`, then re-seal existing `v1` or old-`kid` ciphertexts as `v2:<new-kid>:<base64>`
3. Once no old ciphertexts remain, remove the old key from `ESB_CREDENTIAL_KEYS` and restart

When credential decryption is unavailable, the error message mentions both `ESB_CREDENTIAL_KEY` and `ESB_CREDENTIAL_KEYS`; proxy caches the key on first read via `sync.Once`, so key rotation requires a proxy restart. Legacy unencrypted plaintext credentials are no longer accepted and fail decryption. v2 ciphertexts bind their key `kid` as AES-GCM associated data (AAD), so re-labelling a `kid` fails decryption; legacy v2 ciphertexts written without AAD still decrypt (looked up by their original `kid`) and become bound once re-sealed.

Services may also declare an outbound header pass-through whitelist (`pass_through_headers`). The whitelist can only narrow deployment-level allowances; `X-ESB-*`, hop-by-hop headers and W3C `baggage` are always denied.

**Default pass-through and credential headers (S1)**: when both the deployment-level allow list (`HandlerConfig.PassThroughHeaders`) and the service-level allow list are empty, ordinary headers pass through by default, but credential headers — `Authorization`, `Cookie`, `X-Api-Key`, `X-Auth-Token`, `X-CSRF-Token`, `Proxy-Authorization` — are **no longer forwarded by default**. To relay caller credentials downstream, list them explicitly in the service's pass-through header whitelist. Credentials configured on the service itself still always override same-named caller headers, so callers cannot forge downstream identity.

## Validation, Error Codes & Resilience

- Required headers: `X-ESB-System-Name`, `X-ESB-Service-Id`, `X-ESB-Request-Id` (128 characters max each)
- Only full header spellings are accepted; legacy or abbreviated forms (`Service-Id`, `X-Service-Id`, `X-Request-Id`, `Request-Id`) are rejected with guidance
- Ownership rule: `X-ESB-System-Name` must resolve to the same system owning the service ID on the entry path (system identifiers are 1–128 characters, letters/digits/`-`/`_`/`.` only, and `.`/`..` are rejected when created through the admin API); the path system code is capped at 128 characters and rejects `.`/`..`
- Error response: `{"code":"ESB_40301","message":"...","request_id":"..."}`

| Scenario | HTTP | Error code |
|---|---|---|
| Missing required header or abbreviated header | 400 | `ESB_40001` |
| Data-plane inbound signature verification failed | 401 | `ESB_40101` |
| System name and service ID do not match | 403 | `ESB_40301` |
| Service not configured or disabled | 404 | `ESB_40401` |
| Duplicate request ID | 409 | `ESB_40901` |
| Rate limit exceeded | 429 | `ESB_42901` (with `Retry-After`) |
| Downstream circuit open | 503 | `ESB_50301` |
| Internal retry endpoint disabled (directly constructed handler) | 503 | `ESB_50302` |
| Target unreachable / timeout | 502 | `ESB_50201` |
| Target returns non-2xx | B's status and body passed through | — |

Additional admin-surface error codes:

| Scenario | HTTP | Error code |
|---|---|---|
| Retrying a successful call, or a record containing masked `***` (headers, query parameters or JSON fields) | 409 | `RETRY_NOT_ALLOWED` |
| Deleting/disabling/demoting the last enabled administrator | 409 | `LAST_ADMIN` |
| Deleting/disabling/demoting the account used by the current session | 409 | `SELF_ACCOUNT` |
| Retry failed (rate limited, circuit open, 5-attempt cap reached, upstream error, ...) | 502 | `RETRY_FAILED` (message fixed to `retry failed`; details only in server logs) |

**The system never retries automatically**; failures are recorded and retried manually in the UI. A retry requires `AttemptNo < 5` (at most 5 retries per record), refuses records containing `***` (409 `RETRY_NOT_ALLOWED`), masks request/response bodies and query parameters in the new audit record and shares the main path's global rate limit and circuit breaker. Payload transformation is configured per service via `transform_rule_json`; when unset, the payload passes through untouched. Transform output does not HTML-escape (`<`/`>`/`&` are preserved), and transform rules where one source path is a prefix of another are rejected when saving a service.

**Inbound resilience (P0)**: rate limiting and circuit breaking default to off (zero bypass at threshold 0); rejections are audited as `REJECTED` and counted in `esb_reject_total{code}`. Breakers are isolated per `system_code + "/" + service_id` (matching the rate-limit tenant key), so same-named services in different systems do not interfere; the statistics window is a fixed ring of time buckets (bounded memory) and half-open closes only after all `ESB_CIRCUIT_PROBES` probes succeed. The breaker only counts upstream 5xx, timeouts and network errors — business 4xx is excluded; manual retries share the global rate limit, breaker and attempt cap.

**Cross-instance atomic dedup (P0/batch 3)**: before forwarding, an atomic claim on `(system_code, request_id)` is inserted into MySQL `esb_request_claim`; a unique-key conflict returns `409 / ESB_40901`. Success marks the claim `OK`, failure releases it so manual retry can proceed, and identical request IDs under different systems are independent. `system_code` is `VARCHAR(128)`, matching the system code limit and `esb_call_log.system_name`; older tables are inspected via `information_schema` on first flush initialization and widened with `ALTER`. A background reaper removes `CLAIMED` rows older than 15 minutes every minute so a crash cannot lock a request ID forever. Repositories without claim support fall back to a 200ms MySQL lookup (`esb_status='OK'` only) — the local in-memory dedup map has been removed; unreachable DB fails open and increments `dedupFallbacks`, exposed as `esb_dedup_fallback_total` and the readiness `dedup_fallbacks` field.

## Observability & Startup Security Policy

**Health checks** (all three processes):
- `/healthz/live`: process liveness, no IO, always 200
- `/healthz/ready`: traffic readiness. proxy checks SQLite and audit failures within a 60s sliding window (configured MySQL outage still yields `ready` with `degraded=true`; explicit `ESB_ALLOW_NO_AUDIT=true` degradation returns `degraded: true`, `audit_disabled: true`) and reports `audit_failures_window`, `dedup_fallbacks`, `otel_export_failures` and `otel_dropped_spans`; `degraded` becomes true when `dropped + failed > 0`, `dedup_fallbacks > 0`, or any OTLP export failure or dropped span occurs; admin requires SQLite and marks MySQL degradation; web checks static assets
- `/healthz`: backward-compatible alias (still polled by `deploy.ps1`) preserving previous behavior (admin returns 503 without MySQL; proxy marks `degraded: true` in explicit no-audit mode)
- `/healthz*` stays unauthenticated for probes and the deployment script; `/metrics` is restricted as below

**Metrics & tracing**: `GET /metrics` (on `esb-proxy`) exposes Prometheus text metrics (`esb_forward_total`, `esb_forward_duration_seconds`, `esb_reject_total`, `esb_audit_error_total`, `esb_audit_disabled`, `esb_otel_export_failure_total`, `esb_otel_dropped_spans_total`, `esb_retry_total`, plus `esb_dedup_fallback_total` when a dedup fallback source is registered). `/metrics` is served only to loopback callers or callers presenting `ESB_METRICS_TOKEN` (`X-Metrics-Token` or `Authorization: Bearer <token>`, constant-time comparison); otherwise 403 `FORBIDDEN`. Failed OTLP batch exports increment `esb_otel_export_failure_total` and `esb_otel_dropped_spans_total` (the exporter intentionally does not retry or block forwarding), and both failures and dropped spans set the readiness `degraded` flag; audit failure windows and dedup fail-open are reflected there too. With OTel enabled, W3C `traceparent` is extracted/injected automatically (sampling is decided by local `ESB_OTEL_SAMPLE_RATE`, never amplified by upstream `sampled`; `baggage` is never propagated) and error/rejection logs carry `trace_id` correlated with OTLP spans; `X-ESB-Request-Id` remains the business correlation ID across requests, responses and audit logs. The data-plane service span name is the fixed `Esb/Service`; `esb.system_code` is attached only when the code matches a restricted charset and `request_id`/`service_id` are truncated to 128 characters, preventing attacker-controlled cardinality explosion.

**Security headers & timeouts**: every response from `esb-web` and `esb-admin` (static assets, health checks, proxied replies and errors) carries `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy: no-referrer` and a `Content-Security-Policy`; over TLS an HSTS header is added. `esb-admin` and `esb-web` HTTP servers use a 60s write timeout (above the 30s retry client timeout); `esb-proxy` uses forwarding timeout + 5s.

**Audit masking**: JSON body fields and URL query parameters share `ESB_AUDIT_MASK_FIELDS` (case-insensitive substring match, values written as `***`, identical on the main path and retry path); default sensitive headers now also include `X-ESB-Signature`, `X-Internal-Token` and `X-Admin-Token` on top of `Authorization`, `Cookie`, `X-Api-Key`, `Set-Cookie`, `Proxy-Authorization`, `X-CSRF-Token` and `X-Auth-Token`. Audit `src_path` is truncated to 512 characters (runes) and admin validation caps `target_url` at 2048 characters so oversized rows cannot poison MySQL batches.

**Startup security policy** (`ESB_SECURITY_POLICY`, default `warn`): checks weak admin passwords, weak shared tokens, example/low-entropy credential keys, missing admin credentials (`no_admin_credentials`) and `ESB_STRICT_SSRF=false`. `warn` logs each finding; `fail` refuses to start before binding any port; `off` disables checks.

## Upgrade & Migration Notes

- **Sessions invalidated once**: session tokens are now stored as SHA-256 hashes without plaintext dual-read compatibility; all existing admin sessions are invalidated on upgrade and users must log in again
- **New audit table**: atomic dedup creates `esb_request_claim` (primary key `(system_code, request_id)`); ensure the audit DB account has `CREATE TABLE` permission or pre-create the table before upgrading
- **Mandatory audit DSN**: `esb-proxy` requires `ESB_MYSQL_DSN` starting with `v0.3.0`; MySQL-free demos must explicitly set `ESB_ALLOW_NO_AUDIT=true` and accept that full auditing and `request_id` idempotency are disabled
- **Admin listen surface**: `ESB_ADMIN_ADDR` now defaults to `127.0.0.1:8081`; set it explicitly and enable TLS when exposing the admin API
- **Open mode removed**: `esb-admin` requires `ESB_ADMIN_TOKEN` or at least one enabled admin account; otherwise all requests return 401
- **Internal retry endpoint tightened**: with an empty `ESB_INTERNAL_TOKEN`, `esb-proxy` no longer registers `/internal/retry` (404) and manual retry is unavailable; replay destinations always come from the configured `service.TargetURL`, ignoring any `target_url` in the submitted record

Upgrade notes introduced by the audit v1.0 fixes:

- **Inbound HMAC canonical string changed (incompatible with old signatures)**: the canonical string now joins `method`, `request_id`, `system_code`, `service_id`, `timestamp`, request path and the key-sorted encoded query with newlines, followed by the request body; callers must re-sign accordingly and old signatures get 401. When `ESB_DATA_AUTH_REQUIRED` is unset, any configured `ESB_DATA_AUTH_SECRET` now enforces verification by default (set `ESB_DATA_AUTH_REQUIRED=false` explicitly to keep a configured-but-unenforced secret)
- **Retry semantics changed**: records containing masked `***` (headers, query parameters or JSON fields) are refused with 409 `RETRY_NOT_ALLOWED` (previously placeholders were forwarded and corrupted upstream data); retry audit records mask request/response bodies and query parameters; a record can be retried at most 5 times (`AttemptNo >= 5` refused); retries count against the global rate limit and circuit breaker
- **Credential headers no longer forwarded by default**: `Authorization`, `Cookie`, `X-Api-Key`, `X-Auth-Token`, `X-CSRF-Token`, `Proxy-Authorization` are withheld unless explicitly listed in the service's `pass_through_headers`; service-configured downstream credentials are unaffected
- **Audit query parameter masking**: newly written audit records mask query parameter values matched by `ESB_AUDIT_MASK_FIELDS` as `***`; default sensitive headers add `X-ESB-Signature`, `X-Internal-Token`, `X-Admin-Token`. Historical records are unchanged
- **Audit DB column migration**: `esb_request_claim.system_code` widens from `VARCHAR(64)` to `VARCHAR(128)` — detected on first flush initialization and applied with `ALTER` (the composite primary key is rebuilt), so the audit DB account needs `ALTER` or an operator must migrate manually; after that a background reaper deletes `CLAIMED` rows older than 15 minutes every minute
- **New config DB admin audit table**: SQLite automatically creates `sys_admin_audit`; account, system and service mutations plus manual retries write audit entries there
- **Safer SQLite system-table migration**: runs in a transaction with a `VACUUM INTO` backup at `<config-db-path>.pre-migration.bak`; failures roll back and refuse startup instead of leaving an empty table
- **Admin console permission and account changes**: the unused `dashboard:read` permission is removed and the overview page is gated by `logs:read`; `PUT /api/accounts/{id}` inherits `enabled` when omitted instead of silently disabling; only security-relevant changes (password, role, disable) revoke sessions; the last enabled admin and the caller's own account are protected with 409 `LAST_ADMIN` / `SELF_ACCOUNT`; runtime password rules require 12–1024 characters and reject common weak passwords, so legacy weak-password accounts must meet the new policy on password change
- **Login limiter defaults**: an empty `ESB_TRUSTED_PROXIES` now trusts loopback proxies (`127.0.0.1/32`, `::1/128`), `none` disables it; global per-username (20/window) and per-IP (50/window) caps are added; expired sessions are purged hourly
- **`/metrics` restricted**: `esb-proxy` `/metrics` is loopback-only unless `ESB_METRICS_TOKEN` is set and presented via `X-Metrics-Token` or `Authorization: Bearer`
- **Admin API error messages**: retry failures return 502 `RETRY_FAILED` with the fixed message `retry failed` instead of internal hostnames, SQL or driver errors; see server logs for details
- **Response headers and write timeouts**: `esb-web`/`esb-admin` emit CSP, `X-Content-Type-Options`, `X-Frame-Options`, `Referrer-Policy` (plus HSTS under TLS) and use a 60s write timeout; the `viewer` log detail is now an allow-list
- **`deploy.ps1` defaults**: the script defaults `ESB_ADMIN_ADDR=127.0.0.1:8081` and `ESB_TRUSTED_PROXIES=127.0.0.1,::1`; an empty `ESB_MYSQL_DSN` without `ESB_ALLOW_NO_AUDIT=true` fails immediately

Behavior changes from the v0.5.0 acceptance close-out batches (PR #38 / #39, all backward compatible):

- **Bare retention passes also prune claims**: invoking `RunOnce` directly (manual trigger or custom scheduling) now executes the expired-claim cleanup as well, matching the periodic job; either gate can be disabled independently without short-circuiting the other
- **Audit pool freshness**: connection lifetime reduced from 30m to 5m and idle connections are retired after 60s; `esb-admin` and `esb-proxy` warm 2 pool connections in the background at startup (non-blocking, WARN only on failure)
- **Admin read self-heal**: log list/detail queries retry exactly once on stale pooled connections (`invalid connection`); other errors keep the fixed `AUDIT_QUERY_FAILED` diagnostic path
- **Diagnostic message hardening**: audit query failures return 500 `AUDIT_QUERY_FAILED` with a fixed safe message; the real error is only written to server logs, redacted for DSN credentials and SQL fragments

## Main Endpoints

| Process | Path | Description |
|---|---|---|
| proxy | `ANY /Esb/Service/{system_code}` | Unified synchronous forwarding entry |
| proxy | `POST /internal/retry` | Internal retry endpoint for admin (`X-Internal-Token`; registered only when `ESB_INTERNAL_TOKEN` is set) |
| proxy | `GET /healthz/live`, `/healthz/ready`, `/healthz` | Liveness/readiness/compat health (unauthenticated, for probes and the deployment script) |
| proxy | `GET /metrics` | Prometheus metrics; only loopback callers or callers presenting `ESB_METRICS_TOKEN` (`X-Metrics-Token` / `Authorization: Bearer`) are allowed, otherwise 403 |
| admin | `POST /api/auth/login`, `POST /api/auth/logout` | Issue session, revoke session |
| admin | `GET /api/auth/session`, `GET /api/auth/roles` | Current account & permissions, built-in roles |
| admin | `GET/POST /api/accounts`, `PUT/DELETE /api/accounts/{id}` | Account management (requires `accounts:*`) |
| admin | `GET/POST /api/systems`, `PUT/DELETE /api/systems/{id}` | System catalog |
| admin | `GET/POST /api/services`, `PUT/DELETE /api/services/{id}` | Service configuration |
| admin | `GET /api/logs`, `GET /api/logs/{id}` | Call log pagination and detail |
| admin | `POST /api/logs/{id}/retry` | Manual retry |
| admin | `GET /healthz/live`, `/healthz/ready`, `/healthz` | Liveness/readiness/compat health (unauthenticated) |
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

Documentation is organized under `requirements/`, `development/`, `operations/`, `tests/` and `overview/`. New requirements and tests always create new versioned files without overwriting older versions; see [docs/README.md](docs/README.md).

- `docs/overview/project-overview-v1.0.md` — **Project overview & technical whitepaper (v1.0)**: layout, working principles, code implementation, deployment, service management, operations
- `docs/development/l2-roadmap-v1.0.md` — L2 production delivery & governance roadmap (P0/P1/P2)
- `docs/operations/slo-v1.0.md` — Service level objectives (SLIs, error budget, alert mapping, degraded-mode semantics)
- `docs/operations/audit-retention-v1.0.md` — `esb_call_log` audit retention and JSONL archive runbook
- `docs/operations/audit-pool-warmup-v1.0.md` — audit pool warm-up and stale-connection self-heal design (root cause, three-layer defense, test plan)
- `docs/development/l2-p1-governance-perf-dev-v1.0.md`, `l2-p2-engineering-dev-v1.0.md` — L2-P1 (governance & performance) and L2-P2 (engineering) task briefs
- `docs/development/module-name-assessment-v1.0.md` — `go.mod` module rename impact assessment and migration advice
- `docs/tests/e2e-l2-p1-p2-integration-v1.0.md`, `security-scan-l2-p1-p2-v1.0.md` — L2-P1/P2 integration regression and vulnerability/defect scan reports
- `docs/tests/perf-l2-p1-baseline-v1.0.md` — 500-concurrency performance re-baseline, CPU profile and optimization results
- `docs/tests/e2e-l2-p0-integration-v1.0.md` — L2-P0 integration and full regression report (including target-host acceptance checklist)
- `docs/tests/security-scan-l2-p0-v1.0.md` — L2-P0 vulnerability and defect scan report (govulncheck findings and integration fixes)
- `docs/tests/unit-l2-p0-*.md` — L2-P0 unit test and static verification docs
- `docs/requirements/requirements-v3.1.md` — **Current full requirements (v3.1)**: on top of the v3.0 baseline, incorporates the L2-P0/P1/P2 acceptance close-out (audit data governance, pool warm-up/self-heal, diagnosability), updated gap list and version history (supersedes v3.0)
- `docs/requirements/requirements-v3.0.md` — historical requirements doc (v3.0, archived)
- `docs/requirements/requirements-v2.0.md` — historical requirements doc (v2.0, archived)
- `docs/requirements/requirements-v2.0.md` — Previous requirements (v2.0, archived)
- `docs/development/agent-a-dev-v2.0.md`, `agent-b-dev-v2.0.md`, `agent-c-dev-v2.0.md` — v2 Agent development docs
- `docs/development/l1-roadmap-v1.0.md` — L1 production-grade roadmap
- `docs/development/l1-agent-a-dev-v1.0.md`, `l1-agent-b-dev-v1.0.md` — P0 dual-agent task briefs
- `docs/development/l1-p1-hardening-v1.0.md` — P1 hardening design (observability & security)
- `docs/tests/e2e-p0-full-flow-v1.0.md` — P0 real-MySQL end-to-end test report
- `docs/tests/e2e-p1-full-regression-v1.0.md` — P1 real-MySQL full regression report
- `docs/tests/unit-p1-*.md` — Unit test docs for the seven P1 increments
- `docs/tests/review-issues-v2.0.md` — External review issue list v2.0
- `docs/tests/code-audit-v1.0.md` — Full-project code audit report v1.0 (baseline `8a6babf`, 38 findings)
- `docs/tests/audit-fixes-v1.0.md` — Audit v1.0 fix mapping report (H1–H4 / M1–M17 / L1–L17 and supplements S1–S3)
- `docs/tests/unit-fix-*.md` — Unit test docs for review fixes (batches 1–3)
- `docs/tests/fix-d04-n09-readme-notes-v1.0.md` — README alignment & upgrade note checklist
- `docs/tests/v2-self-check-v2.1.md` — v2 self-check, 500-concurrency benchmark baseline and known gaps

## License

OpenESB is licensed under the [Apache License 2.0](LICENSE); see the root `LICENSE` file.

中文版：[README.md](README.md)
