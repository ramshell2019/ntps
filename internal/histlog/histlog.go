// Package histlog 把「每台客户端的同步记录」以 JSON Lines 落到本地磁盘。
//
// 为什么要切片：
//   - 500 台客户端 × 每 5 分钟一个点 ≈ 14.4 万行/天。若全塞一个文件，一个月 400 万行、
//     几百 MB，查单台要全文件扫描，必然变慢。
//   - 因此按「天目录 + 单客户端文件」切片：history/2026-12-21/10.11.10.46.jsonl，
//     单文件一天只有 288 行（约 30KB），查一台某天就是读一个 30KB 文件，毫秒级。
//   - 再叠一层硬上限 max_shard_bytes：单文件超过阈值自动切成 ip.2.jsonl、ip.3.jsonl…，
//     保证任何配置（例如把间隔调到 15s）都不会产生超大单文件。
//
// 行格式（字段短名是为了省空间，含义固定，改动需升 schema 版本字段 v）：
//
//	{"v":1,"t":1797839540,"st":1,"of":0.000123,"os":"s","fq":-3.2,"rm":0.0004,
//	 "pl":64,"nq":4,"tq":1234,"dr":0,"rs":"ok"}
//
//	t   采样时间（unix 秒）
//	st  在线状态 1=在线 2=迟滞 3=离线
//	of  客户端时钟偏差（秒，正=客户端偏快）；os 指明来源 r=客户端自报 s=旁路估计
//	fq  频率 ppm、rm  RMS 秒（仅自报有）
//	pl  轮询间隔秒、nq 本周期新增请求数、tq 累计请求数、dr 丢弃数
//	rs  客户端自报状态 ok/warn/crit/unsynced（无上报则为空）
package histlog

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// SchemaVersion 是行格式版本，字段语义变化时递增。
const SchemaVersion = 1

// Point 是一条客户端同步记录。
type Point struct {
	V  int      `json:"v,omitempty"`
	T  int64    `json:"t"`
	St int      `json:"st"`
	Of *float64 `json:"of,omitempty"`
	Os string   `json:"os,omitempty"`
	Fq *float64 `json:"fq,omitempty"`
	Rm *float64 `json:"rm,omitempty"`
	Pl int      `json:"pl,omitempty"`
	Nq int64    `json:"nq,omitempty"`
	Tq int64    `json:"tq,omitempty"`
	Dr int64    `json:"dr,omitempty"`
	Rs string   `json:"rs,omitempty"`
}

// Options 是历史写入参数。
type Options struct {
	Enabled       bool
	IntervalS     int
	RetentionDays int
	MaxShardBytes int64
}

// Writer 负责按天/按客户端切片写入与查询。
type Writer struct {
	dir  string
	opt  Options
	mu   sync.Mutex
	last time.Time // 上次落点时间
	prev map[string]prevState

	lastClean time.Time
	err       string
	writes    int64
	points    int64
	bytes     int64
	cleanErr  string
}

type prevState struct {
	ntp int64
	dr  int64
}

// New 创建写入器；dir 一般是 <data_dir>/history。
func New(dir string, opt Options) *Writer {
	if opt.IntervalS < 30 {
		opt.IntervalS = 30
	}
	if opt.RetentionDays < 1 {
		opt.RetentionDays = 1
	}
	if opt.MaxShardBytes < 1024 {
		opt.MaxShardBytes = 1024
	}
	w := &Writer{dir: dir, opt: opt, prev: make(map[string]prevState, 512)}
	if opt.Enabled {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			w.err = err.Error()
		}
	}
	return w
}

// Enabled 报告是否启用本地历史。
func (w *Writer) Enabled() bool { return w != nil && w.opt.Enabled }

// Due 判断此刻是否需要落一个新点（按 interval 节流，不是每个采集周期都写）。
func (w *Writer) Due(now time.Time) bool {
	if !w.Enabled() {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.last.IsZero() {
		return true
	}
	// 时间倒退（NTP 步进 / 测试补历史）时不能拦，否则会一直不落点
	if now.Before(w.last) {
		return true
	}
	return now.Sub(w.last) >= time.Duration(w.opt.IntervalS)*time.Second
}

// Write 落一批客户端点。调用方用 Due 节流，或直接调用由内部自行判断。
func (w *Writer) Write(now time.Time, pts map[string]Point) error {
	if !w.Enabled() || len(pts) == 0 {
		return nil
	}
	w.mu.Lock()
	if !w.last.IsZero() && !now.Before(w.last) &&
		now.Sub(w.last) < time.Duration(w.opt.IntervalS)*time.Second {
		w.mu.Unlock()
		return nil
	}
	w.last = now
	// 差分（本周期新增请求数）依赖 prev，切分片要读文件大小，都在同一把锁里做，
	// 保证同一时刻只有一个 goroutine 在写，也不会与 prev 的读写产生竞争。
	lines := make(map[string][]byte, len(pts))
	for ip, p := range pts {
		if !safeName(ip) {
			continue
		}
		p.V = SchemaVersion
		if ps, ok := w.prev[ip]; ok && p.Tq >= ps.ntp {
			p.Nq = p.Tq - ps.ntp
		}
		w.prev[ip] = prevState{ntp: p.Tq, dr: p.Dr}
		b, err := json.Marshal(p)
		if err != nil {
			continue
		}
		lines[ip] = append(b, '\n')
	}
	w.mu.Unlock()

	day := now.Format("2006-01-02")
	dir := filepath.Join(w.dir, day)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		w.noteErr(err)
		return err
	}

	var firstErr error
	var wroteBytes int64
	var wrotePoints int64
	for ip, line := range lines {
		path, err := w.pickShard(dir, ip, int64(len(line)))
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if _, err := f.Write(line); err != nil {
			if firstErr == nil {
				firstErr = err
			}
		} else {
			wroteBytes += int64(len(line))
			wrotePoints++
		}
		_ = f.Close()
	}

	w.mu.Lock()
	w.writes++
	w.points += wrotePoints
	w.bytes += wroteBytes
	if firstErr != nil {
		w.err = firstErr.Error()
	} else {
		w.err = ""
	}
	needClean := w.lastClean.IsZero() || now.Sub(w.lastClean) > 23*time.Hour
	w.mu.Unlock()

	if needClean {
		w.cleanup(now)
	}
	if firstErr != nil {
		return firstErr
	}
	return nil
}

// pickShard 返回该客户端当天应写入的分片文件；超过上限就顺延序号。
// 序号用 "~N" 而不是 ".N"，否则 10.11.10.46 与 10.11.10.4 的分片名会互相混淆。
func (w *Writer) pickShard(dir, ip string, incoming int64) (string, error) {
	for i := 1; i <= 999; i++ {
		name := ip + ".jsonl"
		if i > 1 {
			name = fmt.Sprintf("%s~%d.jsonl", ip, i)
		}
		path := filepath.Join(dir, name)
		st, err := os.Stat(path)
		if os.IsNotExist(err) {
			return path, nil
		}
		if err != nil {
			return "", err
		}
		if st.Size()+incoming <= w.opt.MaxShardBytes {
			return path, nil
		}
	}
	return "", fmt.Errorf("分片序号耗尽：%s", ip)
}

// shardPaths 精确列出某客户端在一天里的所有分片（不会误匹配同前缀的其它 IP）。
func shardPaths(dir, ip string) []string {
	out := make([]string, 0, 4)
	if st, err := os.Stat(filepath.Join(dir, ip+".jsonl")); err == nil && !st.IsDir() {
		out = append(out, filepath.Join(dir, ip+".jsonl"))
	}
	extra, _ := filepath.Glob(filepath.Join(dir, globSafe(ip)+"~*.jsonl"))
	out = append(out, extra...)
	sort.Slice(out, func(i, j int) bool { return shardOrder(out[i]) < shardOrder(out[j]) })
	return out
}

// Query 返回某客户端在 [from,to] 内的记录，按时间升序；limit>0 时只保留最新的 limit 条。
func (w *Writer) Query(ip string, from, to int64, limit int) ([]Point, error) {
	if !safeName(ip) {
		return nil, fmt.Errorf("非法地址：%s", ip)
	}
	if to <= 0 {
		to = time.Now().Unix()
	}
	if from <= 0 || from > to {
		from = to - 86400
	}
	out := make([]Point, 0, 512)
	day := time.Unix(from, 0).Truncate(24 * time.Hour)
	end := time.Unix(to, 0)
	for !day.After(end) {
		d := filepath.Join(w.dir, day.Format("2006-01-02"))
		for _, p := range shardPaths(d, ip) {
			if err := readRange(p, from, to, &out); err != nil {
				return nil, err
			}
		}
		day = day.AddDate(0, 0, 1)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].T < out[j].T })
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

func readRange(path string, from, to int64, out *[]Point) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		b := sc.Bytes()
		if len(b) == 0 || b[0] != '{' {
			continue
		}
		var p Point
		if err := json.Unmarshal(b, &p); err != nil {
			continue // 单行损坏不影响整体查询
		}
		if p.T < from || p.T > to {
			continue
		}
		*out = append(*out, p)
	}
	return sc.Err()
}

// cleanup 删除超过保留期的日期目录。
func (w *Writer) cleanup(now time.Time) {
	cutoff := now.AddDate(0, 0, -w.opt.RetentionDays).Format("2006-01-02")
	entries, err := os.ReadDir(w.dir)
	if err != nil {
		w.mu.Lock()
		w.cleanErr = err.Error()
		w.mu.Unlock()
		return
	}
	var removed []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if _, err := time.Parse("2006-01-02", name); err != nil {
			continue
		}
		if name < cutoff {
			if err := os.RemoveAll(filepath.Join(w.dir, name)); err == nil {
				removed = append(removed, name)
			}
		}
	}
	w.mu.Lock()
	w.lastClean = now
	w.cleanErr = ""
	w.mu.Unlock()
	_ = removed
}

// Stats 汇总本地历史的磁盘占用。
type Stats struct {
	Enabled       bool   `json:"enabled"`
	Dir           string `json:"dir"`
	IntervalS     int    `json:"interval_s"`
	RetentionDays int    `json:"retention_days"`
	MaxShardBytes int64  `json:"max_shard_bytes"`
	Days          int    `json:"days"`
	Files         int    `json:"files"`
	Clients       int    `json:"clients"`
	Bytes         int64  `json:"bytes"`
	OldestDay     string `json:"oldest_day,omitempty"`
	NewestDay     string `json:"newest_day,omitempty"`
	LastWrite     int64  `json:"last_write,omitempty"`
	PointsWritten int64  `json:"points_written"`
	WriteErrors   int64  `json:"write_errors"`
	Err           string `json:"err,omitempty"`
	CleanErr      string `json:"clean_err,omitempty"`
}

// Stats 扫描目录得到真实占用（不复用内存计数，避免与实际文件不一致）。
func (w *Writer) Stats() Stats {
	s := Stats{Dir: w.dir, Enabled: w.opt.Enabled, IntervalS: w.opt.IntervalS,
		RetentionDays: w.opt.RetentionDays, MaxShardBytes: w.opt.MaxShardBytes}
	if !w.Enabled() {
		return s
	}
	w.mu.Lock()
	s.PointsWritten = w.points
	s.WriteErrors = w.writes
	s.Err = w.err
	s.CleanErr = w.cleanErr
	if !w.last.IsZero() {
		s.LastWrite = w.last.Unix()
	}
	w.mu.Unlock()

	entries, err := os.ReadDir(w.dir)
	if err != nil {
		s.Err = err.Error()
		return s
	}
	clients := make(map[string]struct{}, 512)
	var days []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := time.Parse("2006-01-02", e.Name()); err != nil {
			continue
		}
		days = append(days, e.Name())
		files, err := os.ReadDir(filepath.Join(w.dir, e.Name()))
		if err != nil {
			continue
		}
		for _, f := range files {
			if f.IsDir() || !strings.HasSuffix(f.Name(), ".jsonl") {
				continue
			}
			info, err := f.Info()
			if err != nil {
				continue
			}
			s.Files++
			s.Bytes += info.Size()
			clients[baseIP(f.Name())] = struct{}{}
		}
	}
	sort.Strings(days)
	s.Days = len(days)
	s.Clients = len(clients)
	if len(days) > 0 {
		s.OldestDay = days[0]
		s.NewestDay = days[len(days)-1]
	}
	return s
}

// Files 返回某客户端某天的分片路径（供页面提示"数据在哪"）。
func (w *Writer) Files(ip string, day string) []string {
	if !safeName(ip) {
		return nil
	}
	if day == "" {
		day = time.Now().Format("2006-01-02")
	}
	return shardPaths(filepath.Join(w.dir, day), ip)
}

func (w *Writer) noteErr(err error) {
	w.mu.Lock()
	w.err = err.Error()
	w.mu.Unlock()
}

// safeName 只允许 IP 里可能出现的字符，避免拼接路径时越权。
func safeName(ip string) bool {
	if ip == "" || len(ip) > 64 {
		return false
	}
	for _, r := range ip {
		switch {
		case r >= '0' && r <= '9':
		case r >= 'a' && r <= 'f':
		case r >= 'A' && r <= 'F':
		case r == '.' || r == ':' || r == '-' || r == '_':
		default:
			return false
		}
	}
	return !strings.Contains(ip, "..")
}

// globSafe 转义 glob 元字符（IPv6 里不会有 * ? [ ]，但保持严谨）。
func globSafe(s string) string {
	r := strings.NewReplacer(`*`, `\*`, `?`, `\?`, `[`, `\[`, `]`, `\]`)
	return r.Replace(s)
}

// baseIP 从文件名还原 IP：去掉 .jsonl 与可能的分片序号 "~N"。
func baseIP(name string) string {
	name = strings.TrimSuffix(name, ".jsonl")
	if i := strings.LastIndex(name, "~"); i > 0 {
		if _, err := strconv.Atoi(name[i+1:]); err == nil {
			return name[:i]
		}
	}
	return name
}

func shardOrder(path string) int {
	name := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	i := strings.LastIndex(name, "~")
	if i <= 0 {
		return 1
	}
	n, err := strconv.Atoi(name[i+1:])
	if err != nil {
		return 1
	}
	return n
}
