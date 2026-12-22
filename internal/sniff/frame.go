package sniff

import (
	"encoding/binary"
	"net"
)

const (
	etherTypeIPv4 = 0x0800
	etherTypeVLAN = 0x8100
	etherTypeQinQ = 0x88a8
	protoUDP      = 17
	ntpPort       = 123
)

// ParseFrame 从链路层帧里取出"目的端口 123 的 UDP 载荷"。
// 支持以太网 + 单/双层 VLAN 标签 + IPv4。IPv6、隧道封装不解析（见文档限制）。
func ParseFrame(b []byte) (srcIP string, payload []byte, ok bool) {
	if len(b) < 14 {
		return "", nil, false
	}
	off := 12
	etype := binary.BigEndian.Uint16(b[off : off+2])
	off += 2
	for i := 0; i < 2; i++ { // 最多两层 VLAN
		if etype != etherTypeVLAN && etype != etherTypeQinQ {
			break
		}
		if len(b) < off+4 {
			return "", nil, false
		}
		etype = binary.BigEndian.Uint16(b[off+2 : off+4])
		off += 4
	}
	if etype != etherTypeIPv4 || len(b) < off+20 {
		return "", nil, false
	}
	ip := b[off:]
	if ip[0]>>4 != 4 {
		return "", nil, false
	}
	ihl := int(ip[0]&0x0f) * 4
	if ihl < 20 || len(ip) < ihl+8 {
		return "", nil, false
	}
	total := int(binary.BigEndian.Uint16(ip[2:4]))
	if total > len(ip) {
		total = len(ip) // 抓包缓冲区可能截断，按实际长度处理
	}
	if ip[9] != protoUDP {
		return "", nil, false
	}
	// 分片报文（offset != 0）不处理：NTP 报文远小于 MTU，正常不会分片。
	if binary.BigEndian.Uint16(ip[6:8])&0x1fff != 0 {
		return "", nil, false
	}
	udp := ip[ihl:total]
	if len(udp) < 8 {
		return "", nil, false
	}
	if binary.BigEndian.Uint16(udp[2:4]) != ntpPort {
		// 只关心客户端→服务端的请求
		return "", nil, false
	}
	return net.IP(ip[12:16]).String(), udp[8:], true
}
