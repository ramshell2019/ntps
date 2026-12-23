/* NTP 服务监控台前端：纯原生 JS，无外部依赖，可在完全离线的内网运行 */

const $ = (sel, root = document) => root.querySelector(sel);
const $$ = (sel, root = document) => Array.from(root.querySelectorAll(sel));

const state = {
  tab: 'overview',
  auto: true,
  timer: null,
  clients: { page: 1, size: 50, q: '', status: 'all', sort: 'addr', total: 0 },
  evKind: '',
  cliDays: 1,
  histShow: 60,
};

/* ---------------- 基础工具 ---------------- */

const esc = (s) =>
  String(s == null ? '' : s).replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));

const fmt = {
  // 秒 -> 带符号的偏差文本
  offset(sec) {
    if (sec == null || isNaN(sec)) return '—';
    const us = sec * 1e6;
    if (Math.abs(us) < 1000) return (us >= 0 ? '+' : '') + us.toFixed(1) + ' µs';
    const ms = sec * 1e3;
    if (Math.abs(ms) < 1000) return (ms >= 0 ? '+' : '') + ms.toFixed(3) + ' ms';
    return (sec >= 0 ? '+' : '') + sec.toFixed(3) + ' s';
  },
  ms(sec, digits = 3) {
    if (sec == null || isNaN(sec)) return '—';
    return (sec * 1e3).toFixed(digits) + ' ms';
  },
  ppm(v, digits = 2) {
    if (v == null || isNaN(v)) return '—';
    return (v >= 0 ? '+' : '') + v.toFixed(digits) + ' ppm';
  },
  num(n) {
    if (n == null) return '—';
    return Number(n).toLocaleString('en-US');
  },
  rate(v) {
    if (v == null || isNaN(v)) return '—';
    return v >= 100 ? v.toFixed(0) + ' pkt/s' : v.toFixed(1) + ' pkt/s';
  },
  dur(sec) {
    if (sec == null || sec < 0) return '—';
    if (sec < 60) return sec + ' 秒';
    if (sec < 3600) return Math.floor(sec / 60) + ' 分 ' + (sec % 60) + ' 秒';
    if (sec < 86400) return Math.floor(sec / 3600) + ' 时 ' + Math.floor((sec % 3600) / 60) + ' 分';
    return Math.floor(sec / 86400) + ' 天 ' + Math.floor((sec % 86400) / 3600) + ' 时';
  },
  time(ts) {
    if (!ts) return '—';
    const d = new Date(ts * 1000);
    const p = (n) => String(n).padStart(2, '0');
    return `${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`;
  },
  clock(ts) {
    const d = new Date(ts * 1000);
    const p = (n) => String(n).padStart(2, '0');
    return `${p(d.getHours())}:${p(d.getMinutes())}`;
  },
  hms(ts) {
    const d = new Date(ts * 1000);
    const p = (n) => String(n).padStart(2, '0');
    return `${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`;
  },
};

async function api(path, opts) {
  const res = await fetch(path, Object.assign({ headers: { Accept: 'application/json' } }, opts));
  if (res.status === 401) throw new Error('未授权：请刷新页面并重新输入用户名密码');
  if (!res.ok) throw new Error(`${path} 返回 ${res.status}`);
  return res.json();
}

/* ---------------- SVG 折线图 ---------------- */

function drawChart(el, points, opt = {}) {
  if (!points || points.length < 2) {
    el.innerHTML = '<div class="empty">暂无足够数据（刚启动或采集异常）</div>';
    return;
  }
  const W = 600, H = 190;
  const pad = { l: 56, r: 10, t: 12, b: 24 };
  const scale = opt.scale || 1;
  const ys = points.map((p) => p.v * scale);
  const xs = points.map((p) => p.t);
  let min = Math.min(...ys), max = Math.max(...ys);
  if (opt.zeroLine !== false) { min = Math.min(min, 0); max = Math.max(max, 0); }
  if (min === max) { min -= 1; max += 1; }
  const span = max - min;
  min -= span * 0.12; max += span * 0.12;

  const px = (t) => pad.l + ((t - xs[0]) / ((xs[xs.length - 1] - xs[0]) || 1)) * (W - pad.l - pad.r);
  const py = (v) => pad.t + (1 - (v - min) / (max - min)) * (H - pad.t - pad.b);

  let grid = '';
  for (let i = 0; i <= 4; i++) {
    const v = min + ((max - min) * i) / 4;
    const y = py(v).toFixed(1);
    grid += `<line class="grid-line" x1="${pad.l}" y1="${y}" x2="${W - pad.r}" y2="${y}"/>`;
    grid += `<text x="${pad.l - 8}" y="${Number(y) + 3}" text-anchor="end">${opt.fmtY ? opt.fmtY(v) : v.toFixed(2)}</text>`;
  }
  const zero = min <= 0 && max >= 0 ? `<line class="axis" x1="${pad.l}" y1="${py(0).toFixed(1)}" x2="${W - pad.r}" y2="${py(0).toFixed(1)}"/>` : '';

  let line = '';
  points.forEach((p, i) => {
    line += (i === 0 ? 'M' : 'L') + px(p.t).toFixed(1) + ' ' + py(p.v * scale).toFixed(1) + ' ';
  });
  const area = `${line}L${px(xs[xs.length - 1]).toFixed(1)} ${py(Math.max(min, 0)).toFixed(1)} L${px(xs[0]).toFixed(1)} ${py(Math.max(min, 0)).toFixed(1)} Z`;

  const ticks = 4;
  const spanSec = xs[xs.length - 1] - xs[0];
  const labelOf = spanSec < 7200 ? fmt.hms : fmt.clock;
  let xlabels = '';
  for (let i = 0; i <= ticks; i++) {
    const idx = Math.min(points.length - 1, Math.round((points.length - 1) * (i / ticks)));
    const x = px(points[idx].t).toFixed(1);
    xlabels += `<text x="${x}" y="${H - 6}" text-anchor="middle">${labelOf(points[idx].t)}</text>`;
  }

  const colorClass = opt.color === 'blue' ? 'line-blue' : 'line';
  const areaClass = opt.color === 'blue' ? 'area-blue' : 'area';

  el.innerHTML = `<svg viewBox="0 0 ${W} ${H}" preserveAspectRatio="none">
    ${grid}${zero}
    <path class="${areaClass}" d="${area}"/>
    <path class="${colorClass}" d="${line}"/>
    ${xlabels}
  </svg>`;
}

/* ---------------- 概览 ---------------- */

// 时钟条：显示的是"服务端时间"（即 NTP 服务器自己的时钟），不是浏览器时钟。
// 每次取到 /api/v1/overview 的 now 就重新校一次偏移，抵消浏览器与本机的时间差。
const clock = { offsetMs: 0, synced: false, timer: null, lastSec: -1 };
const WEEK_CN = ['星期日', '星期一', '星期二', '星期三', '星期四', '星期五', '星期六'];

function serverNowMs() {
  return Date.now() + (clock.synced ? clock.offsetMs : 0);
}

function pad2(n) {
  return String(n).padStart(2, '0');
}

function buildClockTicks() {
  const g = document.getElementById('cfTicks');
  if (!g || g.childElementCount) return;
  let html = '';
  for (let i = 0; i < 60; i++) {
    const major = i % 5 === 0;
    const a = ((i * 6) * Math.PI) / 180;
    const r1 = major ? 34 : 37;
    const r2 = 41;
    const x1 = 50 + r1 * Math.sin(a);
    const y1 = 50 - r1 * Math.cos(a);
    const x2 = 50 + r2 * Math.sin(a);
    const y2 = 50 - r2 * Math.cos(a);
    html += `<line class="${major ? 'major' : ''}" x1="${x1.toFixed(1)}" y1="${y1.toFixed(1)}" x2="${x2.toFixed(1)}" y2="${y2.toFixed(1)}"/>`;
  }
  g.innerHTML = html;
}

// 毫秒位每 40ms 刷一次；日期、UTC、时区只在秒变化时重写，避免无谓的 DOM 写。
function tickClock() {
  const hms = document.getElementById('clockHMS');
  if (!hms) return; // 不在概览页
  buildClockTicks();

  const now = new Date(serverNowMs());
  const ms = now.getMilliseconds();
  hms.textContent = `${pad2(now.getHours())}:${pad2(now.getMinutes())}:${pad2(now.getSeconds())}`;
  const msEl = document.getElementById('clockMs');
  if (msEl) msEl.textContent = '.' + String(ms).padStart(3, '0');

  const sec = now.getSeconds();
  if (sec !== clock.lastSec) {
    clock.lastSec = sec;
    document.getElementById('clockDate').textContent =
      `${now.getFullYear()}-${pad2(now.getMonth() + 1)}-${pad2(now.getDate())} ${WEEK_CN[now.getDay()]}`;
    document.getElementById('clockUTC').textContent =
      `${now.toISOString().slice(0, 10)} ${now.toISOString().slice(11, 19)}`;

    const offMin = -now.getTimezoneOffset();
    const sign = offMin >= 0 ? '+' : '-';
    const abs = Math.abs(offMin);
    const zone = Intl.DateTimeFormat().resolvedOptions().timeZone || '本机时区';
    document.getElementById('clockZone').textContent =
      `${zone} UTC${sign}${pad2(Math.floor(abs / 60))}:${pad2(abs % 60)}`;

    document.getElementById('clockBase').textContent = clock.synced
      ? `服务端时钟 ${clock.offsetMs >= 0 ? '+' : ''}${clock.offsetMs.toFixed(0)} ms`
      : '浏览器本地时钟';
  }

  const secF = now.getSeconds() + ms / 1000;
  const min = now.getMinutes() + secF / 60;
  const hr = (now.getHours() % 12) + min / 60;
  document.getElementById('cfSec').setAttribute('transform', `rotate(${(secF * 6).toFixed(2)} 50 50)`);
  document.getElementById('cfMin').setAttribute('transform', `rotate(${(min * 6).toFixed(2)} 50 50)`);
  document.getElementById('cfHour').setAttribute('transform', `rotate(${(hr * 30).toFixed(2)} 50 50)`);
}

function startClock() {
  if (clock.timer) return;
  clock.lastSec = -1;
  tickClock();
  clock.timer = setInterval(tickClock, 40);
}

function stopClock() {
  if (clock.timer) {
    clearInterval(clock.timer);
    clock.timer = null;
  }
}

// 右栏两列：机器信息 / 运行状态。缺字段就不渲染该项，整列为空时自动隐藏。
function renderSysinfo(d) {
  const boxA = document.getElementById('sysinfoMachine');
  const boxB = document.getElementById('sysinfoRuntime');
  if (!boxA || !boxB) return;
  const s = d.system || {};
  const c = d.collect || {};
  const a = [];
  const b = [];
  const push = (arr, k, v) => {
    if (v == null || v === '') return;
    arr.push(`<div class="si"><span class="k">${esc(k)}</span><span class="v">${v}</span></div>`);
  };

  push(a, '主机', esc(s.hostname || '—'));
  if (s.os) push(a, '系统', esc(s.os) + (s.arch ? ` ${esc(s.arch)}` : ''));
  if (s.kernel) push(a, '内核', esc(s.kernel));
  if (s.uptime_s) push(a, '系统运行', fmt.dur(s.uptime_s));
  if (s.load && s.load.length) push(a, '负载', s.load.map((x) => x.toFixed(2)).join(' / '));

  if (s.mem_total_mb) {
    const used = (s.mem_total_mb - (s.mem_avail_mb || 0)) / 1024;
    push(b, '内存', `${used.toFixed(1)} / ${(s.mem_total_mb / 1024).toFixed(1)} GB`);
  }
  if (s.chrony_version || s.chrony_service) {
    const st = s.chrony_service || '未知';
    const cls = st === 'active' ? 'ok' : st === '未知' ? '' : 'crit';
    push(b, 'chronyd', `v${esc(s.chrony_version || '?')} · <span class="${cls}">${esc(st)}</span>`);
  }
  if (c.ok) {
    const ago = c.at ? Math.max(0, Math.round((serverNowMs() - new Date(c.at).getTime()) / 1000)) : null;
    push(b, 'chrony 采集', `<span class="ok">正常</span>${ago != null ? ` · ${fmt.dur(ago)}前` : ''}`);
  } else {
    push(b, 'chrony 采集', `<span class="crit">${esc(c.err || '失败')}</span>`);
  }
  push(b, 'ntpsd', `v${esc(d.version || '—')} · 运行 ${fmt.dur(d.uptime_s)}`);
  if (d.config && d.config.demo) push(b, '数据', '<span class="warn">DEMO 模拟</span>');

  boxA.innerHTML = a.join('');
  boxB.innerHTML = b.join('');
}

async function renderOverview() {
  const d = await api('/api/v1/overview');

  // 用服务端时间校准时钟条：优先毫秒字段，秒级字段会导致 ±1s 误差
  const serverMs = d.now_ms || (typeof d.now === 'number' ? d.now * 1000 : 0);
  if (serverMs > 0) {
    clock.offsetMs = serverMs - Date.now();
    clock.synced = true;
    tickClock();
  }
  renderSysinfo(d);
  const tr = d.collect.tracking || {};
  const counts = d.counts || {};

  // 同步状态徽标
  const badge = $('#syncBadge');
  if (!d.collect.ok) {
    badge.className = 'badge badge-crit';
    badge.textContent = '采集异常';
  } else if (tr.synced) {
    badge.className = 'badge badge-ok';
    badge.textContent = '已同步';
  } else {
    badge.className = 'badge badge-crit';
    badge.textContent = '未同步';
  }
  $('#lastCollect').textContent = '采集于 ' + fmt.time(Math.floor(new Date(d.collect.at).getTime() / 1000));

  // 偏差等级
  const offMs = Math.abs((tr.system_offset || 0) * 1000);
  const th = d.thresholds || {};
  let offLevel = 'ok';
  if (offMs >= (th.offset_crit_ms || 50)) offLevel = 'crit';
  else if (offMs >= (th.offset_warn_ms || 10)) offLevel = 'warn';

  const online = counts.online || 0;
  const total = counts.total || 0;
  const offlinePct = total ? Math.round(((counts.offline || 0) / total) * 100) : 0;

  $('#kpis').innerHTML = `
    <div class="kpi ${tr.synced ? 'ok' : 'crit'}">
      <div class="label"><span>上游同步状态</span><span>Stratum ${tr.stratum || '-'}</span></div>
      <div class="value">${tr.synced ? '正常' : '异常'}</div>
      <div class="foot">参考源 ${esc(tr.ref_name || tr.ref_id || '—')}</div>
    </div>
    <div class="kpi ${offLevel}">
      <div class="label"><span>当前时钟偏差</span><span>阈值 ${th.offset_warn_ms}ms / ${th.offset_crit_ms}ms</span></div>
      <div class="value">${fmt.ms(tr.system_offset)}</div>
      <div class="foot">RMS ${fmt.ms(tr.rms_offset)}</div>
    </div>
    <div class="kpi">
      <div class="label"><span>频率校正</span><span>偏慢为正</span></div>
      <div class="value">${fmt.ppm(tr.frequency_ppm)}</div>
      <div class="foot">残余 ${fmt.ppm(tr.residual_ppm, 3)} · 偏斜 ${fmt.ppm(tr.skew_ppm, 3)}</div>
    </div>
    <div class="kpi">
      <div class="label"><span>根延迟 / 色散</span><span>到参考源</span></div>
      <div class="value">${fmt.ms(tr.root_delay, 2)}</div>
      <div class="foot">根色散 ${fmt.ms(tr.root_dispersion, 2)}</div>
    </div>
    <div class="kpi ${offlinePct > 20 ? 'warn' : ''}">
      <div class="label"><span>客户端在线</span><span>离线 ${offlinePct}%</span></div>
      <div class="value">${online} / ${total}</div>
      <div class="foot">迟滞 ${counts.stale || 0} · 自报未同步 ${counts.reported_unsync || 0}</div>
    </div>
    <div class="kpi">
      <div class="label"><span>NTP 收包速率</span><span>chronyd 累计 ${fmt.num(Math.round(d.collect.server_stats.ntp_received || 0))}</span></div>
      <div class="value">${fmt.rate(d.collect.rx_rate)}</div>
      <div class="foot">报文丢弃 ${fmt.num(Math.round(d.collect.server_stats.ntp_dropped || 0))}</div>
    </div>`;

  // 图表
  try {
    const off = await api('/api/v1/series?metric=upstream.offset&hours=24');
    drawChart($('#chartOffset'), off.points, { scale: 1000, fmtY: (v) => v.toFixed(2) });
  } catch (e) { $('#chartOffset').innerHTML = `<div class="empty">${esc(e.message)}</div>`; }
  try {
    const fr = await api('/api/v1/series?metric=upstream.frequency&hours=24');
    drawChart($('#chartFreq'), fr.points, { scale: 1, fmtY: (v) => v.toFixed(1), color: 'blue' });
  } catch (e) { $('#chartFreq').innerHTML = `<div class="empty">${esc(e.message)}</div>`; }
  try {
    const cl = await api('/api/v1/series?metric=clients.online&hours=24');
    drawChart($('#chartClients'), cl.points, { scale: 1, fmtY: (v) => v.toFixed(0), zeroLine: false });
  } catch (e) { $('#chartClients').innerHTML = `<div class="empty">${esc(e.message)}</div>`; }

  renderSourceMini(d.collect.sources || []);
  renderEvents($('#recentEvents'), d.events || [], false);
}

function renderSourceMini(sources) {
  const el = $('#sourceMini');
  $('#srcHint').textContent = `${sources.filter((s) => s.reach > 0).length} / ${sources.length} 可达`;
  if (!sources.length) { el.innerHTML = '<div class="empty">没有配置上游时间源</div>'; return; }
  el.innerHTML = `<table>
    <thead><tr><th>时间源</th><th>状态</th><th class="num">Stratum</th><th class="num">偏差</th><th class="num">Reach</th></tr></thead>
    <tbody>${sources.map((s) => `
      <tr>
        <td class="mono">${esc(s.name)}</td>
        <td>${stateBadge(s)}</td>
        <td class="num">${s.stratum}</td>
        <td class="num">${fmt.offset(s.offset)}</td>
        <td class="num">${s.reach}</td>
      </tr>`).join('')}
    </tbody></table>`;
}

function stateBadge(s) {
  if (s.state === '*') return '<span class="badge badge-ok">当前最佳</span>';
  if (s.state === '+') return '<span class="badge badge-info">参与组合</span>';
  if (s.state === '?') return '<span class="badge badge-crit">不可达</span>';
  if (s.state === 'x') return '<span class="badge badge-crit">假时钟</span>';
  if (s.state === '-') return '<span class="badge badge-warn">已排除</span>';
  if (s.state === '~') return '<span class="badge badge-warn">抖动</span>';
  return '<span class="badge badge-muted">未知</span>';
}

/* ---------------- 上游 ---------------- */

async function renderUpstream() {
  const d = await api('/api/v1/upstream');
  const tr = d.tracking || {};
  $('#chronyVer').textContent = d.chrony ? d.chrony : '';
  const rows = [
    ['参考源 ID', tr.ref_id + (tr.ref_name ? ' / ' + tr.ref_name : '')],
    ['Stratum', tr.stratum],
    ['系统时间偏差', fmt.offset(tr.system_offset)],
    ['最近偏移', fmt.offset(tr.last_offset)],
    ['RMS 偏移', fmt.offset(tr.rms_offset)],
    ['频率校正', fmt.ppm(tr.frequency_ppm)],
    ['残余频率', fmt.ppm(tr.residual_ppm, 3)],
    ['频率偏斜', fmt.ppm(tr.skew_ppm, 3)],
    ['根延迟', fmt.ms(tr.root_delay, 3)],
    ['根色散', fmt.ms(tr.root_dispersion, 3)],
    ['轮询间隔', (tr.update_interval || 0).toFixed(0) + ' 秒'],
    ['闰秒状态', tr.leap],
    ['参考时间', fmt.time(Math.floor(tr.ref_time || 0))],
  ];
  $('#trackingGrid').innerHTML = rows
    .map(([k, v]) => `<div class="kv"><span class="k">${esc(k)}</span><span class="v">${esc(v == null ? '—' : v)}</span></div>`)
    .join('');

  const srcs = d.sources || [];
  $('#sourcesTable').innerHTML = srcs.length
    ? `<table>
        <thead><tr>
          <th>时间源</th><th>模式</th><th>状态</th><th class="num">Stratum</th><th class="num">Poll</th>
          <th class="num">Reach</th><th class="num">上采样</th><th class="num">偏差</th><th class="num">不确定度</th>
          <th class="num">样本</th><th class="num">频率</th><th class="num">标准差</th>
        </tr></thead>
        <tbody>${srcs.map((s) => `<tr>
          <td class="mono">${esc(s.name)}</td>
          <td class="mono">${esc(s.mode)}</td>
          <td>${stateBadge(s)}</td>
          <td class="num">${s.stratum}</td>
          <td class="num">${Math.pow(2, s.poll)}s</td>
          <td class="num">${s.reach}</td>
          <td class="num">${fmt.dur(Math.round(s.last_sample))}</td>
          <td class="num">${fmt.offset(s.offset)}</td>
          <td class="num">${fmt.offset(s.uncertainty)}</td>
          <td class="num">${s.stats && s.stats.np ? s.stats.np : '—'}</td>
          <td class="num">${s.stats && s.stats.np ? fmt.ppm(s.stats.freq_ppm) : '—'}</td>
          <td class="num">${s.stats && s.stats.np ? fmt.offset(s.stats.std_dev) : '—'}</td>
        </tr>`).join('')}</tbody></table>`
    : '<div class="empty">没有上游时间源</div>';

  const ss = d.server_stats || {};
  const stats = [
    ['NTP 收包总数', fmt.num(Math.round(ss.ntp_received || 0))],
    ['NTP 丢包总数', fmt.num(Math.round(ss.ntp_dropped || 0))],
    ['命令报文接收', fmt.num(Math.round(ss.cmd_received || 0))],
    ['命令报文丢弃', fmt.num(Math.round(ss.cmd_dropped || 0))],
    ['客户端日志丢弃', fmt.num(Math.round(ss.clientlog_dropped || 0))],
    ['当前收包速率', fmt.rate(d.rx_rate)],
  ];
  $('#serverStats').innerHTML = stats
    .map(([k, v]) => `<div class="kv"><span class="k">${esc(k)}</span><span class="v">${esc(v)}</span></div>`)
    .join('');
}

/* ---------------- 客户端 ---------------- */

async function renderClients() {
  const c = state.clients;
  const qs = new URLSearchParams({ page: c.page, size: c.size, q: c.q, status: c.status, sort: c.sort });
  const [d, sn] = await Promise.all([
    api('/api/v1/clients?' + qs.toString()),
    api('/api/v1/sniff').catch(() => ({ stats: {}, items: [] })),
  ]);
  c.total = d.total;
  const counts = d.counts || {};
  $('#cliSummary').textContent = `在线 ${counts.online || 0} · 迟滞 ${counts.stale || 0} · 离线 ${counts.offline || 0} · 共 ${counts.total || 0}`;

  const cap = d.capability || {};
  const snStats = sn.stats || {};
  const snItems = sn.items || [];
  const snByIP = {};
  snItems.forEach((x) => { snByIP[x.ip] = x; });

  const noteEl = $('#cliCapNote');
  const denied = cap.clients_ok === false;
  if (noteEl) {
    if (denied && snItems.length) {
      noteEl.style.display = '';
      noteEl.className = 'notice notice-info';
      noteEl.innerHTML = `<b>chronyd 客户端表不可用（501），下方台账来自旁路抓包</b>。
        偏差是"客户端时间戳 − 本机收到时刻"的估计值（正=客户端偏快），误差约等于单程时延，局域网内通常 &lt;1ms。
        覆盖 ${snStats.clients || 0} 个地址、${fmt.num(snStats.requests || 0)} 个请求。
        <span class="hint">要拿 chronyd 原生口径（含 Int/Drop 列）仍需提权：<span class="mono">sudo ./deploy/fix-run-mode.sh root</span></span>`;
    } else if (denied && snStats.enabled) {
      noteEl.style.display = '';
      noteEl.className = 'notice';
      noteEl.innerHTML = `<b>chronyd 客户端表不可用（501），旁路抓包已开启但还没有收到 NTP 请求</b>。
        确认 ntpsd 有 <span class="mono">CAP_NET_RAW</span>（或 root），并检查 <span class="mono">sniff.iface</span> 是否匹配业务网卡
        ${snStats.err ? `<span class="hint">抓包错误：${esc(snStats.err)}</span>` : ''}`;
    } else if (denied) {
      noteEl.style.display = '';
      noteEl.className = 'notice';
      noteEl.innerHTML = `<b>读不到 chronyd 的客户端表（chronyc clients 被拒），且旁路抓包未开启</b>。
        chrony 3.x/4.x 不把客户端访问写到磁盘（没有 clientlog.log），没有任何兜底——列表会一直是空的。
        两条路任选：① 提权运行（<span class="mono">sudo ./deploy/fix-run-mode.sh root</span>）；
        ② 打开旁路抓包（config 里 <span class="mono">"sniff": {"enabled": true}</span> + root/CAP_NET_RAW），不开 agent 也能看到客户端与偏差估计。`;
    } else {
      noteEl.style.display = 'none';
    }
  }

  // chronyd 客户端表拿不到时，用旁路抓包结果充当台账（字段口径不同，单独渲染）。
  if (denied && snItems.length) {
    const nowS = Date.now() / 1000;
    const stOf = (x) => {
      const ago = Math.max(0, Math.floor(nowS - x.last_seen));
      return ago <= 600 ? 'online' : ago <= 3600 ? 'stale' : 'offline';
    };
    // 旁路模式没有服务端分页，这里在前端补齐：过滤 → 排序 → 切页，交互与台账模式一致
    let list = snItems.filter((x) => !c.q || String(x.ip).includes(c.q));
    if (c.status && c.status !== 'all') list = list.filter((x) => stOf(x) === c.status);
    const sorters = {
      addr: (a, b) => String(a.ip).localeCompare(String(b.ip), undefined, { numeric: true }),
      last: (a, b) => b.last_seen - a.last_seen,
      ntp: (a, b) => (b.requests || 0) - (a.requests || 0),
      offset: (a, b) => Math.abs(b.offset_ms || 0) - Math.abs(a.offset_ms || 0),
    };
    list = list.slice().sort(sorters[c.sort] || sorters.last);

    const pages = Math.max(1, Math.ceil(list.length / c.size));
    c.page = Math.min(Math.max(1, c.page), pages);
    const pageItems = list.slice((c.page - 1) * c.size, c.page * c.size);

    $('#cliSummary').textContent =
      `旁路观测 ${list.length} · 在线 ${list.filter((x) => stOf(x) === 'online').length}` +
      ` · 迟滞 ${list.filter((x) => stOf(x) === 'stale').length}` +
      ` · 离线 ${list.filter((x) => stOf(x) === 'offline').length}`;

    const rows = pageItems.map((x) => {
      const ago = Math.max(0, Math.floor(nowS - x.last_seen));
      return `<tr class="clickable" data-addr="${esc(x.ip)}">
          <td class="mono">${esc(x.ip)}</td>
          <td><span class="badge badge-muted">旁路</span></td>
          <td>${statusBadge(stOf(x))}</td>
          <td class="num">${fmt.dur(ago)}前</td>
          <td class="num">${x.poll_s ? fmt.dur(x.poll_s) : '—'}</td>
          <td class="num">${fmt.num(x.requests)}</td>
          <td class="num">${sniffOffset(x)}</td>
          <td class="num"><span class="hint">详情 ›</span></td>
        </tr>`;
    }).join('');
    $('#clientsTable').innerHTML = `<table>
        <thead><tr>
          <th>地址</th><th>数据源</th><th>状态</th><th class="num">最近请求</th>
          <th class="num">轮询间隔</th><th class="num">请求数</th><th class="num">估计偏差</th><th></th>
        </tr></thead><tbody>${rows}</tbody></table>`;
    $$('#clientsTable tr.clickable').forEach((tr) =>
      tr.addEventListener('click', () => openClient(tr.dataset.addr))
    );
    $('#pageInfo').textContent = `第 ${c.page} / ${pages} 页 · 旁路观测 ${list.length} 条（未接入 chronyd 客户端表）`;
    $('#prevPage').disabled = c.page <= 1;
    $('#nextPage').disabled = c.page >= pages;
    return;
  }

  const items = d.items || [];
  $('#clientsTable').innerHTML = items.length
    ? `<table>
        <thead><tr>
          <th>地址</th><th>主机名</th><th>状态</th><th class="num">最近请求</th>
          <th class="num">请求数</th><th class="num">自报偏差</th><th class="num">旁路估计</th><th>自报状态</th><th></th>
        </tr></thead>
        <tbody>${items.map((it) => {
          const sp = snByIP[it.addr];
          return `<tr class="clickable" data-addr="${esc(it.addr)}">
          <td class="mono">${esc(it.addr)}</td>
          <td>${esc(it.hostname || '—')}</td>
          <td>${statusBadge(it.status)}</td>
          <td class="num">${fmt.dur(it.last_ago)}前</td>
          <td class="num">${fmt.num(it.ntp)}</td>
          <td class="num">${it.report ? fmt.offset(it.report.offset) : '—'}</td>
          <td class="num">${sniffOffset(sp)}</td>
          <td>${reportBadge(it.report_state)}</td>
          <td class="num"><span class="hint">详情 ›</span></td>
        </tr>`;
        }).join('')}</tbody></table>`
    : '<div class="empty">没有符合条件的客户端</div>';

  $$('#clientsTable tr.clickable').forEach((tr) =>
    tr.addEventListener('click', () => openClient(tr.dataset.addr))
  );

  const pages = Math.max(1, Math.ceil(c.total / c.size));
  $('#pageInfo').textContent = `第 ${c.page} / ${pages} 页 · 共 ${c.total} 条`;
  $('#prevPage').disabled = c.page <= 1;
  $('#nextPage').disabled = c.page >= pages;
}

function statusBadge(s) {
  if (s === 'online') return '<span class="badge badge-ok">在线</span>';
  if (s === 'stale') return '<span class="badge badge-warn">迟滞</span>';
  if (s === 'offline') return '<span class="badge badge-crit">离线</span>';
  return '<span class="badge badge-muted">未知</span>';
}

function reportBadge(s) {
  if (s === 'ok') return '<span class="badge badge-ok">正常</span>';
  if (s === 'warn') return '<span class="badge badge-warn">偏差偏大</span>';
  if (s === 'crit') return '<span class="badge badge-crit">偏差超限</span>';
  if (s === 'unsynced') return '<span class="badge badge-crit">未同步</span>';
  return '<span class="badge badge-muted">无上报</span>';
}

async function openClient(addr) {
  $('#drawerTitle').textContent = '客户端 ' + addr;
  $('#drawerBody').innerHTML = '<div class="empty">加载中…</div>';
  $('#drawer').classList.add('open');
  try {
    const d = await api('/api/v1/clients/' + encodeURIComponent(addr));
    const c = d.client || {};
    const r = c.report;
    let html = '';
    if (d.sniff) {
      const s = d.sniff;
      const ago = Math.max(0, Math.floor(Date.now() / 1000 - s.last_seen));
      html += `<div class="card-head"><h2>旁路观测（来自抓包）</h2><span class="hint">NTP v${s.ntp_version}</span></div>
      <div class="kv-grid" style="margin-bottom:14px">
        <div class="kv"><span class="k">估计偏差</span><span class="v">${sniffOffset(s)}${s.offset_valid === false ? '<span class="hint">（报文时间戳无效，无法估计）</span>' : ''}</span></div>
        <div class="kv"><span class="k">最近请求</span><span class="v">${fmt.time(s.last_seen)}（${fmt.dur(ago)}前）</span></div>
        <div class="kv"><span class="k">首次观测</span><span class="v">${fmt.time(s.first_seen)}</span></div>
        <div class="kv"><span class="k">请求次数</span><span class="v">${fmt.num(s.requests)}</span></div>
        <div class="kv"><span class="k">轮询间隔</span><span class="v">${s.poll_s ? fmt.dur(s.poll_s) : '—'}</span></div>
      </div>
      <p class="hint" style="margin-bottom:14px">偏差 = 客户端时间戳 − 本机收到时刻，正=客户端偏快；误差约等于单程时延，不能替代客户端自报。</p>`;
    }
    if (c.addr) {
      html += `<div class="kv-grid" style="margin-bottom:14px">
      <div class="kv"><span class="k">地址</span><span class="v">${esc(c.addr)}</span></div>
      <div class="kv"><span class="k">主机名</span><span class="v">${esc(c.hostname || '—')}</span></div>
      <div class="kv"><span class="k">在线状态</span><span class="v">${esc(c.status)}</span></div>
      <div class="kv"><span class="k">首次出现</span><span class="v">${fmt.time(c.first_seen)}</span></div>
      <div class="kv"><span class="k">最近请求</span><span class="v">${fmt.time(c.last_seen)}（${fmt.dur(c.last_ago)}前）</span></div>
      <div class="kv"><span class="k">NTP 请求数</span><span class="v">${fmt.num(c.ntp)}</span></div>
      <div class="kv"><span class="k">丢弃数</span><span class="v">${fmt.num(c.drop)}</span></div>
      <div class="kv"><span class="k">自报状态</span><span class="v">${esc(c.report_state)}</span></div>
    </div>`;
    }

    if (r) {
      html += `<div class="card-head"><h2>客户端自报（最近一次）</h2><span class="hint">${fmt.time(r.ts)}</span></div>
      <div class="kv-grid" style="margin-bottom:14px">
        <div class="kv"><span class="k">本机偏差</span><span class="v">${fmt.offset(r.offset)}</span></div>
        <div class="kv"><span class="k">RMS</span><span class="v">${fmt.offset(r.rms)}</span></div>
        <div class="kv"><span class="k">频率</span><span class="v">${fmt.ppm(r.freq)}</span></div>
        <div class="kv"><span class="k">Stratum</span><span class="v">${r.stratum}</span></div>
        <div class="kv"><span class="k">参考源</span><span class="v">${esc(r.ref_name || '—')}</span></div>
        <div class="kv"><span class="k">可达源</span><span class="v">${r.sources_ok}/${r.sources_total}</span></div>
        <div class="kv"><span class="k">闰秒</span><span class="v">${esc(r.leap)}</span></div>
        <div class="kv"><span class="k">版本</span><span class="v">${esc(r.agent_version || '—')}</span></div>
      </div>`;
    }

    if (d.ntpdata) {
      const f = d.ntpdata.fields || {};
      const keys = Object.keys(f);
      html += `<div class="card-head" style="margin-top:14px"><h2>chronyd 记录的最近报文（ntpdata）</h2></div>
        <div class="kv-grid">${keys.map((k) => `<div class="kv"><span class="k">${esc(k)}</span><span class="v">${esc(f[k])}</span></div>`).join('')}</div>`;
    } else if (d.ntpdata_error) {
      html += `<p class="hint" style="margin-top:14px">ntpdata 不可用：${esc(d.ntpdata_error)}</p>`;
    }

    // 同步历史：来自本地 JSON 分片（history/YYYY-MM-DD/<ip>.jsonl），与是否装 agent 无关
    html += '<div id="syncHist" style="margin-top:14px"></div>';

    $('#drawerBody').innerHTML = html;
    await loadSyncHistory(addr, d.reports || []);
  } catch (e) {
    $('#drawerBody').innerHTML = `<div class="empty">${esc(e.message)}</div>`;
  }
}

/* ---------------- 客户端同步历史 ---------------- */

const CLIENT_STATUS = { 1: '在线', 2: '迟滞', 3: '离线' };

// 旁路偏差：设备报文时间戳不可用时 offset_valid=false，此时不能显示 0 或垃圾值。
function sniffOffset(s) {
  if (!s) return '—';
  if (s.offset_valid === false) return '—';
  return fmt.offset(s.offset_ms / 1000);
}
const OFFSET_SRC = { r: '客户端自报', s: '旁路估计', x: '时间戳无效' };

async function loadSyncHistory(addr, fallbackReports) {
  const box = document.getElementById('syncHist');
  if (!box) return;
  const days = state.cliDays || 1;
  box.innerHTML = '<div class="empty">加载中…</div>';

  let d;
  try {
    d = await api(`/api/v1/clients/${encodeURIComponent(addr)}/history?days=${days}&limit=5000`);
  } catch (e) {
    box.innerHTML = `<div class="card-head"><h2>同步历史</h2></div><div class="empty">${esc(e.message)}</div>`;
    return;
  }

  const tabs = [1, 7, 30]
    .map((n) => `<button class="btn btn-ghost${n === days ? ' on' : ''}" data-hist-days="${n}">近 ${n} 天</button>`)
    .join('');
  let html = `<div class="card-head"><h2>同步历史</h2>
    <span class="hint">每次同步一条记录 · 间隔 ${d.interval_s || '—'} 秒 · 保留 ${d.retention_days || '—'} 天</span></div>`;

  if (d.enabled === false) {
    box.innerHTML = html + `<div class="empty">本地同步历史未启用（配置项 history.enabled = true 后重启生效）</div>`;
    return;
  }

  const pts = (d.points || []).slice().reverse(); // 最新在前
  html += `<div style="display:flex;gap:8px;align-items:center;margin:0 0 10px">${tabs}
    <span class="hint" style="margin-left:auto">保存位置 <span class="mono">${esc(d.dir || '')}/&lt;日期&gt;/${esc(addr)}.jsonl</span></span></div>`;

  if (!pts.length) {
    const fb = (fallbackReports || []).slice().reverse();
    html += `<div class="empty">本地历史暂无该客户端的记录（刚启用、落点间隔未到，或该客户端本轮未出现在数据源里）</div>`;
    if (fb.length) {
      html += `<div class="card-head"><h2>客户端自报（内存，最近 ${Math.min(fb.length, 50)} 次）</h2>
        <span class="hint">重启即丢，仅作参考</span></div>
        <div class="table-wrap"><table><thead><tr><th>时间</th><th class="num">偏差</th><th class="num">频率</th><th class="num">Stratum</th><th>参考源</th></tr></thead>
        <tbody>${fb.slice(0, 50).map((x) => `<tr>
          <td>${fmt.time(x.ts)}</td><td class="num">${fmt.offset(x.offset)}</td>
          <td class="num">${fmt.ppm(x.freq)}</td><td class="num">${x.stratum}</td>
          <td class="mono">${esc(x.ref_name || '—')}</td></tr>`).join('')}</tbody></table></div>`;
    }
    box.innerHTML = html;
    bindHistTabs(box, addr, fallbackReports);
    return;
  }

  const shown = pts.slice(0, state.histShow || 60);
  html += `<div class="table-wrap"><table>
    <thead><tr>
      <th>时间</th><th>状态</th><th class="num">偏差</th><th>偏差来源</th>
      <th class="num">频率</th><th class="num">轮询</th><th class="num">本周期请求</th><th class="num">累计请求</th><th class="num">丢弃</th>
    </tr></thead><tbody>${shown.map((p) => {
      // 老版本曾把"时间戳无效"的报文按秒换算，落盘成 -1e9 量级的假偏差。
      // 展示层再兜一层：|偏差| > 1 小时一律视为不可用，不显示假数值。
      const ofBad = p.of != null && Math.abs(p.of) > 3600;
      return `<tr>
      <td>${fmt.time(p.t)}</td>
      <td>${badgeStatus(p.st)}</td>
      <td class="num">${p.of == null || ofBad ? '—' : fmt.offset(p.of)}</td>
      <td class="hint">${esc(ofBad ? '不可用' : OFFSET_SRC[p.os] || '—')}</td>
      <td class="num">${p.fq == null ? '—' : fmt.ppm(p.fq)}</td>
      <td class="num">${p.pl ? fmt.dur(p.pl) : '—'}</td>
      <td class="num">${p.nq == null ? '—' : fmt.num(p.nq)}</td>
      <td class="num">${p.tq == null ? '—' : fmt.num(p.tq)}</td>
      <td class="num">${fmt.num(p.dr || 0)}</td>
    </tr>`;
    }).join('')}</tbody></table></div>
    <p class="hint" style="margin-top:8px">共 ${d.count || pts.length} 条，当前显示最近 ${shown.length} 条${pts.length > shown.length
      ? `　<button class="btn btn-ghost" data-hist-more="240">再显示 240 条</button>`
      : ''}；原始数据每行一条 JSON，可直接
      <a href="/api/v1/clients/${encodeURIComponent(addr)}/history?days=${days}&limit=20000" target="_blank">查看 / 下载 JSON</a>。</p>`;

  const chartPts = pts
    .filter((p) => p.of != null && Math.abs(p.of) <= 3600)
    .map((p) => ({ t: p.t, v: p.of }))
    .reverse();
  if (chartPts.length > 1) {
    html += '<div class="card-head" style="margin-top:14px"><h2>偏差曲线</h2><span class="hint">来自同步历史</span></div><div class="chart" id="histChart"></div>';
  }

  box.innerHTML = html;
  if (chartPts.length > 1) {
    drawChart(document.getElementById('histChart'), chartPts, { scale: 1000, fmtY: (v) => v.toFixed(2) });
  }
  bindHistTabs(box, addr, fallbackReports);
}

function bindHistTabs(box, addr, fallbackReports) {
  box.querySelectorAll('[data-hist-days]').forEach((b) => {
    b.addEventListener('click', () => {
      state.cliDays = Number(b.dataset.histDays) || 1;
      state.histShow = 60;
      loadSyncHistory(addr, fallbackReports);
    });
  });
  const more = box.querySelector('[data-hist-more]');
  if (more) {
    more.addEventListener('click', () => {
      state.histShow = (state.histShow || 60) + (Number(more.dataset.histMore) || 240);
      loadSyncHistory(addr, fallbackReports);
    });
  }
}

function badgeStatus(st) {
  const name = CLIENT_STATUS[st] || '未知';
  const cls = st === 1 ? 'badge-ok' : st === 2 ? 'badge-warn' : 'badge-crit';
  return `<span class="badge ${cls}">${esc(name)}</span>`;
}

/* ---------------- 事件 ---------------- */

function renderEvents(el, items, withFilter) {
  if (!items.length) { el.innerHTML = '<div class="empty">暂无事件</div>'; return; }
  el.innerHTML = items
    .map((e) => `<div class="event">
      <span class="t">${fmt.time(e.ts)}</span>
      <span class="tag tag-${e.level === 'crit' ? 'crit' : e.level === 'warn' ? 'warn' : 'info'}">${esc(kindName(e.kind))}</span>
      <span class="msg">${esc(e.message)}</span>
    </div>`)
    .join('');
  if (withFilter) $('#evSummary').textContent = `共 ${items.length} 条`;
}

function kindName(k) {
  return ({ sync: '同步', source: '时间源', client: '客户端', report: '上报', collector: '采集器' }[k] || k);
}

async function renderEventsTab() {
  const qs = new URLSearchParams({ limit: 300 });
  if (state.evKind) qs.set('kind', state.evKind);
  const d = await api('/api/v1/events?' + qs.toString());
  renderEvents($('#eventList'), d.items || [], true);
}

/* ---------------- 设置 ---------------- */

async function renderSettings() {
  const d = await api('/api/v1/config');
  const rows = [
    ['监听地址', d.listen],
    ['数据目录', d.data_dir],
    ['chronyc', d.chrony_bin + (d.chrony_host ? ' @' + d.chrony_host + ':' + d.chrony_port : ' （本地 socket）')],
    ['采集周期', d.collect_interval_s + ' 秒'],
    ['本地趋势保留', d.retention_hours + ' 小时'],
    ['在线判定窗口', d.online_window_s + ' 秒'],
    ['离线判定阈值', d.offline_after_s + ' 秒'],
    ['客户端上报', d.report_enabled ? '已启用' : '已关闭'],
    ['同步历史（本地 JSON）', d.history_enabled
      ? `已启用 · 每 ${d.history_interval_s} 秒一条 · 保留 ${d.history_retention_days} 天 · 单分片上限 ${Math.round(d.history_max_shard_bytes / 1024)}KB`
      : '已关闭（history.enabled）'],
    ['Prometheus', d.prometheus_url || '（未配置，仅使用本地趋势）'],
    ['登录用户', d.auth_enabled ? d.auth_user : '（未启用密码登录）'],
    ['访问模式', d.readonly
      ? '只读：仅 GET，任何写操作/上报都会被拒绝'
      : (d.report_enabled ? '可查看 + 接受客户端上报' : '可查看（上报已关闭）')],
    ['偏差阈值', `警告 ${d.thresholds.offset_warn_ms}ms / 严重 ${d.thresholds.offset_crit_ms}ms`],
    ['客户端偏差阈值', `警告 ${d.thresholds.client_offset_warn_ms}ms / 严重 ${d.thresholds.client_offset_crit_ms}ms`],
  ];
  $('#cfgGrid').innerHTML = rows
    .map(([k, v]) => `<div class="kv"><span class="k">${esc(k)}</span><span class="v">${esc(v == null ? '—' : v)}</span></div>`)
    .join('');
  $('#confPath').textContent = d.chrony_conf ? '/etc/chrony.conf' : '（未读取到配置文件）';
  $('#chronyConf').textContent = d.chrony_conf || '（无权限或文件不存在）';
}

/* ---------------- 页面调度 ---------------- */

const renderers = {
  overview: renderOverview,
  upstream: renderUpstream,
  clients: renderClients,
  events: renderEventsTab,
  settings: renderSettings,
};

async function refresh() {
  const fn = renderers[state.tab];
  if (!fn) return;
  try {
    await fn();
  } catch (e) {
    const t = $(`#tab-${state.tab}`);
    if (t) t.insertAdjacentHTML('afterbegin', `<div class="card" style="border-color:#6b2b28"><span class="hint">加载失败：${esc(e.message)}</span></div>`);
    setTimeout(() => { const el = $(`#tab-${state.tab}`); if (el && el.firstElementChild && el.firstElementChild.style.borderColor) el.firstElementChild.remove(); }, 4000);
  }
}

function switchTab(name) {
  state.tab = name;
  $$('#tabs button').forEach((b) => b.classList.toggle('active', b.dataset.tab === name));
  $$('.tab').forEach((s) => s.classList.toggle('active', s.id === 'tab-' + name));
  if (name === 'overview') startClock();
  else stopClock();
  refresh();
}

function setupAuto() {
  if (state.timer) clearInterval(state.timer);
  if (state.auto) state.timer = setInterval(refresh, 15000);
}

function bind() {
  $$('#tabs button').forEach((b) => b.addEventListener('click', () => switchTab(b.dataset.tab)));

  $('#refreshBtn').addEventListener('click', () => {
    state.auto = !state.auto;
    $('#refreshBtn').textContent = state.auto ? '自动刷新 15s' : '已暂停刷新';
    setupAuto();
  });

  let t = null;
  $('#cliSearch').addEventListener('input', (e) => {
    clearTimeout(t);
    t = setTimeout(() => {
      state.clients.q = e.target.value.trim();
      state.clients.page = 1;
      renderClients();
    }, 250);
  });
  $('#cliStatus').addEventListener('change', (e) => { state.clients.status = e.target.value; state.clients.page = 1; renderClients(); });
  $('#cliSort').addEventListener('change', (e) => { state.clients.sort = e.target.value; state.clients.page = 1; renderClients(); });
  $('#cliSize').addEventListener('change', (e) => { state.clients.size = Number(e.target.value); state.clients.page = 1; renderClients(); });
  $('#prevPage').addEventListener('click', () => { if (state.clients.page > 1) { state.clients.page--; renderClients(); } });
  $('#nextPage').addEventListener('click', () => { state.clients.page++; renderClients(); });

  $('#evKind').addEventListener('change', (e) => { state.evKind = e.target.value; renderEventsTab(); });

  $('#drawerClose').addEventListener('click', () => $('#drawer').classList.remove('open'));
  $('#drawer').addEventListener('click', (e) => { if (e.target.id === 'drawer') $('#drawer').classList.remove('open'); });
  document.addEventListener('keydown', (e) => { if (e.key === 'Escape') $('#drawer').classList.remove('open'); });
}

bind();
switchTab('overview');
setupAuto();
