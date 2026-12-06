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
	"reflect"
	"runtime"
	"strings"
	"sync"
	"time"

	"baton/internal/config"
	"baton/internal/mcp"
	"baton/internal/rpc"
	"baton/internal/store"
	"baton/internal/syncer"
	"baton/internal/updater"
	"baton/internal/web"
)

// Daemon runs the unified local client: background IDE sync + 127.0.0.1:7788 (Web UI, /mcp, /health).
type Daemon struct {
	cfgMu        sync.RWMutex
	cfg          config.ClientConfig
	cfgPath      string
	logPath      string
	version      string
	binaryName   string
	selfExePath  string
	selfSHA256   string
	httpClient   *http.Client
	client       rpc.Backend
	localStore   *store.Store
	backendClose func()
	syncer       *syncer.Syncer
	mcpSrv       *mcp.Server
	logger       *log.Logger
	onStatus     func(web.SyncStatus)

	updateMu      sync.Mutex
	notifiedVer   string
	onUpdateAvail func(web.UpdateCheckResult)
	onRestartReq  func()

	handlerMu     sync.RWMutex
	activeHandler http.Handler

	statusMu sync.RWMutex
	status   web.SyncStatus
	syncMu   sync.Mutex

	pairedCh chan struct{}
	pairOnce sync.Once

	bgMu  sync.Mutex
	bgCtx context.Context
	bgWG  sync.WaitGroup
}

// SetConfigPath sets the config.toml path used when persisting UI/tray source or pairing updates.
func (d *Daemon) SetConfigPath(path string) {
	d.cfgMu.Lock()
	d.cfgPath = strings.TrimSpace(path)
	d.cfgMu.Unlock()
}

// SetLogPath records the local client log file path surfaced via Tray & /api/logs.
func (d *Daemon) SetLogPath(path string) {
	d.cfgMu.Lock()
	d.logPath = strings.TrimSpace(path)
	d.cfgMu.Unlock()
}

// LogPath returns the active client log path (empty when logging solely to stderr).
func (d *Daemon) LogPath() string {
	d.cfgMu.RLock()
	p := d.logPath
	d.cfgMu.RUnlock()
	return p
}

// ReadLogs implements web.LogReader to expose trailing client log lines over /api/logs.
func (d *Daemon) ReadLogs(maxLines int) (string, string, error) {
	p := d.LogPath()
	content, err := ReadLogTail(p, maxLines)
	return p, content, err
}

// SetLocalBackend attaches a private SQLite store and cleanup callback owned by this Daemon.
func (d *Daemon) SetLocalBackend(st *store.Store, closer func()) {
	d.cfgMu.Lock()
	d.localStore = st
	d.backendClose = closer
	d.cfgMu.Unlock()
}

// Close releases any owned local backend resources (such as private.db).
func (d *Daemon) Close() {
	d.cfgMu.Lock()
	closer := d.backendClose
	d.backendClose = nil
	d.localStore = nil
	d.cfgMu.Unlock()
	if closer != nil {
		closer()
	}
}

// New constructs a unified local Daemon. If client == nil, Daemon starts in "unconfigured" pairing-wizard mode.
func New(cfg config.ClientConfig, client rpc.Backend, version string, logger *log.Logger) *Daemon {
	if strings.TrimSpace(cfg.ListenAddr) == "" {
		cfg.ListenAddr = "127.0.0.1:7788"
	}
	if logger == nil {
		logger = log.Default()
	}
	nilClient := isNilBackend(client)
	initialStatus := "ok"
	var syn *syncer.Syncer
	var mcpSrv *mcp.Server
	if nilClient {
		client = nil
		initialStatus = "unconfigured"
	} else {
		syn = syncer.NewSyncer(cfg, client, logger)
		mcpSrv = mcp.NewServer(client, version)
	}
	exePath, _ := updater.CurrentExePath()
	d := &Daemon{
		cfg:         cfg,
		version:     version,
		binaryName:  "baton",
		selfExePath: exePath,
		client:      client,
		syncer:      syn,
		mcpSrv:      mcpSrv,
		logger:      logger,
		pairedCh:    make(chan struct{}),
		status: web.SyncStatus{
			Status:            initialStatus,
			Version:           version,
			Mode:              cfg.EffectiveMode(),
			RemoteReadEnabled: cfg.RemoteReadAllowed(),
			HasRemoteServer:   cfg.HasRemoteServer(),
			PID:               os.Getpid(),
			ListenAddr:        cfg.ListenAddr,
		},
	}
	if !nilClient {
		d.pairOnce.Do(func() { close(d.pairedCh) })
	}
	d.rebuildHandler()
	return d
}

func isNilBackend(b rpc.Backend) bool {
	if b == nil {
		return true
	}
	v := reflect.ValueOf(b)
	return v.Kind() == reflect.Ptr && v.IsNil()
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

// Handler mounts /health, Streamable HTTP /mcp, and the embedded local console (rebuilt hot upon pairing).
func (d *Daemon) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.handlerMu.RLock()
		h := d.activeHandler
		d.handlerMu.RUnlock()
		h.ServeHTTP(w, r)
	})
}

func (d *Daemon) rebuildHandler() {
	d.cfgMu.RLock()
	cfg := cloneClientConfig(d.cfg)
	client := d.client
	mcpSrv := d.mcpSrv
	d.cfgMu.RUnlock()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(d.Status())
	})
	if mcpSrv != nil {
		mux.Handle("/mcp", mcpSrv.HTTPHandler())
	} else {
		mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"尚未配对服务器，请先完成首次连接"}`))
		})
	}
	mux.Handle("/", web.NewHandler(client, cfg, d))

	d.handlerMu.Lock()
	d.activeHandler = mux
	d.handlerMu.Unlock()
}

func (d *Daemon) getSyncer() *syncer.Syncer {
	d.cfgMu.RLock()
	s := d.syncer
	d.cfgMu.RUnlock()
	return s
}

// TriggerSync executes one serialized sync pass and updates daemon status.
func (d *Daemon) TriggerSync(ctx context.Context) (web.SyncStatus, error) {
	syn := d.getSyncer()
	if syn == nil {
		err := fmt.Errorf("device is not paired yet")
		st := d.updateStatus(func(s *web.SyncStatus) {
			s.LastError = err.Error()
		})
		return st, err
	}

	d.syncMu.Lock()
	defer d.syncMu.Unlock()

	firstSync := d.Status().LastSyncAt == ""
	d.updateStatus(func(s *web.SyncStatus) {
		s.Syncing = true
	})

	stats, err := syn.SyncOnce(ctx, false)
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
	if err != nil {
		d.logger.Printf("sync error: %v", err)
	} else if firstSync || stats.Collected > 0 || stats.Inserted > 0 {
		d.logger.Printf("sync ok: collected=%d inserted=%d skipped=%d sources=%v wsl=%v",
			stats.Collected, stats.Inserted, stats.Skipped, stats.ActiveSources, stats.WSLDistros)
	}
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
	d.logger.Printf("baton daemon listening on http://%s (status=%s)", ln.Addr().String(), d.Status().Status)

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
	wg.Add(2)
	go func() {
		defer wg.Done()
		d.syncLoop(ctx)
	}()
	go func() {
		defer wg.Done()
		d.updateLoop(ctx)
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
	d.Close()
	return serveErr
}

func (d *Daemon) syncLoop(ctx context.Context) {
	if d.getSyncer() == nil {
		select {
		case <-ctx.Done():
			return
		case <-d.pairedCh:
		}
	}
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
	return &st, st.Status == "ok" || st.Status == "unconfigured"
}

// OpenBrowser opens rawURL (or a local file path) in the user's default system handler.
func OpenBrowser(rawURL string) error {
	switch runtime.GOOS {
	case "windows":
		cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", rawURL)
		hideCmdWindow(cmd)
		return cmd.Start()
	case "darwin":
		return exec.Command("open", rawURL).Start()
	default:
		return exec.Command("xdg-open", rawURL).Start()
	}
}
