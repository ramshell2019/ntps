#!/usr/bin/env bash
# ntpsd 安装脚本（Anolis OS 8.10 / RHEL 8 系）
#
# 用法:
#   sudo ./install.sh /path/to/ntpsd-linux-amd64
#   sudo NTPS_RUN_MODE=chrony ./install.sh /path/to/ntpsd-linux-amd64   # 用 chrony 账号跑（等价的低权限方案）
#   sudo NTPS_RUN_MODE=ntps   ./install.sh /path/to/ntpsd-linux-amd64   # 非特权，但看不到客户端明细
#
# 为什么默认 root：
#   chrony 把 clients / serverstats / ntpdata 列为特权命令，只允许 root 或 chrony 用户
#   通过本地 Unix socket（/var/run/chrony/chronyd.sock）执行。以普通账号 + TCP 323
#   端口调用这些命令会稳定返回 "501 Not authorised"，客户端列表就是空的。
set -euo pipefail

BIN_SRC="${1:-./ntpsd-linux-amd64}"
BIN_DST=/usr/local/bin/ntpsd
CONF_DIR=/etc/ntpsd
DATA_DIR=/var/lib/ntpsd
RUN_MODE="${NTPS_RUN_MODE:-root}"

log()  { printf '\033[32m[ntpsd]\033[0m %s\n' "$*"; }
warn() { printf '\033[33m[警告]\033[0m %s\n' "$*"; }
die()  { printf '\033[31m[错误]\033[0m %s\n' "$*" >&2; exit 1; }

[[ $(id -u) -eq 0 ]] || die "请用 root 执行（sudo ./install.sh ...）"
[[ -f "$BIN_SRC" ]] || die "找不到二进制文件: $BIN_SRC"

# 1) 依赖检查
if ! command -v chronyc >/dev/null 2>&1; then
  die "未安装 chrony。请先执行: dnf install -y chrony && systemctl enable --now chronyd"
fi
command -v systemctl >/dev/null 2>&1 || die "当前系统没有 systemd，本脚本不适用"
CHRONY_VER=$(chronyc -v 2>/dev/null | head -n1 || echo "未知")
log "检测到 $CHRONY_VER"

# 2) 运行模式（决定能否读取特权命令）
case "$RUN_MODE" in
  root)
    RUN_USER=root
    CHRONY_HOST=""
    CHRONY_PORT=0
    log "运行模式 root：经本地 socket 读取，clients/serverstats 全量可用"
    ;;
  chrony)
    id -u chrony >/dev/null 2>&1 || die "系统没有 chrony 账号（正常装了 chrony 就会有），请改用 NTPS_RUN_MODE=root"
    RUN_USER=chrony
    CHRONY_HOST=""
    CHRONY_PORT=0
    log "运行模式 chrony：以 chrony 账号读取本地 socket，低权限且 clients 可用"
    ;;
  ntps)
    RUN_USER=ntps
    CHRONY_HOST="127.0.0.1"
    CHRONY_PORT=323
    warn "运行模式 ntps（非特权）：clients/serverstats 会被拒（501），客户端列表将为空"
    warn "如需完整客户端明细，请改用 NTPS_RUN_MODE=root 或 chrony"
    ;;
  *)
    die "NTPS_RUN_MODE 只能是 root | chrony | ntps"
    ;;
esac

# 3) 安装二进制
install -m 0755 "$BIN_SRC" "$BIN_DST"
log "已安装 $BIN_DST"

# 4) 账号与目录
if [[ "$RUN_USER" == "ntps" ]]; then
  id -u "$RUN_USER" >/dev/null 2>&1 || useradd -r -s /sbin/nologin -d "$DATA_DIR" -M "$RUN_USER"
fi
install -d -m 0750 -o "$RUN_USER" -g "$RUN_USER" "$DATA_DIR"
install -d -m 0750 -o root -g "$RUN_USER" "$CONF_DIR"

# 5) 生成配置（已存在则保留）
if [[ ! -f "$CONF_DIR/config.json" ]]; then
  PASSWORD=$(head -c 18 /dev/urandom | base64 | tr -d '/+=' | head -c 16)
  HASH=$("$BIN_DST" -hash-password "$PASSWORD")
  TOKEN=$(head -c 24 /dev/urandom | base64 | tr -d '/+=' | head -c 24)
  # 探测本机第一个非 lo 的 IPv4，作为默认建议监听地址
  LAN_IP=$(ip -4 route get 1.1.1.1 2>/dev/null | awk '{for(i=1;i<=NF;i++) if($i=="src"){print $(i+1); exit}}')
  LAN_IP=${LAN_IP:-0.0.0.0}

  cat > "$CONF_DIR/config.json" <<EOF
{
  "listen": "${LAN_IP}:8080",
  "data_dir": "${DATA_DIR}",
  "chrony": {
    "bin": "/usr/bin/chronyc",
    "host": "${CHRONY_HOST}",
    "port": ${CHRONY_PORT},
    "timeout_ms": 5000,
    "conf_path": "/etc/chrony.conf",
    "collect_interval_s": 15,
    "enable_ntpdata": true
  },
  "prometheus": { "url": "", "timeout_ms": 3000 },
  "sniff": { "enabled": true, "iface": "", "keep_s": 3600 },
  "history": { "enabled": true, "interval_s": 300, "retention_days": 30, "max_shard_bytes": 2097152 },
  "local": { "retention_hours": 72, "snapshot_s": 30, "event_keep": 2000 },
  "clients": {
    "online_window_s": 600,
    "offline_after_s": 3600,
    "report_enabled": true,
    "report_token": "${TOKEN}",
    "report_history": 288
  },
  "thresholds": {
    "offset_warn_ms": 10,
    "offset_crit_ms": 50,
    "freq_warn_ppm": 50,
    "client_offset_warn_ms": 100,
    "client_offset_crit_ms": 1000
  },
  "auth": { "enabled": true, "username": "admin", "password_hash": "${HASH}", "realm": "NTPS" },
  "metrics_public": true,
  "metrics_client_detail": true,
  "readonly": false
}
EOF
  chown "root:${RUN_USER}" "$CONF_DIR/config.json"
  chmod 0640 "$CONF_DIR/config.json"
  cat <<EOF

  ┌────────────────────────────  请记录  ────────────────────────────┐
   Web 管理后台 : http://${LAN_IP}:8080/
   用户名       : admin
   初始密码     : ${PASSWORD}
   上报令牌     : ${TOKEN}
  └──────────────────────────────────────────────────────────────────┘
   （初始密码不会再次显示，请立即保存到密码管理器）

EOF
else
  log "检测到已有 $CONF_DIR/config.json，保留原配置（切换运行模式请手工改 chrony.host/port）"
fi

# 6) SELinux：给数据目录打标签（Enforcing 时必须）
if command -v getenforce >/dev/null 2>&1 && [[ "$(getenforce)" == "Enforcing" ]]; then
  if command -v semanage >/dev/null 2>&1; then
    semanage fcontext -a -t var_lib_t "${DATA_DIR}(/.*)?" 2>/dev/null || true
    restorecon -R "$DATA_DIR" || true
    log "已为 $DATA_DIR 设置 SELinux 上下文"
  else
    chcon -Rt var_lib_t "$DATA_DIR" || true
    warn "未安装 policycoreutils-python-utils，已用 chcon 临时打标；重启后可能失效"
  fi
fi

# 7) systemd 单元
# 权限说明：读 chronyd 靠 uid 校验（root / chrony），旁路抓包靠 CAP_NET_RAW（见下方 sed）。
cat > /etc/systemd/system/ntpsd.service <<EOF
[Unit]
Description=NTP Server Observability Daemon (chrony exporter + web console)
Documentation=file:///opt/ntps/docs
After=network-online.target chronyd.service
Wants=network-online.target chronyd.service

[Service]
Type=simple
User=${RUN_USER}
Group=${RUN_USER}
ExecStart=${BIN_DST} -config ${CONF_DIR}/config.json
Restart=always
RestartSec=3
LimitNOFILE=4096
NoNewPrivileges=true
PrivateTmp=true
ProtectHome=true
ProtectSystem=full
ReadWritePaths=${DATA_DIR}
StandardOutput=journal
StandardError=journal
SyslogIdentifier=ntpsd

[Install]
WantedBy=multi-user.target
EOF

# 能力边界（两个都要，缺一个就有一路数据看不到）：
#   1) CAP_NET_RAW        —— 旁路抓包走 AF_PACKET，清空后即便 uid=0 也 EPERM（已实测）。
#   2) CAP_DAC_OVERRIDE   —— root 模式专用：/run/chrony/chronyd.sock 是 0755 chrony:chrony，
#      root 能写它靠的正是这个能力；bounding set 里去掉后 chronyc 会稳定 501，
#      表现就是"客户端表 0 台、请求数很小、同步历史几乎没数据"。
#      以 chrony 账号运行时不需要（socket 属主就是 chrony）。
if [[ "${RUN_USER}" == "root" ]]; then
  CAPS="CAP_NET_RAW CAP_DAC_OVERRIDE"
else
  CAPS="CAP_NET_RAW"
fi
sed -i "/^NoNewPrivileges=/a CapabilityBoundingSet=${CAPS}\nAmbientCapabilities=CAP_NET_RAW" /etc/systemd/system/ntpsd.service
log "capability: CapabilityBoundingSet=${CAPS} + AmbientCapabilities=CAP_NET_RAW"

systemctl daemon-reload
systemctl enable --now ntpsd.service
sleep 2

# 8) chrony 侧的关键配置自检（不改用户配置，只提示）
CONF=/etc/chrony.conf
if [[ -f "$CONF" ]]; then
  grep -qE '^[[:space:]]*logdir' "$CONF" || \
    warn "chrony.conf 缺少 logdir：建议加上 logdir /var/log/chrony（上游日志与排障都要它）"
  grep -qE '^[[:space:]]*noclientlog' "$CONF" && \
    warn "chrony.conf 里有 noclientlog：会关闭 chronyd 内存里的客户端表，导致 chronyc clients 永远是空的，请删掉这一行"
  grep -qE '^[[:space:]]*clientlog[[:space:]]*$' "$CONF" && \
    warn "chrony.conf 里有 clientlog 这一行：chrony 没有这个指令，会导致 chronyd 启动失败（Invalid directive），请删掉"
  if [[ "$RUN_MODE" == "ntps" ]] && ! grep -qE '^[[:space:]]*cmdport' "$CONF"; then
    warn "ntps 模式需要 cmdport 323 才能连 chronyd，否则只能用 root/chrony 模式"
  fi
fi

# 9) 特权命令自检：直接判断客户端明细到底能不能拿到
if [[ "$RUN_USER" == "root" ]]; then
  probe=$(chronyc clients 2>&1 || true)
else
  probe=$(runuser -u "$RUN_USER" -- chronyc clients 2>&1 || true)
fi
if grep -q '501 Not authorised' <<<"$probe"; then
  warn "以 $RUN_USER 执行 chronyc clients 仍被拒绝（501）：客户端列表将为空（chrony 3.x/4.x 没有文件级兜底）"
  warn "请改用 NTPS_RUN_MODE=root 重新安装，或手工把 systemd 单元 User= 改为 root"
else
  log "chronyc clients 自检通过（运行用户 $RUN_USER），客户端明细可用"
fi

# 10) 防火墙
PORT=$(sed -n 's/.*"listen"[^:]*: *"[^:]*:\([0-9]*\)".*/\1/p' "$CONF_DIR/config.json" | head -n1)
PORT=${PORT:-8080}
if command -v firewall-cmd >/dev/null 2>&1 && systemctl is-active --quiet firewalld; then
  firewall-cmd --permanent --add-port=${PORT}/tcp >/dev/null 2>&1 || true
  firewall-cmd --reload >/dev/null 2>&1 || true
  log "已尝试在 firewalld 放行 ${PORT}/tcp（如失败请手工执行 firewall-cmd --add-port=${PORT}/tcp）"
fi

# 11) 健康检查
if systemctl is-active --quiet ntpsd; then
  log "ntpsd 已启动，健康检查: $(curl -s --max-time 3 http://127.0.0.1:${PORT}/healthz || echo '（首次采集尚未完成）')"
else
  warn "ntpsd 未正常运行，请执行: journalctl -u ntpsd -n 50 --no-pager"
fi

cat <<'EOF'

后续步骤：
  1. 按需修改 /etc/chrony.conf：参考 deploy/chrony.conf.example（关键是有 logdir，且不要 noclientlog）
  2. systemctl restart chronyd，再 systemctl restart ntpsd
  3. Prometheus 增加抓取任务（见 deploy/prometheus/ntps-scrape.yml）
  4. 客户端如需精确偏差，部署 deploy/client/ntps-client-report.sh + systemd timer
  5. 打开 Web 后如果客户端页顶部出现"chronyc clients 不可用"提示，按提示改运行用户
EOF
