package histlog

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func optInterval(sec int) Options {
	return Options{Enabled: true, IntervalS: sec, RetentionDays: 30, MaxShardBytes: 1 << 20}
}

func ptr(v float64) *float64 { return &v }

func TestWriteAndQuery(t *testing.T) {
	dir := t.TempDir()
	w := New(dir, optInterval(30))
	base := time.Date(2026, 12, 21, 10, 0, 0, 0, time.Local)

	for i := 0; i < 3; i++ {
		pts := map[string]Point{
			"10.11.10.46": {T: base.Add(time.Duration(i) * time.Minute).Unix(), St: 1, Of: ptr(0.0001 * float64(i)), Os: "s", Tq: int64(100 * (i + 1))},
			"10.11.10.4":  {T: base.Add(time.Duration(i) * time.Minute).Unix(), St: 1, Tq: int64(10 * (i + 1))},
		}
		if err := w.Write(base.Add(time.Duration(i)*time.Minute), pts); err != nil {
			t.Fatalf("写入失败: %v", err)
		}
	}

	// 节流：同一时刻重复写不应增加行
	if err := w.Write(base.Add(2*time.Minute+10*time.Second), map[string]Point{"10.11.10.46": {T: base.Unix(), St: 1}}); err != nil {
		t.Fatalf("写入失败: %v", err)
	}

	got, err := w.Query("10.11.10.46", base.Add(-time.Minute).Unix(), base.Add(10*time.Minute).Unix(), 0)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("期望 3 条，实际 %d 条", len(got))
	}
	if got[0].T >= got[1].T {
		t.Fatalf("结果未按时间升序")
	}
	// 本周期新增请求数应来自差分
	if got[1].Nq != 100 {
		t.Fatalf("差分错误：期望 100，实际 %d", got[1].Nq)
	}
	if got[0].Nq != 0 {
		t.Fatalf("首个点没有基线，Nq 应为 0，实际 %d", got[0].Nq)
	}

	// 同前缀 IP 不能串数据（10.11.10.4 vs 10.11.10.46）
	other, err := w.Query("10.11.10.4", base.Add(-time.Minute).Unix(), base.Add(10*time.Minute).Unix(), 0)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if len(other) != 3 {
		t.Fatalf("10.11.10.4 期望 3 条，实际 %d 条", len(other))
	}
	for i, p := range other {
		if i > 0 && p.Nq != 10 {
			t.Fatalf("10.11.10.4 混入了别的客户端数据：Nq=%d", p.Nq)
		}
	}
}

func TestShardSplit(t *testing.T) {
	dir := t.TempDir()
	o := optInterval(30)
	o.MaxShardBytes = 4096 // 小阈值，强制切片
	w := New(dir, o)
	base := time.Date(2026, 12, 21, 11, 0, 0, 0, time.Local)

	for i := 0; i < 120; i++ {
		now := base.Add(time.Duration(i) * time.Minute)
		pts := map[string]Point{"10.11.10.46": {T: now.Unix(), St: 1, Of: ptr(0.001), Os: "s", Tq: int64(i)}}
		if err := w.Write(now, pts); err != nil {
			t.Fatalf("写入失败: %v", err)
		}
	}

	files, _ := filepath.Glob(filepath.Join(dir, base.Format("2006-01-02"), "10.11.10.46*.jsonl"))
	if len(files) < 2 {
		t.Fatalf("期望切成多个分片，实际 %d 个文件", len(files))
	}
	for _, f := range files {
		st, err := os.Stat(f)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := os.ReadFile(f)
		t.Logf("分片 %s：%d 字节，%d 行", filepath.Base(f), st.Size(), countLines(data))
		if st.Size() > o.MaxShardBytes+200 {
			t.Fatalf("分片 %s 超出上限：%d 字节", filepath.Base(f), st.Size())
		}
	}
	// 跨分片查询仍要拿全
	got, err := w.Query("10.11.10.46", base.Add(-time.Minute).Unix(), base.Add(3*time.Hour).Unix(), 0)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if len(got) != 120 {
		t.Fatalf("跨分片期望 120 条，实际 %d 条", len(got))
	}
}

func countLines(b []byte) int {
	n := 0
	for _, c := range b {
		if c == '\n' {
			n++
		}
	}
	return n
}

func TestCleanupOldDays(t *testing.T) {
	dir := t.TempDir()
	o := optInterval(30)
	o.RetentionDays = 3
	w := New(dir, o)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.Local)

	for d := 0; d < 10; d++ {
		day := now.AddDate(0, 0, -d)
		if err := w.Write(day, map[string]Point{"10.11.10.46": {T: day.Unix(), St: 1}}); err != nil {
			t.Fatalf("写入失败: %v", err)
		}
	}
	w.cleanup(now)

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() < now.AddDate(0, 0, -3).Format("2006-01-02") {
			t.Fatalf("过期目录未清理：%s", e.Name())
		}
	}
	if len(entries) != 4 {
		t.Fatalf("期望保留 4 天目录，实际 %d", len(entries))
	}
}

func TestStats(t *testing.T) {
	dir := t.TempDir()
	w := New(dir, optInterval(30))
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.Local)
	_ = w.Write(now, map[string]Point{
		"10.11.10.46": {T: now.Unix(), St: 1},
		"10.11.10.4":  {T: now.Unix(), St: 1},
	})
	s := w.Stats()
	if s.Files != 2 || s.Clients != 2 || s.Days != 1 || s.Bytes == 0 {
		t.Fatalf("统计不符：%+v", s)
	}
	if s.NewestDay != "2026-12-21" {
		t.Fatalf("最新日期错误：%s", s.NewestDay)
	}
}

func TestSafeName(t *testing.T) {
	bad := []string{"", "../etc/passwd", "10.0.0.1/../../x", "a b", "10.0.0.1;rm"}
	for _, b := range bad {
		if safeName(b) {
			t.Fatalf("应判定为非法：%q", b)
		}
	}
	good := []string{"10.11.10.46", "fe80::1", "2001:db8::10"}
	for _, g := range good {
		if !safeName(g) {
			t.Fatalf("应判定为合法：%q", g)
		}
	}
}

func TestBaseIP(t *testing.T) {
	cases := map[string]string{
		"10.11.10.46.jsonl":   "10.11.10.46",
		"10.11.10.46~2.jsonl": "10.11.10.46",
		"10.11.10.4.jsonl":    "10.11.10.4",
	}
	for in, want := range cases {
		if got := baseIP(in); got != want {
			t.Fatalf("baseIP(%q)=%q，期望 %q", in, got, want)
		}
	}
}
