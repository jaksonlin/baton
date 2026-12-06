package daemon

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"baton/internal/config"
)

// EnsureRunning checks whether the local Baton daemon is alive on ListenAddr and, if not,
// silently spawns baton-tray (preferred) or `baton daemon` in the background.
func EnsureRunning(cfg config.ClientConfig, configPath string) bool {
	if _, ok := CheckHealth(cfg.ListenAddr); ok {
		return true
	}

	bin, args := resolveDaemonCommand(cfg, configPath)
	if bin == "" {
		return false
	}

	cmd := exec.Command(bin, args...)
	configureDetachedCmd(cmd)
	if err := cmd.Start(); err != nil {
		return false
	}
	go func() { _ = cmd.Wait() }()

	deadline := time.Now().Add(1500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if _, ok := CheckHealth(cfg.ListenAddr); ok {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

func resolveDaemonCommand(cfg config.ClientConfig, configPath string) (string, []string) {
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return "", nil
	}
	base := strings.ToLower(filepath.Base(exe))
	if strings.Contains(base, ".test") {
		return "", nil
	}

	dir := filepath.Dir(exe)
	trayName := "baton-tray"
	if runtime.GOOS == "windows" {
		trayName = "baton-tray.exe"
	}

	var args []string
	if strings.TrimSpace(configPath) != "" {
		args = append(args, "--config", configPath)
	}
	if strings.TrimSpace(cfg.ListenAddr) != "" {
		args = append(args, "--listen", cfg.ListenAddr)
	}

	trayPath := filepath.Join(dir, trayName)
	if info, err := os.Stat(trayPath); err == nil && !info.IsDir() {
		return trayPath, args
	}
	return exe, append([]string{"daemon"}, args...)
}
