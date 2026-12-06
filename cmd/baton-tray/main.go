package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"baton/internal/config"
	"baton/internal/daemon"
	"baton/internal/rpc"
	"baton/internal/web"
)

var version = "dev"

func main() {
	fs := flag.NewFlagSet("baton-tray", flag.ContinueOnError)
	cfgPath := fs.String("config", config.DefaultConfigPath(), "Client config TOML path")
	listenFlag := fs.String("listen", "", "Override listen_addr from config")
	if err := fs.Parse(os.Args[1:]); err != nil {
		showErrorDialog("Baton 参数错误", err.Error())
		os.Exit(2)
	}

	cfg, err := config.LoadClientConfig(*cfgPath)
	if err != nil {
		msg := fmt.Sprintf("无法加载配置文件：\n%v\n\n请先创建或检查 %s", err, *cfgPath)
		showErrorDialog("Baton 启动失败", msg)
		os.Exit(2)
	}
	if strings.TrimSpace(*listenFlag) != "" {
		cfg.ListenAddr = strings.TrimSpace(*listenFlag)
	}

	// Single-instance check: if Baton is already running locally, open the console and exit cleanly.
	if _, ok := daemon.CheckHealth(cfg.ListenAddr); ok {
		_ = daemon.OpenBrowser("http://" + cfg.ListenAddr)
		return
	}

	client, err := rpc.NewClient(cfg.ServerURL, cfg.ServerPubKey, cfg.DeviceToken, nil)
	if err != nil {
		showErrorDialog("Baton 配置错误", err.Error())
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logger := log.New(os.Stderr, "", log.LstdFlags)
	d := daemon.New(cfg, client, version, logger)
	d.SetConfigPath(*cfgPath)

	if err := runTray(ctx, stop, d, cfg); err != nil {
		showErrorDialog("Baton 运行错误", err.Error())
		os.Exit(2)
	}
}

func formatTrayStatus(st web.SyncStatus) string {
	if st.Syncing {
		return "状态: 同步中..."
	}
	if st.LastError != "" {
		return "状态: 离线重试中"
	}
	if st.LastSyncAt == "" {
		return "状态: 已启动 (等待首次同步)"
	}
	if st.LastInserted > 0 {
		return fmt.Sprintf("状态: 已同步 (本次推送 %d 条)", st.LastInserted)
	}
	return fmt.Sprintf("状态: 已同步 (累计 %d 条)", st.TotalPushed)
}
