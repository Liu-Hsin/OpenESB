# OpenESB L2 路线图：生产交付与治理（v1.0）

- 基线：`master` @ `ff4f085`（PR #26 合并后，含白皮书 v1.0 与需求 v3.0）
- 定位：L1 让转发引擎"敢接核心流量"，L2 让它"拿去即跑、一眼看懂、可持续运维"
- 版本区间：v0.4.x → v0.5.x
- 对应差距：`docs/requirements/requirements-v3.0.md` 第 12 章 GAP-03/04/05/06/10/11/12/13/14/15

---

## 1. 分期总览

| 迭代 | 主题 | 内容 | 出口标准 |
|---|---|---|---|
| **L2-P0** | 交付与可诊断性 | ① 容器化 + Linux 交付（Dockerfile / compose / systemd / Linux 部署脚本 / MySQL 初始化 SQL）<br>② 排障短板修复（`/api/logs` 错误日志与可定位提示；服务保存凭据加密器未配置细分 503）<br>③ 开箱监控（Prometheus 告警规则、Grafana 看板、SLO 文档） | 全新 Linux 上 compose 一条命令拉起三进程 + MySQL；历史两个 400/500 故障点给出可读错误；告警规则覆盖核心指标且能触发 |
| **L2-P1** | 治理与性能 | ④ `esb_call_log` 归档/保留期作业（GAP-05）<br>⑤ 管理审计界面 + 登录/登出事件（GAP-10）<br>⑥ 500 并发性能复测与专项优化（GAP-06） | 归档任务可运行且不丢数据；管理台可查询操作记录；压测报告给出与 ≤5ms 目标的差距及优化后基线 |
| **L2-P2** | 工程规范化 | ⑦ CI 覆盖率门槛 + `govulncheck` 依赖扫描；`go.mod` 模块名是否改名单独评估（GAP-12）<br>⑧ 脱敏精度、`ESB_ALLOW_NO_AUDIT` 提示文案补测试与文档（GAP-09/13/14） | CI 卡住低覆盖与新增漏洞；模块改名有留档结论 |

**L2 出口标准**：全新 Linux 机器 5 分钟内启动；"保存失败只知道 invalid service"这类黑盒消失；告警与归档有模板可直接使用；性能基线有复测报告。

---

## 2. L2-P0 详细范围与拆分

按改动范围拆为两条互不重叠的工作线，各占一座独立工作树：

### 线 A：交付与监控（纯新增文件，不碰 Go 代码）

| 小项 | 文件 | 验收要点 |
|---|---|---|
| A1 容器化 | `Dockerfile`、`docker-compose.yml`、`.dockerignore` | 多阶段构建（Go 1.22+ 与 Node 22 构建阶段 → 精简运行镜像）；compose 含 MySQL 8.0、三进程、健康检查、命名卷、环境变量样例；密码不得硬编码为生产默认值 |
| A2 Linux 交付 | `deployments/systemd/openesb-{proxy,admin,web}.service`、`deployments/linux/deploy.sh`、`deployments/mysql/init.sql` | systemd 单元与白皮书 5.7 一致，`EnvironmentFile` 权限 600；`deploy.sh` 支持 `start/stop/status/restart` 且只操作自身 PID/单元；SQL 与白皮书 5.9 一致并带安全提示 |
| A3 开箱监控 | `deployments/prometheus/alerts.yml`、`deployments/grafana/dashboard.json`、`docs/operations/slo-v1.0.md` | 告警规则覆盖白皮书 7.2 全部指标与 `/healthz/ready degraded`；Grafana 看板 JSON 合法且 panels 引用真实指标；SLO 文档给出 SLI、目标值、错误预算与告警对应关系 |

### 线 B：可诊断性（仅 `internal/admin` 与对应测试）

| 小项 | 文件 | 验收要点 |
|---|---|---|
| B1 日志查询诊断 | `internal/admin/logs_api.go`、`internal/admin/logs_api_diagnostics_test.go`、`docs/tests/unit-l2-p0-logs-diagnostics-v1.0.md` | `auditRepo.Query` 失败时 `slog.Error` 记录真实 error；HTTP 响应给可定位提示且不泄露 DSN 密码/SQL 原文 |
| B2 服务保存错误细分 | `internal/admin/services_api.go`、`internal/admin/services_api_errors_test.go`、`docs/tests/unit-l2-p0-service-credential-error-v1.0.md` | 凭据加密器不可用时返回 `503 CREDENTIAL_ENCRYPTION_UNAVAILABLE` 并提示配置 `ESB_CREDENTIAL_KEY`/`ESB_CREDENTIAL_KEYS`（32 字节 Base64）；字段校验失败仍 `400 INVALID_PARAM`；不泄露密钥或密文 |

---

## 3. 通用约束（两条线共同遵守）

1. **文档规范**：新增文档带版本号，不修改历史文档；测试文档落 `docs/tests/`，SLO 落 `docs/operations/`。
2. **分支规范**：每个小项独立分支，完成后单测 + 文档，再合并到集成分支；不直接向 `master` 提交。
3. **安全基线**：不引入新外部 Go 依赖；不降低现有安全策略（SSRF、HMAC、TLS、脱敏、RBAC）；示例密码/密钥全部为占位符且标注"部署前必须替换"。
4. **CI 要求**：`gofmt`、`go vet`、`go test -race ./...`、Vue `npm run build` 全绿；新增 YAML/JSON/Shell 文件需通过语法校验。
5. **集成后检查**：漏洞/bug 扫描（`go vet`、`govulncheck`、依赖审计、代码复核）+ 全量回归测试 + 扫描与测试文档，完成后再建 PR。

---

## 4. 后续路线（L3 / L4，非本轮范围）

- **L3（v0.6.x → v0.9.x，奔 1.0）**：配置存储多副本共享（GAP-01/07）、前端会话改 HttpOnly Cookie + CSRF（GAP-02）、重试加密原文方案（GAP-08）、脱敏精确匹配（GAP-09 升级）
- **L4（1.0 之后）**：多协议适配（gRPC / SOAP / MQ）、可视化编排；在同步 HTTP 主路做到极致前不启动
