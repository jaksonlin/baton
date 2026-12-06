package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"baton/internal/collector"
	"baton/internal/config"
	"baton/internal/mcp"
	"baton/internal/rpc"
	"baton/internal/syncer"
	"baton/internal/web"
)

// Daemon runs the unified local client: background IDE sync + 127.0.0.1:7788 (Web UI, /mcp, /health).
type Daemon struct {
	cfgMu    sync.RWMutex
	cfg      config.ClientConfig
	cfgPath  string
	client   *rpc.Client
	syncer   *syncer.Syncer
	mcpSrv   *mcp.Server
	logger   *log.Logger
	onStatus func(web.SyncStatus)

	statusMu sync.RWMutex
	status   web.SyncStatus
	syncMu   sync.Mutex

	bgMu  sync.Mutex
	bgCtx context.Context
	bgWG  sync.WaitGroup
}

// SetConfigPath sets the config.toml path used when persisting UI/tray source updates.
func (d *Daemon) SetConfigPath(path string) {
	d.cfgMu.Lock()
	d.cfgPath = strings.TrimSpace(path)
	d.cfgMu.Unlock()
}

// New constructs a unified local Daemon.
func New(cfg config.ClientConfig, client *rpc.Client, version string, logger *log.Logger) *Daemon {
	if strings.TrimSpace(cfg.ListenAddr) == "" {
		cfg.ListenAddr = "127.0.0.1:7788"
	}
	if logger == nil {
		logger = log.Default()
	}
	return &Daemon{
		cfg:    cfg,
		client: client,
		syncer: syncer.NewSyncer(cfg, client, logger),
		mcpSrv: mcp.NewServer(client, version),
		logger: logger,
		status: web.SyncStatus{
			Status:     "ok",
			PID:        os.Getpid(),
			ListenAddr: cfg.ListenAddr,
		},
	}
}

// SetOnStatus registers a callback fired whenever sync status changes (used by tray tooltips).
func (d *Daemon) SetOnStatus(fn func(web.SyncStatus)) {
	d.statusMu.Lock()
	d.onStatus = fn
	d.statusMu.Unlock()
}

// Status returns a snapshot of current sync & daemon health.
func (d *Daemon) Status() web.SyncStatus {
	d.statusMu.RLock()
	defer d.statusMu.RUnlock()
	out := d.status
	if len(d.status.WSLDistros) > 0 {
		out.WSLDistros = append([]string(nil), d.status.WSLDistros...)
	}
	if len(d.status.ActiveSources) > 0 {
		out.ActiveSources = append([]string(nil), d.status.ActiveSources...)
	}
	return out
}

// Handler mounts /health, Streamable HTTP /mcp, and the embedded 4-page Web console.
func (d *Daemon) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(d.Status())
	})
	mux.Handle("/mcp", d.mcpSrv.HTTPHandler())
	mux.Handle("/", web.NewHandler(d.client, d.cfg, d))
	return mux
}

// TriggerSync executes one serialized sync pass and updates daemon status.
func (d *Daemon) TriggerSync(ctx context.Context) (web.SyncStatus, error) {
	d.syncMu.Lock()
	defer d.syncMu.Unlock()

	d.updateStatus(func(s *web.SyncStatus) {
		s.Syncing = true
	})

	stats, err := d.syncer.SyncOnce(ctx, false)
	nowStr := time.Now().UTC().Format(time.RFC3339)

	st := d.updateStatus(func(s *web.SyncStatus) {
		s.Syncing = false
		s.WSLDistros = stats.WSLDistros
		s.ActiveSources = stats.ActiveSources
		if err != nil {
			s.LastError = err.Error()
			return
		}
		s.LastError = ""
		s.LastSyncAt = nowStr
		s.LastInserted = stats.Inserted
		s.TotalPushed += stats.Inserted
	})
	return st, err
}

func (d *Daemon) updateStatus(fn func(*web.SyncStatus)) web.SyncStatus {
	d.statusMu.Lock()
	fn(&d.status)
	snapshot := d.status
	if len(d.status.WSLDistros) > 0 {
		snapshot.WSLDistros = append([]string(nil), d.status.WSLDistros...)
	}
	if len(d.status.ActiveSources) > 0 {
		snapshot.ActiveSources = append([]string(nil), d.status.ActiveSources...)
	}
	cb := d.onStatus
	d.statusMu.Unlock()

	if cb != nil {
		cb(snapshot)
	}
	return snapshot
}

// Run binds ListenAddr, starts the local HTTP server and sync loop, and blocks until ctx is done.
func (d *Daemon) Run(ctx context.Context) error {
	ln, err := net.Listen("tcp", d.cfg.ListenAddr)
	if err != nil {
		return err
	}
	return d.ServeListener(ctx, ln)
}

// ServeListener runs the HTTP server and sync loop on an existing listener (useful in tests).
func (d *Daemon) ServeListener(ctx context.Context, ln net.Listener) error {
	d.bgMu.Lock()
	d.bgCtx = ctx
	d.bgMu.Unlock()

	d.updateStatus(func(s *web.SyncStatus) {
		s.ListenAddr = ln.Addr().String()
	})

	httpSrv := &http.Server{
		Handler:           d.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	httpErrCh := make(chan error, 1)
	go func() {
		err := httpSrv.Serve(ln)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			httpErrCh <- err
			return
		}
		httpErrCh <- nil
	}()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		d.syncLoop(ctx)
	}()

	var serveErr error
	select {
	case <-ctx.Done():
	case serveErr = <-httpErrCh:
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutdownCtx)
	wg.Wait()
	d.bgWG.Wait()
	return serveErr
}

func (d *Daemon) syncLoop(ctx context.Context) {
	if _, err := d.TriggerSync(ctx); err != nil && ctx.Err() == nil {
		d.logger.Printf("baton daemon initial sync: %v", err)
	}
	d.cfgMu.RLock()
	interval := d.cfg.ParseSyncInterval()
	d.cfgMu.RUnlock()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := d.TriggerSync(ctx); err != nil && ctx.Err() == nil {
				d.logger.Printf("baton daemon sync: %v", err)
			}
		}
	}
}

// CheckHealth probes http://<listenAddr>/health with a short timeout.
func CheckHealth(listenAddr string) (*web.SyncStatus, bool) {
	if strings.TrimSpace(listenAddr) == "" {
		listenAddr = "127.0.0.1:7788"
	}
	client := &http.Client{Timeout: 500 * time.Millisecond}
	resp, err := client.Get("http://" + listenAddr + "/health")
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, false
	}
	var st web.SyncStatus
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return nil, false
	}
	return &st, st.Status == "ok"
}

// OpenBrowser opens rawURL in the user's default system browser.
func OpenBrowser(rawURL string) error {
	switch runtime.GOOS {
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", rawURL).Start()
	case "darwin":
		return exec.Command("open", rawURL).Start()
	default:
		return exec.Command("xdg-open", rawURL).Start()
	}
}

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
	d.cfgMu.Unlock()

	d.syncer.UpdateConfig(nextCfg)
	rep := d.DiscoverSources()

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
