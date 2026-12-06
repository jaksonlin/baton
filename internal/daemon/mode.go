package daemon

import (
	"context"
	"fmt"
	"strings"

	"baton/internal/config"
	"baton/internal/mcp"
	"baton/internal/private"
	"baton/internal/syncer"
	"baton/internal/web"
)

// ModeState implements web.ModeManager, returning current mode & redaction settings.
func (d *Daemon) ModeState() web.ModeStateResponse {
	d.cfgMu.RLock()
	cfg := cloneClientConfig(d.cfg)
	cfgPath := d.cfgPath
	d.cfgMu.RUnlock()

	terms := cfg.RedactTerms
	if terms == nil {
		terms = []string{}
	}
	return web.ModeStateResponse{
		Mode:              cfg.EffectiveMode(),
		RemoteReadEnabled: cfg.RemoteReadAllowed(),
		HasRemoteServer:   cfg.HasRemoteServer(),
		RedactTerms:       terms,
		PrivateDBPath:     cfg.PrivateDBPath,
		ConfigPath:        cfgPath,
		ServerURL:         cfg.ServerURL,
	}
}

// UpdateMode validates, persists, and hot-swaps client mode (read-write <-> readonly-private) without restarting Daemon.
func (d *Daemon) UpdateMode(_ context.Context, req web.ModeUpdateRequest) (web.ModeStateResponse, error) {
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode != config.ModeReadWrite && mode != config.ModeReadOnlyPrivate {
		return web.ModeStateResponse{}, web.ValidationError{Msg: fmt.Sprintf("不支持的模式 %q (可选 read-write 或 readonly-private)", req.Mode)}
	}

	d.cfgMu.Lock()
	nextCfg := cloneClientConfig(d.cfg)
	nextCfg.Mode = mode
	if req.RemoteReadEnabled != nil {
		v := *req.RemoteReadEnabled
		nextCfg.RemoteReadEnabled = &v
	} else if mode == config.ModeReadOnlyPrivate && nextCfg.RemoteReadEnabled == nil {
		disableRemoteRead := false
		nextCfg.RemoteReadEnabled = &disableRemoteRead
	}
	if req.RedactTerms != nil {
		nextCfg.RedactTerms = append([]string(nil), req.RedactTerms...)
	}
	nextCfg.ApplyDefaults()

	if !nextCfg.IsReady() {
		d.cfgMu.Unlock()
		return web.ModeStateResponse{}, web.ValidationError{Msg: "切换至读写模式需要先在「首次配对」页绑定远端 Baton 服务器"}
	}

	backend, localSt, closer, err := private.OpenBackend(nextCfg, d.httpClient)
	if err != nil {
		d.cfgMu.Unlock()
		return web.ModeStateResponse{}, err
	}
	if d.cfgPath != "" {
		if err := config.SaveClientConfig(d.cfgPath, nextCfg); err != nil {
			d.cfgMu.Unlock()
			closer()
			return web.ModeStateResponse{}, err
		}
	}

	prevCloser := d.backendClose
	d.cfg = nextCfg
	d.client = backend
	d.localStore = localSt
	d.backendClose = closer
	d.syncer = syncer.NewSyncer(nextCfg, backend, d.logger)
	d.mcpSrv = mcp.NewServer(backend, d.version)
	d.cfgMu.Unlock()

	if prevCloser != nil {
		prevCloser()
	}

	d.updateStatus(func(s *web.SyncStatus) {
		s.Status = "ok"
		s.Mode = nextCfg.EffectiveMode()
		s.RemoteReadEnabled = nextCfg.RemoteReadAllowed()
		s.HasRemoteServer = nextCfg.HasRemoteServer()
		s.LastError = ""
		if !nextCfg.HasRemoteServer() || (nextCfg.IsReadOnlyPrivate() && !nextCfg.RemoteReadAllowed()) {
			s.UpdateAvailable = false
			s.LatestVersion = ""
			s.UpdateNotes = ""
			s.UpdateError = ""
		}
	})
	d.rebuildHandler()
	_ = d.DiscoverSources()

	d.bgMu.Lock()
	loopCtx := d.bgCtx
	d.bgMu.Unlock()

	alreadyStarted := false
	d.pairOnce.Do(func() {
		close(d.pairedCh)
		alreadyStarted = true
	})
	if loopCtx == nil {
		loopCtx = context.Background()
	}
	if !alreadyStarted || d.bgCtx == nil {
		d.bgWG.Add(1)
		go func() {
			defer d.bgWG.Done()
			_, _ = d.TriggerSync(loopCtx)
		}()
	}

	d.logger.Printf("mode updated: mode=%s remote_read=%v redact_terms=%d",
		nextCfg.EffectiveMode(), nextCfg.RemoteReadAllowed(), len(nextCfg.RedactTerms))
	return d.ModeState(), nil
}

// ExportKnowledge implements web.ModeManager, returning sanitized NotebookLM-ready Markdown.
func (d *Daemon) ExportKnowledge(ctx context.Context, req web.ExportRequest) (string, int, error) {
	d.cfgMu.RLock()
	cfg := cloneClientConfig(d.cfg)
	backend := d.client
	localSt := d.localStore
	d.cfgMu.RUnlock()

	if isNilBackend(backend) {
		return "", 0, web.ValidationError{Msg: "尚未配置服务器或私有模式，无法导出"}
	}
	md, cnt, err := private.ExportMarkdown(ctx, localSt, backend, private.ExportOptions{
		Scope:            req.Scope,
		Since:            req.Since,
		IncludeTasks:     req.IncludeTasks,
		ExtraRedactTerms: cfg.RedactTerms,
	})
	if err != nil {
		return "", 0, err
	}
	return md, cnt, nil
}

// ImportKnowledge implements web.ModeManager, importing Markdown bullet items into the active backend.
func (d *Daemon) ImportKnowledge(ctx context.Context, req web.ImportRequest) (int, int, error) {
	d.cfgMu.RLock()
	cfg := cloneClientConfig(d.cfg)
	backend := d.client
	d.cfgMu.RUnlock()

	if isNilBackend(backend) {
		return 0, 0, web.ValidationError{Msg: "尚未配置服务器或私有模式，无法导入"}
	}
	if strings.TrimSpace(req.Markdown) == "" {
		return 0, 0, web.ValidationError{Msg: "请输入或选择要导入的 Markdown 内容"}
	}
	return private.ImportMarkdownMemories(ctx, backend, req.Markdown, cfg.RedactTerms)
}
