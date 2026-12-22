package chrony

// Tracking 对应 `chronyc tracking` 的输出，统一换算为 SI 单位（秒 / ppm）。
type Tracking struct {
	RefID          string  `json:"ref_id"`
	RefName        string  `json:"ref_name"`
	Stratum        int     `json:"stratum"`
	RefTimeUnix    float64 `json:"ref_time"`
	SystemOffset   float64 `json:"system_offset"` // 本机时钟相对 NTP 的偏差，正=本机偏快
	LastOffset     float64 `json:"last_offset"`
	RMSOffset      float64 `json:"rms_offset"`
	FrequencyPPM   float64 `json:"frequency_ppm"` // 正=本机时钟偏慢、chrony 正在加速校正
	ResidualPPM    float64 `json:"residual_ppm"`
	SkewPPM        float64 `json:"skew_ppm"`
	RootDelay      float64 `json:"root_delay"`
	RootDispersion float64 `json:"root_dispersion"`
	UpdateInterval float64 `json:"update_interval"`
	Leap           string  `json:"leap"`
	Synced         bool    `json:"synced"`
}

// Source 对应 `chronyc sources` 的一行。
type Source struct {
	Mode        string      `json:"mode"`  // ^=服务器, ==对等体
	State       string      `json:"state"` // * 当前最佳 / + 参与组合 / - 被排除 / ? 不可达 / x 假时钟 / ~ 抖动
	Name        string      `json:"name"`
	Stratum     int         `json:"stratum"`
	Poll        int         `json:"poll"`  // log2 秒
	Reach       int         `json:"reach"` // 8 次探测的位图，0-255
	LastSample  float64     `json:"last_sample"`
	Offset      float64     `json:"offset"`
	OffsetErr   float64     `json:"offset_err"`
	Uncertainty float64     `json:"uncertainty"`
	Stats       SourceStats `json:"stats"`
}

// HasStats 表示是否成功取到 sourcestats 数据。
func (s Source) HasStats() bool { return s.Stats.NP > 0 || s.Stats.Span > 0 }

// Reachable 判断该源最近是否可达。
func (s Source) Reachable() bool { return s.Reach > 0 }

// Selected 判断是否为当前选中的最佳源。
func (s Source) Selected() bool { return s.State == "*" }

// SourceStats 对应 `chronyc sourcestats` 的一行。
type SourceStats struct {
	NP      int     `json:"np"`
	NR      int     `json:"nr"`
	Span    float64 `json:"span"`
	FreqPPM float64 `json:"freq_ppm"`
	SkewPPM float64 `json:"skew_ppm"`
	Offset  float64 `json:"offset"`
	StdDev  float64 `json:"std_dev"`
}

// ClientStat 对应 `chronyc clients` 的一行：来自 chronyd 内存客户端表。
type ClientStat struct {
	Addr    string `json:"addr"`
	NTP     int64  `json:"ntp"`
	Drop    int64  `json:"drop"`
	IntS    int    `json:"interval"`
	LastAgo int    `json:"last_ago"`
}

// ServerStats 是 `chronyc serverstats` 解析后的键值（已做单位归一）。
type ServerStats struct {
	NTPReceived   float64 `json:"ntp_received"`
	NTPDropped    float64 `json:"ntp_dropped"`
	CmdReceived   float64 `json:"cmd_received"`
	CmdDropped    float64 `json:"cmd_dropped"`
	ClientLogDrop float64 `json:"clientlog_dropped"`
	Raw           map[string]float64 `json:"raw"`
}

// NTPData 是 `chronyc ntpdata <addr>` 的解析结果，用于单客户端深度诊断。
type NTPData struct {
	Addr      string             `json:"addr"`
	Fields    map[string]string  `json:"fields"`
	Offset    float64            `json:"offset"`
	Delay     float64            `json:"delay"`
	Dispersion float64           `json:"dispersion"`
	Stratum   int                `json:"stratum"`
	Version   int                `json:"version"`
	Local     string             `json:"local"`
	Remote    string             `json:"remote"`
}
