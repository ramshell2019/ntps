// Package store 维护"下游客户端台账"和"事件流"。
//
// 设计取舍：
//   - 指标时序数据交给 Prometheus 长期保存，本地只保留最近 N 小时的环形缓冲用于页面趋势图；
//   - 客户端台账是 ntpsd 独有的信息（chronyd 内存表重启即丢），因此落盘为 JSON 快照；
//   - 事件单独追加写入 events.jsonl，便于审计和事后追溯（即使 ntpsd 重启也不丢）。
package store

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"ntps/internal/chrony"
	"ntps/internal/config"
)

// 客户端在线状态。
const (
	StatusOnline  = "online"
	StatusStale   = "stale"
	StatusOffline = "offline"
)

// 客户端自报状态。
const (
	ReportOK      = "ok"
	ReportWarn    = "warn"
	ReportCrit    = "crit"
	ReportUnsync  = "unsynced"
	ReportNone    = "none"
)

// Report 是客户端主动上报的一次同步状态（来自客户端本机 chronyc tracking）。
type Report struct {
	TS           int64   `json:"ts"`
	Hostname     string  `json:"hostname"`
	Offset       float64 `json:"offset"`    // 客户端本机时钟偏差（秒）
	RMS          float64 `json:"rms"`       // 秒
	Freq         float64 `json:"freq"`      // ppm
	Stratum      int     `json:"stratum"`
	RefName      string  `json:"ref_name"`
	Leap         string  `json:"leap"`
	Synced       bool    `json:"synced"`
	SourcesTotal int     `json:"sources_total"`
	SourcesOK    int     `json:"sources_ok"`
	AgentVersion string  `json:"agent_version"`
}

// Client 是一个下游客户端（NTP 客户端）的台账记录。
type Client struct {
	Addr         string   `json:"addr"`
	Hostname     string   `json:"hostname,omitempty"`
	FirstSeen    int64    `json:"first_seen"`
	LastSeen     int64    `json:"last_seen"`
	NTP          int64    `json:"ntp"`
	Drop         int64    `json:"drop"`
	Interval     int      `json:"interval"`
	OfflineSince int64    `json:"offline_since,omitempty"`
	Report       *Report  `json:"report,omitempty"`
	Reports      []Report `json:"-"` // 仅内存保留，用于单客户端曲线
}

// ClientView 是给前端的只读视图（带派生状态）。
type ClientView struct {
	Addr        string  `json:"addr"`
	Hostname    string  `json:"hostname"`
	FirstSeen   int64   `json:"first_seen"`
	LastSeen    int64   `json:"last_seen"`
	LastAgo     int64   `json:"last_ago"`
	NTP         int64   `json:"ntp"`
	Drop        int64   `json:"drop"`
	Interval    int     `json:"interval"`
	Status      string  `json:"status"`
	ReportState string  `json:"report_state"`
	Report      *Report `json:"report"`
}

// Event 是一条可审计的事件记录。
type Event struct {
	ID      int64  `json:"id"`
	TS      int64  `json:"ts"`
	Level   string `json:"level"` // info / warn / crit
	Kind    string `json:"kind"`  // sync / source / client / report / collector
	Subject string `json:"subject"`
	Message string `json:"message"`
}

type persisted struct {
	Version     int       `json:"version"`
	SavedAt     int64     `json:"saved_at"`
	Clients     []*Client `json:"clients"`
	Events      []Event   `json:"events"`
	NextEventID int64     `json:"next_event_id"`
}

// Store 是进程内的台账 + 事件 + 环形历史。
type Store struct {
	mu     sync.RWMutex
	cfg    *config.Config
	clients map[string]*Client
	events []Event
	nextID int64
	hist   *Ring
	dedup  map[string]int64

	statePath string
	eventPath string
	eventFile *os.File
}

// New 创建 Store（不读盘）。
func New(cfg *config.Config) *Store {
	interval := cfg.Chrony.CollectIntervalS
	points := cfg.Local.RetentionHours * 3600 / maxI(interval, 5)
	s := &Store{
		cfg:      cfg,
		clients:  make(map[string]*Client, 512),
		hist:     NewRing(points),
		dedup:    make(map[string]int64, 64),
		nextID:   1,
	}
	s.statePath = filepath.Join(cfg.DataDir, "state.json")
	s.eventPath = filepath.Join(cfg.DataDir, "events.jsonl")
	return s
}

func maxI(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// Hist 返回环形历史缓冲。
func (s *Store) Hist() *Ring { return s.hist }

// Load 从磁盘恢复台账与事件。
func (s *Store) Load() error {
	if err := os.MkdirAll(s.cfg.DataDir, 0o750); err != nil {
		return err
	}
	b, err := os.ReadFile(s.statePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var p persisted
	if err := json.Unmarshal(b, &p); err != nil {
		return fmt.Errorf("state.json 解析失败: %w", err)
	}
	s.mu.Lock()
	for _, c := range p.Clients {
		if c == nil || c.Addr == "" {
			continue
		}
		s.clients[c.Addr] = c
	}
	s.events = p.Events
	if p.NextEventID > 0 {
		s.nextID = p.NextEventID
	}
	s.mu.Unlock()
	return nil
}

// Save 原子落盘（临时文件 + rename）。
func (s *Store) Save() error {
	s.mu.RLock()
	p := persisted{Version: 1, SavedAt: time.Now().Unix(), NextEventID: s.nextID}
	p.Clients = make([]*Client, 0, len(s.clients))
	for _, c := range s.clients {
		p.Clients = append(p.Clients, c)
	}
	p.Events = append([]Event(nil), s.events...)
	s.mu.RUnlock()

	b, err := json.Marshal(&p)
	if err != nil {
		return err
	}
	tmp := s.statePath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, s.statePath)
}

// RunAutosave 周期性落盘，直到 ctx 结束（由调用方控制 ticker）。
func (s *Store) AutosaveOnce() error { return s.Save() }

// AddEvent 写一条事件。相同 kind+subject 在去重窗口内只记录一次，避免抖动刷屏。
func (s *Store) AddEvent(level, kind, subject, msg string) *Event {
	now := time.Now()
	key := kind + "|" + subject
	// 采集类错误（如 chronyc 权限被拒）通常是持续状态，去重窗口放长到 10 分钟，
	// 避免每轮采集都刷一条相同事件；客户端/时间源的跳变仍用 90 秒。
	window := int64(90)
	if kind == "collector" {
		window = 600
	}
	s.mu.Lock()
	if t, ok := s.dedup[key]; ok && now.Unix()-t < window {
		s.mu.Unlock()
		return nil
	}
	s.dedup[key] = now.Unix()
	ev := Event{ID: s.nextID, TS: now.Unix(), Level: level, Kind: kind, Subject: subject, Message: msg}
	s.nextID++
	s.events = append(s.events, ev)
	if keep := s.cfg.Local.EventKeep; keep > 0 && len(s.events) > keep {
		s.events = s.events[len(s.events)-keep:]
	}
	s.mu.Unlock()

	s.appendEventFile(&ev)
	return &ev
}

func (s *Store) appendEventFile(ev *Event) {
	f, err := os.OpenFile(s.eventPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o640)
	if err != nil {
		return
	}
	defer f.Close()
	b, err := json.Marshal(ev)
	if err != nil {
		return
	}
	f.Write(append(b, '\n'))
}

// Events 返回最近的事件（新到旧），kind 为空表示全部。
func (s *Store) Events(limit int, kind string) []Event {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Event, 0, limit)
	for i := len(s.events) - 1; i >= 0; i-- {
		if kind != "" && s.events[i].Kind != kind {
			continue
		}
		out = append(out, s.events[i])
		if len(out) >= limit {
			break
		}
	}
	return out
}

// UpsertClient 用 chronyc clients 的一条记录更新台账。
// 返回 (是否首次出现, 是否从离线恢复)。
func (s *Store) UpsertClient(c chrony.ClientStat, now int64) (created, recovered bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cl, ok := s.clients[c.Addr]
	if !ok {
		cl = &Client{Addr: c.Addr, FirstSeen: now}
		s.clients[c.Addr] = cl
		created = true
	}
	// chrony 的 Last 列是"距上次收到该客户端报文的秒数"，用它回推真实请求时刻，
	// 否则每次采集都会把 LastSeen 刷新成 now，离线的客户端永远显示在线。
	seen := now - int64(c.LastAgo)
	if c.LastAgo <= 0 || seen > now {
		seen = now
	}
	if seen > cl.LastSeen {
		cl.LastSeen = seen
	}
	if cl.OfflineSince > 0 && now-seen <= int64(s.cfg.Clients.OnlineWindowS) {
		recovered = true
		cl.OfflineSince = 0
	}
	if c.NTP > 0 {
		cl.NTP = c.NTP
	}
	cl.Drop = c.Drop
	cl.Interval = c.IntS
	return created, recovered
}

// MarkOffline 把超过阈值未发包的客户端标记为离线，返回本次新转为离线的列表。
func (s *Store) MarkOffline(now int64) []string {
	limit := int64(s.cfg.Clients.OfflineAfterS)
	s.mu.Lock()
	defer s.mu.Unlock()
	var changed []string
	for _, c := range s.clients {
		if limit <= 0 || c.LastSeen == 0 {
			continue
		}
		if now-c.LastSeen > limit && c.OfflineSince == 0 {
			c.OfflineSince = now
			changed = append(changed, c.Addr)
		}
	}
	return changed
}

// PutReport 记录客户端主动上报。
func (s *Store) PutReport(addr string, r Report) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cl, ok := s.clients[addr]
	if !ok {
		cl = &Client{Addr: addr, FirstSeen: r.TS}
		s.clients[addr] = cl
	}
	if r.Hostname != "" {
		cl.Hostname = r.Hostname
	}
	if cl.LastSeen < r.TS {
		cl.LastSeen = r.TS
	}
	cl.OfflineSince = 0
	rr := r
	cl.Report = &rr
	cl.Reports = append(cl.Reports, rr)
	if n := s.cfg.Clients.ReportHistory; len(cl.Reports) > n {
		cl.Reports = cl.Reports[len(cl.Reports)-n:]
	}
}

// ReportHistory 返回某客户端的自报历史。
func (s *Store) ReportHistory(addr string) []Report {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cl, ok := s.clients[addr]
	if !ok {
		return nil
	}
	out := make([]Report, len(cl.Reports))
	copy(out, cl.Reports)
	return out
}

// statusOf 按最后发包时间判断在线状态。
func (s *Store) statusOf(c *Client, now int64) string {
	window := int64(s.cfg.Clients.OnlineWindowS)
	limit := int64(s.cfg.Clients.OfflineAfterS)
	age := now - c.LastSeen
	switch {
	case age <= window:
		return StatusOnline
	case age <= limit:
		return StatusStale
	default:
		return StatusOffline
	}
}

// reportState 按客户端自报的偏差判断其同步质量。
func (s *Store) reportState(r *Report) string {
	if r == nil {
		return ReportNone
	}
	if !r.Synced {
		return ReportUnsync
	}
	ms := abs(r.Offset) * 1000
	switch {
	case ms >= s.cfg.Thresholds.ClientOffsetCritMS:
		return ReportCrit
	case ms >= s.cfg.Thresholds.ClientOffsetWarnMS:
		return ReportWarn
	default:
		return ReportOK
	}
}

func abs(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

// view 把内部记录转成只读视图。
func (s *Store) view(c *Client, now int64) ClientView {
	v := ClientView{
		Addr:        c.Addr,
		Hostname:    c.Hostname,
		FirstSeen:   c.FirstSeen,
		LastSeen:    c.LastSeen,
		LastAgo:     now - c.LastSeen,
		NTP:         c.NTP,
		Drop:        c.Drop,
		Interval:    c.Interval,
		Status:      s.statusOf(c, now),
		ReportState: s.reportState(c.Report),
		Report:      c.Report,
	}
	return v
}

// Clients 返回按 IP 升序排列的客户端视图。
func (s *Store) Clients() []ClientView {
	now := time.Now().Unix()
	s.mu.RLock()
	out := make([]ClientView, 0, len(s.clients))
	for _, c := range s.clients {
		out = append(out, s.view(c, now))
	}
	s.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return ipLess(out[i].Addr, out[j].Addr) })
	return out
}

// Client 返回单个客户端视图。
func (s *Store) Client(addr string) (ClientView, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	c, ok := s.clients[addr]
	if !ok {
		return ClientView{}, false
	}
	return s.view(c, time.Now().Unix()), true
}

// Counts 汇总各类状态数量。
func (s *Store) Counts() map[string]int {
	now := time.Now().Unix()
	got := map[string]int{StatusOnline: 0, StatusStale: 0, StatusOffline: 0, "total": 0}
	s.mu.RLock()
	for _, c := range s.clients {
		got["total"]++
		got[s.statusOf(c, now)]++
		if c.Report != nil && s.reportState(c.Report) == ReportUnsync {
			got["reported_unsync"]++
		}
	}
	s.mu.RUnlock()
	return got
}

// ipLess 按 IPv4 数值排序，非 IPv4 走字符串比较。
func ipLess(a, b string) bool {
	ia, oka := ipv4Key(a)
	ib, okb := ipv4Key(b)
	if oka && okb {
		return ia < ib
	}
	return strings.Compare(a, b) < 0
}

func ipv4Key(s string) (uint32, bool) {
	parts := strings.Split(s, ".")
	if len(parts) != 4 {
		return 0, false
	}
	var v uint32
	for _, p := range parts {
		n := 0
		if p == "" || len(p) > 3 {
			return 0, false
		}
		for i := 0; i < len(p); i++ {
			if p[i] < '0' || p[i] > '9' {
				return 0, false
			}
			n = n*10 + int(p[i]-'0')
		}
		if n > 255 {
			return 0, false
		}
		v = v<<8 | uint32(n)
	}
	return v, true
}
