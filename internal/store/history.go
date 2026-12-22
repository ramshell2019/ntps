package store

import "sync"

// Point 是时间序列上的一个采样点。
type Point struct {
	T int64   `json:"t"`
	V float64 `json:"v"`
}

// Ring 是按序列名分组的环形历史缓冲，供 Web 趋势图使用。
// 它的定位是"最近 72 小时的可视化"，长期留存交给 Prometheus。
type Ring struct {
	mu     sync.RWMutex
	max    int
	series map[string][]Point
}

// NewRing 创建环形缓冲，maxPoints 为每条序列保留的点数。
func NewRing(maxPoints int) *Ring {
	if maxPoints < 60 {
		maxPoints = 60
	}
	return &Ring{max: maxPoints, series: make(map[string][]Point, 32)}
}

// Add 追加一个点，超出容量时丢弃最旧的点。
func (r *Ring) Add(name string, t int64, v float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.series[name]
	if n := len(s); n > 0 && s[n-1].T == t {
		s[n-1].V = v
		r.series[name] = s
		return
	}
	s = append(s, Point{T: t, V: v})
	if len(s) > r.max {
		s = s[len(s)-r.max:]
	}
	r.series[name] = s
}

// Get 返回 since 之后的点。
func (r *Ring) Get(name string, since int64) []Point {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s := r.series[name]
	if len(s) == 0 {
		return nil
	}
	i := 0
	for i < len(s) && s[i].T < since {
		i++
	}
	out := make([]Point, len(s)-i)
	copy(out, s[i:])
	return out
}

// Names 返回所有序列名，便于调试。
func (r *Ring) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.series))
	for k := range r.series {
		out = append(out, k)
	}
	return out
}

// Cap 返回单序列容量。
func (r *Ring) Cap() int { return r.max }
