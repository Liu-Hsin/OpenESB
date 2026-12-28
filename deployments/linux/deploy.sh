#!/usr/bin/env bash
# OpenESB L2-P0 Linux systemd deployment helper (v1.0)
# 仅通过 systemd 单元管理 openesb-proxy / openesb-admin / openesb-web，
# 绝不按进程名批量杀进程；不依赖 Windows 或第三方工具。
set -euo pipefail

INSTALL_DIR="${OPENESB_INSTALL_DIR:-/opt/openesb}"
ENV_DIR="${OPENESB_ENV_DIR:-/etc/openesb}"
UNITS=(openesb-proxy.service openesb-admin.service openesb-web.service)
ENV_FILES=("${ENV_DIR}/proxy.env" "${ENV_DIR}/admin.env" "${ENV_DIR}/web.env")
BINARIES=("${INSTALL_DIR}/bin/esb-proxy" "${INSTALL_DIR}/bin/esb-admin" "${INSTALL_DIR}/bin/esb-web")
PROBE_PATHS=("/healthz" "/healthz" "/healthz/ready")
ADDR_KEYS=("ESB_PROXY_ADDR" "ESB_ADMIN_ADDR" "ESB_WEB_ADDR")
DEFAULT_PORTS=("8080" "8081" "8082")

die() { printf 'ERROR: %s\n' "$*" >&2; exit 1; }
warn() { printf 'WARN: %s\n' "$*" >&2; }
info() { printf 'INFO: %s\n' "$*"; }

need_cmd() {
  command -v "$1" >/dev/null 2>&1 || die "缺少命令 $1"
}

# 从 EnvironmentFile 中按 KEY=VALUE 读取原始值，不 source 文件、不打印密钥。
env_value() {
  local file="$1" key="$2" line k v
  [[ -f "$file" ]] || return 0
  while IFS= read -r line || [[ -n "$line" ]]; do
    line="${line%$'\r'}"
    line="${line#"${line%%[![:space:]]*}"}"
    [[ -z "$line" || "$line" == \#* ]] && continue
    line="${line#export }"
    [[ "$line" == *=* ]] || continue
    k="${line%%=*}"
    k="${k%"${k##*[![:space:]]}"}"
    [[ "$k" == "$key" ]] || continue
    v="${line#*=}"
    # 去除 systemd EnvironmentFile 允许的一对包裹引号与首尾空白
    v="${v#"${v%%[![:space:]]*}"}"
    v="${v%"${v##*[![:space:]]}"}"
    if [[ ${#v} -ge 2 && ( "${v:0:1}" == '"' || "${v:0:1}" == "'" ) && "${v: -1}" == "${v:0:1}" ]]; then
      v="${v:1:${#v}-2}"
    fi
    printf '%s' "$v"
    return 0
  done < "$file"
}

require_var() {
  local file="$1" key="$2" hint="$3" value
  value="$(env_value "$file" "$key")"
  [[ -n "$value" ]] || die "$(basename "$file") 缺少必填变量 $key（$hint）"
}

check_env_file() {
  local file="$1" mode
  [[ -f "$file" ]] || die "EnvironmentFile 不存在：$file（参考 deployments/linux/env.example）"
  mode="$(stat -c '%a' "$file" 2>/dev/null || true)"
  [[ "$mode" == "600" ]] || die "$file 权限必须为 600（当前：${mode:-未知}），请执行 chmod 600 $file"
}

preflight() {
  need_cmd systemctl
  need_cmd curl
  need_cmd stat

  local i
  for (( i = 0; i < ${#ENV_FILES[@]}; i++ )); do
    check_env_file "${ENV_FILES[$i]}"
    [[ -x "${BINARIES[$i]}" ]] || die "找不到可执行文件 ${BINARIES[$i]}"
  done

  local proxy_env="${ENV_FILES[0]}" admin_env="${ENV_FILES[1]}" web_env="${ENV_FILES[2]}"
  local proxy_sqlite admin_sqlite proxy_dsn admin_dsn proxy_token admin_token
  local allow_no_audit proxy_cred_key proxy_cred_keys admin_cred_key admin_cred_keys
  local admin_user admin_pass admin_token_val web_dir

  require_var "$proxy_env" "ESB_SQLITE_PATH" "三进程共享的 SQLite 配置库路径"
  proxy_dsn="$(env_value "$proxy_env" "ESB_MYSQL_DSN")"
  allow_no_audit="$(env_value "$proxy_env" "ESB_ALLOW_NO_AUDIT")"
  if [[ -z "$proxy_dsn" && "$allow_no_audit" != "true" ]]; then
    die "$(basename "$proxy_env") 缺少 ESB_MYSQL_DSN；且未显式设置 ESB_ALLOW_NO_AUDIT=true（无审计降级）"
  fi
  [[ -z "$proxy_dsn" ]] && warn "proxy 处于 ESB_ALLOW_NO_AUDIT=true 无审计降级模式：审计与幂等保护均关闭"

  require_var "$admin_env" "ESB_SQLITE_PATH" "需与 proxy 指向同一配置库"
  require_var "$admin_env" "ESB_MYSQL_DSN" "审计读库 DSN；缺失时 /healthz 与 /api/logs 不可用"
  proxy_cred_key="$(env_value "$proxy_env" "ESB_CREDENTIAL_KEY")"
  proxy_cred_keys="$(env_value "$proxy_env" "ESB_CREDENTIAL_KEYS")"
  admin_cred_key="$(env_value "$admin_env" "ESB_CREDENTIAL_KEY")"
  admin_cred_keys="$(env_value "$admin_env" "ESB_CREDENTIAL_KEYS")"
  if [[ -z "$proxy_cred_key" && -z "$proxy_cred_keys" ]]; then
    die "$(basename "$proxy_env") 缺少 ESB_CREDENTIAL_KEY 或 ESB_CREDENTIAL_KEYS（proxy 无法解密下游凭据）"
  fi
  if [[ -z "$admin_cred_key" && -z "$admin_cred_keys" ]]; then
    die "$(basename "$admin_env") 缺少 ESB_CREDENTIAL_KEY 或 ESB_CREDENTIAL_KEYS（保存服务凭据将失败）"
  fi
  if [[ "$proxy_cred_key" != "$admin_cred_key" || "$proxy_cred_keys" != "$admin_cred_keys" ]]; then
    die "proxy 与 admin 的凭据密钥/密钥环不一致，保存的下游凭据将无法在转发时解密"
  fi
  admin_user="$(env_value "$admin_env" "ESB_ADMIN_USERNAME")"
  admin_pass="$(env_value "$admin_env" "ESB_ADMIN_PASSWORD")"
  admin_token_val="$(env_value "$admin_env" "ESB_ADMIN_TOKEN")"
  if [[ -z "$admin_token_val" && ( -z "$admin_user" || -z "$admin_pass" ) ]]; then
    warn "$(basename "$admin_env") 未配置 ESB_ADMIN_TOKEN 且未成对配置 ESB_ADMIN_USERNAME/ESB_ADMIN_PASSWORD；空库初始化将无管理员，ESB_SECURITY_POLICY=fail 会拒绝启动"
  fi

  proxy_sqlite="$(env_value "$proxy_env" "ESB_SQLITE_PATH")"
  admin_sqlite="$(env_value "$admin_env" "ESB_SQLITE_PATH")"
  [[ "$proxy_sqlite" == "$admin_sqlite" ]] || die "proxy 与 admin 的 ESB_SQLITE_PATH 不一致（必须共享同一配置库）"

  proxy_dsn="$(env_value "$proxy_env" "ESB_MYSQL_DSN")"
  admin_dsn="$(env_value "$admin_env" "ESB_MYSQL_DSN")"
  if [[ -n "$proxy_dsn" && "$proxy_dsn" != "$admin_dsn" ]]; then
    die "proxy 与 admin 的 ESB_MYSQL_DSN 不一致（应指向同一审计库）"
  fi

  proxy_token="$(env_value "$proxy_env" "ESB_INTERNAL_TOKEN")"
  admin_token="$(env_value "$admin_env" "ESB_INTERNAL_TOKEN")"
  if [[ -z "$proxy_token" || -z "$admin_token" ]]; then
    warn "proxy/admin 未成对配置 ESB_INTERNAL_TOKEN，手动重试端点 /internal/retry 不可用"
  elif [[ "$proxy_token" != "$admin_token" ]]; then
    die "proxy 与 admin 的 ESB_INTERNAL_TOKEN 不一致，手动重试将鉴权失败"
  fi

  web_dir="$(env_value "$web_env" "ESB_WEB_DIR")"
  web_dir="${web_dir:-${INSTALL_DIR}/web/dist}"
  [[ -f "${web_dir}/index.html" ]] || die "前端产物不存在：${web_dir}/index.html（请先 npm ci && npm run build 并部署 web/dist）"
  info "preflight 通过：EnvironmentFile 权限 600、必填变量、三进程共享路径与前端产物均已核对"
}

port_from_env() {
  local file="$1" key="$2" fallback="$3" addr port
  addr="$(env_value "$file" "$key")"
  if [[ -z "$addr" ]]; then
    printf '%s' "$fallback"
    return 0
  fi
  port="${addr##*:}"
  port="${port%\]}"
  [[ "$port" =~ ^[0-9]+$ ]] || die "$key 的端口无法解析：$addr"
  printf '%s' "$port"
}

http_status() {
  local url="$1" code
  code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 3 "$url" 2>/dev/null || true)"
  printf '%s' "${code:-000}"
}

do_check() {
  need_cmd systemctl
  need_cmd curl
  local i unit port code path ok=0 failed=0 degraded=0
  for (( i = 0; i < ${#UNITS[@]}; i++ )); do
    unit="${UNITS[$i]}"
    path="${PROBE_PATHS[$i]}"
    if ! systemctl is-active --quiet "$unit"; then
      printf 'FAIL   %s  systemd inactive\n' "$unit"
      failed=1
      continue
    fi
    port="$(port_from_env "${ENV_FILES[$i]}" "${ADDR_KEYS[$i]}" "${DEFAULT_PORTS[$i]}")"
    code="$(http_status "http://127.0.0.1:${port}${path}")"
    if [[ "$code" == "200" ]]; then
      printf 'OK     %s  %s -> HTTP 200\n' "$unit" "${path}"
      ok=$((ok + 1))
    elif [[ "$i" == 1 && "$code" == "503" ]]; then
      # esb-admin 在 MySQL 不可达时 /healthz 返回 503，按白皮书 5.5/7.1 视为降级存活
      printf 'DEGRADED %s  %s -> HTTP 503（MySQL 不可达，管理面降级存活；请核对 ESB_MYSQL_DSN 与 MySQL 状态）\n' "$unit" "${path}"
      degraded=$((degraded + 1))
    else
      printf 'FAIL   %s  %s -> HTTP %s\n' "$unit" "${path}" "$code"
      failed=1
    fi
  done
  printf 'check 汇总：OK=%d DEGRADED=%d FAIL=%s\n' "$ok" "$degraded" "$([[ $failed -eq 0 ]] && echo 0 || echo 1)"
  [[ "$failed" -eq 0 ]] || {
    printf '排查：journalctl -u openesb-proxy.service -u openesb-admin.service -u openesb-web.service -n 100 --no-pager\n' >&2
    return 1
  }
  return 0
}

do_start() {
  preflight
  systemctl start "${UNITS[@]}"
  do_check
}

do_stop() {
  need_cmd systemctl
  systemctl stop openesb-web.service openesb-admin.service openesb-proxy.service
  info "已通过 systemd 停止三个单元"
}

do_restart() {
  preflight
  systemctl restart "${UNITS[@]}"
  do_check
}

do_status() {
  need_cmd systemctl
  local unit state enabled pid failed=0
  for unit in "${UNITS[@]}"; do
    if systemctl is-active --quiet "$unit"; then state="active"; else state="$(systemctl is-active "$unit" || true)"; failed=1; fi
    enabled="$(systemctl is-enabled "$unit" 2>/dev/null || echo unknown)"
    pid="$(systemctl show -p MainPID --value "$unit" 2>/dev/null || echo 0)"
    printf '%-24s state=%-10s enabled=%-10s MainPID=%s\n' "$unit" "$state" "$enabled" "$pid"
  done
  return "$failed"
}

usage() {
  cat <<'EOF'
用法：deploy.sh {start|stop|restart|status|check}

  start    校验 EnvironmentFile 权限 600 与必填变量后，按 systemd 单元启动三进程并体检
  stop     按 systemd 单元逆序停止（web -> admin -> proxy）
  restart  重新校验后按 systemd 单元重启并体检
  status   显示三单元 active/enabled/MainPID
  check    依次探测 /healthz（admin 503 视为预期降级），不修改服务状态

可选环境变量：OPENESB_INSTALL_DIR（默认 /opt/openesb）、OPENESB_ENV_DIR（默认 /etc/openesb）
EOF
}

case "${1:-}" in
  start)   do_start ;;
  stop)    do_stop ;;
  restart) do_restart ;;
  status)  do_status ;;
  check)   do_check ;;
  *)       usage; exit 2 ;;
esac
