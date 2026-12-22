// ntpsd 是 chrony 的可观测性增强服务：采集上游同步状态、下游客户端记录，
// 以 Prometheus 指标 + 内置 Web 管理界面两种方式对外提供。
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"ntps/internal/chrony"
	"ntps/internal/collector"
	"ntps/internal/config"
	"ntps/internal/httpapi"
	"ntps/internal/store"
)

func main() {
	cfgPath := flag.String("config", envOr("NTPS_CONFIG", "/etc/ntpsd/config.json"), "配置文件路径")
	hashPw := flag.String("hash-password", "", "生成 Web 登录密码哈希后退出")
	listen := flag.String("listen", "", "覆盖配置文件中的监听地址")
	demo := flag.Bool("demo", false, "使用模拟数据运行（无需 chrony，用于预览界面）")
	showVer := flag.Bool("version", false, "打印版本后退出")
	flag.Parse()

	if *showVer {
		fmt.Println("ntpsd", httpapi.Version)
		return
	}
	if *hashPw != "" {
		h, err := httpapi.HashPassword(*hashPw)
		if err != nil {
			log.Fatalf("生成密码哈希失败: %v", err)
		}
		fmt.Println(h)
		return
	}

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		log.Fatalf("加载配置失败: %v", err)
	}
	if *listen != "" {
		cfg.Listen = *listen
	}
	if *demo {
		cfg.Demo = true
	}

	st := store.New(cfg)
	if err := st.Load(); err != nil {
		log.Printf("加载台账快照失败（将以空台账启动）: %v", err)
	}

	ch := chrony.New(cfg.Chrony.Bin, cfg.Chrony.Host, cfg.Chrony.Port,
		time.Duration(cfg.Chrony.TimeoutMS)*time.Millisecond, cfg.Demo)
	col := collector.New(cfg, ch, st)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go col.Run(ctx.Done())
	go autosave(ctx, cfg, st)

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           httpapi.New(cfg, st, col).Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       20 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       90 * time.Second,
	}

	go func() {
		log.Printf("ntpsd %s 启动: listen=%s data=%s demo=%v auth=%v 采集周期=%ds",
			httpapi.Version, cfg.Listen, cfg.DataDir, cfg.Demo, cfg.Auth.Enabled, cfg.Chrony.CollectIntervalS)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("HTTP 服务异常退出: %v", err)
		}
	}()

	<-ctx.Done()
	log.Println("收到退出信号，正在停止...")
	shutCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutCtx)
	if err := st.Save(); err != nil {
		log.Printf("退出时保存台账失败: %v", err)
	}
	log.Println("已退出")
}

func autosave(ctx context.Context, cfg *config.Config, st *store.Store) {
	interval := time.Duration(cfg.Local.SnapshotS) * time.Second
	if interval <= 0 {
		interval = 30 * time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := st.AutosaveOnce(); err != nil {
				log.Printf("台账落盘失败: %v", err)
			}
		}
	}
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
