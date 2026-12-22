package chrony

import (
	"errors"
	"math"
	"strconv"
	"strings"
	"time"
)

// ---------- 通用小工具 ----------

// parseKV 把 "Key : Value" 形式的输出解析为小写键映射（同名键保留第一个）。
func parseKV(out string) map[string]string {
	m := make(map[string]string, 24)
	for _, line := range strings.Split(out, "\n") {
		i := strings.Index(line, ":")
		if i <= 0 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(line[:i]))
		v := strings.TrimSpace(line[i+1:])
		if k == "" || v == "" {
			continue
		}
		if _, ok := m[k]; !ok {
			m[k] = v
		}
	}
	return m
}

// firstFloat 取出字符串中第一个数字（含正负号与小数、指数）。
func firstFloat(s string) (float64, bool) {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '+' || c == '-' || c == '.' || (c >= '0' && c <= '9') {
			j := i
			for j < len(s) {
				d := s[j]
				if d == '+' || d == '-' || d == '.' || (d >= '0' && d <= '9') || d == 'e' || d == 'E' {
					j++
					continue
				}
				break
			}
			if v, err := strconv.ParseFloat(s[i:j], 64); err == nil {
				return v, true
			}
			i = j
		}
	}
	return 0, false
}

func atof(s string) float64 {
	v, _ := firstFloat(s)
	return v
}

func atoi(s string) int {
	v, _ := firstFloat(s)
	return int(v)
}

// parseSeconds 解析带方向词的秒数，例如 "0.000012345 seconds fast of NTP time" -> +1.2345e-5。
func parseSeconds(v string) float64 {
	f, ok := firstFloat(v)
	if !ok {
		return math.NaN()
	}
	low := strings.ToLower(v)
	scale := 1.0
	switch {
	case strings.Contains(low, "microsecond") || strings.HasSuffix(strings.TrimSpace(low), "us"):
		scale = 1e-6
	case strings.Contains(low, "millisecond") || strings.HasSuffix(strings.TrimSpace(low), "ms"):
		scale = 1e-3
	}
	s := f * scale
	switch {
	case strings.Contains(low, "slow") || strings.Contains(low, "behind"):
		return -math.Abs(s)
	case strings.Contains(low, "fast") || strings.Contains(low, "ahead"):
		return math.Abs(s)
	}
	return s
}

// parseFrequencyPPM 统一频率偏差符号：正值 = 本机时钟偏慢、chrony 正在加速校正。
func parseFrequencyPPM(v string) float64 {
	f, ok := firstFloat(v)
	if !ok {
		return math.NaN()
	}
	low := strings.ToLower(v)
	switch {
	case strings.Contains(low, "fast"):
		return -math.Abs(f)
	case strings.Contains(low, "slow"):
		return math.Abs(f)
	}
	return f
}

// parseDurToken 解析表格式输出的时间量，如 "+123us"、"1.2ms"、"-3.4s"。
func parseDurToken(tok string) float64 {
	tok = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(tok, "["), "]"))
	if tok == "" || tok == "-" {
		return math.NaN()
	}
	scale := 1.0
	switch {
	case strings.HasSuffix(tok, "us"):
		scale, tok = 1e-6, strings.TrimSuffix(tok, "us")
	case strings.HasSuffix(tok, "ms"):
		scale, tok = 1e-3, strings.TrimSuffix(tok, "ms")
	case strings.HasSuffix(tok, "ns"):
		scale, tok = 1e-9, strings.TrimSuffix(tok, "ns")
	case strings.HasSuffix(tok, "s"):
		scale, tok = 1.0, strings.TrimSuffix(tok, "s")
	}
	if v, err := strconv.ParseFloat(tok, 64); err == nil {
		return v * scale
	}
	return math.NaN()
}

func splitRefID(v string) (id, name string) {
	v = strings.TrimSpace(v)
	if v == "" {
		return "", ""
	}
	if i := strings.Index(v, "("); i > 0 {
		id = strings.TrimSpace(v[:i])
		name = strings.Trim(strings.TrimSpace(v[i:]), "()")
		return id, name
	}
	return v, ""
}

func parseRefTime(v string) float64 {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	layouts := []string{
		"Mon Jan _2 15:04:05 2006",
		"Mon Jan 2 15:04:05 2006",
		"2006-01-02T15:04:05Z",
	}
	for _, l := range layouts {
		if t, err := time.Parse(l, v); err == nil {
			return float64(t.UnixNano()) / 1e9
		}
	}
	return 0
}

func leapStatus(v string) (string, bool) {
	low := strings.ToLower(strings.TrimSpace(v))
	switch {
	case low == "":
		return "", false
	case strings.Contains(low, "not synchronised") || strings.Contains(low, "not synchronized"):
		return "not_synchronised", false
	case strings.Contains(low, "insert"):
		return "insert_second", true
	case strings.Contains(low, "delete"):
		return "delete_second", true
	default:
		return "normal", true
	}
}

// ---------- tracking ----------

// ParseTracking 解析 `chronyc tracking`。
func ParseTracking(out string) (Tracking, error) {
	kv := parseKV(out)
	if len(kv) == 0 {
		return Tracking{}, errors.New("chronyc tracking 输出为空或格式不可识别")
	}
	var t Tracking
	t.RefID, t.RefName = splitRefID(kv["reference id"])
	t.Stratum = atoi(kv["stratum"])
	t.RefTimeUnix = parseRefTime(kv["ref time (utc)"])
	if t.RefTimeUnix == 0 {
		t.RefTimeUnix = parseRefTime(kv["ref time"])
	}
	t.SystemOffset = parseSeconds(kv["system time"])
	t.LastOffset = parseSeconds(kv["last offset"])
	t.RMSOffset = parseSeconds(kv["rms offset"])
	t.FrequencyPPM = parseFrequencyPPM(kv["frequency"])
	t.ResidualPPM = parseSeconds(kv["residual freq"])
	t.SkewPPM = parseSeconds(kv["skew"])
	t.RootDelay = parseSeconds(kv["root delay"])
	t.RootDispersion = parseSeconds(kv["root dispersion"])
	t.UpdateInterval = parseSeconds(kv["update interval"])
	leap, ok := leapStatus(kv["leap status"])
	t.Leap = leap
	t.Synced = ok && t.Stratum >= 1 && t.Stratum <= 15
	if t.Leap == "" {
		return t, errors.New("chronyc tracking 缺少 leap status 字段")
	}
	return t, nil
}

// ---------- sources ----------

// ParseSources 自动识别 CSV / 纯文本两种输出。
func ParseSources(out string) ([]Source, error) {
	if s := parseSourcesCSV(out); len(s) > 0 {
		return s, nil
	}
	if s := parseSourcesPlain(out); len(s) > 0 {
		return s, nil
	}
	return nil, errors.New("chronyc sources 输出无法解析")
}

func parseSourcesCSV(out string) []Source {
	var res []Source
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		// chrony -c 输出：mode,state,name,stratum,poll,reach,last_sample,offset,offset_err[,uncertainty]
		if line == "" || !strings.Contains(line, ",") {
			continue
		}
		f := strings.Split(line, ",")
		if len(f) < 9 {
			continue
		}
		s := Source{
			Mode:       strings.TrimSpace(f[0]),
			State:      strings.TrimSpace(f[1]),
			Name:       strings.TrimSpace(f[2]),
			Stratum:    atoi(f[3]),
			Poll:       atoi(f[4]),
			Reach:      parseReach(f[5]),
			LastSample: atof(f[6]),
			Offset:     parseSeconds(f[7]),
			OffsetErr:  parseSeconds(f[8]),
		}
		if len(f) > 9 {
			s.Uncertainty = parseSeconds(f[9])
		}
		if s.Name == "" {
			continue
		}
		res = append(res, s)
	}
	return res
}

func parseSourcesPlain(out string) []Source {
	var res []Source
	for _, line := range strings.Split(out, "\n") {
		if len(line) < 4 {
			continue
		}
		mode := string(line[0])
		if !strings.ContainsAny(mode, "^=") {
			continue
		}
		state := strings.TrimSpace(string(line[1]))
		rest := strings.Fields(line[2:])
		// name stratum poll reach lastrx sample
		if len(rest) < 6 {
			continue
		}
		s := Source{
			Mode:       mode,
			State:      state,
			Name:       rest[0],
			Stratum:    atoi(rest[1]),
			Poll:       atoi(rest[2]),
			Reach:      parseReach(rest[3]),
			LastSample: atof(rest[4]),
			Offset:     parseDurToken(strings.TrimSuffix(rest[5], "[")),
		}
		// 末尾形如 : +123us[ +234us] +/- 1234us
		if idx := strings.Index(line, "+/-"); idx > 0 {
			s.Uncertainty = parseDurToken(lastField(line[idx+3:]))
		}
		if strings.Contains(line, "[") {
			i := strings.Index(line, "[")
			j := strings.Index(line[i:], "]")
			if j > 0 {
				s.OffsetErr = parseDurToken(strings.TrimSpace(line[i+1 : i+j]))
			}
		}
		res = append(res, s)
	}
	return res
}

func lastField(s string) string {
	f := strings.Fields(s)
	if len(f) == 0 {
		return ""
	}
	return f[len(f)-1]
}

// parseReach 把 reach 位图统一到 0-255。chrony 以八进制打印，这里做一次兼容处理。
func parseReach(s string) int {
	s = strings.TrimSpace(s)
	if s == "" || s == "-" {
		return 0
	}
	if v, err := strconv.Atoi(s); err == nil {
		if v <= 255 {
			return v
		}
		if o, err := strconv.ParseInt(s, 8, 32); err == nil && o <= 255 {
			return int(o)
		}
		return 255
	}
	return 0
}

// ---------- sourcestats ----------

// ParseSourceStats 自动识别 CSV / 纯文本两种输出。
func ParseSourceStats(out string) ([]SourceStats, error) {
	var res []SourceStats
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || !strings.Contains(line, ",") {
			continue
		}
		f := strings.Split(line, ",")
		if len(f) < 8 {
			continue
		}
		st := SourceStats{
			NP:      atoi(f[1]),
			NR:      atoi(f[2]),
			Span:    atof(f[3]),
			FreqPPM: atof(f[4]),
			SkewPPM: atof(f[5]),
			Offset:  parseSeconds(f[6]),
			StdDev:  parseSeconds(f[7]),
		}
		res = append(res, st)
	}
	if len(res) > 0 {
		return res, nil
	}

	// 纯文本回退：Name/IP NP NR Span Frequency Freq Skew Offset Std Dev
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 8 {
			continue
		}
		if _, err := strconv.ParseFloat(strings.TrimPrefix(f[1], "+"), 64); err != nil {
			continue
		}
		st := SourceStats{
			NP:      atoi(f[1]),
			NR:      atoi(f[2]),
			Span:    atof(f[3]),
			FreqPPM: atof(f[4]),
			SkewPPM: atof(f[5]),
			Offset:  parseDurToken(f[6]),
			StdDev:  parseDurToken(f[7]),
		}
		res = append(res, st)
	}
	if len(res) == 0 {
		return nil, errors.New("chronyc sourcestats 输出无法解析")
	}
	return res, nil
}

// ---------- clients ----------

// ParseClients 解析 `chronyc clients`（纯文本表格）。
func ParseClients(out string) ([]ClientStat, error) {
	var res []ClientStat
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "Hostname") || strings.HasPrefix(line, "---") {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 6 {
			continue
		}
		c := ClientStat{Addr: f[0]}
		c.NTP = int64(atof(f[1]))
		c.Drop = int64(atof(f[2]))
		c.IntS = atoi(f[3]) // chrony 的 Int 列，原样保留，不做语义推断
		c.LastAgo = atoi(f[5])
		if c.Addr == "" {
			continue
		}
		res = append(res, c)
	}
	return res, nil
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// ---------- serverstats ----------

var statKeyMap = map[string]string{
	"ntp packets received":       "ntp_received",
	"ntp packets dropped":        "ntp_dropped",
	"command packets received":   "cmd_received",
	"command packets dropped":    "cmd_dropped",
	"client log records dropped": "clientlog_dropped",
}

// ParseServerStats 解析 `chronyc serverstats`。
func ParseServerStats(out string) (ServerStats, error) {
	kv := parseKV(out)
	if len(kv) == 0 {
		return ServerStats{}, errors.New("chronyc serverstats 输出为空")
	}
	s := ServerStats{Raw: map[string]float64{}}
	for k, v := range kv {
		val := atof(strings.ReplaceAll(v, ",", ""))
		s.Raw[sanitizeKey(k)] = val
		if alias, ok := statKeyMap[k]; ok {
			s.Raw[alias] = val
		}
	}
	s.NTPReceived = s.Raw["ntp_received"]
	s.NTPDropped = s.Raw["ntp_dropped"]
	s.CmdReceived = s.Raw["cmd_received"]
	s.CmdDropped = s.Raw["cmd_dropped"]
	s.ClientLogDrop = s.Raw["clientlog_dropped"]
	return s, nil
}

func sanitizeKey(k string) string {
	var b strings.Builder
	for _, r := range k {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == ' ' || r == '-' || r == '/' || r == '(' || r == ')':
			b.WriteByte('_')
		}
	}
	return strings.Trim(b.String(), "_")
}

// ---------- ntpdata ----------

// ParseNTPData 解析 `chronyc ntpdata <addr>`。
func ParseNTPData(addr, out string) (NTPData, error) {
	kv := parseKV(out)
	if len(kv) == 0 {
		return NTPData{}, errors.New("chronyc ntpdata 输出为空（客户端可能长时间未发包）")
	}
	d := NTPData{Addr: addr, Fields: kv}
	d.Remote = kv["remote address"]
	d.Local = kv["local address"]
	d.Stratum = atoi(kv["stratum"])
	d.Version = atoi(kv["version"])
	d.Offset = parseSeconds(kv["offset"])
	d.Delay = parseSeconds(kv["peer delay"])
	d.Dispersion = parseSeconds(kv["peer dispersion"])
	return d, nil
}
