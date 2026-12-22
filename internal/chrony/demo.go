package chrony

import (
	"fmt"
	"math"
	"math/rand"
	"time"
)

const demoVersion = "4.5"

// demoState 生成一套随时间缓慢变化的模拟 chrony 数据，用于无 chrony 环境下预览界面 / 自测。
type demoState struct {
	start   time.Time
	rnd     *rand.Rand
	addrs []string
}

func newDemoState() *demoState {
	d := &demoState{start: time.Now(), rnd: rand.New(rand.NewSource(20261221))}
	for i := 0; i < 500; i++ {
		d.addrs = append(d.addrs, fmt.Sprintf("10.%d.%d.%d", 20+i/250, (i*7)%250+1, (i*13)%250+2))
	}
	return d
}

func (d *demoState) elapsed() float64 { return time.Since(d.start).Seconds() }

func (d *demoState) tracking() Tracking {
	el := d.elapsed()
	off := 1.2e-3*math.Sin(el/240) + 2.5e-5*math.Sin(el/11)
	leapOK := true
	return Tracking{
		RefID:          "CB6B0658",
		RefName:        "203.107.6.88",
		Stratum:        2,
		RefTimeUnix:    float64(time.Now().Add(-64 * time.Second).UnixNano()) / 1e9,
		SystemOffset:   off,
		LastOffset:     off,
		RMSOffset:      8.4e-4,
		FrequencyPPM:   12.48 + 0.3*math.Sin(el/600),
		ResidualPPM:    0.012,
		SkewPPM:        0.031,
		RootDelay:      0.0213,
		RootDispersion: 0.0018,
		UpdateInterval: 64,
		Leap:           "normal",
		Synced:         leapOK,
	}
}

func (d *demoState) sources() []Source {
	el := d.elapsed()
	// 203.107.6.88 为当前最佳源，第二路在 5 分钟周期里 "掉线" 一次，用于演示事件流
	flap := math.Mod(el, 300) < 40
	reach2 := 377
	if flap {
		reach2 = 0
	}
	return []Source{
		{Mode: "^", State: "*", Name: "203.107.6.88", Stratum: 2, Poll: 6, Reach: 255, LastSample: 12, Offset: 8.6e-4, OffsetErr: 1.2e-3, Uncertainty: 2.1e-3},
		{Mode: "^", State: "+", Name: "120.25.115.20", Stratum: 2, Poll: 6, Reach: reach2, LastSample: 14, Offset: -1.9e-3, OffsetErr: 2.4e-3, Uncertainty: 3.6e-3},
		{Mode: "^", State: "x", Name: "10.0.0.9", Stratum: 3, Poll: 6, Reach: 241, LastSample: 22, Offset: 42e-3, OffsetErr: 1.1e-3, Uncertainty: 1.4e-3},
	}
}

func (d *demoState) sourceStats() []SourceStats {
	return []SourceStats{
		{NP: 24, NR: 16, Span: 377, FreqPPM: 12.4, SkewPPM: 0.12, Offset: 8.6e-4, StdDev: 3.2e-4},
		{NP: 21, NR: 12, Span: 340, FreqPPM: 12.8, SkewPPM: 0.21, Offset: -1.9e-3, StdDev: 6.8e-4},
		{NP: 24, NR: 18, Span: 377, FreqPPM: 96.3, SkewPPM: 0.44, Offset: 42e-3, StdDev: 5.1e-4},
	}
}

func (d *demoState) clients() []ClientStat {
	res := make([]ClientStat, 0, len(d.addrs))
	el := int64(d.elapsed())
	for i, ip := range d.addrs {
		// 约 3% 客户端模拟长时间未同步
		gap := int64((i*37)%1800) + 5
		if i%31 == 0 {
			gap = 7000 + int64(i)
		}
		last := gap
		if i%17 == 0 {
			last = el % 60
		}
		res = append(res, ClientStat{
			Addr:    ip,
			NTP:     int64(120 + (i*13)%900),
			Drop:    0,
			IntS:    6,
			LastAgo: int(last),
		})
	}
	return res
}

func (d *demoState) serverStats() ServerStats {
	el := d.elapsed()
	rx := 4e6 + el*520
	return ServerStats{
		NTPReceived:   rx,
		NTPDropped:    math.Floor(el / 120),
		CmdReceived:   1200 + el/3,
		CmdDropped:    0,
		ClientLogDrop: 0,
		Raw: map[string]float64{
			"ntp_received":   rx,
			"ntp_dropped":    math.Floor(el / 120),
			"cmd_received":   1200 + el/3,
			"cmd_dropped":    0,
			"clientlog_dropped": 0,
		},
	}
}

func (d *demoState) ntpData(addr string) NTPData {
	return NTPData{
		Addr:   addr,
		Remote: addr,
		Local:  "10.0.0.10",
		Offset: 1.4e-4,
		Delay:  2.3e-3,
		Dispersion: 1.1e-3,
		Stratum: 2,
		Version: 4,
		Fields: map[string]string{
			"remote address":  addr,
			"local address":   "10.0.0.10",
			"leap status":     "Normal",
			"version":         "4",
			"mode":            "Server",
			"stratum":         "2",
			"poll interval":   "6 (64 seconds)",
			"precision":       "1 (1.000000000 seconds)",
			"root delay":      "0.021300138 seconds",
			"root dispersion": "0.001800775 seconds",
			"reference id":    "CB6B0658 (203.107.6.88)",
			"offset":          "0.000140000 seconds",
			"peer delay":      "0.002300000 seconds",
			"peer dispersion": "0.001100000 seconds",
		},
	}
}


