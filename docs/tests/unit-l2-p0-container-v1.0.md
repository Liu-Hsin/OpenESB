# L2-P0 线 A · 容器化静态验证文档（v1.0）

- 分支：`feat/l2-p0-container`（基线 `l2-p0-delivery` @ `7973a27`）
- 验证日期：2026-12-28
- 验证方式：**未做实机运行，仅静态校验**。本机无 `docker` 命令（`docker: command not found`），无 PyYAML / js-yaml；采用自编 Python 3.13 YAML 子集静态解析器（支持块映射/序列、流式集合、锚点/别名、引号闭合、缩进与 Tab 检查）解析 `docker-compose.yml`，并做字段与变量交叉核对。该解析器不是完整 YAML 1.2 引擎，`docker compose config` 仍需在具备 Docker 的目标机复验。

## 1. 新增文件与构建设想

| 文件 | 说明 |
|---|---|
| `Dockerfile` | 三阶段：`golang:1.22-bookworm`（`CGO_ENABLED=0 GOOS=linux` 编译 `esb-proxy`、`esb-admin`、`esb-web`、`forwardmq` 四个二进制）→ `node:22-bookworm-slim`（`npm ci && npm run build`）→ `debian:bookworm-slim`（仅复制二进制与 `web/dist`，安装 `ca-certificates` 与 `curl` 供 HEALTHCHECK，创建非 root 用户 `openesb` UID/GID 10001，内置 `HEALTHCHECK` 探 `esb-proxy` `/healthz/live`）。运行镜像不含源码、Go/Node 工具链与构建缓存。 |
| `.dockerignore` | 排除 `.git`、`.github`、`bin`、`data`、`logs`、`run`、`node_modules`、`web/node_modules`、`web/dist`、`*.log`、`.env`/`.env.*`（保留 `!.env.example`）、`docs`、`deployments`、`scripts`、README 与 LICENSE。 |
| `docker-compose.yml` | `mysql:8.0` + `esb-proxy` + `esb-admin` + `esb-web`；命名卷 `esb_mysql_data`、`esb_data`；固定网桥子网 `172.28.0.0/16`；四服务均含 `healthcheck`；`esb-admin` 不向宿主机发布 8081，仅经 compose 内网供 `esb-web` 同源反代。 |
| `deployments/mysql/init.sql` | 与白皮书 5.9 一致：`CREATE DATABASE IF NOT EXISTS openesb`、`CREATE USER IF NOT EXISTS 'openesb'@'%'`、`GRANT SELECT, INSERT, UPDATE, DELETE, CREATE, ALTER, INDEX`；注释说明表由程序自动创建、`parseTime=true` 必须、口令占位符部署前必须替换。 |
| `.env.example` | compose 全部 13 个 `${VAR}` 的说明模板；口令/密钥均为 `<REPLACE_WITH_...>` 占位符，无可用默认生产口令。 |

**反代目标确认**：`cmd/esb-web/main.go:107` 读取 `ESB_ADMIN_UPSTREAM`（默认 `http://127.0.0.1:8081`，`cmd/esb-web/proxy.go:16`）；`docker-compose.yml` 中 `esb-web` 设为 `http://esb-admin:8081`。

**监听地址口径**：`esb-admin` 在裸机部署默认回环 `127.0.0.1:8081`（白皮书 5.3/5.7）；容器拓扑中为使独立容器 `esb-web` 能反代 `esb-admin:8081`，容器内 `ESB_ADMIN_ADDR=:8081`，且 compose **不映射 8081 到宿主机**，外部仅能经 `esb-web:8082` 同源访问 `/api`，等效于收敛管理面暴露面。`ESB_TRUSTED_PROXIES=172.28.0.0/16` 与固定子网匹配，使 `esb-admin` 按 `X-Forwarded-For` 最右侧非可信地址统计登录限流（见 `internal/admin/login_limiter.go:216`）。

**安全注入**：6 个必填口令/密钥使用 `${VAR:?must be set}`；`ESB_SECURITY_POLICY` 默认 `fail`（`internal/admin/security_policy.go` 启动期拦截弱口令/弱令牌/弱密钥）。`init.sql` 的 `CREATE USER IF NOT EXISTS` 在 compose 下由官方镜像提前按 `MYSQL_PASSWORD` 创建账号，故占位符不会被写入 MySQL；独立手工执行 SQL 前必须替换占位符。

## 2. 静态校验实际输出

```
compose YAML static parse: OK, top keys = ['name', 'networks', 'services', 'volumes', 'x-esb-common-env', 'x-esb-image']
compose anchors: ['esb-common-env', 'esb-image']
compose services/healthchecks/networks: OK
admin not published / esb-web upstream: OK
named volumes: ['esb_data', 'esb_mysql_data']
compose ${VAR} count: 13 -> ['ESB_ADMIN_PASSWORD', 'ESB_ADMIN_TOKEN', 'ESB_ADMIN_USERNAME', 'ESB_CREDENTIAL_KEY', 'ESB_CREDENTIAL_KEYS', 'ESB_DATA_AUTH_SECRET', 'ESB_INTERNAL_TOKEN', 'ESB_METRICS_TOKEN', 'ESB_MYSQL_PASSWORD', 'ESB_MYSQL_ROOT_PASSWORD', 'ESB_OTEL_ENABLED', 'ESB_OTEL_ENDPOINT', 'ESB_SECURITY_POLICY']
missing in .env.example: []
mandatory vars (${VAR:?must be set}): ['ESB_ADMIN_PASSWORD', 'ESB_CREDENTIAL_KEY', 'ESB_INTERNAL_TOKEN', 'ESB_METRICS_TOKEN', 'ESB_MYSQL_PASSWORD', 'ESB_MYSQL_ROOT_PASSWORD']
Dockerfile stages: [('golang:1.22-bookworm', 'go-builder'), ('node:22-bookworm-slim', 'web-builder'), ('debian:bookworm-slim', 'runtime')]
Dockerfile four binaries / non-root / healthcheck: OK
```

## 3. 字段与变量核对

- 13 个 `${VAR}` 均在 `.env.example` 中有对应赋值或注释说明，缺失数 `0`。
- 6 个必填项全部以 `:?must be set` 形式强制注入；可选 7 项使用 `:-` 默认值（空值或 `false`），不含任何可用生产口令。
- `mysql` 健康检查：`mysqladmin ping -h 127.0.0.1 -u root -p"$$MYSQL_ROOT_PASSWORD" --silent`（`$$` 供容器运行时展开）；三进程健康检查使用 `curl -fsS .../healthz/ready`。
- `esb-proxy` 与 `esb-admin` 使用 `depends_on.mysql.condition: service_healthy`；`esb-web` 依赖 `esb-admin` 启动。
- `ESB_MYSQL_DSN` 由 `openesb:<ESB_MYSQL_PASSWORD>@tcp(mysql:3306)/openesb?parseTime=true&charset=utf8mb4&loc=Local` 组装，满足白皮书 5.9 的 `parseTime=true` 要求。

## 4. 未验证项

- 未执行 `docker compose config`、`docker build`、`docker compose up`（本机无 Docker）。
- 未验证镜像内实际文件清单、非 root 运行与端口连通性；需在目标 Linux 主机完成实机验收。
