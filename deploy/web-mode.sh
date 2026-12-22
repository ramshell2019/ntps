#!/usr/bin/env bash
# 切换 Web 访问模式（是否要密码登录 / 是否允许任何写操作）。
#
# 用法：
#   sudo bash deploy/web-mode.sh                    # 只显示当前模式，不改
#   sudo bash deploy/web-mode.sh ro                 # 免登录 + 只读（推荐给"只给看"的机器）
#   sudo bash deploy/web-mode.sh ro-auth            # 保留密码登录 + 只读
#   sudo bash deploy/web-mode.sh rw                 # 免登录 + 允许客户端上报（原来的默认）
#   sudo bash deploy/web-mode.sh rw-auth            # 密码登录 + 允许客户端上报
#
# 只读由两部分共同保证：
#   1) 服务端：config 里 "readonly": true —— 除 GET/HEAD 外全部 403（含 /api/v1/report）；
#   2) 界面本身：没有任何编辑类控件，唯一的写接口就是客户端时间上报。
set -Eeuo pipefail

MODE="${1:-}"
CONF=/etc/ntpsd/config.json

log()  { printf '\033[32m[mode]\033[0m %s\n' "$*"; }
die()  { printf '\033[31m[fail]\033[0m %s\n' "$*" >&2; exit 1; }

[[ $(id -u) -eq 0 ]] || die "请用 root 执行"
[[ -f "$CONF" ]] || die "没找到 $CONF"

show() {
  python3 - "$CONF" <<'PY'
import json,sys
d=json.load(open(sys.argv[1]))
a=d.get('auth',{}); ro=d.get('readonly',False); rp=d.get('clients',{}).get('report_enabled',True)
print('当前：登录=%s 只读=%s 客户端上报=%s' % (
    '开' if a.get('enabled') else '关',
    '是（非 GET 一律 403）' if ro else '否',
    '开' if rp else '关'))
PY
}

if [[ -z "$MODE" ]]; then
  show
  echo
  echo "可选：ro（免登录只读）| ro-auth（密码+只读）| rw（免登录可上报）| rw-auth（密码+可上报）"
  exit 0
fi

case "$MODE" in
  ro)      AUTH=false; RO=true;  ;;
  ro-auth) AUTH=true;  RO=true;  ;;
  rw)      AUTH=false; RO=false; ;;
  rw-auth) AUTH=true;  RO=false; ;;
  *) die "参数只能是 ro | ro-auth | rw | rw-auth" ;;
esac

python3 - "$CONF" "$AUTH" "$RO" <<'PY'
import json,sys,os
path, auth, ro = sys.argv[1], sys.argv[2]=='true', sys.argv[3]=='true'
d=json.load(open(path))
d.setdefault('auth',{})['enabled']=auth
d['readonly']=ro
if ro:
    # 只读时顺手关掉客户端上报入口，避免"看着是只读、实际还能写数据"
    d.setdefault('clients',{})['report_enabled']=False
json.dump(d,open(path,'w'),ensure_ascii=False,indent=2)
open(path,'a').write('\n')
os.chmod(path,0o640)
PY

systemctl restart ntpsd
sleep 3
systemctl is-active --quiet ntpsd || die "重启后服务未起来：journalctl -u ntpsd -n 30 --no-pager"

show
LISTEN=$(python3 -c "import json;print(json.load(open('$CONF')).get('listen',''))")
BASE="http://${LISTEN:-127.0.0.1:8080}"
echo
log "验证：GET /healthz → $(curl -s -o /dev/null -w '%{http_code}' --max-time 5 "$BASE/healthz")"
log "验证：POST /api/v1/report → $(curl -s -o /dev/null -w '%{http_code}' -X POST --max-time 5 "$BASE/api/v1/report")  （只读模式下期望 403）"
log "完成。浏览器打开 $BASE/"
