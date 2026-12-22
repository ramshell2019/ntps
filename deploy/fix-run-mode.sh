#!/usr/bin/env bash
# 切换已安装 ntpsd 的运行模式（修 "501 Not authorised" 最快的一条路）
#
# 用法：
#   sudo ./fix-run-mode.sh                # 查看当前状态并给出建议，不做修改
#   sudo ./fix-run-mode.sh root           # 改为 root 运行（推荐，clients 全量可用）
#   sudo ./fix-run-mode.sh chrony         # 改为 chrony 账号运行（低权限等价方案）
#   sudo ./fix-run-mode.sh ntps           # 改为非特权（clients 会被拒，仅 tracking/sources）
set -euo pipefail

MODE="${1:-}"
UNIT=/etc/systemd/system/ntpsd.service
CONF=/etc/ntpsd/config.json
BIN=/usr/local/bin/ntpsd

log()  { printf '\033[32m[fix]\033[0m %s\n' "$*"; }
warn() { printf '\033[33m[警告]\033[0m %s\n' "$*"; }
die()  { printf '\033[31m[错误]\033[0m %s\n' "$*" >&2; exit 1; }

[[ $(id -u) -eq 0 ]] || die "请用 root 执行"
[[ -f "$UNIT" ]] || die "没找到 $UNIT，请先用 install.sh 安装"

cur_user=$(sed -n 's/^User=//p' "$UNIT" | head -n1)

# 用 setpriv 模拟 unit 的能力边界再测，否则以 root shell 直跑永远成功、看不出问题
probe() {
  local u="$1"
  if [[ "$u" == "root" ]]; then
    setpriv --bounding-set=-all,+net_raw --inh-caps=-all,+net_raw \
      chronyc clients 2>&1 | tail -2
  else
    runuser -u "$u" -- chronyc clients 2>&1 | tail -2
  fi
}

if [[ -z "$MODE" ]]; then
  echo "当前运行用户: ${cur_user:-未知}"
  echo "当前采集通道: $(python3 -c "import json;c=json.load(open('$CONF'))['chrony'];print('本地 socket' if not c['host'] else c['host']+':'+str(c['port']))" 2>/dev/null || echo '读取配置失败')"
  echo "--- chronyc clients 实测（运行用户 ${cur_user}）---"
  probe "${cur_user}" || true
  echo "-----------------------------------------------"
  echo "如出现 501 Not authorised，执行: sudo $0 root"
  exit 0
fi

case "$MODE" in
  root)   NEW_USER=root;  HOST="";           PORT=0 ;;
  chrony) NEW_USER=chrony; HOST="";          PORT=0 ;;
  ntps)   NEW_USER=ntps;  HOST="127.0.0.1";  PORT=323 ;;
  *) die "参数只能是 root | chrony | ntps" ;;
esac

if [[ "$NEW_USER" != "root" ]] && ! id -u "$NEW_USER" >/dev/null 2>&1; then
  [[ "$NEW_USER" == "ntps" ]] || die "系统没有 $NEW_USER 账号"
  useradd -r -s /sbin/nologin -d /var/lib/ntpsd -M ntps
fi

log "切换运行用户: ${cur_user:-?} -> $NEW_USER"
sed -i "s/^User=.*/User=$NEW_USER/; s/^Group=.*/Group=$NEW_USER/" "$UNIT"

# 能力边界：CAP_NET_RAW 给旁路抓包；root 模式再加 CAP_DAC_OVERRIDE，
# 否则 root 写不了 0755 chrony:chrony 的 /run/chrony/chronyd.sock，chronyc 会 501
# （症状：客户端 0 台、请求数很小、同步历史几乎没有数据）。
if [[ "$NEW_USER" == "root" ]]; then
  CAPS="CAP_NET_RAW CAP_DAC_OVERRIDE"
else
  CAPS="CAP_NET_RAW"
fi
if grep -q '^CapabilityBoundingSet=' "$UNIT"; then
  sed -i "s/^CapabilityBoundingSet=.*/CapabilityBoundingSet=${CAPS}/" "$UNIT"
else
  sed -i "/^NoNewPrivileges=/a CapabilityBoundingSet=${CAPS}" "$UNIT"
fi
if grep -q '^AmbientCapabilities=' "$UNIT"; then
  sed -i 's/^AmbientCapabilities=.*/AmbientCapabilities=CAP_NET_RAW/' "$UNIT"
else
  sed -i "/^CapabilityBoundingSet=${CAPS}/a AmbientCapabilities=CAP_NET_RAW" "$UNIT"
fi
log "capability: CapabilityBoundingSet=${CAPS} + AmbientCapabilities=CAP_NET_RAW"

# 数据目录属主跟着走
chown -R "$NEW_USER:$NEW_USER" /var/lib/ntpsd 2>/dev/null || true
chgrp "$NEW_USER" "$CONF" 2>/dev/null || true

# 采集通道：本地 socket 还是 TCP
python3 - "$CONF" "$HOST" "$PORT" <<'PY'
import json, sys
path, host, port = sys.argv[1], sys.argv[2], int(sys.argv[3])
c = json.load(open(path))
c['chrony']['host'] = host
c['chrony']['port'] = port
json.dump(c, open(path, 'w'), indent=2, ensure_ascii=False)
PY
log "采集通道: $([[ -z "$HOST" ]] && echo '本地 socket' || echo "$HOST:$PORT")"

systemctl daemon-reload
systemctl restart ntpsd
sleep 3

if systemctl is-active --quiet ntpsd; then
  log "ntpsd 已重启"
else
  die "ntpsd 启动失败，请看 journalctl -u ntpsd -n 50 --no-pager"
fi

echo "--- 复测 chronyc clients（$NEW_USER）---"
out=$(probe "$NEW_USER" || true)
echo "$out"
if grep -q '501 Not authorised' <<<"$out"; then
  warn "仍被拒绝：请检查 /var/run/chrony/chronyd.sock 是否存在、目录属主是否正确"
else
  log "客户端明细可用"
fi

echo "--- 页面侧确认 ---"
curl -s --max-time 3 "http://127.0.0.1:$(python3 -c "import json;print(json.load(open('$CONF'))['listen'].split(':')[-1])" 2>/dev/null || echo 8080)/metrics" \
  | grep -E '^ntps_(chrony_clients_available|sniff_up)' || true

cat <<'TIP'

说明：ntps_chrony_clients_available=1 表示 chronyc 全量可用；
      ntps_sniff_up=1 表示旁路抓包正常（不依赖 chronyc 特权，可独立提供客户端偏差估计）。
      若两者都是 0，客户端页会显示空表并给出提示。
TIP
