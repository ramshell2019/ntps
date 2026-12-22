package chrony

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// IsNotAuthorized 判断错误是否是 chronyd 返回的 501 Not authorised。
//
// chrony 把 clients / serverstats / ntpdata / makestep 等命令列为特权命令，
// 只允许 root 或 chrony 用户通过本地 Unix domain socket 执行；通过
// TCP/UDP 的 323 命令端口（bindcmdaddress + cmdport）访问这些命令一定被拒。
func IsNotAuthorized(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "501 Not authorised") || strings.Contains(msg, "501 Not authorized")
}

// Client 封装对 chronyd 的查询：通过 chronyc 调用本地或远端 chronyd。
// 不使用 chronyc 的 -c（CSV）以外的私有接口，保持对 chrony 3.5+ / 4.x 的兼容。
type Client struct {
	Bin     string
	Host    string
	Port    int
	Timeout time.Duration
	Demo    bool
	demo    *demoState
}

// New 创建一个 chronyc 调用封装。
func New(bin, host string, port int, timeout time.Duration, demo bool) *Client {
	c := &Client{Bin: bin, Host: host, Port: port, Timeout: timeout, Demo: demo}
	if demo {
		c.demo = newDemoState()
	}
	return c
}

func (c *Client) run(args ...string) (string, error) {
	if c.Timeout <= 0 {
		c.Timeout = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), c.Timeout)
	defer cancel()

	argv := make([]string, 0, len(args)+4)
	if c.Host != "" {
		argv = append(argv, "-h", c.Host)
	}
	if c.Port > 0 {
		argv = append(argv, "-p", strconv.Itoa(c.Port))
	}
	argv = append(argv, args...)

	cmd := exec.CommandContext(ctx, c.Bin, argv...)
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		msg := errb.String()
		if msg == "" {
			msg = out.String()
		}
		return "", fmt.Errorf("chronyc %v 失败: %v: %s", args, err, trim(msg))
	}
	return out.String(), nil
}

func trim(s string) string {
	if len(s) > 300 {
		return s[:300]
	}
	return s
}

// Tracking 读取 `chronyc tracking`。
func (c *Client) Tracking() (Tracking, error) {
	if c.Demo {
		return c.demo.tracking(), nil
	}
	out, err := c.run("tracking")
	if err != nil {
		return Tracking{}, err
	}
	return ParseTracking(out)
}

// Sources 读取 `chronyc sources`。优先使用 -c（CSV）输出，解析失败时回退纯文本。
func (c *Client) Sources() ([]Source, error) {
	if c.Demo {
		return c.demo.sources(), nil
	}
	if out, err := c.run("-c", "sources"); err == nil {
		if s, perr := ParseSources(out); perr == nil && len(s) > 0 {
			return s, nil
		}
	}
	out, err := c.run("sources")
	if err != nil {
		return nil, err
	}
	return ParseSources(out)
}

// SourceStats 读取 `chronyc sourcestats`。
func (c *Client) SourceStats() ([]SourceStats, error) {
	if c.Demo {
		return c.demo.sourceStats(), nil
	}
	if out, err := c.run("-c", "sourcestats"); err == nil {
		if s, perr := ParseSourceStats(out); perr == nil && len(s) > 0 {
			return s, nil
		}
	}
	out, err := c.run("sourcestats")
	if err != nil {
		return nil, err
	}
	return ParseSourceStats(out)
}

// Clients 读取 `chronyc clients`（chronyd 内存客户端表，重启后清零）。
func (c *Client) Clients() ([]ClientStat, error) {
	if c.Demo {
		return c.demo.clients(), nil
	}
	out, err := c.run("clients")
	if err != nil {
		return nil, err
	}
	return ParseClients(out)
}

// ServerStats 读取 `chronyc serverstats`。
func (c *Client) ServerStats() (ServerStats, error) {
	if c.Demo {
		return c.demo.serverStats(), nil
	}
	out, err := c.run("serverstats")
	if err != nil {
		return ServerStats{}, err
	}
	return ParseServerStats(out)
}

// NTPData 读取 `chronyc ntpdata <addr>`，用于单客户端深度诊断。
func (c *Client) NTPData(addr string) (NTPData, error) {
	if c.Demo {
		return c.demo.ntpData(addr), nil
	}
	out, err := c.run("ntpdata", addr)
	if err != nil {
		return NTPData{}, err
	}
	return ParseNTPData(addr, out)
}

// Version 返回 chrony 客户端版本，用于页面展示与兼容性排查。
func (c *Client) Version() string {
	if c.Demo {
		return "chrony " + demoVersion
	}
	out, err := c.run("-v")
	if err != nil {
		return "unknown"
	}
	return firstLine(out)
}

func firstLine(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			return trim(s[:i])
		}
	}
	return trim(s)
}
