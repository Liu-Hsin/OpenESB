# L2-P0 集成与全量回归测试报告（v1.0）

- 集成分支：`integration/l2-p0`（基线 `master` @ `ff4f085`，路线图与任务书 `7973a27`）
- 测试日期：2026-12-28
- 运行环境：Windows / Git Bash，Go 1.27.5，Node 22；**无 Docker、systemd、Prometheus、Grafana 实机环境**

---

## 1. 两线分支与集成记录

| 线 | 独立分支 | 提交 | 合并提交 |
|---|---|---|---|
| 线 A · 容器化 | `feat/l2-p0-container` | `ec2c97f` | `ff4b3f8` → `l2-p0-delivery` |
| 线 A · Linux 交付 | `feat/l2-p0-linux-deploy` | `9b8bb87` | `0f76567` → `l2-p0-delivery` |
| 线 A · 开箱监控 | `feat/l2-p0-observability` | `ff9c6dd` | `93a1548` → `l2-p0-delivery` |
| 线 B · 日志查询诊断 | `fix/l2-p0-logs-diagnostics` | `2fe18a8` | `19eee01` → `l2-p0-diagnostics` |
| 线 B · 服务保存错误细分 | `fix/l2-p0-service-credential-error` | `e6ac3b6` | `ced01c1` → `l2-p0-diagnostics` |
| 集成 | `l2-p0-delivery` + `l2-p0-diagnostics` → `integration/l2-p0` | — | `4e03a10`、`7b44dd7` |

集成阶段另有一次修复提交，处理漏洞/缺陷扫描发现的 4 处问题与 1 处既有测试断言对齐，详见 `docs/tests/security-scan-l2-p0-v1.0.md` 第 2 节。

---

## 2. 单元测试与构建（全量实测）

| 项目 | 命令 | 结果 |
|---|---|---|
| 格式 | `gofmt -l .` | 空 |
| 静态分析 | `go vet ./...` | 退出码 0 |
| 竞态单测 | `go test -race -count=1 ./...` | 19/19 包全部 ok；`internal/admin` 45.071s、`pkg/secretbox` 1.775s、`internal/syncproxy` 6.150s |
| 构建 | `go build ./...` | 退出码 0 |
| 前端构建 | `npm run build`（`web/`） | 成功，70 modules，3.49s，产物 `dist/assets/index-CdOuCylB.css`、`index-CIwImGSr.js` |
| 前端依赖审计 | `npm audit --omit=dev` | 0 漏洞 |

### 本轮新增测试覆盖

- `internal/admin/logs_api_diagnostics_test.go`：`auditRepo.Query` 失败 → 断言 `500 AUDIT_QUERY_FAILED`、可定位提示、响应不含底层错误/DSN 密码、服务端错误日志经脱敏；`auditRepo == nil` → 既有 `503 REPOSITORY_UNAVAILABLE` 不变。
- `internal/admin/services_api_errors_test.go`：`sealer == nil` 带凭据 POST/PUT → `503 CREDENTIAL_ENCRYPTION_UNAVAILABLE`；不带凭据 → 正常校验保存；字段非法 → `400 INVALID_PARAM`；正常加密 → 201/200 且不回显明文凭据。
- `internal/admin/service_payload_test.go`：`TestServiceRejectsCredentialWithoutMasterKey` 断言更新为 503 + 错误码。
- 各小项验证文档：`docs/tests/unit-l2-p0-container-v1.0.md`、`unit-l2-p0-linux-deploy-v1.0.md`、`unit-l2-p0-observability-v1.0.md`、`unit-l2-p0-logs-diagnostics-v1.0.md`、`unit-l2-p0-service-credential-error-v1.0.md`。

---

## 3. L2-P0 验收对照

| 验收项 | 交付物 | 静态验证结论 | 实机验证 |
|---|---|---|---|
| 容器化一键启动 | `Dockerfile`、`.dockerignore`、`docker-compose.yml`、`.env.example`、`deployments/mysql/init.sql` | 三阶段构建、四二进制、非 root、HEALTHCHECK；4 服务 / 2 命名卷；13 个 `${VAR}` 全有模板说明；proxy/admin 共享凭据密钥；admin 不发布宿主机 8081 | **未执行**（无 Docker） |
| Linux 服务化交付 | `deployments/systemd/openesb-{proxy,admin,web}.service`、`deployments/linux/{deploy.sh,env.example,README.md}` | `bash -n` OK；单元字段对齐白皮书 5.7；`deploy.sh` 只按 systemd 单元管理，不按进程名杀进程；preflight 校验 600 权限、必填变量、proxy/admin 共享 SQLite/DSN/内部令牌/凭据密钥；`check` 容忍 admin 503 降级 | **未执行**（无 systemd） |
| 排障黑盒消除 | `internal/admin/logs_api.go`、`internal/admin/services_api.go`、`pkg/secretbox` | `/api/logs` 失败写脱敏错误日志 + `AUDIT_QUERY_FAILED` 提示；保存服务加密器不可用返回 `503 CREDENTIAL_ENCRYPTION_UNAVAILABLE` + 配置提示；单测全绿 | 单测覆盖；现场服务未重启验证 |
| 开箱监控 | `deployments/prometheus/alerts.yml`、`deployments/grafana/dashboard.json`、`docs/operations/slo-v1.0.md` | 15 条告警规则（含 `for`/`severity`/排查描述）；10 面板看板 JSON 合法，11 个表达式引用指标 0 个未定义；SLO 定义 SLI、目标、错误预算与降级口径 | **未执行**（无 Prometheus/Grafana） |

---

## 4. 漏洞扫描摘要

详见 `docs/tests/security-scan-l2-p0-v1.0.md`：

- 集成期发现并修复 4 处缺陷（BUG-01 高：compose 漏给 proxy 注入凭据密钥；BUG-02 中：Dockerfile 默认 admin 监听所有网卡；BUG-03 中：Linux 模板与 preflight 漏检 proxy 凭据密钥；BUG-04 低：错误脱敏按字节截断 UTF-8）。
- `govulncheck` 检出 **11 条可达依赖漏洞**（`golang.org/x/net@v0.30.0`、`go.opentelemetry.io/otel/*@v1.32.0`、`google.golang.org/grpc@v1.67.1`），依赖升级未在 L2-P0 夹带，建议单开 L2-P2 升级分支并附兼容性复核。
- `npm audit --omit=dev`：0 漏洞。

---

## 5. 目标 Linux 主机实机验收清单（待执行）

1. 复制 `.env.example` 为 `.env`，替换全部 `<REPLACE_WITH_...>` 占位符；生成 Base64 32 字节 `ESB_CREDENTIAL_KEY` 并固定保存；执行 `docker compose config` 校验。
2. `docker compose up -d --build`，等待 mysql 与三进程 `healthy`；`docker compose ps` 确认 admin 8081 未映射到宿主机。
3. 浏览器访问 `http://<host>:8082` 登录管理台，创建系统与服务（带 `auth_type=basic` 与 `auth_credential`），确认保存成功且 proxy 能解密并发起转发。
4. 在管理台触发一条失败调用后点手动重试，确认 `/internal/retry` 鉴权与审计写入正常；查看 `/api/logs` 正常返回。
5. 模拟故障验证可诊断性：临时将 admin 的 `ESB_MYSQL_DSN` 指向错误库 → `/api/logs` 返回 `500 AUDIT_QUERY_FAILED` 与提示、admin 日志有脱敏后的真实错误；临时清空 `ESB_CREDENTIAL_KEY` → 保存带凭据服务返回 `503 CREDENTIAL_ENCRYPTION_UNAVAILABLE`。
6. systemd 路径：按 `deployments/linux/README.md` 安装单元与 `600` 权限 `EnvironmentFile`，执行 `deploy.sh start/status/check/restart/stop`，确认 `check` 输出 `OK=3 DEGRADED=0 FAIL=0`。
7. 接入 Prometheus 抓取 `esb-proxy:8080/metrics`（携带 `X-Metrics-Token` 与 `job="openesb"`）、导入 `deployments/grafana/dashboard.json`、加载 `alerts.yml`，触发一条 `ESB_42901` 或 `esb_audit_error_total` 验证告警规则生效。

---

## 6. 结论

L2-P0 的代码、部署模板、监控模板与配套文档均已完成，Go/Vue 全量单测、竞态检测、格式/静态检查与依赖审计全部通过；集成期缺陷已修复。依赖漏洞与实机验收项已如实列出，不影响本次合并，但建议在发布新版本前完成 L2-P2 依赖升级与目标主机实机验收。
