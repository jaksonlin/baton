package web

import (
	"context"
	"errors"
	"net/http"

	"baton/internal/collector"
	"baton/internal/config"
)

// ValidationError signals client-fixable input errors (maps to HTTP 400).
type ValidationError struct {
	Msg string
}

func (e ValidationError) Error() string { return e.Msg }

// SourcePatchRequest updates one collector source's enabled flag and custom directories.
type SourcePatchRequest struct {
	Enabled   *bool    `json:"enabled,omitempty"`
	ExtraDirs []string `json:"extra_dirs"`
}

// UpdateSourcesRequest updates source overrides and persists them to config.toml.
type UpdateSourcesRequest struct {
	AutoDiscoverWSL *bool                         `json:"auto_discover_wsl,omitempty"`
	Sources         map[string]SourcePatchRequest `json:"sources"`
}

// SourceManager is optionally implemented by SyncController (daemon.Daemon) to support live discovery and config updates.
type SourceManager interface {
	DiscoverSources() collector.DiscoveryReport
	UpdateSources(ctx context.Context, req UpdateSourcesRequest) (collector.DiscoveryReport, error)
}

func mountDiscoverRoutes(mux *http.ServeMux, cfg config.ClientConfig, ctrl SyncController) {
	discoverFn := func(w http.ResponseWriter, r *http.Request) {
		if sm, ok := ctrl.(SourceManager); ok {
			writeJSON(w, http.StatusOK, sm.DiscoverSources())
			return
		}
		writeJSON(w, http.StatusOK, fallbackDiscover(cfg))
	}
	mux.HandleFunc("GET /api/discover", discoverFn)
	mux.HandleFunc("POST /api/discover", discoverFn)

	mux.HandleFunc("POST /api/sources", func(w http.ResponseWriter, r *http.Request) {
		sm, ok := ctrl.(SourceManager)
		if !ok {
			writeErr(w, http.StatusNotImplemented, "source configuration requires running baton daemon / tray")
			return
		}
		var req UpdateSourcesRequest
		if err := decodeJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		rep, err := sm.UpdateSources(r.Context(), req)
		if err != nil {
			var ve ValidationError
			if errors.As(err, &ve) {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, rep)
	})
}

func fallbackDiscover(cfg config.ClientConfig) collector.DiscoveryReport {
	var distros []string
	if cfg.WSLDiscoveryEnabled() {
		distros = collector.DiscoverRunningWSLDistros()
	}
	extraDirs := make(map[string][]string, len(cfg.Sources))
	for k := range cfg.Sources {
		if dirs := cfg.SourceExtraDirs(k); len(dirs) > 0 {
			extraDirs[k] = dirs
		}
	}
	rep := collector.DiscoverAll(collector.Options{
		DisableDefaultHomeDiscovery: cfg.DisableDefaultSources,
		AntigravityDirs:             cfg.EffectiveAntigravityDirs(),
		CursorProjectsDirs:          cfg.EffectiveCursorProjectsDirs(),
		CursorWorkspaceStorageDir:   cfg.CursorWorkspaceStorageDir,
		WSLDistros:                  distros,
		ExtraDirs:                   extraDirs,
	}, cfg.SourceEnabled)
	rep.AutoDiscoverWSL = cfg.WSLDiscoveryEnabled()
	return rep
}
