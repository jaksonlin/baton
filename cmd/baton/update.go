package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"runtime"
	"sort"
	"strings"

	"baton/internal/config"
	"baton/internal/private"
	"baton/internal/updater"
)

func runUpdate(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	fs.SetOutput(stderr)

	cfgPath := fs.String("config", config.DefaultConfigPath(), "Client config TOML path")
	checkOnly := fs.Bool("check", false, "Only check whether a newer release is available")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := config.LoadClientConfig(*cfgPath)
	if err != nil {
		return err
	}
	if cfg.IsReadOnlyPrivate() && !cfg.RemoteReadAllowed() {
		return fmt.Errorf("offline readonly-private mode blocks network update checks (enable remote_read_enabled or switch mode in Web UI)")
	}

	backend, _, closer, err := private.OpenBackend(cfg, nil)
	if err != nil {
		return err
	}
	defer closer()

	exePath, err := updater.CurrentExePath()
	if err != nil {
		return err
	}
	selfSHA, _, _ := updater.FileSHA256(exePath)
	target := updater.TargetName("baton", runtime.GOOS, runtime.GOARCH)

	manifest, err := backend.CheckUpdate(ctx)
	if err != nil {
		return err
	}
	res := updater.Evaluate(manifest, version, selfSHA, target)
	fmt.Fprintf(stdout, "target=%s current=%s latest=%s available=%v\n", target, res.CurrentVersion, res.LatestVersion, res.Available)
	if res.Notes != "" {
		fmt.Fprintf(stdout, "notes=%s\n", res.Notes)
	}
	if !res.Available || *checkOnly {
		return nil
	}

	art, siblingUpdated, err := updater.ApplySelfUpdate(ctx, backend, manifest, "baton", exePath, nil)
	if err != nil {
		return err
	}
	updater.CleanupOldBinary(exePath)
	fmt.Fprintf(stdout, "updated=true version=%s target=%s path=%s sibling_tray_updated=%v\n", art.Version, target, exePath, siblingUpdated)
	return nil
}

func runRelease(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] != "manifest" {
		return fmt.Errorf("usage: baton release manifest --dir <dir> --version <ver> [--notes \"...\"]")
	}

	fs := flag.NewFlagSet("release manifest", flag.ContinueOnError)
	fs.SetOutput(stderr)

	dir := fs.String("dir", "./dist/release-stage", "Directory containing release binaries")
	ver := fs.String("version", "", "Release version tag (required)")
	notes := fs.String("notes", "", "Optional release notes shown to clients")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}

	m, err := updater.GenerateManifest(*dir, strings.TrimSpace(*ver), strings.TrimSpace(*notes))
	if err != nil {
		return err
	}

	fmt.Fprintf(stdout, "manifest=written version=%s targets=%d\n", m.Version, len(m.Artifacts))
	keys := make([]string, 0, len(m.Artifacts))
	for k := range m.Artifacts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		art := m.Artifacts[k]
		fmt.Fprintf(stdout, "  %s -> %s (%d bytes, sha256=%s)\n", art.Target, art.Filename, art.Size, art.SHA256[:12])
	}
	return nil
}
