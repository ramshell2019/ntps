package sniff

import (
	"encoding/binary"
	"testing"
	"time"
)

// buildNTPRequest 造一个 mode=3、version=4 的 NTP 请求报文。
func buildNTPRequest(clientTime time.Time, withTS bool) []byte {
	b := make([]byte, 48)
	b[0] = 0<<6 | 4<<3 | 3 // LI=0, VN=4, Mode=3
	b[1] = 2               // stratum（客户端一般不填）
	if withTS {
		secs := uint32(clientTime.Unix() + ntpEpochOffset)
		frac := uint32(float64(clientTime.Nanosecond()) / 1e9 * 4294967296.0)
		binary.BigEndian.PutUint32(b[40:44], secs)
		binary.BigEndian.PutUint32(b[44:48], frac)
	}
	return b
}

// buildFrame 造一个 以太网 + IPv4 + UDP 帧。
func buildFrame(srcIP string, dstPort int, payload []byte, vlan bool) []byte {
	ipLen := 20 + 8 + len(payload)
	frame := make([]byte, 0, 14+4+ipLen)
	// 以太网头
	frame = append(frame, []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}...)
	if vlan {
		frame = append(frame, 0x81, 0x00, 0x00, 0x0a) // 802.1Q, VLAN 10
	}
	frame = append(frame, 0x08, 0x00) // IPv4

	ip := make([]byte, 20)
	ip[0] = 0x45
	binary.BigEndian.PutUint16(ip[2:4], uint16(ipLen))
	ip[8] = 64
	ip[9] = protoUDP
	copy(ip[12:16], parseIP(srcIP))
	binary.BigEndian.PutUint16(ip[10:12], 0) // checksum 不校验
	frame = append(frame, ip...)

	udp := make([]byte, 8)
	binary.BigEndian.PutUint16(udp[0:2], 12345) // src port
	binary.BigEndian.PutUint16(udp[2:4], uint16(dstPort))
	binary.BigEndian.PutUint16(udp[4:6], uint16(8+len(payload)))
	frame = append(frame, udp...)
	frame = append(frame, payload...)
	return frame
}

func parseIP(s string) []byte {
	b := make([]byte, 4)
	var a, c, d, e int
	_, _ = sscanf(s, &a, &c, &d, &e)
	b[0], b[1], b[2], b[3] = byte(a), byte(c), byte(d), byte(e)
	return b
}

func sscanf(s string, a, b, c, d *int) (int, error) {
	cur := 0
	n := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == '.' {
			v := 0
			for j := cur; j < i; j++ {
				v = v*10 + int(s[j]-'0')
			}
			switch n {
			case 0:
				*a = v
			case 1:
				*b = v
			case 2:
				*c = v
			case 3:
				*d = v
			}
			n++
			cur = i + 1
		}
	}
	return n, nil
}

func TestParseFrameIPv4(t *testing.T) {
	now := time.Unix(1766000000, 500*1e6)
	frame := buildFrame("10.20.30.40", 123, buildNTPRequest(now, true), false)
	src, payload, ok := ParseFrame(frame)
	if !ok {
		t.Fatal("期望解析成功")
	}
	if src != "10.20.30.40" {
		t.Fatalf("源地址错误: %s", src)
	}
	if len(payload) != 48 {
		t.Fatalf("载荷长度错误: %d", len(payload))
	}
}

func TestParseFrameVLAN(t *testing.T) {
	frame := buildFrame("192.168.9.9", 123, buildNTPRequest(time.Unix(1766000000, 0), true), true)
	src, _, ok := ParseFrame(frame)
	if !ok || src != "192.168.9.9" {
		t.Fatalf("VLAN 帧解析失败: ok=%v src=%s", ok, src)
	}
}

func TestParseFrameOtherPort(t *testing.T) {
	frame := buildFrame("10.0.0.1", 9999, buildNTPRequest(time.Unix(1766000000, 0), true), false)
	if _, _, ok := ParseFrame(frame); ok {
		t.Fatal("非 123 端口不应被采集")
	}
}

func TestParseRequestMode(t *testing.T) {
	b := buildNTPRequest(time.Unix(1766000000, 0), true)
	b[0] = 0<<6 | 4<<3 | 4 // server 模式
	if _, ok := ParseRequest(b); ok {
		t.Fatal("mode=4 不应作为客户端请求")
	}
	if _, ok := ParseRequest(b[:30]); ok {
		t.Fatal("过短报文不应解析成功")
	}
}

func TestObserveOffsetAndPoll(t *testing.T) {
	m := New(true, "", 3600)
	base := time.Unix(1766000000, 0)
	// 客户端比服务端快 250ms
	for i := 0; i < 3; i++ {
		at := base.Add(time.Duration(i) * 64 * time.Second)
		client := at.Add(250 * time.Millisecond)
		m.Observe("10.1.1.1", buildNTPRequest(client, true), at)
	}
	list, st := m.Snapshot()
	if len(list) != 1 {
		t.Fatalf("期望 1 个客户端，实际 %d", len(list))
	}
	c := list[0]
	if c.IP != "10.1.1.1" || c.Requests != 3 {
		t.Fatalf("观测结果异常: %+v", c)
	}
	if c.OffsetMS < 200 || c.OffsetMS > 300 {
		t.Fatalf("偏差估计异常: %.3f", c.OffsetMS)
	}
	if c.PollS < 63 || c.PollS > 65 {
		t.Fatalf("poll 估计异常: %.3f", c.PollS)
	}
	if st.Requests != 3 || st.Clients != 1 {
		t.Fatalf("统计异常: %+v", st)
	}
}

func TestObserveWithoutTimestamp(t *testing.T) {
	m := New(true, "", 3600)
	at := time.Unix(1766000000, 0)
	m.Observe("10.1.1.2", buildNTPRequest(at, false), at)
	list, _ := m.Snapshot()
	if len(list) != 1 || list[0].OffsetMS != 0 {
		t.Fatalf("无时间戳时报文仍应记账且偏差为 0: %+v", list)
	}
}

func TestObserveRejectsInvalidTimestamp(t *testing.T) {
	m := New(true, "", 3600)
	at := time.Unix(1766000000, 0)
	// 模拟现场固件客户端：transmit 时间戳是与真实时间无关的随机值。
	m.Observe("10.1.1.9", buildNTPRequest(time.Unix(-601563207, 0), true), at)
	list, st := m.Snapshot()
	if len(list) != 1 {
		t.Fatalf("期望 1 个客户端，实际 %d", len(list))
	}
	if list[0].OffsetValid {
		t.Fatalf("荒谬时间戳应判为不可用: %+v", list[0])
	}
	if list[0].BadRequests != 1 || st.InvalidTS != 1 {
		t.Fatalf("应计入不可用计数: %+v %+v", list[0], st)
	}
	// 之后来一个正常报文，偏差应恢复可用，且不保留之前的垃圾值。
	at2 := at.Add(10 * time.Second)
	m.Observe("10.1.1.9", buildNTPRequest(at2.Add(2*time.Millisecond), true), at2)
	list, _ = m.Snapshot()
	if !list[0].OffsetValid || list[0].OffsetMS != 2 {
		t.Fatalf("正常报文应恢复偏差估计: %+v", list[0])
	}
}

func TestDisabledMonitor(t *testing.T) {
	m := New(false, "", 3600)
	m.Observe("10.1.1.3", buildNTPRequest(time.Unix(1766000000, 0), true), time.Unix(1766000000, 0))
	m.CountPacket()
	list, st := m.Snapshot()
	if len(list) != 0 || st.Enabled || st.Packets != 0 {
		t.Fatalf("关闭时不应记录: %+v %+v", list, st)
	}
}
