// Package sysinfo 采集本机与 chrony 的运行信息，供 Web 概览页右栏展示。
//
// 设计要点：
//   - 只读 /proc 与 /etc/os-release，不依赖 root，不改变任何系统状态；
//   - chronyc -v / systemctl is-active 需要 fork，结果缓存 30s，避免每个页面请求都拉起进程；
//   - 所有读取失败都降级为空值，前端据此隐藏对应条目，不会让接口报错。
package sysinfo

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Info 是一份系统运行信息快照。
type Info struct {
	Hostname      string    `json:"hostname"`
	OS            string    `json:"os"`
	Kernel        string    `json:"kernel"`
	Arch          string    `json:"arch"`
	UptimeS       int64     `json:"uptime_s"`
	Load          []float64 `json:"load,omitempty"`
	MemTotalMB    int64     `json:"mem_total_mb,omitempty"`
	MemAvailMB    int64     `json:"mem_avail_mb,omitempty"`
	ChronyVersion string    `json:"chrony_version,omitempty"`
	ChronyService string    `json:"chrony_service,omitempty"`
}

var (
	execMu     sync.Mutex
	execVal    [2]string // chrony 版本、chrony 服务状态
	execAt     time.Time
	execTTL    = 30 * time.Second
	execTimout = 1500 * time.Millisecond
)

// Get 读取一份当前系统信息。任何字段读不到就留空。
func Get() Info {
	info := Info{Arch: runtime.GOARCH}
	if h, err := os.Hostname(); err == nil {
		info.Hostname = h
	}
	info.OS = readOSName()
	info.Kernel = strings.TrimSpace(readFile("/proc/sys/kernel/osrelease"))
	info.UptimeS, info.Load, info.MemTotalMB, info.MemAvailMB = readRuntime()
	info.ChronyVersion, info.ChronyService = readChrony()
	return info
}

// Demo 用演示值补齐空字段，只用于 demo 模式（config.demo=true），
// 让界面在没有 /proc 的机器上也能看到完整排版。
func Demo(in Info) Info {
	if in.OS == "" || in.OS == runtime.GOOS {
		in.OS = "Anolis OS 8.10 (demo)"
	}
	if in.Kernel == "" {
		in.Kernel = "5.10.134-16.3.an8.x86_64"
	}
	if in.UptimeS == 0 {
		in.UptimeS = 26*86400 + 7*3600 + 12*60
	}
	if len(in.Load) == 0 {
		in.Load = []float64{0.14, 0.09, 0.06}
	}
	if in.MemTotalMB == 0 {
		in.MemTotalMB = 15872
		in.MemAvailMB = 11049
	}
	if in.ChronyVersion == "" {
		in.ChronyVersion = "4.5"
	}
	if in.ChronyService == "" {
		in.ChronyService = "active"
	}
	// demo 固定用生产机主机名，截图/演示与现场一致
	in.Hostname = "XM-NTP-66"
	return in
}

func readFile(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return string(b)
}

// readOSName 取 /etc/os-release 的 PRETTY_NAME，取不到就退回 GOOS。
func readOSName() string {
	for _, line := range strings.Split(readFile("/etc/os-release"), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "PRETTY_NAME=") {
			v := strings.TrimPrefix(line, "PRETTY_NAME=")
			v = strings.Trim(v, `"'`)
			if v != "" {
				return v
			}
		}
	}
	return runtime.GOOS
}

// readRuntime 读 uptime / loadavg / meminfo，任一失败返回零值。
func readRuntime() (uptimeS int64, load []float64, memTotalMB, memAvailMB int64) {
	if f := strings.Fields(readFile("/proc/uptime")); len(f) > 0 {
		if v, err := strconv.ParseFloat(f[0], 64); err == nil {
			uptimeS = int64(v)
		}
	}
	if f := strings.Fields(readFile("/proc/loadavg")); len(f) >= 3 {
		for _, s := range f[:3] {
			if v, err := strconv.ParseFloat(s, 64); err == nil {
				load = append(load, v)
			}
		}
	}
	for _, line := range strings.Split(readFile("/proc/meminfo"), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		if v, err := strconv.ParseInt(f[1], 10, 64); err == nil {
			switch f[0] {
			case "MemTotal:":
				memTotalMB = v / 1024
			case "MemAvailable:":
				memAvailMB = v / 1024
			}
		}
	}
	return
}

// readChrony 取 chrony 版本与服务状态，结果缓存 30 秒。
func readChrony() (version, service string) {
	execMu.Lock()
	defer execMu.Unlock()
	if !execAt.IsZero() && time.Since(execAt) < execTTL {
		return execVal[0], execVal[1]
	}
	version = chronyVersion()
	service = chronyService()
	execVal = [2]string{version, service}
	execAt = time.Now()
	return
}

// chronyVersion 解析 `chronyc -v` 的版本号，如 "4.5"。
func chronyVersion() string {
	out := run("chronyc", "-v")
	if out == "" {
		return ""
	}
	// chronyc (chrony) version 4.5 (+READLINE +SECHASH +IPV6 -DEBUG)
	f := strings.Fields(out)
	for i, s := range f {
		if s == "version" && i+1 < len(f) {
			return strings.TrimSpace(f[i+1])
		}
	}
	return ""
}

// chronyService 取 systemd 视角的 chronyd 状态：active / inactive / failed …
func chronyService() string {
	out := strings.TrimSpace(run("systemctl", "is-active", "chronyd"))
	if out == "" {
		out = strings.TrimSpace(run("systemctl", "is-active", "chronyd.service"))
	}
	return out
}

// run 执行一条只读命令并返回标准输出首行；超时或失败返回空串。
func run(name string, args ...string) string {
	if _, err := exec.LookPath(name); err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), execTimout)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		return ""
	}
	line := strings.SplitN(string(out), "\n", 2)[0]
	return strings.TrimSpace(line)
}
