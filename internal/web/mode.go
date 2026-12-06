package web

import (
	"context"
	"errors"
	"net/http"
	"time"

	"baton/internal/config"
	"baton/internal/private"
)

// ModeStateResponse exposes current operating mode, airgap read setting, and custom redaction terms.
type ModeStateResponse struct {
	Mode              string   `json:"mode"`
	RemoteReadEnabled bool     `json:"remote_read_enabled"`
	HasRemoteServer   bool     `json:"has_remote_server"`
	RedactTerms       []string `json:"redact_terms"`
	PrivateDBPath     string   `json:"private_db_path"`
	ConfigPath        string   `json:"config_path,omitempty"`
	ServerURL         string   `json:"server_url,omitempty"`
}

// ModeUpdateRequest updates client privacy mode and custom redaction terms cleanly from GUI without manual TOML editing.
type ModeUpdateRequest struct {
	Mode              string   `json:"mode"`
	RemoteReadEnabled *bool    `json:"remote_read_enabled,omitempty"`
	RedactTerms       []string `json:"redact_terms"`
}

// ExportRequest filters NotebookLM Markdown exports.
type ExportRequest struct {
	Scope        string `json:"scope,omitempty"`
	Since        string `json:"since,omitempty"`
	IncludeTasks bool   `json:"include_tasks,omitempty"`
}

// ImportRequest imports curated Markdown bullet lines into the active backend.
type ImportRequest struct {
	Markdown string `json:"markdown"`
}

// ModeManager is optionally implemented by SyncController (daemon.Daemon) for hot-swapping client mode & export/import.
type ModeManager interface {
	ModeState() ModeStateResponse
	UpdateMode(ctx context.Context, req ModeUpdateRequest) (ModeStateResponse, error)
	ExportKnowledge(ctx context.Context, req ExportRequest) (markdown string, count int, err error)
	ImportKnowledge(ctx context.Context, req ImportRequest) (imported, skipped int, err error)
}

func mountModeRoutes(mux *http.ServeMux, cfg config.ClientConfig, ctrl SyncController) {
	mux.HandleFunc("GET /api/mode", func(w http.ResponseWriter, r *http.Request) {
		if mm, ok := ctrl.(ModeManager); ok {
			writeJSON(w, http.StatusOK, mm.ModeState())
			return
		}
		writeJSON(w, http.StatusOK, ModeStateResponse{
			Mode:              cfg.EffectiveMode(),
			RemoteReadEnabled: cfg.RemoteReadAllowed(),
			HasRemoteServer:   cfg.HasRemoteServer(),
			RedactTerms:       nonNilStrings(cfg.RedactTerms),
			PrivateDBPath:     cfg.PrivateDBPath,
			ServerURL:         cfg.ServerURL,
		})
	})

	mux.HandleFunc("POST /api/mode", func(w http.ResponseWriter, r *http.Request) {
		mm, ok := ctrl.(ModeManager)
		if !ok {
			writeErr(w, http.StatusNotImplemented, "mode switching requires running baton daemon / tray")
			return
		}
		var req ModeUpdateRequest
		if err := decodeJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := mm.UpdateMode(r.Context(), req)
		if err != nil {
			var ve ValidationError
			if errors.As(err, &ve) {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})

	mux.HandleFunc("GET /api/export/markdown", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		incTasks := q.Get("include_tasks") == "1" || q.Get("include_tasks") == "true"
		req := ExportRequest{
			Scope:        q.Get("scope"),
			Since:        q.Get("since"),
			IncludeTasks: incTasks,
		}
		var (
			md    string
			count int
			err   error
		)
		if mm, ok := ctrl.(ModeManager); ok {
			md, count, err = mm.ExportKnowledge(r.Context(), req)
		} else {
			writeErr(w, http.StatusNotImplemented, "export requires running baton daemon / tray")
			return
		}
		if err != nil {
			var ve ValidationError
			if errors.As(err, &ve) {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		if q.Get("download") == "1" || q.Get("download") == "true" {
			fname := "baton-knowledge-" + time.Now().Format("2006-01-02") + ".md"
			w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
			w.Header().Set("Content-Disposition", `attachment; filename="`+fname+`"`)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(md))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"markdown": md,
			"count":    count,
		})
	})

	mux.HandleFunc("POST /api/import/markdown", func(w http.ResponseWriter, r *http.Request) {
		mm, ok := ctrl.(ModeManager)
		if !ok {
			writeErr(w, http.StatusNotImplemented, "import requires running baton daemon / tray")
			return
		}
		var req ImportRequest
		if err := decodeJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		imported, skipped, err := mm.ImportKnowledge(r.Context(), req)
		if err != nil {
			var ve ValidationError
			if errors.As(err, &ve) {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]int{
			"imported": imported,
			"skipped":  skipped,
		})
	})
}

func nonNilStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	return append([]string(nil), in...)
}

var _ = private.LocalDeviceID
