package daemon

import (
	"context"
	"fmt"
	"os"
	"strings"

	"baton/internal/collector"
	"baton/internal/config"
	"baton/internal/syncer"
	"baton/internal/web"
)

// DiscoverSources probes local + WSL AI tool directories under current config and updates status badges.
func (d *Daemon) DiscoverSources() collector.DiscoveryReport {
	d.cfgMu.RLock()
	cfg := cloneClientConfig(d.cfg)
	cfgPath := d.cfgPath
	d.cfgMu.RUnlock()

	opts, distros := syncer.BuildCollectorOptions(cfg, false)
	rep := collector.DiscoverAll(opts, cfg.SourceEnabled)
	rep.ConfigPath = cfgPath
	rep.AutoDiscoverWSL = cfg.WSLDiscoveryEnabled()

	active := make([]string, 0, len(rep.Sources))
	for _, s := range rep.Sources {
		if s.Enabled && s.Found {
			active = append(active, s.Name)
		}
	}
	d.updateStatus(func(s *web.SyncStatus) {
		s.WSLDistros = distros
		s.ActiveSources = active
	})
	return rep
}

// UpdateSources validates, persists (if ConfigPath is set), hot-reloads, re-discovers, and triggers sync.
func (d *Daemon) UpdateSources(_ context.Context, req web.UpdateSourcesRequest) (collector.DiscoveryReport, error) {
	known := make(map[string]struct{})
	for _, src := range collector.DefaultSources() {
		known[src.Name()] = struct{}{}
	}

	cleanedPatches := make(map[string]web.SourcePatchRequest, len(req.Sources))
	for rawName, patch := range req.Sources {
		name := strings.ToLower(strings.TrimSpace(rawName))
		if _, ok := known[name]; !ok {
			return collector.DiscoveryReport{}, web.ValidationError{Msg: fmt.Sprintf("未知的采集来源: %s", rawName)}
		}
		var cleanDirs []string
		if patch.ExtraDirs != nil {
			cleanDirs = make([]string, 0, len(patch.ExtraDirs))
			for _, rawDir := range patch.ExtraDirs {
				trimmed := strings.TrimSpace(rawDir)
				if trimmed == "" {
					continue
				}
				expanded := config.ExpandHome(trimmed)
				info, err := os.Stat(expanded)
				if err != nil || !info.IsDir() {
					return collector.DiscoveryReport{}, web.ValidationError{
						Msg: fmt.Sprintf("来源 %s 的目录不存在: %s", name, trimmed),
					}
				}
				cleanDirs = append(cleanDirs, trimmed)
			}
		}
		cleanedPatches[name] = web.SourcePatchRequest{
			Enabled:   patch.Enabled,
			ExtraDirs: cleanDirs,
		}
	}

	d.cfgMu.Lock()
	nextCfg := cloneClientConfig(d.cfg)
	if req.AutoDiscoverWSL != nil {
		v := *req.AutoDiscoverWSL
		nextCfg.AutoDiscoverWSL = &v
	}
	if len(cleanedPatches) > 0 {
		if nextCfg.Sources == nil {
			nextCfg.Sources = make(map[string]config.SourceConfig, len(cleanedPatches))
		}
		for name, patch := range cleanedPatches {
			sc := nextCfg.Sources[name]
			if patch.Enabled != nil {
				ev := *patch.Enabled
				sc.Enabled = &ev
			}
			if patch.ExtraDirs != nil {
				sc.ExtraDirs = append([]string(nil), patch.ExtraDirs...)
			}
			nextCfg.Sources[name] = sc
		}
	}
	nextCfg.ApplyDefaults()
	cfgPath := d.cfgPath
	if cfgPath != "" {
		if err := config.SaveClientConfig(cfgPath, nextCfg); err != nil {
			d.cfgMu.Unlock()
			return collector.DiscoveryReport{}, err
		}
	}
	d.cfg = nextCfg
	syn := d.syncer
	d.cfgMu.Unlock()

	if syn != nil {
		syn.UpdateConfig(nextCfg)
	}
	rep := d.DiscoverSources()
	d.logger.Printf("sources updated: wsl=%v active=%v", rep.AutoDiscoverWSL, d.Status().ActiveSources)

	if syn != nil {
		d.bgMu.Lock()
		syncCtx := d.bgCtx
		d.bgMu.Unlock()
		if syncCtx == nil {
			syncCtx = context.Background()
		}
		d.bgWG.Add(1)
		go func() {
			defer d.bgWG.Done()
			_, _ = d.TriggerSync(syncCtx)
		}()
	}

	return rep, nil
}

func cloneClientConfig(c config.ClientConfig) config.ClientConfig {
	out := c
	if len(c.AntigravityDirs) > 0 {
		out.AntigravityDirs = append([]string(nil), c.AntigravityDirs...)
	}
	if len(c.CursorProjectsDirs) > 0 {
		out.CursorProjectsDirs = append([]string(nil), c.CursorProjectsDirs...)
	}
	if len(c.RedactTerms) > 0 {
		out.RedactTerms = append([]string(nil), c.RedactTerms...)
	}
	if len(c.Sources) > 0 {
		out.Sources = make(map[string]config.SourceConfig, len(c.Sources))
		for k, sc := range c.Sources {
			copied := config.SourceConfig{}
			if sc.Enabled != nil {
				v := *sc.Enabled
				copied.Enabled = &v
			}
			if len(sc.ExtraDirs) > 0 {
				copied.ExtraDirs = append([]string(nil), sc.ExtraDirs...)
			}
			out.Sources[k] = copied
		}
	}
	return out
}
