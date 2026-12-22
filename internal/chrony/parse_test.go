package chrony

import (
	"math"
	"testing"
)

const trackingOut = `Reference ID    : CB6B0658 (203.107.6.88)
Stratum         : 2
Ref time (UTC)  : Mon Dec 21 09:31:44 2026
System time     : 0.000012345 seconds fast of NTP time
Last offset     : +0.000013000 seconds
RMS offset      : 0.000015000 seconds
Frequency       : 12.345 ppm slow
Residual freq   : +0.001 ppm
Skew            : 0.012 ppm
Root delay      : 0.023456789 seconds
Root dispersion : 0.001234567 seconds
Update interval : 64.0 seconds
Leap status     : Normal
`

const trackingUnsyncOut = `Reference ID    : 00000000 ()
Stratum         : 0
Ref time (UTC)  : Thu Jan 01 00:00:00 1970
System time     : 0.000000000 seconds
Last offset     : +0.000000000 seconds
RMS offset      : 0.000000000 seconds
Frequency       : 12.345 ppm slow
Residual freq   : +0.000 ppm
Skew            : 0.000 ppm
Root delay      : 0.000000001 seconds
Root dispersion : 0.000000001 seconds
Update interval : 0.0 seconds
Leap status     : Not synchronised
`

const sourcesPlain = `MS Name/IP address         Stratum Poll Reach LastRx Last sample
===============================================================================
^* 203.107.6.88                  2   6   377    33   +123us[ +234us] +/- 1234us
^+ 120.25.115.20                 2   6   377    35   -124us[ -235us] +/- 2.1ms
^x 10.0.0.9                     3   6   373    12    +42ms[  +41ms] +/-  12ms
^? ntp.example.com              0   6     0     -     +0ns[   +0ns] +/-    0ns
`

const sourcesCSV = `^,*,203.107.6.88,2,6,377,33,+0.000123456,+0.000234567,+0.001234567
^,+,120.25.115.20,2,6,377,35,-0.000124000,-0.000235000,+0.002100000
`

const statsCSV = `203.107.6.88,24,16,377,12.4,0.12,+0.000860000,0.000320000
120.25.115.20,21,12,340,12.8,0.21,-0.001900000,0.000680000
`

const clientsOut = `Hostname                      NTP   Drop Int IntL Last     Cmd   Drop Int IntL Last
--------------------------------------------------------------------------------------
10.20.1.2                     145      0   6   0    34       0      0   0   0
10.20.1.3                      88      2   6   0    12       0      0   0   0
`
const serverStatsOut = `NTP packets received       : 4100123
NTP packets dropped        : 0
Command packets received   : 1456
Command packets dropped    : 0
Client log records dropped : 7
`

const ntpdataOut = `Remote address  : 10.20.1.2 (10.20.1.2)
Remote port     : 123
Local address   : 10.0.0.10 (10.0.0.10)
Leap status     : Normal
Version         : 4
Mode            : Server
Stratum         : 2
Poll interval   : 6 (64 seconds)
Precision       : -24 (0.000000060 seconds)
Root delay      : 0.021300 seconds
Root dispersion : 0.001801 seconds
Reference ID    : CB6B0658 (203.107.6.88)
Offset          : 0.000140000 seconds
Peer delay      : 0.002300000 seconds
Peer dispersion : 0.001100000 seconds
`

func near(a, b, eps float64) bool { return math.Abs(a-b) <= eps }

func TestParseTracking(t *testing.T) {
	tr, err := ParseTracking(trackingOut)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if tr.Stratum != 2 || tr.RefID != "CB6B0658" || tr.RefName != "203.107.6.88" {
		t.Fatalf("基础字段错误: %+v", tr)
	}
	if !tr.Synced || tr.Leap != "normal" {
		t.Fatalf("同步状态错误: %+v", tr)
	}
	if !near(tr.SystemOffset, 12.345e-6, 1e-12) {
		t.Fatalf("system offset 错误: %v", tr.SystemOffset)
	}
	// Frequency "12.345 ppm slow" -> 正值表示本机偏慢
	if !near(tr.FrequencyPPM, 12.345, 1e-9) {
		t.Fatalf("frequency 错误: %v", tr.FrequencyPPM)
	}
	if !near(tr.RootDelay, 0.023456789, 1e-12) {
		t.Fatalf("root delay 错误: %v", tr.RootDelay)
	}
	if tr.RefTimeUnix < 1.7e9 {
		t.Fatalf("ref time 解析错误: %v", tr.RefTimeUnix)
	}
}

func TestParseTrackingUnsynced(t *testing.T) {
	tr, err := ParseTracking(trackingUnsyncOut)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if tr.Synced {
		t.Fatalf("未同步状态判断错误: %+v", tr)
	}
	if tr.Leap != "not_synchronised" {
		t.Fatalf("leap 解析错误: %v", tr.Leap)
	}
}

func TestParseSourcesPlain(t *testing.T) {
	srcs, err := ParseSources(sourcesPlain)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if len(srcs) != 4 {
		t.Fatalf("期望 4 个源，实际 %d", len(srcs))
	}
	s := srcs[0]
	if s.State != "*" || s.Name != "203.107.6.88" || s.Reach != 255 || s.Poll != 6 {
		t.Fatalf("首行解析错误: %+v", s)
	}
	if !near(s.Offset, 123e-6, 1e-9) {
		t.Fatalf("offset 错误: %v", s.Offset)
	}
	if !near(s.Uncertainty, 1234e-6, 1e-9) {
		t.Fatalf("uncertainty 错误: %v", s.Uncertainty)
	}
	if srcs[3].Reachable() {
		t.Fatalf("reach 0 应判断为不可达: %+v", srcs[3])
	}
}

func TestParseSourcesCSV(t *testing.T) {
	srcs, err := ParseSources(sourcesCSV)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if len(srcs) != 2 {
		t.Fatalf("期望 2 个源，实际 %d", len(srcs))
	}
	if srcs[1].State != "+" || srcs[1].Name != "120.25.115.20" {
		t.Fatalf("解析错误: %+v", srcs[1])
	}
	if !near(srcs[1].Offset, -124e-6, 1e-9) {
		t.Fatalf("offset 错误: %v", srcs[1].Offset)
	}
}

func TestParseSourceStats(t *testing.T) {
	st, err := ParseSourceStats(statsCSV)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if len(st) != 2 || st[0].NP != 24 || !near(st[0].Span, 377, 1e-9) {
		t.Fatalf("解析错误: %+v", st)
	}
}

func TestParseClients(t *testing.T) {
	cs, err := ParseClients(clientsOut)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if len(cs) != 2 {
		t.Fatalf("期望 2 个客户端，实际 %d", len(cs))
	}
	if cs[0].Addr != "10.20.1.2" || cs[0].NTP != 145 || cs[0].LastAgo != 34 {
		t.Fatalf("解析错误: %+v", cs[0])
	}
	if cs[1].Drop != 2 {
		t.Fatalf("drop 解析错误: %+v", cs[1])
	}
}

func TestParseServerStats(t *testing.T) {
	s, err := ParseServerStats(serverStatsOut)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if s.NTPReceived != 4100123 || s.NTPDropped != 0 || s.ClientLogDrop != 7 {
		t.Fatalf("解析错误: %+v", s)
	}
}

func TestParseNTPData(t *testing.T) {
	d, err := ParseNTPData("10.20.1.2", ntpdataOut)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if d.Version != 4 || d.Stratum != 2 || !near(d.Offset, 140e-6, 1e-9) {
		t.Fatalf("解析错误: %+v", d)
	}
}

func TestParseReach(t *testing.T) {
	cases := map[string]int{"377": 255, "0": 0, "1": 1, "-": 0, "": 0}
	for in, want := range cases {
		if got := parseReach(in); got != want {
			t.Fatalf("parseReach(%q)=%d, want %d", in, got, want)
		}
	}
}
