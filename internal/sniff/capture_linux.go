//go:build linux

package sniff

import (
	"fmt"
	"log"
	"net"
	"syscall"
	"time"
)

// Run 阻塞抓包，stop 关闭后返回。需要在 linux 上以 root（或带 CAP_NET_RAW）运行。
func (m *Monitor) Run(stop <-chan struct{}) {
	if m == nil || !m.enabled {
		return
	}
	fd, err := openRaw(m.iface)
	if err != nil {
		m.setErr(fmt.Sprintf("打开抓包套接字失败（需要 root 或 CAP_NET_RAW）: %v", err))
		log.Printf("sniff: %v", err)
		return
	}
	defer syscall.Close(fd)
	log.Printf("sniff: 已开始在 %s 上旁路观测 UDP/123", ifaceName(m.iface))

	buf := make([]byte, 2048)
	for {
		select {
		case <-stop:
			return
		default:
		}
		n, _, err := syscall.Recvfrom(fd, buf, 0)
		if err != nil {
			if err == syscall.EAGAIN || err == syscall.EWOULDBLOCK || err == syscall.EINTR {
				continue // SO_RCVTIMEO 到期，回头检查 stop
			}
			m.setErr(fmt.Sprintf("读取抓包套接字失败: %v", err))
			return
		}
		if n <= 0 {
			continue
		}
		m.CountPacket()
		if src, payload, ok := ParseFrame(buf[:n]); ok {
			m.Observe(src, payload, time.Now())
		}
	}
}

func ifaceName(s string) string {
	if s == "" {
		return "所有网卡"
	}
	return s
}

func openRaw(iface string) (int, error) {
	fd, err := syscall.Socket(syscall.AF_PACKET, syscall.SOCK_RAW, int(htons(syscall.ETH_P_IP)))
	if err != nil {
		return -1, err
	}
	// 收包超时 1s：让主循环有机会响应退出信号。
	tv := syscall.NsecToTimeval(int64(time.Second))
	if err := syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &tv); err != nil {
		syscall.Close(fd)
		return -1, err
	}
	// 加大接收缓冲，避免突发时丢包（无权限设置时忽略错误）。
	_ = syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_RCVBUF, 4<<20)

	if iface != "" {
		netIface, err := net.InterfaceByName(iface)
		if err != nil {
			syscall.Close(fd)
			return -1, fmt.Errorf("网卡 %s 不存在: %w", iface, err)
		}
		sa := &syscall.SockaddrLinklayer{
			Protocol: htons(syscall.ETH_P_IP),
			Ifindex:  netIface.Index,
		}
		if err := syscall.Bind(fd, sa); err != nil {
			syscall.Close(fd)
			return -1, fmt.Errorf("绑定网卡 %s 失败: %w", iface, err)
		}
	}
	return fd, nil
}

func htons(v int) uint16 {
	return uint16(v<<8)&0xff00 | uint16(v)>>8
}
