#!/usr/bin/env bash
# 从 1.0.x / 1.1.x 原地升级到 1.2.1（保留现有配置，只补必需项），并做自检。
# 用法：以 root 在解压后的包目录执行  bash deploy/upgrade-1.2.1.sh [二进制路径]
#   默认二进制路径：./dist/ntpsd-linux-amd64
set -Eeuo pipefail

BIN_SRC="${1:-./dist/ntpsd-linux-amd64}"
BIN_DST=/usr/local/bin/ntpsd
UNIT=/etc/systemd/system/ntpsd.service
CONF=/etc/ntpsd/config.json
DATA=/var/lib/ntpsd
STAMP=$(date +%Y%m%d-%H%M%S)

log()  { printf '\033[32m[upgrade]\033[0m %s\n' "$*"; }
warn() { printf '\033[33m[warn]\033[0m %s\n' "$*"; }
die()  { printf '\033[31m[fail]\033[0m %s\n' "$*"; exit 1; }

[[ $(id -u) -eq 0 ]] || die "请用 root 执行"
[[ -f "$BIN_SRC" ]] || die "找不到二进制：$BIN_SRC（在解压目录里执行，或把路径作为第一个参数传进来）"
[[ -f "$UNIT" ]] || die "未安装 ntpsd.service，新装请直接跑 install.sh"

# 1) 备份 + 停旧进程
cp -a "$UNIT" "/root/ntpsd.service.$STAMP.bak"
[[ -f "$CONF" ]] && cp -a "$CONF" "/root/config.json.$STAMP.bak"
log "已备份：/root/ntpsd.service.$STAMP.bak /root/config.json.$STAMP.bak"

systemctl stop ntpsd.service 2>/dev/null || true
install -m 0755 "$BIN_SRC" "$BIN_DST"
log "二进制已替换：$("$BIN_DST" -version 2>/dev/null || echo '版本未知')"

# 2) 能力：两种模式都只留 CAP_NET_RAW（旁路抓包必需，清空后即便 root 也 EPERM）
if grep -q '^CapabilityBoundingSet=' "$UNIT"; then
  sed -i 's/^CapabilityBoundingSet=.*/CapabilityBoundingSet=CAP_NET_RAW/' "$UNIT"
else
  sed -i '/^NoNewPrivileges=/a CapabilityBoundingSet=CAP_NET_RAW' "$UNIT"
fi
if grep -q '^AmbientCapabilities=' "$UNIT"; then
  sed -i 's/^AmbientCapabilities=.*/AmbientCapabilities=CAP_NET_RAW/' "$UNIT"
else
  sed -i '/^CapabilityBoundingSet=CAP_NET_RAW/a AmbientCapabilities=CAP_NET_RAW' "$UNIT"
fi
log "能力已设为 CAP_NET_RAW + AmbientCapabilities=CAP_NET_RAW"

# 3) 配置：删废弃的 client_log，补 sniff 段，补齐 chrony.host/port 语义
if [[ -f "$CONF" ]]; then
  python3 - "$CONF" <<'PY'
import json,sys,collections
p=sys.argv[1]
d=json.load(open(p),object_pairs_hook=collections.OrderedDict)
changed=[]
if 'client_log' in d:
    d.pop('client_log'); changed.append('删除废弃字段 client_log')
ch=d.setdefault('chrony',{})
if ch.get('host') in (None,''):
    ch['host']=''
if ch.get('port') in (None,):
    ch['port']=0
if ch.get('port')==323:
    ch['host']=''; ch['port']=0; changed.append('chrony 改回本地 unix socket（TCP 323 会被 chronyd 判 501）')
sn=d.get('sniff')
if not isinstance(sn,dict):
    d['sniff']={'enabled':True,'iface':'','keep_s':3600}; changed.append('新增 sniff 段（enabled=true）')
else:
    if sn.get('enabled') is not True:
        sn['enabled']=True; changed.append('sniff.enabled 置为 true')
    sn.setdefault('iface',''); sn.setdefault('keep_s',3600)
json.dump(d,open(p,'w'),ensure_ascii=False,indent=2)
open(p,'a').write('\n')
print('配置调整：' + ('；'.join(changed) if changed else '无需调整'))
PY
  chown root:root "$CONF"; chmod 0640 "$CONF"
else
  warn "未找到 $CONF，跳过配置调整（首次安装请用 install.sh）"
fi

# 4) 启动 + 自检
systemctl daemon-reload
systemctl enable --now ntpsd.service
sleep 6

systemctl is-active --quiet ntpsd.service || { journalctl -u ntpsd -n 30 --no-pager; die "服务未起来"; }

LISTEN=$(sed -n 's/.*"listen"[^:]*: *"\([^"]*\)".*/\1/p' "$CONF" | head -n1)
BASE="http://${LISTEN:-127.0.0.1:8080}"

echo
log "服务已启动，版本：$("$BIN_DST" -version)"
echo "---- 指标自检（$BASE/metrics）----"
curl -fsS --max-time 5 "$BASE/metrics" 2>/dev/null | grep -E '^ntps_(up|chrony_clients_available|clients_total|clients_online|sniff_up|sniff_clients|upstream_sync_state)' || warn "指标取不到，检查 listen 与防火墙"
echo "---- 客户端能力 ----"
if curl -fsS --max-time 5 "$BASE/metrics" 2>/dev/null | grep -q '^ntps_chrony_clients_available 1'; then
  log "chronyc clients 可用，客户端台账会正常填充"
else
  warn "chronyc clients 不可用：确认 chrony.host=\"\" / port=0，且服务以 root 或 chrony 用户运行"
fi
if curl -fsS --max-time 5 "$BASE/metrics" 2>/dev/null | grep -q '^ntps_sniff_up 1'; then
  log "旁路抓包已生效（无需客户端 agent 也能看到偏差估计）"
else
  warn "旁路抓包未生效：journalctl -u ntpsd | grep -i sniff（多为 CAP_NET_RAW 或网卡名问题）"
fi

echo
log "完成。浏览器打开 $BASE/ ；API 若开了鉴权，curl 需加 -u admin:<安装时打印的密码>"
log "回滚：cp -a /root/ntpsd.service.$STAMP.bak $UNIT && cp -a /root/config.json.$STAMP.bak $CONF && systemctl daemon-reload && systemctl restart ntpsd"
