package web

import (
	"context"
	"errors"
	"net/http"
)

// UpdateCheckResult summarizes whether a newer binary is hosted by the paired Baton server.
type UpdateCheckResult struct {
	Available      bool   `json:"available"`
	CurrentVersion string `json:"current_version,omitempty"`
	LatestVersion  string `json:"latest_version,omitempty"`
	Notes          string `json:"notes,omitempty"`
	PublishedAt    string `json:"published_at,omitempty"`
	Target         string `json:"target,omitempty"`
}

// UpdateApplyResult summarizes a verified encrypted binary replacement and restart state.
type UpdateApplyResult struct {
	Updated        bool   `json:"updated"`
	Version        string `json:"version"`
	Target         string `json:"target"`
	ExePath        string `json:"exe_path,omitempty"`
	SiblingUpdated bool   `json:"sibling_updated,omitempty"`
	Restarting     bool   `json:"restarting"`
}

// UpdateManager is optionally implemented by SyncController (daemon.Daemon) for self-update controls.
type UpdateManager interface {
	CheckUpdate(ctx context.Context) (UpdateCheckResult, error)
	ApplyUpdate(ctx context.Context) (UpdateApplyResult, error)
}

func mountUpdateRoutes(mux *http.ServeMux, ctrl SyncController) {
	mux.HandleFunc("POST /api/update/check", func(w http.ResponseWriter, r *http.Request) {
		um, ok := ctrl.(UpdateManager)
		if !ok {
			writeErr(w, http.StatusNotImplemented, "update check requires running baton daemon / tray")
			return
		}
		res, err := um.CheckUpdate(r.Context())
		if err != nil {
			var ve ValidationError
			if errors.As(err, &ve) {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})

	mux.HandleFunc("POST /api/update/apply", func(w http.ResponseWriter, r *http.Request) {
		um, ok := ctrl.(UpdateManager)
		if !ok {
			writeErr(w, http.StatusNotImplemented, "self-update requires running baton daemon / tray")
			return
		}
		res, err := um.ApplyUpdate(r.Context())
		if err != nil {
			var ve ValidationError
			if errors.As(err, &ve) {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
}
