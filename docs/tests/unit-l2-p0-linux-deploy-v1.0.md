# L2-P0 线 A · Linux 交付静态验证文档（v1.0）

- 分支：`feat/l2-p0-linux-deploy`（基线 `l2-p0-delivery` @ `7973a27`）
- 验证日期：2026-12-28
- 验证方式：**未做实机运行，仅静态校验**。本机为 Windows/Git Bash 环境，无 systemd 与 `/etc/openesb`，故 `start/stop/restart/status/check` 的真实服务操作未运行；仅执行 `bash -n`、无参数用法输出与字段/变量静态核对。

## 1. 新增文件

| 文件 | 说明 |
|---|---|
| `deployments/systemd/openesb-proxy.service`、`openesb-admin.service`、`openesb-web.service` | 与白皮书 5.7 一致：`After=network-online.target`、`Wants=network-online.target`、`User=openesb`、`WorkingDirectory=/opt/openesb`、`EnvironmentFile=/etc/openesb/{proxy,admin,web}.env`、`ExecStart=/opt/openesb/bin/esb-{proxy,admin,web}`、`Restart=on-failure`、`RestartSec=3`、`LimitNOFILE=65536`、`StandardOutput/StandardError=journal`、`WantedBy=multi-user.target`。 |
| `deployments/linux/deploy.sh` | `#!/usr/bin/env bash`、`set -euo pipefail`；支持 `start|stop|restart|status|check`；仅通过 `systemctl` 操作自身三单元，不按进程名杀进程；`start` 前校验 `EnvironmentFile` 存在且权限 `600`、必填变量、proxy/admin 共享路径一致性、凭据密钥与前端产物；`check` 按 proxy → admin → web 顺序探 `/healthz`（admin `503` 输出 `DEGRADED` 但不判失败）。 |
| `deployments/linux/env.example` | 三进程环境变量模板（proxy/admin/web 分段），并附 `docker-compose.yml` 全部 13 个 `${VAR}` 的说明对照；所有口令/密钥均为占位符，部署前必须替换。 |
| `deployments/linux/README.md` | 安装步骤（含 `install -m 600`、创建 `openesb` 用户、systemd daemon-reload）、服务管理、日志位置、升级/回滚顺序与 TLS 安全提示。 |

## 2. 静态校验实际输出

```
bash -n: OK
systemd units fields: OK ['openesb-admin.service', 'openesb-proxy.service', 'openesb-web.service']
deploy.sh static checks: OK (no kill-by-name, 600 check, admin 503 tolerated)
env.example compose ${VAR} descriptions missing: []
```

无参数运行 `bash deployments/linux/deploy.sh` 实际输出用法并退出码 `2`（符合预期）：

```
用法：deploy.sh {start|stop|restart|status|check}

  start    校验 EnvironmentFile 权限 600 与必填变量后，按 systemd 单元启动三进程并体检
  stop     按 systemd 单元逆序停止（web -> admin -> proxy）
  restart  重新校验后按 systemd 单元重启并体检
  status   显示三单元 active/enabled/MainPID
  check    依次探测 /healthz（admin 503 视为预期降级），不修改服务状态

可选环境变量：OPENESB_INSTALL_DIR（默认 /opt/openesb）、OPENESB_ENV_DIR（默认 /etc/openesb）
```

## 3. 核对结论

- 三单元字段与白皮书 5.7 逐项一致；`EnvironmentFile` 与 `ExecStart` 按角色对应。
- 脚本未出现 `pkill`/`killall`/`kill -9` 等按进程名终止逻辑；`stop` 仅执行 `systemctl stop openesb-web.service openesb-admin.service openesb-proxy.service`。
- `check` 对 admin `/healthz` 返回 `503` 的处理与白皮书 5.5、7.1 一致：MySQL 不可达时 `/healthz` 为 503、`/healthz/ready` 为 200 且 `degraded=true`，脚本视为降级存活而非崩溃。
- `env.example` 覆盖三进程所需变量且对 compose 13 个 `${VAR}` 均有描述，缺失 `0`；示例中无可用默认生产口令。

## 4. 未验证项

- 未在真实 Linux/systemd 主机执行 `systemctl daemon-reload/enable/start/stop/restart/status/check`。
- 未验证 `EnvironmentFile` 权限 600 校验在真实文件上的行为、`curl` 探针与 journal 日志输出；需在目标机实机验收。
