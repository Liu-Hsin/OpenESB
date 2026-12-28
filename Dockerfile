# syntax=docker/dockerfile:1
# OpenESB L2-P0 multi-stage build.
# Stage 1 builds four Go binaries (CGO_ENABLED=0, pure-Go SQLite driver).
# Stage 2 builds the Vue SPA with Node 22.
# Runtime stage contains only binaries, web/dist, CA certificates and curl
# (used by HEALTHCHECK); no source code, Go toolchain or Node toolchain.
# No secrets are baked into the image: supply all credentials at runtime.

FROM golang:1.22-bookworm AS go-builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY pkg/ ./pkg/
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/esb-proxy ./cmd/esb-proxy \
 && CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/esb-admin ./cmd/esb-admin \
 && CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/esb-web ./cmd/esb-web \
 && CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/forwardmq ./cmd/forwardmq

FROM node:22-bookworm-slim AS web-builder
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM debian:bookworm-slim AS runtime
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl \
 && rm -rf /var/lib/apt/lists/*
RUN groupadd --system --gid 10001 openesb \
 && useradd --system --uid 10001 --gid openesb --home-dir /opt/openesb --no-create-home --shell /usr/sbin/nologin openesb \
 && mkdir -p /opt/openesb/bin /opt/openesb/web/dist /opt/openesb/data /opt/openesb/logs \
 && chown -R openesb:openesb /opt/openesb
COPY --from=go-builder /out/ /opt/openesb/bin/
COPY --from=web-builder /src/web/dist/ /opt/openesb/web/dist/
USER openesb
WORKDIR /opt/openesb
ENV ESB_SQLITE_PATH=/opt/openesb/data/esb_config.db \
    ESB_WEB_DIR=/opt/openesb/web/dist \
    ESB_PROXY_ADDR=:8080 \
    ESB_ADMIN_ADDR=127.0.0.1:8081 \
    ESB_WEB_ADDR=:8082
VOLUME ["/opt/openesb/data"]
EXPOSE 8080 8081 8082
HEALTHCHECK --interval=10s --timeout=3s --start-period=15s --retries=3 \
    CMD curl -fsS http://127.0.0.1:8080/healthz/live >/dev/null || exit 1
