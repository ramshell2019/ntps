// Package config 负责 ntpsd 的配置加载。
//
// 配置文件采用 JSON（标准库自带解析器，内网离线环境无需任何第三方依赖）。
// 加载顺序：内置默认值 -> 配置文件覆盖 -> 命令行参数覆盖。
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// Config 是 ntpsd 的全部运行配置。
type Config struct {
	// Listen 是 Web/API 监听地址，建议只绑定内网管理地址，例如 10.0.0.10:8080。
	Listen string `json:"listen"`
	// DataDir 存放客户端台账快照、事件日志。
	DataDir string `json:"data_dir"`
	// Demo 为 true 时使用内置模拟数据，便于在没有 chrony 的机器上预览界面。
	Demo bool `json:"demo"`

	Chrony struct {
		// Bin 是 chronyc 路径。
		Bin string `json:"bin"`
		// Host/Port 为空时走本地 chronyd socket（/var/run/chrony/chronyd.sock）。
		Host string `json:"host"`
		Port int    `json:"port"`
		// TimeoutMS 单次 chronyc 调用超时。
		TimeoutMS int `json:"timeout_ms"`
		// ConfPath 用于在 Web 上只读展示当前 chrony 配置。
		ConfPath string `json:"conf_path"`
		// CollectIntervalS 采集周期（秒）。
		CollectIntervalS int `json:"collect_interval_s"`
		// EnableNTPData 允许通过 Web 按需拉取某个客户端的 ntpdata 详情。
		EnableNTPData bool `json:"enable_ntpdata"`
	} `json:"chrony"`

	// Sniff 是旁路抓包观测：不依赖 chronyc 特权命令、也不需要客户端 agent，
	// 直接看 UDP/123 报文就能知道"谁在同步、多久一次、时钟大概偏多少"。
	// 需要 root 或 CAP_NET_RAW。
	Sniff struct {
		Enabled bool `json:"enabled"`
		// Iface 为空表示监听所有网卡；多网卡/多 VLAN 环境建议留空。
		Iface string `json:"iface"`
		// KeepS 是客户端条目在内存里的保留时长（秒）。
		KeepS int `json:"keep_s"`
	} `json:"sniff"`

	Prometheus struct {
		URL       string `json:"url"`
		TimeoutMS int    `json:"timeout_ms"`
	} `json:"prometheus"`

	Local struct {
		// RetentionHours 本地环形历史保留时长，供 Web 趋势图使用。
		RetentionHours int `json:"retention_hours"`
		// SnapshotS 台账落盘周期（秒）。
		SnapshotS int `json:"snapshot_s"`
		// EventKeep 内存中保留的事件条数。
		EventKeep int `json:"event_keep"`
	} `json:"local"`

	// History 是「每客户端同步记录」的本地 JSON 落盘（按天目录 + 单客户端文件分片），
	// 与 Prometheus 长期存储互补：断监控、离线审计时也能查到"某台机器某天几点偏多少"。
	History struct {
		Enabled bool `json:"enabled"`
		// IntervalS 落点间隔（秒）：不是每个采集周期都写，避免文件暴涨。
		IntervalS int `json:"interval_s"`
		// RetentionDays 保留天数，过期日期目录自动删除。
		RetentionDays int `json:"retention_days"`
		// MaxShardBytes 单分片文件上限（字节），超过即切成 ip~2.jsonl、ip~3.jsonl…
		MaxShardBytes int64 `json:"max_shard_bytes"`
	} `json:"history"`

	Clients struct {
		// OnlineWindowS 多久内有 NTP 请求视为在线。
		OnlineWindowS int `json:"online_window_s"`
		// OfflineAfterS 超过多久无请求判定为离线。
		OfflineAfterS int `json:"offline_after_s"`
		// ReportEnabled 是否接受客户端主动上报（精确 offset）。
		ReportEnabled bool `json:"report_enabled"`
		// ReportToken 客户端上报令牌，放在 X-NTPS-Token 头。
		ReportToken string `json:"report_token"`
		// ReportHistory 每个客户端保留多少条上报记录。
		ReportHistory int `json:"report_history"`
	} `json:"clients"`

	Thresholds Thresholds `json:"thresholds"`

	Auth struct {
		Enabled      bool   `json:"enabled"`
		Username     string `json:"username"`
		PasswordHash string `json:"password_hash"`
		Realm        string `json:"realm"`
	} `json:"auth"`

	// MetricsPublic 为 true 时 /metrics 不校验 Basic Auth（便于 Prometheus 抓取）。
	MetricsPublic bool `json:"metrics_public"`
	// MetricsClientDetail 为 true 时按客户端维度导出 last_seen 等指标；
	// 客户端数量很大时可关闭，只保留聚合指标，避免 Prometheus 基数膨胀。
	MetricsClientDetail bool `json:"metrics_client_detail"`
	// ReadOnly 为 true 时，所有非 GET/HEAD 请求一律 403（含客户端上报 /api/v1/report），
	// 整个 Web 只剩"看"的能力。配合 auth.enabled=false 可做免登录的只读大屏。
	ReadOnly bool `json:"readonly"`
}

// Thresholds 用于前端着色与事件判定；告警阈值另见 Prometheus 规则文件。
type Thresholds struct {
	OffsetWarnMS       float64 `json:"offset_warn_ms"`
	OffsetCritMS       float64 `json:"offset_crit_ms"`
	FreqWarnPPM        float64 `json:"freq_warn_ppm"`
	ClientOffsetWarnMS float64 `json:"client_offset_warn_ms"`
	ClientOffsetCritMS float64 `json:"client_offset_crit_ms"`
}

// Default 返回一份可直接运行的默认配置。
func Default() *Config {
	c := &Config{}
	c.Listen = ":8080"
	c.DataDir = "/var/lib/ntpsd"
	c.Chrony.Bin = "/usr/bin/chronyc"
	c.Chrony.TimeoutMS = 5000
	c.Chrony.ConfPath = "/etc/chrony.conf"
	c.Chrony.CollectIntervalS = 15
	c.Chrony.EnableNTPData = true
	c.Prometheus.TimeoutMS = 3000
	c.Sniff.KeepS = 3600
	c.Local.RetentionHours = 72
	c.Local.SnapshotS = 30
	c.Local.EventKeep = 2000
	c.Clients.OnlineWindowS = 600
	c.Clients.OfflineAfterS = 3600
	c.Clients.ReportEnabled = true
	c.Clients.ReportHistory = 288
	c.History.Enabled = true
	c.History.IntervalS = 300
	c.History.RetentionDays = 30
	c.History.MaxShardBytes = 2 << 20
	c.Thresholds = Thresholds{
		OffsetWarnMS:       10,
		OffsetCritMS:       50,
		FreqWarnPPM:        50,
		ClientOffsetWarnMS: 100,
		ClientOffsetCritMS: 1000,
	}
	c.Auth.Enabled = true
	c.Auth.Username = "admin"
	c.Auth.Realm = "NTPS"
	c.MetricsPublic = true
	c.MetricsClientDetail = true
	return c
}

// Load 读取配置文件并合并到默认值上。
func Load(path string) (*Config, error) {
	c := Default()
	if path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				return c, nil
			}
			return nil, err
		}
		if err := json.Unmarshal(b, c); err != nil {
			return nil, fmt.Errorf("解析配置文件 %s 失败: %w", path, err)
		}
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return c, nil
}

// Validate 做基本自检，避免带着明显错误的配置启动。
func (c *Config) Validate() error {
	if c.Chrony.CollectIntervalS < 5 {
		c.Chrony.CollectIntervalS = 5
	}
	if c.Local.RetentionHours < 1 {
		c.Local.RetentionHours = 1
	}
	if c.Clients.ReportHistory < 10 {
		c.Clients.ReportHistory = 10
	}
	if c.Sniff.KeepS < 60 {
		c.Sniff.KeepS = 60
	}
	if c.History.Enabled {
		if c.History.IntervalS < 30 {
			c.History.IntervalS = 30
		}
		if c.History.RetentionDays < 1 {
			c.History.RetentionDays = 1
		}
		if c.History.MaxShardBytes < 64*1024 {
			c.History.MaxShardBytes = 64 * 1024
		}
		// 落点间隔不能比采集周期还短，否则等于每个采集周期都写
		if c.History.IntervalS < c.Chrony.CollectIntervalS {
			c.History.IntervalS = c.Chrony.CollectIntervalS
		}
	}
	if c.Auth.Enabled {
		if c.Auth.Username == "" {
			return fmt.Errorf("auth.enabled 为 true 但未设置用户名")
		}
		if !strings.HasPrefix(c.Auth.PasswordHash, "pbkdf2$") {
			return fmt.Errorf("auth.password_hash 格式非法，应为 pbkdf2$...（用 ntpsd -hash-password 生成）")
		}
	}
	return nil
}
