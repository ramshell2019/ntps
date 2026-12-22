//go:build !linux

package sniff

import "log"

// Run 在非 linux 平台上是空操作：旁路抓包依赖 AF_PACKET。
// 该分支主要保证 Windows/macOS 上仍能编译出开发用二进制。
func (m *Monitor) Run(stop <-chan struct{}) {
	if m == nil || !m.enabled {
		return
	}
	m.setErr("当前平台不支持旁路抓包（仅 linux）")
	log.Printf("sniff: 当前平台不支持旁路抓包，已跳过")
}
