package web

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"

	"baton/internal/config"
	"baton/internal/domain"
	"baton/internal/rpc"
)

//go:embed static/*
var staticFS embed.FS

// SyncStatus reports live local daemon & sync state to the Web UI and /health.
type SyncStatus struct {
	Status            string   `json:"status"`
	Version           string   `json:"version,omitempty"`
	Mode              string   `json:"mode,omitempty"`
	RemoteReadEnabled bool     `json:"remote_read_enabled"`
	HasRemoteServer   bool     `json:"has_remote_server"`
	UpdateAvailable   bool     `json:"update_available,omitempty"`
	LatestVersion     string   `json:"latest_version,omitempty"`
	UpdateNotes       string   `json:"update_notes,omitempty"`
	Updating          bool     `json:"updating,omitempty"`
	UpdateProgress    int      `json:"update_progress,omitempty"`
	UpdateError       string   `json:"update_error,omitempty"`
	PID               int      `json:"pid"`
	Syncing           bool     `json:"syncing"`
	LastSyncAt        string   `json:"last_sync_at,omitempty"`
	LastError         string   `json:"last_error,omitempty"`
	LastInserted      int      `json:"last_inserted"`
	TotalPushed       int      `json:"total_pushed"`
	WSLDistros        []string `json:"wsl_distros,omitempty"`
	ActiveSources     []string `json:"active_sources,omitempty"`
	ListenAddr        string   `json:"listen_addr"`
}

// SyncController lets the Web console query status and trigger an immediate sync pass.
type SyncController interface {
	Status() SyncStatus
	TriggerSync(ctx context.Context) (SyncStatus, error)
}

// NewHandler serves the embedded local console and proxies all reads/writes through rpc.Backend.
func NewHandler(client rpc.Backend, cfg config.ClientConfig, ctrl SyncController) http.Handler {
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		panic("web: embed static sub failed: " + err.Error())
	}

	mux := http.NewServeMux()
	ovCache := newOverviewCache(30 * time.Second)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, sub, "index.html")
	})
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(sub)))

	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) {
		if ctrl == nil {
			writeJSON(w, http.StatusOK, SyncStatus{
				Status:            "ui-only",
				Mode:              cfg.EffectiveMode(),
				RemoteReadEnabled: cfg.RemoteReadAllowed(),
				HasRemoteServer:   cfg.HasRemoteServer(),
				ListenAddr:        cfg.ListenAddr,
			})
			return
		}
		writeJSON(w, http.StatusOK, ctrl.Status())
	})

	mux.HandleFunc("POST /api/sync", func(w http.ResponseWriter, r *http.Request) {
		if ctrl == nil {
			writeErr(w, http.StatusBadRequest, "background sync is not active in ui-only mode")
			return
		}
		st, err := ctrl.TriggerSync(r.Context())
		if err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		ovCache.invalidate()
		writeJSON(w, http.StatusOK, st)
	})

	mux.HandleFunc("GET /api/overview", func(w http.ResponseWriter, r *http.Request) {
		if !requireClient(w, client) {
			return
		}
		refresh := strings.TrimSpace(r.URL.Query().Get("refresh"))
		force := refresh == "1" || strings.EqualFold(refresh, "true")
		res, err := ovCache.get(r.Context(), force, client.Overview)
		if err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})

	mux.HandleFunc("GET /api/tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !requireClient(w, client) {
			return
		}
		id := r.PathValue("id")
		res, err := client.ResumeTask(r.Context(), rpc.TaskResumeRequest{TaskID: id, CheckpointLimit: 50})
		if err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})

	mux.HandleFunc("POST /api/tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !requireClient(w, client) {
			return
		}
		var in rpc.TaskUpdateRequest
		if err := decodeJSON(r, &in); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		in.ID = r.PathValue("id")
		res, err := client.UpdateTask(r.Context(), in)
		if err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		ovCache.invalidate()
		writeJSON(w, http.StatusOK, res)
	})

	mux.HandleFunc("POST /api/tasks/{id}/merge", func(w http.ResponseWriter, r *http.Request) {
		if !requireClient(w, client) {
			return
		}
		var in rpc.TaskMergeRequest
		if err := decodeJSON(r, &in); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		in.SourceID = r.PathValue("id")
		if strings.TrimSpace(in.SourceID) == "" || strings.TrimSpace(in.TargetID) == "" {
			writeErr(w, http.StatusBadRequest, "target_task_id is required")
			return
		}
		res, err := client.MergeTasks(r.Context(), in)
		if err != nil {
			if errors.Is(err, domain.ErrValidation) {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		ovCache.invalidate()
		writeJSON(w, http.StatusOK, res)
	})

	mux.HandleFunc("GET /api/memories", func(w http.ResponseWriter, r *http.Request) {
		if !requireClient(w, client) {
			return
		}
		q := r.URL.Query()
		limit, _ := strconv.Atoi(q.Get("limit"))
		res, err := client.ListMemories(r.Context(), rpc.MemoryListRequest{
			Status: q.Get("status"),
			Query:  q.Get("q"),
			Limit:  limit,
		})
		if err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})

	mux.HandleFunc("POST /api/memories", func(w http.ResponseWriter, r *http.Request) {
		if !requireClient(w, client) {
			return
		}
		var in rpc.MemoryRememberRequest
		if err := decodeJSON(r, &in); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := client.Remember(r.Context(), in)
		if err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		ovCache.invalidate()
		writeJSON(w, http.StatusOK, res)
	})

	mux.HandleFunc("POST /api/memories/{id}/retract", func(w http.ResponseWriter, r *http.Request) {
		if !requireClient(w, client) {
			return
		}
		res, err := client.Forget(r.Context(), rpc.ForgetRequest{TargetType: "memory", ID: r.PathValue("id")})
		if err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		ovCache.invalidate()
		writeJSON(w, http.StatusOK, res)
	})

	mux.HandleFunc("POST /api/memories/{id}/restore", func(w http.ResponseWriter, r *http.Request) {
		if !requireClient(w, client) {
			return
		}
		res, err := client.RestoreMemory(r.Context(), r.PathValue("id"))
		if err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		ovCache.invalidate()
		writeJSON(w, http.StatusOK, res)
	})

	mux.HandleFunc("POST /api/devices", func(w http.ResponseWriter, r *http.Request) {
		if !requireClient(w, client) {
			return
		}
		var in rpc.DeviceCreateRequest
		if err := decodeJSON(r, &in); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := client.CreateDevice(r.Context(), in)
		if err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		ovCache.invalidate()
		httpJSON, stdioJSON := buildMCPSnippets(cfg.ListenAddr)
		writeJSON(w, http.StatusOK, map[string]any{
			"device":          res.Device,
			"token":           res.Token,
			"config_toml":     buildConfigTOML(cfg.ServerURL, cfg.ServerPubKey, res.Token, cfg.ListenAddr),
			"mcp_http_json":   httpJSON,
			"mcp_stdio_json":  stdioJSON,
		})
	})

	mux.HandleFunc("POST /api/devices/{id}/revoke", func(w http.ResponseWriter, r *http.Request) {
		if !requireClient(w, client) {
			return
		}
		res, err := client.RevokeDevice(r.Context(), r.PathValue("id"))
		if err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		ovCache.invalidate()
		writeJSON(w, http.StatusOK, res)
	})

	mux.HandleFunc("GET /api/snippets", func(w http.ResponseWriter, r *http.Request) {
		httpJSON, stdioJSON := buildMCPSnippets(cfg.ListenAddr)
		writeJSON(w, http.StatusOK, map[string]string{
			"mcp_http_json":  httpJSON,
			"mcp_stdio_json": stdioJSON,
		})
	})

	mux.HandleFunc("POST /api/ingest", handleIngest(client, cfg, ovCache.invalidate))
	mountDiscoverRoutes(mux, cfg, ctrl)
	mountPairRoutes(mux, ctrl)
	mountLogRoute(mux, ctrl)
	mountModeRoutes(mux, cfg, ctrl)
	mountUpdateRoutes(mux, ctrl)

	return localGuard(mux)
}

func localGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && !isLocalOrigin(r.Header.Get("Origin")) {
			writeErr(w, http.StatusForbidden, "forbidden origin")
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

func isLocalOrigin(origin string) bool {
	origin = strings.TrimSpace(origin)
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

func buildConfigTOML(serverURL, pubKey, token, listenAddr string) string {
	if strings.TrimSpace(listenAddr) == "" {
		listenAddr = "127.0.0.1:7788"
	}
	return fmt.Sprintf(`server_url = %q
server_pubkey = %q
device_token = %q
listen_addr = %q
sync_interval = "15s"
`, serverURL, pubKey, token, listenAddr)
}

func buildMCPSnippets(listenAddr string) (httpJSON, stdioJSON string) {
	if strings.TrimSpace(listenAddr) == "" {
		listenAddr = "127.0.0.1:7788"
	}
	httpObj := map[string]any{
		"mcpServers": map[string]any{
			"baton": map[string]any{
				"url": "http://" + listenAddr + "/mcp",
			},
		},
	}
	stdioObj := map[string]any{
		"mcpServers": map[string]any{
			"baton": map[string]any{
				"command": "baton",
				"args":    []string{"mcp"},
			},
		},
	}
	hb, _ := json.MarshalIndent(httpObj, "", "  ")
	sb, _ := json.MarshalIndent(stdioObj, "", "  ")
	return string(hb), string(sb)
}

func decodeJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	return dec.Decode(dst)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func isNilBackend(client rpc.Backend) bool {
	if client == nil {
		return true
	}
	v := reflect.ValueOf(client)
	return v.Kind() == reflect.Ptr && v.IsNil()
}

func requireClient(w http.ResponseWriter, client rpc.Backend) bool {
	if !isNilBackend(client) {
		return true
	}
	writeErr(w, http.StatusServiceUnavailable, "尚未配对服务器，请先完成首次连接或切换至私有模式")
	return false
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
