# OpenESB Linux systemd 部署指南（v1.0）

适用基线：`integration/l2-p0` @ `7973a27`；与 `docs/overview/project-overview-v1.0.md` 5.3、5.7、5.8、5.9、7.1、7.5 一致。

## 1. 前置条件

- Linux x86_64，systemd，`bash`、`curl`、`stat`（coreutils）；无 Windows 或第三方工具依赖。
- Go 1.26.12+ 与 Node 22 构建机（或在构建机产出二进制与 `web/dist` 后拷贝到目标机）。
- MySQL 8.0+ 审计库，按白皮书 5.9 或 `deployments/mysql/init.sql` 初始化，DSN 必须含 `parseTime=true&charset=utf8mb4`。
- 系统时间同步（入站 HMAC 签名允许 ±300 秒偏差）。

## 2. 首次安装

以 root 执行（路径可按实际调整）：

```bash
# 1) 创建运行用户与目录
useradd --system --home-dir /opt/openesb --shell /usr/sbin/nologin openesb
install -d -m 755 -o openesb -g openesb /opt/openesb/bin /opt/openesb/data /opt/openesb/logs /opt/openesb/web/dist

# 2) 部署二进制与前端产物（在构建机执行 go build 与 npm ci && npm run build）
install -m 750 -o openesb -g openesb bin/esb-proxy bin/esb-admin bin/esb-web /opt/openesb/bin/
cp -a web/dist/. /opt/openesb/web/dist/
chown -R openesb:openesb /opt/openesb/web/dist

# 3) 安装 systemd 单元
install -m 644 deployments/systemd/openesb-*.service /etc/systemd/system/

# 4) 按 deployments/linux/env.example 拆分并替换全部占位符（部署前必须替换）
install -d -m 700 /etc/openesb
install -m 600 proxy.env /etc/openesb/proxy.env
install -m 600 admin.env /etc/openesb/admin.env
install -m 600 web.env   /etc/openesb/web.env

# 5) 重载 systemd 并启动、体检
systemctl daemon-reload
systemctl enable openesb-proxy.service openesb-admin.service openesb-web.service
deployments/linux/deploy.sh start
```

`deploy.sh start` 会先校验三份 `EnvironmentFile` 存在且权限为 `600`，校验必填变量、proxy/admin 共享 `ESB_SQLITE_PATH` 与 `ESB_MYSQL_DSN` 一致、`ESB_INTERNAL_TOKEN` 一致、凭据密钥与前端产物齐全，之后按 systemd 单元启动并执行 `check`。脚本**只操作自身 systemd 单元**，不按进程名杀进程。

## 3. 服务管理

```bash
deployments/linux/deploy.sh status    # 查看三单元 active/enabled/MainPID
deployments/linux/deploy.sh check     # 依次探测 /healthz（admin 503 视为预期降级）
deployments/linux/deploy.sh restart   # 重新校验后重启并体检
deployments/linux/deploy.sh stop      # 逆序停止 web -> admin -> proxy
```

`check` 判定口径（与白皮书 5.5、7.1 一致）：

- `esb-proxy` `/healthz`、`esb-web` `/healthz/ready` 需返回 `200`；
- `esb-admin` `/healthz` 返回 `503` 表示 MySQL 暂不可达时的预期降级存活，脚本打印 `DEGRADED` 但不判失败；需结合 `journalctl -u openesb-admin.service` 与 DSN 排查，`/api/logs` 此时不可用；
- 单元 inactive 或其他非预期状态码判 `FAIL` 并输出 `journalctl` 排查命令。

## 4. 日志位置

- 三进程 stdout/stderr 由 systemd 收集至 journal：`journalctl -u openesb-proxy.service -n 100 --no-pager`（admin/web 同理）。
- 如需文件日志，可在单元中追加 `StandardOutput=append:/opt/openesb/logs/esb-proxy.out.log` 与 `StandardError=append:/opt/openesb/logs/esb-proxy.err.log`（需目录属主 `openesb`）。
- 应用日志为 `slog` JSON，可用 `request_id` 贯穿请求、审计与追踪（白皮书 7.3）。

## 5. 升级与回滚顺序

1. 备份：`data/esb_config.db`（含 `-wal`/`-shm`，或使用 `VACUUM INTO`）与 MySQL `esb_call_log`、`esb_request_claim`；密钥与 env 文件单独离线保管（白皮书 7.5）。
2. 停止：`deployments/linux/deploy.sh stop`。
3. 替换：先覆盖 `/opt/openesb/bin/` 下三个二进制与 `/opt/openesb/web/dist/`；如需变更单元文件，覆盖后执行 `systemctl daemon-reload`。
4. 启动：`deployments/linux/deploy.sh start`；若 `EnvironmentFile` 变更，保持 `install -m 600` 权限。
5. 验证：`status`、`check`、抽查一次转发与一次手动重试、重新登录管理台（会话一次性失效见白皮书 5.10）。
6. 回滚：按同样顺序恢复备份的二进制/`web/dist` 与数据库，再 `deploy.sh start`。

## 6. 安全与 TLS 提示

- 三份 env 文件权限必须 `600`，目录 `/etc/openesb` 建议 `700`；不要将明文口令写入单元文件或提交到版本库。
- `ESB_ADMIN_ADDR` 默认仅回环 `127.0.0.1:8081`；如需跨主机访问，优先由 `esb-web` 或反向代理统一对外终止 TLS，不要直接暴露 admin（白皮书 5.8）。
- 启用 TLS 时证书/私钥同时设置 `*_TLS_CERT` / `*_TLS_KEY`，最低 TLS 1.2，并重启对应单元；admin 开启 TLS 后 `esb-web` 的 `ESB_ADMIN_UPSTREAM` 需改为 `https://127.0.0.1:8081`。
- 生产建议 `ESB_SECURITY_POLICY=fail`；先在预发确认无安全策略告警后再启用。
