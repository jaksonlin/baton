package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"baton/internal/config"
	"baton/internal/daemon"
	"baton/internal/private"
	"baton/internal/rpc"
	"baton/internal/store"
	"baton/internal/updater"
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

	cfg, configured, err := config.LoadClientConfigOptional(*cfgPath)
	if err != nil {
		msg := fmt.Sprintf("配置文件格式有误：\n%v\n\n请检查或备份删除 %s 后重开。", err, *cfgPath)
		showErrorDialog("Baton 启动失败", msg)
		os.Exit(2)
	}
	if strings.TrimSpace(*listenFlag) != "" {
		cfg.ListenAddr = strings.TrimSpace(*listenFlag)
	}

	// Single-instance check: if Baton is already running locally, open the console (or setup wizard) and exit cleanly.
	if st, ok := daemon.CheckHealth(cfg.ListenAddr); ok {
		target := "http://" + cfg.ListenAddr
		if st != nil && st.Status == "unconfigured" {
			target += "/#setup"
		}
		_ = daemon.OpenBrowser(target)
		return
	}

	origExePath, _ := updater.CurrentExePath()
	updater.CleanupOldBinary(origExePath)

	var (
		backend      rpc.Backend
		localSt      *store.Store
		backendClose func()
	)
	if configured {
		backend, localSt, backendClose, err = private.OpenBackend(cfg, nil)
		if err != nil {
			showErrorDialog("Baton 初始化错误", err.Error())
			os.Exit(2)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logWriter := os.Stderr
	logFile, logPath, logErr := daemon.OpenLogFile(config.DefaultLogPath())
	if logErr == nil {
		logWriter = logFile
	}
	logger := log.New(logWriter, "", log.LstdFlags)
	d := daemon.New(cfg, backend, version, logger)
	d.SetBinaryName("baton-tray")
	if backendClose != nil {
		d.SetLocalBackend(localSt, backendClose)
	}
	d.SetConfigPath(*cfgPath)
	if logPath != "" {
		d.SetLogPath(logPath)
	}

	var wantRestart atomic.Bool
	d.SetOnRestartRequired(func() {
		wantRestart.Store(true)
		stop()
	})

	if backend == nil {
		go openSetupWhenReady(ctx, cfg.ListenAddr)
	}

	runErr := runTray(ctx, stop, d, cfg)
	d.Close()
	if logFile != nil {
		_ = logFile.Close()
	}
	if wantRestart.Load() && origExePath != "" {
		_ = exec.Command(origExePath, os.Args[1:]...).Start()
		return
	}
	if runErr != nil {
		showErrorDialog("Baton 运行错误", runErr.Error())
		os.Exit(2)
	}
}

func openSetupWhenReady(ctx context.Context, listenAddr string) {
	ticker := time.NewTicker(60 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(4 * time.Second)
	defer deadline.Stop()
	for {
		if _, ok := daemon.CheckHealth(listenAddr); ok {
			_ = daemon.OpenBrowser("http://" + listenAddr + "/#setup")
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-deadline.C:
			return
		case <-ticker.C:
		}
	}
}

func formatTrayStatus(st web.SyncStatus) string {
	if st.Status == "unconfigured" {
		return "状态: 待配对 (点击打开配对向导)"
	}
	if st.Updating {
		return fmt.Sprintf("状态: 更新下载中 (%d%%)...", st.UpdateProgress)
	}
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
