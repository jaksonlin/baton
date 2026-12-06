package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"baton/internal/config"
	"baton/internal/mcp"
	"baton/internal/rpc"
	"baton/internal/syncer"
	"baton/internal/web"
)

// Daemon runs the unified local client: background IDE sync + 127.0.0.1:7788 (Web UI, /mcp, /health).
type Daemon struct {
	cfg      config.ClientConfig
	client   *rpc.Client
	syncer   *syncer.Syncer
	mcpSrv   *mcp.Server
	logger   *log.Logger
	onStatus func(web.SyncStatus)

	statusMu sync.RWMutex
	status   web.SyncStatus
	syncMu   sync.Mutex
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
	return serveErr
}

func (d *Daemon) syncLoop(ctx context.Context) {
	if _, err := d.TriggerSync(ctx); err != nil && ctx.Err() == nil {
		d.logger.Printf("baton daemon initial sync: %v", err)
	}
	interval := d.cfg.ParseSyncInterval()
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
