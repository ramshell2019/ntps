// Package collector 负责按周期从 chronyd 采集状态，写入本地历史与事件，并供 /metrics 与 API 读取。
package collector

import (
	"fmt"
	"log"
	"math"
	"path/filepath"
	"sync"
	"time"

	"ntps/internal/chrony"
	"ntps/internal/config"
	"ntps/internal/histlog"
	"ntps/internal/sniff"
	"ntps/internal/store"
)

// Snapshot 是一次采集的结果快照。
type Snapshot struct {
	At          time.Time          `json:"at"`
	OK          bool               `json:"ok"`
	Err         string             `json:"err,omitempty"`
	Tracking    chrony.Tracking    `json:"tracking"`
	Sources     []chrony.Source    `json:"sources"`
	ServerStats chrony.ServerStats `json:"server_stats"`
	RxRate      float64            `json:"rx_rate"`
	TxRate      float64            `json:"tx_rate"`
	ClientCount int                `json:"client_count"`
	ClientsOK   bool               `json:"clients_ok"`
	ClientsErr  string             `json:"clients_err,omitempty"`
	DurationMS  float64            `json:"duration_ms"`
	Errors      int64              `json:"errors_total"`
	LastOKUnix  int64              `json:"last_ok"`
	ChronyVer   string             `json:"chrony_version"`
}

// Collector 采集器。
type Collector struct {
	cfg *config.Config
	ch  *chrony.Client
	st  *store.Store
	sn  *sniff.Monitor
	hl  *histlog.Writer

	mu   sync.RWMutex
	snap Snapshot
	errs int64

	// 事件检测状态
	syncedKnown  bool
	synced       bool
	reach        map[string]int
	best         string
	stratum      int
	reportStates map[string]string
	// firstCycle 为 true 时是首次采集，500 台客户端同时"首次出现"会造成事件洪水，
	// 因此首轮只建立台账、不产生事件。
	firstCycle bool

	// 速率计算
	prevRx, prevTx float64
	prevAt         time.Time

	// 客户端数据源能力：clients/serverstats 是 chrony 的特权命令，
	// 只允许 root 或 chrony 用户经本地 socket 执行，否则返回 501 Not authorised。
	// 注意：chrony 3.x/4.x 不把客户端访问写到磁盘（没有 clientlog.log），
	// 所以这里没有任何文件级兜底——拿不到就是拿不到，必须提权或装 agent。
	clientsDenied  bool
	clientsErr     string
	nextClientsTry time.Time
}

// New 创建采集器。
func New(cfg *config.Config, ch *chrony.Client, st *store.Store) *Collector {
	hl := histlog.New(filepath.Join(cfg.DataDir, "history"), histlog.Options{
		Enabled:       cfg.History.Enabled,
		IntervalS:     cfg.History.IntervalS,
		RetentionDays: cfg.History.RetentionDays,
		MaxShardBytes: cfg.History.MaxShardBytes,
	})
	return &Collector{
		cfg:          cfg,
		ch:           ch,
		st:           st,
		hl:           hl,
		sn:           sniff.New(cfg.Sniff.Enabled, cfg.Sniff.Iface, int64(cfg.Sniff.KeepS)),
		reach:        make(map[string]int, 8),
		reportStates: make(map[string]string, 512),
		firstCycle:   true,
	}
}

// History 暴露本地 JSON 分片历史，供 API 查询与统计。
func (c *Collector) History() *histlog.Writer { return c.hl }

// Run 启动采集循环，stop 关闭后退出。
func (c *Collector) Run(stop <-chan struct{}) {
	if c.cfg.Demo {
		c.seed()
	} else {
		go c.sn.Run(stop)
	}
	interval := time.Duration(c.cfg.Chrony.CollectIntervalS) * time.Second
	t := time.NewTicker(interval)
	defer t.Stop()
	c.cycle()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			c.cycle()
		}
	}
}

// Snapshot 返回最近一次采集结果。
func (c *Collector) Snapshot() Snapshot {
	c.mu.RLock()
	defer c.mu.RUnlock()
	s := c.snap
	s.Sources = append([]chrony.Source(nil), c.snap.Sources...)
	return s
}

// NTPData 按需查询单客户端详情。
func (c *Collector) NTPData(addr string) (chrony.NTPData, error) {
	return c.ch.NTPData(addr)
}

// Sniff 返回旁路抓包的观测结果（不部署 agent 时的主要数据源）。
func (c *Collector) Sniff() ([]sniff.Client, sniff.Stats) {
	return c.sn.Snapshot()
}

// SniffClient 返回单个 IP 的旁路观测结果。
func (c *Collector) SniffClient(ip string) (sniff.Client, bool) {
	return c.sn.Client(ip)
}

// seed 在演示模式下预填最近 24 小时的合成历史，便于直接查看趋势图效果。
func (c *Collector) seed() {
	now := time.Now().Unix()
	h := c.st.Hist()
	for t := now - 24*3600; t <= now; t += 300 {
		f := float64(t%86400) / 86400
		off := 1.1e-3*math.Sin(f*2*math.Pi*2) + 2e-4*math.Sin(f*2*math.Pi*24)
		h.Add("upstream.offset", t, off)
		h.Add("upstream.rms_offset", t, 8e-4+2e-4*math.Sin(f*8*math.Pi))
		h.Add("upstream.frequency", t, 12.4+0.6*math.Sin(f*2*math.Pi*3))
		h.Add("upstream.skew", t, 0.03)
		h.Add("upstream.root_delay", t, 0.021+0.002*math.Sin(f*6*math.Pi))
		h.Add("upstream.root_dispersion", t, 0.0018)
		h.Add("upstream.stratum", t, 2)
		h.Add("clients.online", t, 186+8*math.Sin(f*4*math.Pi))
		h.Add("clients.total", t, 500)
	}
}

// seedSniff 在演示模式下为台账里的前 32 台设备造旁路观测，便于预览"旁路估计"列。
func (c *Collector) seedSniff() {
	if !c.sn.Enabled() {
		return
	}
	now := time.Now().Unix()
	all := c.st.Clients()
	if len(all) > 32 {
		all = all[:32]
	}
	for i, cl := range all {
		// 大多数设备偏差在 ±3ms 内，留两台明显跑偏的用于演示着色。
		offMS := math.Sin(float64(i)) * 2.4
		if i == 4 {
			offMS = 180
		}
		if i == 17 {
			offMS = -1350
		}
		pollS := 64.0
		if i%5 == 0 {
			pollS = 1024
		}
		last := now - int64(i*13%240)
		reqs := uint64((now-last)/int64(pollS)) + 3
		c.sn.SeedDemo(cl.Addr, last-7200, last, reqs, pollS, offMS, 4)
	}
}

func (c *Collector) cycle() {
	start := time.Now()
	now := start.Unix()

	tr, err := c.ch.Tracking()
	if err != nil {
		c.errs++
		c.st.AddEvent("crit", "collector", "chrony", "调用 chronyc tracking 失败: "+err.Error())
		c.mu.Lock()
		c.snap.At = start
		c.snap.OK = false
		c.snap.Err = err.Error()
		c.snap.Errors = c.errs
		c.mu.Unlock()
		return
	}
	cleanTracking(&tr)

	srcs, err := c.ch.Sources()
	if err != nil {
		c.st.AddEvent("warn", "collector", "sources", "chronyc sources 失败: "+err.Error())
	}
	stats, err := c.ch.SourceStats()
	if err != nil {
		c.st.AddEvent("warn", "collector", "sourcestats", "chronyc sourcestats 失败: "+err.Error())
	}
	c.attachStats(srcs, stats)

	clientCount, clientsOK := c.collectClients(now)
	if c.cfg.Demo && c.firstCycle {
		c.seedSniff()
		c.seedHistory()
	}

	ss, err := c.ch.ServerStats()
	if err != nil {
		if chrony.IsNotAuthorized(err) {
			c.notePrivilegeDenied()
		} else {
			c.st.AddEvent("warn", "collector", "serverstats", "chronyc serverstats 失败: "+err.Error())
		}
	}

	c.detect(tr, srcs, now)
	c.record(tr, srcs, ss, start, now)
	c.writeHistory(now)
	c.firstCycle = false

	c.mu.Lock()
	c.snap = Snapshot{
		At:          start,
		OK:          true,
		Tracking:    tr,
		Sources:     srcs,
		ServerStats: ss,
		RxRate:      c.snap.RxRate,
		TxRate:      c.snap.TxRate,
		ClientCount: clientCount,
		ClientsOK:   clientsOK,
		ClientsErr:  c.clientsErr,
		DurationMS:  float64(time.Since(start).Microseconds()) / 1000,
		Errors:      c.errs,
		LastOKUnix:  now,
		ChronyVer:   c.ch.Version(),
	}
	c.mu.Unlock()
}

// collectClients 采集下游客户端台账，返回（台账总数, 明细是否可用）。
//
// chrony 只提供一条通道：chronyc 的 clients 命令，它读的是 chronyd 内存里的
// 客户端表，且只允许 root / chrony 用户经本地 socket 执行。
// 3.x/4.x 不会把客户端访问写到磁盘（没有 clientlog.log），所以没有文件级兜底：
// 权限拿不到就等于看不到客户端，这是设计结论，不是实现缺陷。
func (c *Collector) collectClients(now int64) (int, bool) {
	dataOK := false

	if !c.clientsDenied || !time.Now().Before(c.nextClientsTry) {
		clients, err := c.ch.Clients()
		switch {
		case err == nil:
			if c.clientsDenied {
				c.st.AddEvent("info", "collector", "privilege", "chronyc clients 权限已恢复，客户端明细采集回归正常")
			}
			c.clientsDenied = false
			c.clientsErr = ""
			dataOK = true
			for _, cs := range clients {
				created, recovered := c.st.UpsertClient(cs, now)
				c.clientEvent(cs.Addr, created, recovered)
			}
		case chrony.IsNotAuthorized(err):
			c.notePrivilegeDenied()
		default:
			c.clientsErr = err.Error()
			c.st.AddEvent("warn", "collector", "clients", "chronyc clients 失败: "+err.Error())
		}
	} else {
		// 处于重试冷却期：数据仍不可用，不能据此判定谁掉线
		c.clientsErr = "chronyc 特权命令被拒绝（501 Not authorised）"
	}

	// 只有拿到过真实数据才做"离线判定"，否则 chronyc 一失败就会误报全量离线
	if dataOK {
		offlined := c.st.MarkOffline(now)
		if !c.firstCycle {
			for _, addr := range offlined {
				c.st.AddEvent("warn", "client", addr, fmt.Sprintf("客户端 %s 超过 %d 秒未发出 NTP 请求", addr, c.cfg.Clients.OfflineAfterS))
			}
		}
	}

	return c.st.Counts()["total"], dataOK
}

// notePrivilegeDenied 记录一次权限被拒事件，并把重试推迟到 5 分钟后。
func (c *Collector) notePrivilegeDenied() {
	c.clientsErr = "chronyc 特权命令被拒绝（501 Not authorised）"
	if !c.clientsDenied {
		c.st.AddEvent("warn", "collector", "privilege",
			"chronyc clients/serverstats 返回 501 Not authorised：chrony 只允许 root 或 chrony 用户经本地 socket 执行特权命令。即使以 root 运行，若 unit 的 CapabilityBoundingSet 去掉了 CAP_DAC_OVERRIDE，也写不了 0755 的 /run/chrony/chronyd.sock（照样 501）；请检查 unit 能力，或执行 fix-run-mode.sh chrony 改用 socket 属主账号。chrony 3.x/4.x 不写客户端日志文件，没有兜底通道")
	}
	c.clientsDenied = true
	c.nextClientsTry = time.Now().Add(5 * time.Minute)
}

func (c *Collector) clientEvent(addr string, created, recovered bool) {
	if c.firstCycle {
		return
	}
	if created {
		c.st.AddEvent("info", "client", addr, fmt.Sprintf("发现新的 NTP 客户端 %s", addr))
	}
	if recovered {
		c.st.AddEvent("info", "client", addr, fmt.Sprintf("客户端 %s 恢复发包", addr))
	}
}

func (c *Collector) attachStats(srcs []chrony.Source, stats []chrony.SourceStats) {
	if len(stats) == 0 || len(srcs) == 0 {
		return
	}
	// chronyc sourcestats 与 sources 顺序一致，按同序配对最稳。
	if len(stats) == len(srcs) {
		for i := range srcs {
			srcs[i].Stats = stats[i]
		}
	}
}

func cleanTracking(t *chrony.Tracking) {
	f := func(v float64) float64 {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return 0
		}
		return v
	}
	t.SystemOffset = f(t.SystemOffset)
	t.LastOffset = f(t.LastOffset)
	t.RMSOffset = f(t.RMSOffset)
	t.FrequencyPPM = f(t.FrequencyPPM)
	t.ResidualPPM = f(t.ResidualPPM)
	t.SkewPPM = f(t.SkewPPM)
	t.RootDelay = f(t.RootDelay)
	t.RootDispersion = f(t.RootDispersion)
	t.UpdateInterval = f(t.UpdateInterval)
}

// detect 负责把"状态变化"翻译成事件，只在跳变时产生记录，避免噪声。
func (c *Collector) detect(tr chrony.Tracking, srcs []chrony.Source, now int64) {
	if !c.syncedKnown {
		c.syncedKnown = true
		c.synced = tr.Synced
		c.stratum = tr.Stratum
		for _, s := range srcs {
			c.reach[s.Name] = s.Reach
		}
		return
	}
	if tr.Synced != c.synced {
		if tr.Synced {
			c.st.AddEvent("info", "sync", "upstream", fmt.Sprintf("上游恢复同步，当前源 %s，Stratum %d", firstNonEmpty(tr.RefName, tr.RefID), tr.Stratum))
		} else {
			c.st.AddEvent("crit", "sync", "upstream", "上游失去同步（Leap status: "+tr.Leap+"）")
		}
		c.synced = tr.Synced
	}
	if tr.Stratum != c.stratum && tr.Stratum > 0 {
		c.st.AddEvent("info", "sync", "stratum", fmt.Sprintf("上游 Stratum 由 %d 变为 %d", c.stratum, tr.Stratum))
		c.stratum = tr.Stratum
	}
	if tr.Leap != "" && tr.Leap != "normal" {
		c.st.AddEvent("warn", "sync", "leap", "上游闰秒标志异常: "+tr.Leap)
	}

	best := ""
	for _, s := range srcs {
		if s.Selected() {
			best = s.Name
		}
		prev, ok := c.reach[s.Name]
		if ok && prev > 0 && s.Reach == 0 {
			c.st.AddEvent("warn", "source", s.Name, fmt.Sprintf("时间源 %s 不可达（reach=0）", s.Name))
		}
		if ok && prev == 0 && s.Reach > 0 {
			c.st.AddEvent("info", "source", s.Name, fmt.Sprintf("时间源 %s 恢复可达", s.Name))
		}
		c.reach[s.Name] = s.Reach
	}
	if best != "" && c.best != "" && best != c.best {
		c.st.AddEvent("info", "source", "best", fmt.Sprintf("当前最佳时间源切换: %s -> %s", c.best, best))
	}
	if best != "" {
		c.best = best
	}
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// record 写入本地环形历史（供页面趋势图）。
func (c *Collector) record(tr chrony.Tracking, srcs []chrony.Source, ss chrony.ServerStats, start time.Time, now int64) {
	h := c.st.Hist()
	h.Add("upstream.offset", now, tr.SystemOffset)
	h.Add("upstream.rms_offset", now, tr.RMSOffset)
	h.Add("upstream.frequency", now, tr.FrequencyPPM)
	h.Add("upstream.skew", now, tr.SkewPPM)
	h.Add("upstream.root_delay", now, tr.RootDelay)
	h.Add("upstream.root_dispersion", now, tr.RootDispersion)
	h.Add("upstream.stratum", now, float64(tr.Stratum))
	for _, s := range srcs {
		h.Add("source."+s.Name+".offset", now, s.Offset)
		h.Add("source."+s.Name+".reach", now, float64(s.Reach))
	}
	counts := c.st.Counts()
	h.Add("clients.online", now, float64(counts[store.StatusOnline]))
	h.Add("clients.total", now, float64(counts["total"]))

	// 速率：用累计计数差分，避免依赖 snapshot 里的旧值
	if !c.prevAt.IsZero() {
		dt := start.Sub(c.prevAt).Seconds()
		if dt > 0 {
			c.mu.Lock()
			c.snap.RxRate = (ss.NTPReceived - c.prevRx) / dt
			c.snap.TxRate = (ss.Raw["ntp_sent"] - c.prevTx) / dt
			c.mu.Unlock()
			h.Add("server.rx_rate", now, (ss.NTPReceived-c.prevRx)/dt)
		}
	}
	c.prevRx = ss.NTPReceived
	c.prevTx = ss.Raw["ntp_sent"]
	c.prevAt = start
}

// writeHistory 把「每台客户端这一时刻的同步状态」落成一行 JSON（按天/按客户端分片）。
//
// 数据来源优先级：
//   - 偏差：客户端自报（agent，精确）> 旁路抓包估计（无 agent 时的近似值）
//   - 请求数：chronyc clients 的累计值（并自动差分出本周期新增）
//
// 落点频率由 history.interval_s 控制（默认 300 秒），不是每个采集周期都写，
// 否则 500 台 × 15 秒 ≈ 288 万行/天，文件与查询都会失控。
func (c *Collector) writeHistory(now int64) {
	if !c.hl.Enabled() {
		return
	}
	t := time.Unix(now, 0)
	if !c.hl.Due(t) {
		return
	}

	views := c.st.Clients()
	byIP := make(map[string]sniff.Client, 512)
	if list, _ := c.Sniff(); len(list) > 0 {
		for _, s := range list {
			byIP[s.IP] = s
		}
	}

	pts := make(map[string]histlog.Point, len(views)+len(byIP))
	for _, v := range views {
		p := histlog.Point{
			T:  now,
			St: statusCode(v.Status),
			Tq: v.NTP,
			Dr: v.Drop,
			Pl: v.Interval,
			Rs: v.ReportState,
		}
		if v.Report != nil {
			off, fq, rm := v.Report.Offset, v.Report.Freq, v.Report.RMS
			p.Of, p.Os, p.Fq, p.Rm = &off, "r", &fq, &rm
		}
		pts[v.Addr] = p
	}

	// 只有抓包看到、台账里还没有的客户端（例如 chronyc 特权被拒）也留痕，
	// 这条通道正是"不部署 agent 也能有历史"的关键。
	for ip, s := range byIP {
		p, ok := pts[ip]
		if !ok {
			p = histlog.Point{T: now, St: 1}
		}
		if p.Of == nil {
			if s.OffsetValid {
				off := s.OffsetMS / 1000
				p.Of, p.Os = &off, "s"
			} else {
				// 该客户端报文里的时间戳不可用（固件客户端常见），
				// 保留一条"在线但偏差不可用"的记录，不写垃圾数值。
				p.Os = "x"
			}
		}
		if p.Pl == 0 && s.PollS > 0 {
			p.Pl = int(s.PollS)
		}
		pts[ip] = p
	}

	if len(pts) == 0 {
		return
	}
	if err := c.hl.Write(t, pts); err != nil {
		c.st.AddEvent("warn", "collector", "history", "本地同步历史写入失败: "+err.Error())
	}
}

// seedHistory 在演示模式下为前 24 台设备造 24 小时同步历史，便于预览"同步历史"表与曲线。
func (c *Collector) seedHistory() {
	if !c.hl.Enabled() {
		return
	}
	now := time.Now().Unix()
	all := c.st.Clients()
	if len(all) > 24 {
		all = all[:24]
	}
	if len(all) == 0 {
		return
	}
	for t := now - 24*3600; t <= now; t += 300 {
		f := float64(t%86400) / 86400
		pts := make(map[string]histlog.Point, len(all))
		for i, cl := range all {
			off := 2e-3*math.Sin(f*2*math.Pi+float64(i)) + 1.5e-4*math.Sin(f*2*math.Pi*8+float64(i)*0.7)
			st := 1
			if i == 3 {
				off += 0.18
				st = 2
			}
			if i == 7 && t > now-3*3600 {
				st = 3 // 造一台三小时前掉线的
			}
			fq := 4.2*math.Sin(f*2*math.Pi*2+float64(i)*0.3) - 1.1
			rm := 4e-4 + 1e-4*math.Sin(f*8*math.Pi)
			o, q, r := off, fq, rm
			pts[cl.Addr] = histlog.Point{
				T: t, St: st, Of: &o, Os: "r", Fq: &q, Rm: &r,
				Pl: 64, Tq: int64((t - (now - 24*3600)) / 64), Rs: "ok",
			}
		}
		_ = c.hl.Write(time.Unix(t, 0), pts)
	}
}

func statusCode(s string) int {
	switch s {
	case store.StatusOnline:
		return 1
	case store.StatusStale:
		return 2
	case store.StatusOffline:
		return 3
	}
	return 0
}

// LogStats 在启动时打印一次采集概况，方便排查。
func (c *Collector) LogStats() {
	s := c.Snapshot()
	log.Printf("采集状态: ok=%v synced=%v stratum=%d offset=%.3fms clients=%d",
		s.OK, s.Tracking.Synced, s.Tracking.Stratum, s.Tracking.SystemOffset*1000, s.ClientCount)
}
