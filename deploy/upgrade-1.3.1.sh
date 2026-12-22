#!/usr/bin/env bash
# 从 1.0.x ~ 1.3.0 原地升级到 1.3.1，并做自检。
# 用法：以 root 在解压后的包目录执行  bash deploy/upgrade-1.3.1.sh [二进制路径]
#   默认二进制路径：./dist/ntpsd-linux-amd64
#
# 1.3.1 修的是 1.2.1/1.3.0 的一个真问题：unit 把 CapabilityBoundingSet 收成只剩
# CAP_NET_RAW 后，root 也失去了 CAP_DAC_OVERRIDE，写不了 0755 chrony:chrony 的
# /run/chrony/chronyd.sock → chronyc 稳定 501 → 客户端表 0 台、请求数很小、
# 同步历史几乎没数据。本脚本按运行用户补齐能力（root 加 CAP_DAC_OVERRIDE）。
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

# 2) 能力：按运行用户补齐（见文件头说明）
RUN_USER=$(sed -n 's/^User=//p' "$UNIT" | head -n1); RUN_USER=${RUN_USER:-root}
if [[ "$RUN_USER" == "root" ]]; then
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
log "运行用户 ${RUN_USER}；capability: CapabilityBoundingSet=${CAPS} + AmbientCapabilities=CAP_NET_RAW"

# 3) 配置：删废弃 client_log，补 sniff / history 段，补齐 chrony.host/port 语义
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
if ch.get('port')==323 and ch.get('host') in ('127.0.0.1','localhost','::1'):
    ch['host']=''; ch['port']=0; changed.append('chrony 改回本地 unix socket（TCP 323 会被 chronyd 判 501）')
sn=d.get('sniff')
if not isinstance(sn,dict):
    d['sniff']={'enabled':True,'iface':'','keep_s':3600}; changed.append('新增 sniff 段（enabled=true）')
else:
    if sn.get('enabled') is not True:
        sn['enabled']=True; changed.append('sniff.enabled 置为 true')
    sn.setdefault('iface',''); sn.setdefault('keep_s',3600)
hi=d.get('history')
if not isinstance(hi,dict):
    d['history']={'enabled':True,'interval_s':300,'retention_days':30,'max_shard_bytes':2097152}
    changed.append('新增 history 段（本地同步历史，5 分钟一点、保留 30 天）')
else:
    hi.setdefault('enabled',True)
    hi.setdefault('interval_s',300)
    hi.setdefault('retention_days',30)
    hi.setdefault('max_shard_bytes',2097152)
json.dump(d,open(p,'w'),ensure_ascii=False,indent=2)
open(p,'a').write('\n')
print('配置调整：' + ('；'.join(changed) if changed else '无需调整'))
PY
  chown root:"$RUN_USER" "$CONF"; chmod 0640 "$CONF"
else
  warn "未找到 $CONF，跳过配置调整（首次安装请用 install.sh）"
fi

# 4) 数据目录
mkdir -p "$DATA/history"
chown -R "$RUN_USER":"$RUN_USER" "$DATA"
chmod 0750 "$DATA"
log "已准备 $DATA/history（属主 $RUN_USER）"

# 5) 启动 + 自检
systemctl daemon-reload
systemctl enable --now ntpsd.service
sleep 8

systemctl is-active --quiet ntpsd.service || { journalctl -u ntpsd -n 30 --no-pager; die "服务未起来"; }

LISTEN=$(sed -n 's/.*"listen"[^:]*: *"\([^"]*\)".*/\1/p' "$CONF" | head -n1)
BASE="http://${LISTEN:-127.0.0.1:8080}"

echo
log "服务已启动，版本：$("$BIN_DST" -version)"
echo "---- 进程能力（期望含 bit 13=CAP_NET_RAW；root 模式还应含 CAP_DAC_OVERRIDE）----"
grep -E '^Cap(Eff|Bnd):' /proc/$(pgrep -x ntpsd | head -n1)/status || warn "读不到进程能力"

echo "---- 指标自检（$BASE/metrics）----"
curl -fsS --max-time 5 "$BASE/metrics" 2>/dev/null \
  | grep -E '^ntps_(up|chrony_clients_available|clients_total|clients_online|sniff_up|sniff_clients|upstream_sync_state)' \
  || warn "指标取不到：确认 listen 地址、防火墙，以及 curl 必须写完整 URL（不能是 :8080/metrics）"

if curl -fsS --max-time 5 "$BASE/metrics" 2>/dev/null | grep -q '^ntps_chrony_clients_available 1'; then
  log "chronyc clients 可用，客户端台账会正常填充"
else
  warn "chronyc clients 仍不可用（501）：确认 chrony.host=\"\" / port=0；root 模式需 CAP_DAC_OVERRIDE；也可直接 sudo bash deploy/fix-run-mode.sh chrony"
fi
if curl -fsS --max-time 5 "$BASE/metrics" 2>/dev/null | grep -q '^ntps_sniff_up 1'; then
  log "旁路抓包已生效"
else
  warn "旁路抓包未生效：journalctl -u ntpsd | grep -i sniff（多为 CAP_NET_RAW 或网卡名问题）"
fi

echo "---- 同步历史自检 ----"
if [[ -d "$DATA/history" ]]; then
  N=$(find "$DATA/history" -name '*.jsonl' 2>/dev/null | wc -l | tr -d ' ')
  D=$(du -sh "$DATA/history" 2>/dev/null | awk '{print $1}')
  log "history 目录：$N 个文件，占用 ${D:-0}（首个点在一个采集周期后出现）"
  find "$DATA/history" -name '*.jsonl' 2>/dev/null | head -n 3
else
  warn "history 目录不存在：检查 data_dir 与 history.enabled"
fi

echo
log "完成。浏览器打开 $BASE/ ，客户端页点任意一台即可看到“同步历史”"
log "回滚：cp -a /root/ntpsd.service.$STAMP.bak $UNIT && cp -a /root/config.json.$STAMP.bak $CONF && systemctl daemon-reload && systemctl restart ntpsd"
