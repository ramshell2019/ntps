package httpapi

import (
	"fmt"
	"math"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"ntps/internal/store"
)

// ---------- Prometheus 文本格式输出 ----------

type promWriter struct {
	sb   strings.Builder
	seen map[string]bool
}

func newProm() *promWriter {
	p := &promWriter{seen: make(map[string]bool, 64)}
	p.sb.Grow(32 * 1024)
	return p
}

func (p *promWriter) header(name, typ, help string) {
	if p.seen[name] {
		return
	}
	p.seen[name] = true
	p.sb.WriteString("# HELP ")
	p.sb.WriteString(name)
	p.sb.WriteByte(' ')
	p.sb.WriteString(help)
	p.sb.WriteString("\n# TYPE ")
	p.sb.WriteString(name)
	p.sb.WriteByte(' ')
	p.sb.WriteString(typ)
	p.sb.WriteByte('\n')
}

// sample 写入一条样本，labels 为 key/value 交替出现。
func (p *promWriter) sample(name, typ, help string, v float64, labels ...string) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return
	}
	p.header(name, typ, help)
	p.sb.WriteString(name)
	if len(labels) >= 2 {
		p.sb.WriteByte('{')
		for i := 0; i+1 < len(labels); i += 2 {
			if i > 0 {
				p.sb.WriteByte(',')
			}
			p.sb.WriteString(labels[i])
			p.sb.WriteString(`="`)
			p.sb.WriteString(escapeLabel(labels[i+1]))
			p.sb.WriteByte('"')
		}
		p.sb.WriteByte('}')
	}
	p.sb.WriteByte(' ')
	p.sb.WriteString(strconv.FormatFloat(v, 'g', -1, 64))
	p.sb.WriteByte('\n')
}

func (p *promWriter) gauge(name, help string, v float64, labels ...string) {
	p.sample(name, "gauge", help, v, labels...)
}

func (p *promWriter) counter(name, help string, v float64, labels ...string) {
	p.sample(name, "counter", help, v, labels...)
}

func escapeLabel(s string) string {
	if !strings.ContainsAny(s, "\\\"\n") {
		return s
	}
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "\"", "\\\"")
	return strings.ReplaceAll(s, "\n", "\\n")
}

func stateCode(s string) float64 {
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

func reportCode(s string) float64 {
	switch s {
	case store.ReportOK:
		return 1
	case store.ReportWarn:
		return 2
	case store.ReportCrit:
		return 3
	case store.ReportUnsync:
		return 4
	}
	return 0
}

func leapCode(l string) float64 {
	switch l {
	case "normal":
		return 1
	case "insert_second":
		return 2
	case "delete_second":
		return 3
	case "not_synchronised":
		return 4
	}
	return 0
}

func sourceStateCode(s string) float64 {
	switch s {
	case "*":
		return 1
	case "+":
		return 2
	case "-":
		return 3
	case "?":
		return 4
	case "x":
		return 5
	case "~":
		return 6
	}
	return 0
}

// handleMetrics 输出 Prometheus 抓取格式。
func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	snap := s.col.Snapshot()
	now := time.Now()
	p := newProm()

	p.gauge("ntps_build_info", "构建信息，恒为 1", 1,
		"version", Version, "go_version", runtime.Version(), "demo", strconv.FormatBool(s.cfg.Demo))
	p.gauge("ntps_uptime_seconds", "ntpsd 运行时长（秒）", now.Sub(s.start).Seconds())

	up := 0.0
	if snap.OK {
		up = 1
	}
	p.gauge("ntps_collector_up", "最近一次采集是否成功", up)
	p.gauge("ntps_collector_last_success_timestamp_seconds", "最近一次采集成功的 Unix 时间戳", float64(snap.LastOKUnix))
	p.counter("ntps_collector_errors_total", "采集失败累计次数", float64(snap.Errors))
	p.gauge("ntps_collector_duration_seconds", "单次采集耗时（秒）", snap.DurationMS/1000)
	p.gauge("ntps_collect_interval_seconds", "采集周期（秒）", float64(s.cfg.Chrony.CollectIntervalS))

	tr := snap.Tracking
	if snap.OK {
		p.gauge("ntps_chrony_info", "chrony 版本信息，恒为 1", 1, "version", snap.ChronyVer)
		p.gauge("ntps_upstream_info", "上游参考源信息，恒为 1", 1,
			"ref_id", tr.RefID, "ref_name", tr.RefName)
		sync := 0.0
		if tr.Synced {
			sync = 1
		}
		p.gauge("ntps_upstream_sync_state", "上游是否已同步：1=已同步 0=未同步", sync)
		p.gauge("ntps_upstream_stratum", "当前上游 Stratum", float64(tr.Stratum))
		p.gauge("ntps_upstream_offset_seconds", "本机时钟相对 NTP 的偏差（正=本机偏快）", tr.SystemOffset)
		p.gauge("ntps_upstream_last_offset_seconds", "最近一次校时的偏差", tr.LastOffset)
		p.gauge("ntps_upstream_rms_offset_seconds", "RMS 偏差", tr.RMSOffset)
		p.gauge("ntps_upstream_frequency_ppm", "频率校正量（正=本机偏慢、正在加速）", tr.FrequencyPPM)
		p.gauge("ntps_upstream_residual_frequency_ppm", "残余频率偏差", tr.ResidualPPM)
		p.gauge("ntps_upstream_skew_ppm", "频率估计偏差", tr.SkewPPM)
		p.gauge("ntps_upstream_root_delay_seconds", "到参考源的根延迟", tr.RootDelay)
		p.gauge("ntps_upstream_root_dispersion_seconds", "根色散", tr.RootDispersion)
		p.gauge("ntps_upstream_update_interval_seconds", "当前轮询间隔", tr.UpdateInterval)
		p.gauge("ntps_upstream_leap_status", "闰秒标志：1=正常 2=插入 3=删除 4=未同步", leapCode(tr.Leap))
		if tr.RefTimeUnix > 0 {
			p.gauge("ntps_upstream_last_update_timestamp_seconds", "最近一次参考时间戳", tr.RefTimeUnix)
			p.gauge("ntps_upstream_last_update_age_seconds", "距最近一次校时的秒数", now.Sub(time.Unix(0, int64(tr.RefTimeUnix*1e9))).Seconds())
		}
	}

	for _, src := range snap.Sources {
		reach := 0.0
		if src.Reachable() {
			reach = 1
		}
		sel := 0.0
		if src.Selected() {
			sel = 1
		}
		nm := src.Name
		p.gauge("ntps_source_info", "时间源信息，恒为 1", 1, "source", nm, "mode", src.Mode)
		p.gauge("ntps_source_reachable", "时间源是否可达", reach, "source", nm)
		p.gauge("ntps_source_selected", "是否为当前选中的最佳源", sel, "source", nm)
		p.gauge("ntps_source_state", "时间源状态码：1=* 2=+ 3=- 4=? 5=x 6=~", sourceStateCode(src.State), "source", nm)
		p.gauge("ntps_source_stratum", "时间源 Stratum", float64(src.Stratum), "source", nm)
		p.gauge("ntps_source_poll_interval_seconds", "轮询间隔（2^poll）", math.Pow(2, float64(src.Poll)), "source", nm)
		p.gauge("ntps_source_reach", "reach 位图（0-255）", float64(src.Reach), "source", nm)
		p.gauge("ntps_source_last_sample_age_seconds", "距上次采样秒数", src.LastSample, "source", nm)
		p.gauge("ntps_source_offset_seconds", "与时间源的偏差估计", src.Offset, "source", nm)
		p.gauge("ntps_source_offset_error_seconds", "偏差估计误差", src.OffsetErr, "source", nm)
		p.gauge("ntps_source_uncertainty_seconds", "偏差不确定度", src.Uncertainty, "source", nm)
		if src.Stats.NP > 0 {
			p.gauge("ntps_source_samples_total", "已参与计算的历史样本数", float64(src.Stats.NP), "source", nm)
			p.gauge("ntps_source_frequency_ppm", "该源的频率估计", src.Stats.FreqPPM, "source", nm)
			p.gauge("ntps_source_frequency_skew_ppm", "该源频率估计偏差", src.Stats.SkewPPM, "source", nm)
			p.gauge("ntps_source_stddev_seconds", "该源偏差标准差", src.Stats.StdDev, "source", nm)
			p.gauge("ntps_source_span_seconds", "样本覆盖时长", src.Stats.Span, "source", nm)
		}
	}

	ss := snap.ServerStats
	p.counter("ntps_server_ntp_packets_received_total", "收到的 NTP 报文总数", ss.NTPReceived)
	p.counter("ntps_server_ntp_packets_dropped_total", "丢弃的 NTP 报文总数", ss.NTPDropped)
	p.counter("ntps_server_command_packets_received_total", "收到的命令报文总数", ss.CmdReceived)
	p.counter("ntps_server_command_packets_dropped_total", "丢弃的命令报文总数", ss.CmdDropped)
	p.counter("ntps_server_clientlog_records_dropped_total", "因限流丢弃的客户端日志记录数", ss.ClientLogDrop)
	p.gauge("ntps_server_ntp_rx_rate", "NTP 收包速率（个/秒）", snap.RxRate)

	counts := s.st.Counts()
	p.gauge("ntps_clients_total", "台账中的客户端总数", float64(counts["total"]))
	p.gauge("ntps_clients_online", "在线客户端数", float64(counts[store.StatusOnline]))
	p.gauge("ntps_clients_stale", "迟滞（介于在线/离线之间）客户端数", float64(counts[store.StatusStale]))
	p.gauge("ntps_clients_offline", "离线客户端数", float64(counts[store.StatusOffline]))
	p.gauge("ntps_clients_reported_unsynced", "自报未同步的客户端数", float64(counts["reported_unsync"]))

	// 数据源健康度：clients_ok=0 说明 chronyc 特权命令被拒（501），
	// 此时客户端台账为空，且 chrony 3.x/4.x 没有文件级兜底。
	clientsOK := 0.0
	if snap.ClientsOK {
		clientsOK = 1
	}
	p.gauge("ntps_chrony_clients_available", "chronyc clients 是否可用：1=可用 0=被拒（ntpsd 需以 root 或 chrony 运行）", clientsOK)

	// 旁路抓包：不依赖 chronyc 特权命令与客户端 agent。
	snClients, snStats := s.col.Sniff()
	snUp := 0.0
	if snStats.Enabled && snStats.Err == "" {
		snUp = 1
	}
	p.gauge("ntps_sniff_up", "旁路抓包是否正常工作：1=正常 0=关闭或失败", snUp)
	p.counter("ntps_sniff_packets_total", "旁路抓到的 IP 包总数", float64(snStats.Packets))
	p.counter("ntps_sniff_requests_total", "旁路识别出的 NTP 请求总数", float64(snStats.Requests))
	p.counter("ntps_sniff_invalid_ts_total", "报文时间戳不可用（无法估计偏差）的请求数，固件类客户端常见", float64(snStats.InvalidTS))
	p.gauge("ntps_sniff_clients", "旁路观测到的客户端数", float64(snStats.Clients))
	if s.cfg.MetricsClientDetail {
		for _, c := range snClients {
			if c.OffsetValid {
				p.gauge("ntps_sniff_client_offset_seconds", "旁路估计的客户端时钟偏差（正=客户端偏快），误差约等于单程时延", c.OffsetMS/1000, "ip", c.IP)
			}
			p.gauge("ntps_sniff_client_last_seen_timestamp_seconds", "旁路观测到的客户端最近一次请求时间戳", float64(c.LastSeen), "ip", c.IP)
			p.gauge("ntps_sniff_client_requests_total", "旁路观测到的客户端请求次数（进程生命周期内）", float64(c.Requests), "ip", c.IP)
			if c.PollS > 0 {
				p.gauge("ntps_sniff_client_poll_interval_seconds", "旁路估计的客户端轮询间隔", c.PollS, "ip", c.IP)
			}
		}
	}

	if s.cfg.MetricsClientDetail {
		for _, c := range s.st.Clients() {
			lbl := []string{"ip", c.Addr, "host", c.Hostname, "status", c.Status}
			p.gauge("ntps_client_last_seen_timestamp_seconds", "客户端最近一次发出 NTP 请求的时间戳", float64(c.LastSeen), lbl...)
			p.gauge("ntps_client_status", "客户端状态码：1=在线 2=迟滞 3=离线", stateCode(c.Status), "ip", c.Addr, "status", c.Status)
			p.gauge("ntps_client_ntp_requests_total", "chronyd 记录的该客户端请求数（随重启清零）", float64(c.NTP), "ip", c.Addr)
			if c.Report != nil {
				p.gauge("ntps_client_report_offset_seconds", "客户端自报时钟偏差", c.Report.Offset, "ip", c.Addr, "host", c.Hostname)
				p.gauge("ntps_client_report_state", "客户端自报状态码：1=ok 2=warn 3=crit 4=unsynced", reportCode(c.ReportState), "ip", c.Addr)
				p.gauge("ntps_client_report_timestamp_seconds", "客户端最近一次上报的时间戳", float64(c.Report.TS), "ip", c.Addr)
			}
		}
	}

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write([]byte(p.sb.String()))
}

// readFileLimited 读取小文件，避免把超大文件读进内存。
func readFileLimited(path string, limit int64) ([]byte, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if st.Size() > limit {
		return nil, fmt.Errorf("%s 超过 %d 字节", path, limit)
	}
	return os.ReadFile(path)
}
