#!/usr/bin/env bash
# =============================================================================
# ntps-client-report.sh —— 把本机 chrony 同步状态上报给 ntpsd
#
# 为什么需要它：
#   NTP 服务端只能看到"客户端来请求过时间"，看不到"客户端自己的钟准不准"。
#   只有客户端侧把 chronyc tracking 的 offset 上报上来，"客户端同步状态"
#   才是真实可信的。500 台规模下每 5 分钟一次上报，总流量可以忽略。
#
# 用法：
#   NTPS_SERVER=http://10.0.0.10:8080 NTPS_TOKEN=xxxx ./ntps-client-report.sh
#   systemd 部署见同目录的 .service / .timer
# =============================================================================
set -euo pipefail

SERVER="${NTPS_SERVER:-http://127.0.0.1:8080}"
TOKEN="${NTPS_TOKEN:-}"
AGENT_VERSION="1.0.0"

log() { logger -t ntps-report "$*" 2>/dev/null || echo "[ntps-report] $*" >&2; }

[[ -n "$TOKEN" ]] || { log "缺少 NTPS_TOKEN，跳过上报"; exit 1; }
command -v chronyc >/dev/null 2>&1 || { log "未安装 chronyc，跳过上报"; exit 0; }

TRACK=$(chronyc tracking 2>/dev/null || true)
[[ -n "$TRACK" ]] || { log "chronyc tracking 调用失败，可能 chronyd 未运行"; exit 1; }

# 按标签取值（比 CSV 列序更稳）：返回冒号右侧内容
get() {
  printf '%s\n' "$TRACK" | awk -F: -v key="$1" '
    tolower($1) ~ tolower(key) { v=$0; sub(/^[^:]*:[ \t]*/, "", v); print v; exit }
  '
}

num() { awk -v v="$1" 'BEGIN{ if (v+0 == v+0 && v != "") printf "%.9f", v+0; else printf "0" }'; }

sysline=$(get "system time")
offset=$(printf '%s' "$sysline" | awk '{print $1+0}')
case "$sysline" in *slow*|*behind*) offset="-$offset" ;; esac

rms=$(get "rms offset" | awk '{print $1+0}')
freqline=$(get "frequency")
freq=$(printf '%s' "$freqline" | awk '{print $1+0}')
case "$freqline" in *fast*) freq="-$freq" ;; esac

stratum=$(get "stratum" | awk '{print $1+0}')
stratum=${stratum:-0}
refname=$(get "reference id" | grep -o '([^)]*)' | tr -d '()' || true)
leap=$(get "leap status")
leap=${leap:-unknown}

synced=false
if [[ "$leap" != "Not synchronised" && "$leap" != "Not synchronized" && "$stratum" -ge 1 && "$stratum" -le 15 ]]; then
  synced=true
fi

if chronyc -c sources >/dev/null 2>&1; then
  SRC=$(chronyc -c sources 2>/dev/null || true)
  total=$(printf '%s\n' "$SRC" | awk -F, 'NF>=6 { c++ } END { printf "%d", c+0 }')
  ok=$(printf '%s\n' "$SRC" | awk -F, 'NF>=6 && $6+0 > 0 { c++ } END { printf "%d", c+0 }')
else
  SRC=$(chronyc sources 2>/dev/null || true)
  total=$(printf '%s\n' "$SRC" | awk '/^[\^=]/ { c++ } END { printf "%d", c+0 }')
  ok=$(printf '%s\n' "$SRC" | awk '/^[\^=]/ { if ($5+0 > 0) c++ } END { printf "%d", c+0 }')
fi

host=$(hostname -f 2>/dev/null || hostname)
ts=$(date +%s)

BODY=$(printf '{"hostname":"%s","ts":%s,"tracking":{"offset":%s,"rms":%s,"freq":%s,"stratum":%s,"ref_name":"%s","leap":"%s","synced":%s},"sources_total":%s,"sources_ok":%s,"agent_version":"%s"}' \
  "$host" "$ts" "$(num "$offset")" "$(num "$rms")" "$(num "$freq")" "$stratum" "$refname" "$leap" "$synced" \
  "${total:-0}" "${ok:-0}" "$AGENT_VERSION")

code=$(curl -sS --max-time 6 -o /dev/null -w '%{http_code}' \
  -X POST "$SERVER/api/v1/report" \
  -H "Content-Type: application/json" \
  -H "X-NTPS-Token: $TOKEN" \
  --data-binary "$BODY" 2>/dev/null) || code="000"

if [[ "$code" != "200" ]]; then
  log "上报失败 HTTP $code（body: $BODY）"
  exit 1
fi
