// Package sniff 通过旁路抓取 UDP 123 报文，在"不部署客户端 agent"的前提下
// 观测下游设备的同步行为。
//
// 能拿到什么、为什么：
//   - 某个 IP 最近一次请求的时刻、请求总次数、轮询间隔（poll）——直接来自报文到达时间；
//   - 该客户端时钟的大致偏差——NTP 请求报文里带着客户端自己的发送时间戳 t1，
//     服务端收到时刻 T2 用的是自己的时钟，于是 t1-T2 就是"客户端比服务端快多少"的估计，
//     误差等于下行单程时延（局域网通常 <1ms）。
//
// 拿不到什么：客户端最终算出的 offset（协议上不回传）、客户端的 root delay/dispersion。
// 因此这里的偏差是"旁路估计值"，用于发现"某台设备明显跑偏"，不能替代客户端自报。
package sniff

import (
	"encoding/binary"
	"sort"
	"sync"
	"time"
)

// ntpEpochOffset 是 NTP 纪元（1900-01-01）到 Unix 纪元（1970-01-01）的秒数。
const ntpEpochOffset = 2208988800

// offsetSaneSpan 是"报文时间戳可信"的判定门限。
// 实测局域网里 3%~4% 的设备（简易固件 NTP 客户端）会把 transmit 时间戳
// 填成无意义的值（orig=ref=0，secs 每次随机），按秒换算会得到 -70 年这种
// 荒谬偏差。超过一天一律视为该报文时间戳不可用，不参与偏差估计。
const offsetSaneSpan = 24 * time.Hour

// sample 是单次抓包的解析结果。
type sample struct {
	ok       bool
	version  int
	mode     int
	clientTS time.Time // 客户端发送时间戳（用客户端时钟表示）
	stratum  int       // 请求报文里的 stratum 字段（客户端一般不填，仅供参考）
}

// ParseRequest 解析一个 NTP 请求报文（不含 IP/UDP 头）。
// 只接受 mode=3（client）、版本 3/4 的报文。
func ParseRequest(b []byte) (sample, bool) {
	if len(b) < 48 {
		return sample{}, false
	}
	liVnMode := b[0]
	version := int(liVnMode>>3) & 0x07
	mode := int(liVnMode) & 0x07
	if mode != 3 {
		return sample{}, false
	}
	if version < 3 || version > 4 {
		return sample{}, false
	}
	// transmit timestamp: 字节 40..48，64 位定点数（高 32 位秒，低 32 位小数）
	secs := binary.BigEndian.Uint32(b[40:44])
	frac := binary.BigEndian.Uint32(b[44:48])
	if secs == 0 && frac == 0 {
		// 客户端未填 transmit（极少数实现如此），无法估计偏差。
		return sample{ok: true, version: version, mode: mode, stratum: int(b[1])}, true
	}
	unix := int64(secs) - ntpEpochOffset
	ns := int64(float64(frac) / 4294967296.0 * 1e9)
	return sample{
		ok:       true,
		version:  version,
		mode:     mode,
		clientTS: time.Unix(unix, ns),
		stratum:  int(b[1]),
	}, true
}

// Client 是单个下游客户端的旁路观测结果。
type Client struct {
	IP        string  `json:"ip"`
	FirstSeen int64   `json:"first_seen"`
	LastSeen  int64   `json:"last_seen"`
	Requests  uint64  `json:"requests"`
	PollS     float64 `json:"poll_s"`
	// OffsetMS 是"客户端时钟 - 服务端时钟"的估计值，正=客户端偏快。
	// 误差约等于下行单程时延，局域网内可认为 <1ms。
	OffsetMS float64 `json:"offset_ms"`
	// OffsetValid 表示该客户端最近一次请求的时间戳是否可用。
	// false 时 OffsetMS 无意义，页面应显示"不可用"而不是 0。
	OffsetValid bool `json:"offset_valid"`
	// BadRequests 是时间戳不可用的请求数（固件客户端常见）。
	BadRequests uint64 `json:"bad_ts_requests"`
	Version     int    `json:"ntp_version"`
}

// Stats 是抓包整体健康度。
type Stats struct {
	Enabled  bool   `json:"enabled"`
	Iface    string `json:"iface"`
	Packets  uint64 `json:"packets"`  // 抓到的 IP 包总数
	Requests uint64 `json:"requests"` // 其中的 NTP 请求数
	// InvalidTS 是时间戳不可用（无法估计偏差）的请求数。
	InvalidTS uint64 `json:"invalid_ts"`
	Clients   int    `json:"clients"`
	Err       string `json:"err,omitempty"`
}

type entry struct {
	first, last int64
	requests    uint64
	lastOffset  float64
	offsetValid bool
	badTS       uint64
	version     int
	gaps        []float64 // 最近若干个到达间隔（秒），用于估计 poll
}

// Monitor 汇总抓包结果。并发安全。
type Monitor struct {
	enabled  bool
	iface    string
	keepSecs int64

	mu        sync.Mutex
	clients   map[string]*entry
	packets   uint64
	reqs      uint64
	invalidTS uint64
	err       string
}

// New 创建监视器。enabled=false 时所有方法都是空操作。
func New(enabled bool, iface string, keepSecs int64) *Monitor {
	if keepSecs <= 0 {
		keepSecs = 3600
	}
	return &Monitor{
		enabled:  enabled,
		iface:    iface,
		keepSecs: keepSecs,
		clients:  make(map[string]*entry, 640),
	}
}

func (m *Monitor) Enabled() bool { return m != nil && m.enabled }

func (m *Monitor) setErr(s string) {
	m.mu.Lock()
	m.err = s
	m.mu.Unlock()
}

// CountPacket 记录一个被读到的 IP 包（用于估算抓包开销）。
func (m *Monitor) CountPacket() {
	if m == nil || !m.enabled {
		return
	}
	m.mu.Lock()
	m.packets++
	m.mu.Unlock()
}

// Observe 记录一次 NTP 请求：srcIP、报文载荷、本地收到时刻。
func (m *Monitor) Observe(srcIP string, payload []byte, at time.Time) {
	if m == nil || !m.enabled {
		return
	}
	s, ok := ParseRequest(payload)
	if !ok {
		return
	}
	now := at.Unix()
	var offsetMS float64
	hasTS := !s.clientTS.IsZero()
	sane := false
	if hasTS {
		if d := s.clientTS.Sub(at); d < offsetSaneSpan && d > -offsetSaneSpan {
			offsetMS = float64(d) / float64(time.Millisecond)
			sane = true
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.reqs++
	e := m.clients[srcIP]
	if e == nil {
		e = &entry{first: now}
		m.clients[srcIP] = e
	}
	if gap := float64(now - e.last); e.last > 0 && gap > 0 {
		e.gaps = append(e.gaps, gap)
		if len(e.gaps) > 6 {
			e.gaps = e.gaps[len(e.gaps)-6:]
		}
	}
	e.last = now
	e.requests++
	e.version = s.version
	if hasTS {
		if sane {
			e.lastOffset = offsetMS
		} else {
			e.badTS++
			m.invalidTS++
		}
		e.offsetValid = sane
	}
	m.prune(now)
}

func (m *Monitor) prune(now int64) {
	if len(m.clients) < 2*1024 {
		return
	}
	for ip, e := range m.clients {
		if now-e.last > m.keepSecs*4 {
			delete(m.clients, ip)
		}
	}
}

// Snapshot 返回当前观测结果与统计。
func (m *Monitor) Snapshot() ([]Client, Stats) {
	if m == nil {
		return nil, Stats{}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Client, 0, len(m.clients))
	for ip, e := range m.clients {
		out = append(out, Client{
			IP:          ip,
			FirstSeen:   e.first,
			LastSeen:    e.last,
			Requests:    e.requests,
			PollS:       medianGap(e.gaps),
			OffsetMS:    round3(e.lastOffset),
			OffsetValid: e.offsetValid,
			BadRequests: e.badTS,
			Version:     e.version,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].IP < out[j].IP })
	return out, Stats{
		Enabled:   m.enabled,
		Iface:     m.iface,
		Packets:   m.packets,
		Requests:  m.reqs,
		InvalidTS: m.invalidTS,
		Clients:   len(out),
		Err:       m.err,
	}
}

// Client 返回单个 IP 的观测结果。
func (m *Monitor) Client(ip string) (Client, bool) {
	list, _ := m.Snapshot()
	for _, c := range list {
		if c.IP == ip {
			return c, true
		}
	}
	return Client{}, false
}

// SeedDemo 仅用于演示模式：直接写入一条观测，避免依赖真实抓包。
func (m *Monitor) SeedDemo(ip string, first, last int64, requests uint64, pollS, offsetMS float64, version int) {
	if m == nil || !m.enabled {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.packets += requests
	m.reqs += requests
	m.clients[ip] = &entry{
		first:       first,
		last:        last,
		requests:    requests,
		lastOffset:  offsetMS,
		offsetValid: true,
		version:     version,
		gaps:        []float64{pollS},
	}
}

func medianGap(g []float64) float64 {
	switch len(g) {
	case 0:
		return 0
	case 1:
		return round3(g[0])
	}
	cp := append([]float64(nil), g...)
	sort.Float64s(cp)
	mid := len(cp) / 2
	if len(cp)%2 == 1 {
		return round3(cp[mid])
	}
	return round3((cp[mid-1] + cp[mid]) / 2)
}

func round3(v float64) float64 {
	const k = 1000
	if v >= 0 {
		return float64(int64(v*k+0.5)) / k
	}
	return float64(int64(v*k-0.5)) / k
}
