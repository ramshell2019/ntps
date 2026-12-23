package httpapi

import (
	"encoding/json"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"ntps/internal/collector"
	"ntps/internal/config"
	"ntps/internal/store"
	"ntps/internal/sysinfo"
	"ntps/web"
)

// Version 是程序版本，构建时可用 -ldflags 覆盖。
var Version = "1.0.0"

// Server 汇总 Web/API 依赖。
type Server struct {
	cfg   *config.Config
	st    *store.Store
	col   *collector.Collector
	mux   *http.ServeMux
	start time.Time
}

// New 构造 Server 并注册路由。
func New(cfg *config.Config, st *store.Store, col *collector.Collector) *Server {
	s := &Server{cfg: cfg, st: st, col: col, start: time.Now()}
	s.routes()
	return s
}

func (s *Server) routes() {
	m := http.NewServeMux()
	m.HandleFunc("GET /{$}", s.handleIndex)
	m.HandleFunc("GET /static/{name}", s.handleStatic)
	m.HandleFunc("GET /healthz", s.handleHealth)
	m.HandleFunc("GET /metrics", s.handleMetrics)
	m.HandleFunc("GET /api/v1/overview", s.handleOverview)
	m.HandleFunc("GET /api/v1/upstream", s.handleUpstream)
	m.HandleFunc("GET /api/v1/sources", s.handleSources)
	m.HandleFunc("GET /api/v1/clients", s.handleClients)
	m.HandleFunc("GET /api/v1/sniff", s.handleSniff)
	m.HandleFunc("GET /api/v1/clients/{addr}", s.handleClient)
	m.HandleFunc("GET /api/v1/clients/{addr}/history", s.handleClientHistory)
	m.HandleFunc("GET /api/v1/history", s.handleHistoryStats)
	m.HandleFunc("GET /api/v1/events", s.handleEvents)
	m.HandleFunc("GET /api/v1/series", s.handleSeries)
	m.HandleFunc("GET /api/v1/config", s.handleConfig)
	m.HandleFunc("POST /api/v1/report", s.handleReport)
	s.mux = m
}

// Handler 返回带鉴权与安全响应头的最终 handler。
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Referrer-Policy", "no-referrer")

		if r.URL.Path == "/healthz" {
			s.mux.ServeHTTP(w, r)
			return
		}
		// 只读模式：除了 GET/HEAD 一律拒绝（含客户端上报），页面只保留查看能力。
		// 放在鉴权之前，保证"免登录 + 只读"的组合也不会被任何写方法穿过去。
		if s.cfg.ReadOnly && r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "403 readonly: 本实例为只读模式，不接受任何写操作", http.StatusForbidden)
			return
		}
		if s.cfg.MetricsPublic && r.URL.Path == "/metrics" {
			s.mux.ServeHTTP(w, r)
			return
		}
		if s.cfg.Auth.Enabled && !s.authorized(r) {
			realm := s.cfg.Auth.Realm
			if realm == "" {
				realm = "NTPS"
			}
			w.Header().Set("WWW-Authenticate", `Basic realm="`+realm+`"`)
			http.Error(w, "401 unauthorized", http.StatusUnauthorized)
			return
		}
		s.mux.ServeHTTP(w, r)
	})
}

func (s *Server) authorized(r *http.Request) bool {
	u, p, ok := r.BasicAuth()
	if !ok {
		return false
	}
	if subtleCompare(u, s.cfg.Auth.Username) != 1 {
		return false
	}
	return VerifyPassword(p, s.cfg.Auth.PasswordHash)
}

func subtleCompare(a, b string) int {
	return len2cmp(a, b)
}

// len2cmp 用等长比较规避用户名枚举带来的时序差异。
func len2cmp(a, b string) int {
	if len(a) != len(b) {
		return 0
	}
	for i := 0; i < len(a); i++ {
		if a[i] != b[i] {
			return 0
		}
	}
	return 1
}

// ---------- 基础页面 ----------

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	b, err := web.FS.ReadFile("index.html")
	if err != nil {
		http.Error(w, "界面资源缺失", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b)
}

func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	switch name {
	case "app.js":
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	case "style.css":
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
	default:
		http.NotFound(w, r)
		return
	}
	b, err := web.FS.ReadFile(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	snap := s.col.Snapshot()
	writeJSON(w, map[string]any{
		"status":     "ok",
		"version":    Version,
		"uptime_s":   int(time.Since(s.start).Seconds()),
		"last_ok":    snap.LastOKUnix,
		"collect_ok": snap.OK,
	})
}

// ---------- 概览 ----------

type overviewResp struct {
	Version      string             `json:"version"`
	Now          int64              `json:"now"`
	NowMs        int64              `json:"now_ms"`
	Collect      collector.Snapshot `json:"collect"`
	Counts       map[string]int     `json:"counts"`
	Thresholds   config.Thresholds  `json:"thresholds"`
	Config       map[string]any     `json:"config"`
	Events       []store.Event      `json:"events"`
	UptimeSecond int64              `json:"uptime_s"`
	System       sysinfo.Info       `json:"system"`
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	snap := s.col.Snapshot()
	sys := sysinfo.Get()
	if s.cfg.Demo {
		sys = sysinfo.Demo(sys)
	}
	writeJSON(w, overviewResp{
		Version:      Version,
		Now:          time.Now().Unix(),
		NowMs:        time.Now().UnixMilli(),
		Collect:      snap,
		Counts:       s.st.Counts(),
		Thresholds:   s.cfg.Thresholds,
		Events:       s.st.Events(8, ""),
		UptimeSecond: int64(time.Since(s.start).Seconds()),
		System:       sys,
		Config: map[string]any{
			"collect_interval_s": s.cfg.Chrony.CollectIntervalS,
			"online_window_s":    s.cfg.Clients.OnlineWindowS,
			"offline_after_s":    s.cfg.Clients.OfflineAfterS,
			"report_enabled":     s.cfg.Clients.ReportEnabled,
			"prometheus_url":     s.cfg.Prometheus.URL,
			"retention_hours":    s.cfg.Local.RetentionHours,
			"demo":               s.cfg.Demo,
		},
	})
}

func (s *Server) handleUpstream(w http.ResponseWriter, r *http.Request) {
	snap := s.col.Snapshot()
	writeJSON(w, map[string]any{
		"at":           snap.At,
		"ok":           snap.OK,
		"err":          snap.Err,
		"tracking":     snap.Tracking,
		"sources":      snap.Sources,
		"server_stats": snap.ServerStats,
		"rx_rate":      snap.RxRate,
		"tx_rate":      snap.TxRate,
		"chrony":       snap.ChronyVer,
		"thresholds":   s.cfg.Thresholds,
	})
}

func (s *Server) handleSources(w http.ResponseWriter, r *http.Request) {
	snap := s.col.Snapshot()
	writeJSON(w, map[string]any{"at": snap.At, "items": snap.Sources})
}

// ---------- 客户端 ----------

func (s *Server) handleClients(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	kw := strings.ToLower(strings.TrimSpace(q.Get("q")))
	status := q.Get("status")
	sortBy := q.Get("sort")
	if sortBy == "" {
		sortBy = "addr"
	}
	page, _ := strconv.Atoi(q.Get("page"))
	if page < 1 {
		page = 1
	}
	size, _ := strconv.Atoi(q.Get("size"))
	if size <= 0 || size > 500 {
		size = 50
	}

	all := s.st.Clients()
	filtered := make([]store.ClientView, 0, len(all))
	for _, c := range all {
		if status != "" && status != "all" && c.Status != status {
			continue
		}
		if kw != "" && !strings.Contains(strings.ToLower(c.Addr), kw) && !strings.Contains(strings.ToLower(c.Hostname), kw) {
			continue
		}
		filtered = append(filtered, c)
	}

	switch sortBy {
	case "last":
		sort.SliceStable(filtered, func(i, j int) bool { return filtered[i].LastAgo < filtered[j].LastAgo })
	case "offset":
		sort.SliceStable(filtered, func(i, j int) bool {
			return absOf(filtered[i]) > absOf(filtered[j])
		})
	case "ntp":
		sort.SliceStable(filtered, func(i, j int) bool { return filtered[i].NTP > filtered[j].NTP })
	}

	total := len(filtered)
	from := (page - 1) * size
	if from > total {
		from = total
	}
	to := from + size
	if to > total {
		to = total
	}

	snap := s.col.Snapshot()
	writeJSON(w, map[string]any{
		"total":  total,
		"page":   page,
		"size":   size,
		"counts": s.st.Counts(),
		"items":  filtered[from:to],
		// clients_ok=false 表示 chronyc clients 被拒（ntpsd 非 root/chrony）。
		// chrony 3.x/4.x 不写客户端日志文件，没有兜底：此时页面必须明确告知，而不是显示空表。
		"capability": map[string]any{
			"clients_ok":  snap.ClientsOK,
			"clients_err": snap.ClientsErr,
		},
	})
}

func absOf(c store.ClientView) float64 {
	if c.Report == nil {
		return -1
	}
	if c.Report.Offset < 0 {
		return -c.Report.Offset
	}
	return c.Report.Offset
}

func (s *Server) handleClient(w http.ResponseWriter, r *http.Request) {
	addr := r.PathValue("addr")
	c, ok := s.st.Client(addr)
	if !ok {
		// 台账里没有（例如 chronyc 被拒、只有旁路抓包数据）时，仍尽量给出旁路观测。
		if sc, sniffed := s.col.SniffClient(addr); sniffed {
			writeJSON(w, map[string]any{"client": nil, "sniff": sc, "reports": []any{}})
			return
		}
		http.Error(w, "客户端不存在", http.StatusNotFound)
		return
	}
	resp := map[string]any{
		"client":    c,
		"reports":   s.st.ReportHistory(addr),
		"source_ip": r.RemoteAddr,
		"history":   s.historyMeta(addr),
	}
	if s.cfg.Chrony.EnableNTPData {
		if d, err := s.col.NTPData(addr); err == nil {
			resp["ntpdata"] = d
		} else {
			resp["ntpdata_error"] = err.Error()
		}
	}
	if sc, ok := s.col.SniffClient(addr); ok {
		resp["sniff"] = sc
	}
	writeJSON(w, resp)
}

// handleSniff 返回旁路抓包的客户端列表。
// 这是"没有 chronyc 特权 + 没有 agent"时唯一的客户端视角。
func (s *Server) handleSniff(w http.ResponseWriter, r *http.Request) {
	clients, st := s.col.Sniff()
	writeJSON(w, map[string]any{"stats": st, "items": clients})
}

// ---------- 本地同步历史（JSON 分片） ----------

// historyMeta 给客户端详情页用：告诉页面"历史存在哪、多久一个点"。
func (s *Server) historyMeta(addr string) map[string]any {
	h := s.col.History()
	st := h.Stats()
	day := time.Now().Format("2006-01-02")
	return map[string]any{
		"enabled":        st.Enabled,
		"dir":            st.Dir,
		"interval_s":     st.IntervalS,
		"retention_days": st.RetentionDays,
		"files":          h.Files(addr, day),
	}
}

// handleClientHistory 返回某客户端在时间窗内的每次同步记录。
// 参数：days（1~90，默认 1）、from/to（unix 秒，优先于 days）、limit（默认 1000，上限 20000）。
func (s *Server) handleClientHistory(w http.ResponseWriter, r *http.Request) {
	addr := r.PathValue("addr")
	h := s.col.History()
	if !h.Enabled() {
		writeJSON(w, map[string]any{"addr": addr, "enabled": false, "count": 0, "points": []any{},
			"note": "本地同步历史未启用（配置 history.enabled）"})
		return
	}
	q := r.URL.Query()
	to, _ := strconv.ParseInt(q.Get("to"), 10, 64)
	if to <= 0 {
		to = time.Now().Unix()
	}
	from, _ := strconv.ParseInt(q.Get("from"), 10, 64)
	if from <= 0 {
		days, _ := strconv.Atoi(q.Get("days"))
		if days <= 0 {
			days = 1
		}
		if days > 90 {
			days = 90
		}
		from = to - int64(days)*86400
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 {
		limit = 1000
	}
	if limit > 20000 {
		limit = 20000
	}

	points, err := h.Query(addr, from, to, limit)
	if err != nil {
		http.Error(w, "读取历史失败："+err.Error(), http.StatusInternalServerError)
		return
	}
	st := h.Stats()
	writeJSON(w, map[string]any{
		"addr":           addr,
		"enabled":        true,
		"from":           from,
		"to":             to,
		"count":          len(points),
		"interval_s":     st.IntervalS,
		"retention_days": st.RetentionDays,
		"dir":            st.Dir,
		"points":         points,
	})
}

// handleHistoryStats 返回本地历史整体占用（页面"配置与接口"页展示）。
func (s *Server) handleHistoryStats(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, s.col.History().Stats())
}

// ---------- 事件 / 历史 ----------

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	writeJSON(w, map[string]any{"items": s.st.Events(limit, r.URL.Query().Get("kind"))})
}

func (s *Server) handleSeries(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	name := q.Get("metric")
	if name == "" {
		http.Error(w, "缺少 metric 参数", http.StatusBadRequest)
		return
	}
	hours, _ := strconv.Atoi(q.Get("hours"))
	if hours <= 0 {
		hours = 24
	}
	since := time.Now().Add(-time.Duration(hours) * time.Hour).Unix()
	writeJSON(w, map[string]any{
		"metric": name,
		"since":  since,
		"points": s.st.Hist().Get(name, since),
	})
}

// ---------- 配置 ----------

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	conf := ""
	if b, err := readFileLimited(s.cfg.Chrony.ConfPath, 256*1024); err == nil {
		conf = string(b)
	}
	writeJSON(w, map[string]any{
		"listen":                  s.cfg.Listen,
		"data_dir":                s.cfg.DataDir,
		"chrony_bin":              s.cfg.Chrony.Bin,
		"chrony_host":             s.cfg.Chrony.Host,
		"chrony_port":             s.cfg.Chrony.Port,
		"collect_interval_s":      s.cfg.Chrony.CollectIntervalS,
		"sniff_enabled":           s.cfg.Sniff.Enabled,
		"sniff_iface":             s.cfg.Sniff.Iface,
		"prometheus_url":          s.cfg.Prometheus.URL,
		"retention_hours":         s.cfg.Local.RetentionHours,
		"online_window_s":         s.cfg.Clients.OnlineWindowS,
		"offline_after_s":         s.cfg.Clients.OfflineAfterS,
		"report_enabled":          s.cfg.Clients.ReportEnabled,
		"history_enabled":         s.cfg.History.Enabled,
		"history_interval_s":      s.cfg.History.IntervalS,
		"history_retention_days":  s.cfg.History.RetentionDays,
		"history_max_shard_bytes": s.cfg.History.MaxShardBytes,
		"thresholds":              s.cfg.Thresholds,
		"auth_user":               s.cfg.Auth.Username,
		"auth_enabled":            s.cfg.Auth.Enabled,
		"readonly":                s.cfg.ReadOnly,
		"chrony_conf":             conf,
		"demo":                    s.cfg.Demo,
	})
}

// ---------- 客户端上报 ----------

type reportReq struct {
	Hostname string `json:"hostname"`
	TS       int64  `json:"ts"`
	Tracking struct {
		Offset  float64 `json:"offset"`
		RMS     float64 `json:"rms"`
		Freq    float64 `json:"freq"`
		Stratum int     `json:"stratum"`
		RefName string  `json:"ref_name"`
		Leap    string  `json:"leap"`
		Synced  bool    `json:"synced"`
	} `json:"tracking"`
	SourcesTotal int    `json:"sources_total"`
	SourcesOK    int    `json:"sources_ok"`
	AgentVersion string `json:"agent_version"`
}

func (s *Server) handleReport(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.Clients.ReportEnabled {
		http.Error(w, "客户端上报未启用", http.StatusForbidden)
		return
	}
	if !tokenEqual(r.Header.Get("X-NTPS-Token"), s.cfg.Clients.ReportToken) {
		http.Error(w, "上报令牌无效", http.StatusUnauthorized)
		return
	}
	var req reportReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024)).Decode(&req); err != nil {
		http.Error(w, "请求体解析失败", http.StatusBadRequest)
		return
	}
	ip := clientIP(r)
	now := time.Now().Unix()
	ts := req.TS
	if ts == 0 || ts > now+300 || ts < now-3600 {
		ts = now
	}

	rp := store.Report{
		TS:           ts,
		Hostname:     strings.TrimSpace(req.Hostname),
		Offset:       req.Tracking.Offset,
		RMS:          req.Tracking.RMS,
		Freq:         req.Tracking.Freq,
		Stratum:      req.Tracking.Stratum,
		RefName:      req.Tracking.RefName,
		Leap:         req.Tracking.Leap,
		Synced:       req.Tracking.Synced,
		SourcesTotal: req.SourcesTotal,
		SourcesOK:    req.SourcesOK,
		AgentVersion: req.AgentVersion,
	}
	before, existed := s.st.Client(ip)
	s.st.PutReport(ip, rp)
	after, _ := s.st.Client(ip)

	if existed && before.ReportState != after.ReportState {
		lvl := "info"
		if after.ReportState == store.ReportCrit || after.ReportState == store.ReportUnsync {
			lvl = "warn"
		}
		s.st.AddEvent(lvl, "report", ip, "客户端自报同步状态变化: "+before.ReportState+" -> "+after.ReportState)
	} else if !existed {
		s.st.AddEvent("info", "report", ip, "客户端开始上报同步状态: "+rp.Hostname)
	}
	writeJSON(w, map[string]any{"ok": true, "addr": ip, "state": after.ReportState})
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// ---------- 工具 ----------

func writeJSON(w http.ResponseWriter, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "序列化失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b)
}
