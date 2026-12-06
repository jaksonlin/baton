package daemon

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"time"

	"baton/internal/updater"
	"baton/internal/web"
)

// SetBinaryName selects the release target prefix ("baton" or "baton-tray") used when checking updates.
func (d *Daemon) SetBinaryName(name string) {
	if trimmed := strings.TrimSpace(name); trimmed != "" {
		d.cfgMu.Lock()
		d.binaryName = trimmed
		d.cfgMu.Unlock()
	}
}

// SetOnUpdateAvailable registers a callback fired once per newly discovered server version.
func (d *Daemon) SetOnUpdateAvailable(fn func(web.UpdateCheckResult)) {
	d.cfgMu.Lock()
	d.onUpdateAvail = fn
	d.cfgMu.Unlock()
}

// SetOnRestartRequired registers the shutdown/respawn callback run right after a self-update completes.
func (d *Daemon) SetOnRestartRequired(fn func()) {
	d.cfgMu.Lock()
	d.onRestartReq = fn
	d.cfgMu.Unlock()
}

// SelfExePath returns the canonical running executable path captured before any rename.
func (d *Daemon) SelfExePath() string {
	d.cfgMu.RLock()
	p := d.selfExePath
	d.cfgMu.RUnlock()
	return p
}

func (d *Daemon) getSelfSHA256() string {
	d.cfgMu.RLock()
	cached := d.selfSHA256
	exe := d.selfExePath
	d.cfgMu.RUnlock()
	if cached != "" || exe == "" {
		return cached
	}
	sum, _, err := updater.FileSHA256(exe)
	if err != nil {
		return ""
	}
	d.cfgMu.Lock()
	if d.selfSHA256 == "" {
		d.selfSHA256 = sum
	}
	cached = d.selfSHA256
	d.cfgMu.Unlock()
	return cached
}

// CheckUpdate implements web.UpdateManager, checking the paired server manifest over encrypted read-only RPC.
func (d *Daemon) CheckUpdate(ctx context.Context) (web.UpdateCheckResult, error) {
	d.cfgMu.RLock()
	cfg := cloneClientConfig(d.cfg)
	backend := d.client
	ver := d.version
	binName := d.binaryName
	d.cfgMu.RUnlock()

	if binName == "" {
		binName = "baton"
	}
	target := updater.TargetName(binName, runtime.GOOS, runtime.GOARCH)

	if isNilBackend(backend) || (cfg.IsReadOnlyPrivate() && !cfg.RemoteReadAllowed()) {
		d.updateStatus(func(s *web.SyncStatus) {
			s.Version = ver
			s.UpdateAvailable = false
			s.LatestVersion = ""
			s.UpdateNotes = ""
			s.UpdateError = ""
		})
		return web.UpdateCheckResult{
			Available:      false,
			CurrentVersion: ver,
			Target:         target,
		}, nil
	}

	manifest, err := backend.CheckUpdate(ctx)
	if err != nil {
		d.updateStatus(func(s *web.SyncStatus) {
			s.Version = ver
			s.UpdateError = err.Error()
		})
		return web.UpdateCheckResult{
			Available:      false,
			CurrentVersion: ver,
			Target:         target,
		}, err
	}

	ev := updater.Evaluate(manifest, ver, d.getSelfSHA256(), target)
	out := web.UpdateCheckResult{
		Available:      ev.Available,
		CurrentVersion: ev.CurrentVersion,
		LatestVersion:  ev.LatestVersion,
		Notes:          ev.Notes,
		PublishedAt:    ev.PublishedAt,
		Target:         ev.Target,
	}

	d.updateStatus(func(s *web.SyncStatus) {
		s.Version = ver
		s.UpdateAvailable = out.Available
		s.LatestVersion = out.LatestVersion
		s.UpdateNotes = out.Notes
		s.UpdateError = ""
	})

	if out.Available && out.LatestVersion != "" {
		var cb func(web.UpdateCheckResult)
		d.cfgMu.Lock()
		if d.notifiedVer != out.LatestVersion {
			d.notifiedVer = out.LatestVersion
			cb = d.onUpdateAvail
		}
		d.cfgMu.Unlock()
		if cb != nil {
			d.logger.Printf("update available: current=%s latest=%s target=%s", ver, out.LatestVersion, target)
			go cb(out)
		}
	}
	return out, nil
}

// ApplyUpdate implements web.UpdateManager, verifying SHA-256 chunks, replacing the running executable, and scheduling restart.
func (d *Daemon) ApplyUpdate(ctx context.Context) (web.UpdateApplyResult, error) {
	if !d.updateMu.TryLock() {
		return web.UpdateApplyResult{}, web.ValidationError{Msg: "更新正在进行中，请稍候"}
	}
	defer d.updateMu.Unlock()

	d.cfgMu.RLock()
	cfg := cloneClientConfig(d.cfg)
	backend := d.client
	ver := d.version
	binName := d.binaryName
	exePath := d.selfExePath
	d.cfgMu.RUnlock()

	if binName == "" {
		binName = "baton"
	}
	target := updater.TargetName(binName, runtime.GOOS, runtime.GOARCH)

	if isNilBackend(backend) {
		return web.UpdateApplyResult{}, web.ValidationError{Msg: "尚未配对服务器，无法执行在线更新"}
	}
	if cfg.IsReadOnlyPrivate() && !cfg.RemoteReadAllowed() {
		return web.UpdateApplyResult{}, web.ValidationError{Msg: "当前为离线私有防外发模式，已禁止联网拉取更新"}
	}
	if strings.TrimSpace(exePath) == "" {
		return web.UpdateApplyResult{}, fmt.Errorf("cannot locate running executable path")
	}

	d.updateStatus(func(s *web.SyncStatus) {
		s.Updating = true
		s.UpdateProgress = 0
		s.UpdateError = ""
	})
	fail := func(err error) (web.UpdateApplyResult, error) {
		d.updateStatus(func(s *web.SyncStatus) {
			s.Updating = false
			s.UpdateError = err.Error()
		})
		return web.UpdateApplyResult{}, err
	}

	manifest, err := backend.CheckUpdate(ctx)
	if err != nil {
		return fail(err)
	}
	ev := updater.Evaluate(manifest, ver, d.getSelfSHA256(), target)
	if !ev.Available {
		d.updateStatus(func(s *web.SyncStatus) {
			s.Updating = false
			s.UpdateAvailable = false
			s.UpdateError = ""
		})
		if _, has := manifest.Artifacts[target]; !has {
			return web.UpdateApplyResult{}, web.ValidationError{Msg: fmt.Sprintf("服务器暂未上传 %s 的安装包", target)}
		}
		return web.UpdateApplyResult{}, web.ValidationError{Msg: "当前已是最新版本"}
	}

	art, siblingUpdated, err := updater.ApplySelfUpdate(ctx, backend, manifest, binName, exePath, func(pct int) {
		d.updateStatus(func(s *web.SyncStatus) {
			s.UpdateProgress = pct
		})
	})
	if err != nil {
		return fail(err)
	}

	newSHA, _, _ := updater.FileSHA256(exePath)
	d.cfgMu.Lock()
	d.version = art.Version
	d.selfSHA256 = newSHA
	d.notifiedVer = ""
	restartFn := d.onRestartReq
	d.cfgMu.Unlock()

	d.updateStatus(func(s *web.SyncStatus) {
		s.Version = art.Version
		s.UpdateAvailable = false
		s.LatestVersion = ""
		s.UpdateNotes = ""
		s.Updating = false
		s.UpdateProgress = 100
		s.UpdateError = ""
	})
	d.logger.Printf("update applied: target=%s version=%s sibling=%v", target, art.Version, siblingUpdated)

	if restartFn != nil {
		go func() {
			time.Sleep(350 * time.Millisecond)
			restartFn()
		}()
	}
	return web.UpdateApplyResult{
		Updated:        true,
		Version:        art.Version,
		Target:         target,
		ExePath:        exePath,
		SiblingUpdated: siblingUpdated,
		Restarting:     restartFn != nil,
	}, nil
}

func (d *Daemon) updateLoop(ctx context.Context) {
	timer := time.NewTimer(8 * time.Second)
	select {
	case <-ctx.Done():
		timer.Stop()
		return
	case <-timer.C:
	}
	_, _ = d.CheckUpdate(ctx)

	ticker := time.NewTicker(30 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_, _ = d.CheckUpdate(ctx)
		}
	}
}
