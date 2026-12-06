//go:build !windows

package main

import (
	"context"
	"fmt"
	"os"

	"baton/internal/config"
	"baton/internal/daemon"
)

func showErrorDialog(title, msg string) {
	fmt.Fprintf(os.Stderr, "%s: %s\n", title, msg)
}

func runTray(ctx context.Context, _ context.CancelFunc, d *daemon.Daemon, cfg config.ClientConfig) error {
	fmt.Fprintf(os.Stderr, "baton-tray running headless on http://%s\n", cfg.ListenAddr)
	return d.Run(ctx)
}
