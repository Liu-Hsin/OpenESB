# L2-P0 任务书 · 线 A：交付与监控（v1.0）

- 工作基线：`integration/l2-p0`（源自 `master` @ `ff4f085`）
- 改动范围：**只新增文件**，不修改任何现有 Go / Vue / 文档文件
- 参考材料：`docs/overview/project-overview-v1.0.md` 的 5.3（环境变量）、5.7（Linux 参考部署）、5.8（TLS）、5.9（MySQL 初始化）、7.2（告警规则参考）、4.12（Prometheus 指标）

---

## 1. 目标

让 OpenESB 在全新 Linux 主机上能"拿来即跑"、服务崩溃后能自愈、监控告警开箱可用。

## 2. 小项与独立分支

### A1 · 容器化（`feat/l2-p0-container`）

新增：
- `Dockerfile`：多阶段构建。阶段 1 `golang:1.22` 编译四个二进制（`esb-proxy`、`esb-admin`、`esb-web`、`forwardmq`）；阶段 2 `node:22` 执行 `npm ci && npm run build` 产出 `web/dist`；最终阶段使用轻量基础镜像（如 `debian:bookworm-slim` 或 `alpine:3.20`，注意 `modernc.org/sqlite` 纯 Go 无 CGO，可用 distroless/scratch 但需 CA 证书），仅复制二进制、`web/dist` 与入口脚本，以非 root 用户运行，内置 `HEALTHCHECK`（探 `esb-proxy` 的 `/healthz/live` 或由 compose 分别健康检查）。
- `.dockerignore`：忽略 `.git`、`bin`、`data`、`logs`、`run`、`node_modules`、`web/dist`、`*.log` 等。
- `docker-compose.yml`：默认提供可一键启动的拓扑：`mysql:8.0`（命名卷 + 健康检查 + `deployments/mysql/init.sql` 初始化）、`esb-proxy`、`esb-admin`、`esb-web`。三进程共享 `ESB_MYSQL_DSN`、`ESB_SQLITE_PATH`（落在共享命名卷）与 `ESB_CREDENTIAL_KEY`；`esb-admin` 仅绑定回环；`esb-web` 暴露 `8082:8082` 并将 `/api` 反代至 `esb-admin:8081`（注意 `cmd/esb-web` 的 `ESB_ADMIN_UPSTREAM` 变量，需按实际源码确认名称）。所有口令/密钥使用 `${VAR:?must be set}` 形式强制部署前提供，**不得出现可用的默认生产口令**。
- `deployments/mysql/init.sql`：建库 `openesb`、`CREATE USER`、`GRANT`（与白皮书 5.9 一致），附注释说明表由程序自动创建及 `parseTime=true` 要求。

验收：`docker compose config` 语法通过（若本机无 docker，用 Python/PyYAML 或等价方式校验 YAML 结构与字段引用）；所有 `${VAR}` 有 `.env.example` 对应说明；镜像内无源码与构建工具。

### A2 · Linux 交付（`feat/l2-p0-linux-deploy`）

新增：
- `deployments/systemd/openesb-proxy.service`、`openesb-admin.service`、`openesb-web.service`：与白皮书 5.7 一致（`After=network-online.target`、`Restart=on-failure`、`RestartSec=3`、`LimitNOFILE=65536`、`EnvironmentFile=/etc/openesb/{proxy,admin,web}.env`、`User=openesb`、`WorkingDirectory=/opt/openesb`）。
- `deployments/linux/deploy.sh`：`#!/usr/bin/env bash` + `set -euo pipefail`，支持 `start|stop|restart|status|check`；按 systemd 单元管理，不按进程名杀进程；`check` 顺序探三进程 `/healthz`（admin 异常 503 时识别为预期降级而非脚本崩溃）；`start` 前校验 `EnvironmentFile` 存在且权限为 `600`，缺失必填变量时给出明确提示；提供 `deployments/linux/env.example` 三份变量模板（proxy/admin/web）。
- 在 `deployments/linux/README.md` 中给出安装步骤（含 `install -m 600`、创建 `openesb` 用户、systemd daemon-reload、日志位置与升级顺序），版本号规范按 `docs/README.md` 执行——若放 `docs/operations/` 则命名带 `-v1.0.md`。

验收：`bash -n deploy.sh` 通过；systemd 单元字段合法；脚本不引入对 Windows 或额外第三方工具的依赖。

### A3 · 开箱监控（`feat/l2-p0-observability`）

新增：
- `deployments/prometheus/alerts.yml`：基于白皮书 7.2 扩展，规则覆盖：`esb_forward_total` 上游错误率/超时率、`esb_reject_total{code=~"ESB_42901|ESB_50301|ESB_40101|ESB_40901"}` 激增、`esb_audit_error_total`、`esb_dedup_fallback_total`、`esb_audit_disabled == 1`、`esb_otel_export_failure_total`/`esb_otel_dropped_spans_total`、`esb_retry_total` 突增、`up{job="openesb"} == 0`，以及 `/healthz/ready` `degraded` 的 blackbox/探针规则（如无 blackbox exporter，用 `probe_success` 形式并注明依赖）。每条含 `for`、`labels.severity`、`annotations.summary`/`description`（含排查指引）。
- `deployments/grafana/dashboard.json`：合法 Grafana dashboard JSON，面板覆盖转发 QPS/错误率、延迟（P50/P95，由 summary `_sum/_count` 计算或注明近似）、拒绝原因分布、审计与去重 fail-open、OTel 导出健康、实例存活。仅引用 `esb-proxy` `/metrics` 中真实存在的指标名。
- `docs/operations/slo-v1.0.md`：定义可用性 SLI（`/healthz/ready` 与转发成功率）、延迟 SLI、审计完整性 SLI、错误预算（如 30 天 99.9%）、告警与 SLO 的对应关系、降级模式（无审计/熔断/限流）下的口径说明、以及"示例模板可按实际业务调整"的声明。

验收：YAML/JSON 通过解析；所有指标名与 `internal/syncproxy/metrics.go` 一致；SLO 文档无与现有契约矛盾的承诺。

---

## 3. 测试与文档要求

- 每个小项完成后各自提交，并在 `docs/tests/` 新增带版本号的验证文档：
  - `docs/tests/unit-l2-p0-container-v1.0.md`（构建设想、YAML 校验结果、字段核对）
  - `docs/tests/unit-l2-p0-linux-deploy-v1.0.md`（`bash -n`、单元字段核对、变量模板核对）
  - `docs/tests/unit-l2-p0-observability-v1.0.md`（YAML/JSON 校验、指标名交叉核对、告警表达式核对）
- 若本机无 Docker/systemd 运行环境，如实注明"未做实机运行，仅静态校验"，不得伪造运行结果。
- 严禁修改任何既有文件（含 `README.md`、`docs/README.md`、Go/Vue 源码）；索引更新由集成阶段统一完成。
