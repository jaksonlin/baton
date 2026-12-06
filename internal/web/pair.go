package web

import (
	"context"
	"errors"
	"net/http"
	"os"
	"runtime"
	"strings"
	"time"

	"baton/internal/collector"
	"baton/internal/rpc"
)

// PairProbeRequest inspects a Baton server URL or baton://pair?... invite string.
type PairProbeRequest struct {
	Input string `json:"input"`
}

// PairProbeResponse displays server identity and parsed pairing defaults to the setup wizard.
type PairProbeResponse struct {
	ServerURL    string `json:"server_url"`
	ServerPubKey string `json:"server_pubkey"`
	Fingerprint  string `json:"fingerprint"`
	Code         string `json:"code,omitempty"`
	Hostname     string `json:"hostname,omitempty"`
	OS           string `json:"os,omitempty"`
}

// PairCompleteRequest submits a pairing code (or invite URI) to claim a token and start syncing.
type PairCompleteRequest struct {
	Invite        string `json:"invite,omitempty"`
	ServerURL     string `json:"server_url,omitempty"`
	ServerPubKey  string `json:"server_pubkey,omitempty"`
	Code          string `json:"code"`
	DeviceID      string `json:"device_id,omitempty"`
	DeviceName    string `json:"device_name,omitempty"`
	DefaultClient string `json:"default_client,omitempty"`
}

// PairCompleteResponse returns live status, paired device metadata, and initial local discovery results.
type PairCompleteResponse struct {
	Status    SyncStatus                `json:"status"`
	Device    rpc.DeviceView            `json:"device"`
	Discovery collector.DiscoveryReport `json:"discovery"`
}

// PairInviteResponse exposes a single-use pairing code and shareable baton://pair URI for additional devices.
type PairInviteResponse struct {
	Code         string    `json:"code"`
	ExpiresAt    time.Time `json:"expires_at"`
	ServerURL    string    `json:"server_url"`
	ServerPubKey string    `json:"server_pubkey"`
	Fingerprint  string    `json:"fingerprint"`
	PairURI      string    `json:"pair_uri"`
}

// PairManager is optionally implemented by SyncController (daemon.Daemon) to negotiate pairing in-process.
type PairManager interface {
	ProbeServer(ctx context.Context, rawInput string) (PairProbeResponse, error)
	CompletePairing(ctx context.Context, req PairCompleteRequest) (PairCompleteResponse, error)
	CreateInvite(ctx context.Context, ttlSeconds int) (PairInviteResponse, error)
}

func mountPairRoutes(mux *http.ServeMux, ctrl SyncController) {
	mux.HandleFunc("POST /api/pair/probe", func(w http.ResponseWriter, r *http.Request) {
		var req PairProbeRequest
		if err := decodeJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		var (
			res PairProbeResponse
			err error
		)
		if pm, ok := ctrl.(PairManager); ok {
			res, err = pm.ProbeServer(r.Context(), req.Input)
		} else {
			res, err = ProbeServerInput(r.Context(), req.Input, nil)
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
		writeJSON(w, http.StatusOK, res)
	})

	mux.HandleFunc("POST /api/pair/complete", func(w http.ResponseWriter, r *http.Request) {
		pm, ok := ctrl.(PairManager)
		if !ok {
			writeErr(w, http.StatusNotImplemented, "pairing setup requires running baton daemon / tray")
			return
		}
		var req PairCompleteRequest
		if err := decodeJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := pm.CompletePairing(r.Context(), req)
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

	mux.HandleFunc("POST /api/pair/create", func(w http.ResponseWriter, r *http.Request) {
		pm, ok := ctrl.(PairManager)
		if !ok {
			writeErr(w, http.StatusNotImplemented, "creating pairing invites requires running baton daemon / tray")
			return
		}
		var body struct {
			TTLSeconds int `json:"ttl_seconds,omitempty"`
		}
		_ = decodeJSON(r, &body)
		res, err := pm.CreateInvite(r.Context(), body.TTLSeconds)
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

// ProbeServerInput resolves either a server URL or a baton://pair?... URI and verifies its public key.
func ProbeServerInput(ctx context.Context, rawInput string, httpClient *http.Client) (PairProbeResponse, error) {
	trimmed := strings.TrimSpace(rawInput)
	if trimmed == "" {
		return PairProbeResponse{}, ValidationError{Msg: "请输入服务器地址或配对邀请串"}
	}

	var serverURL, pinnedPub, code string
	if strings.HasPrefix(strings.ToLower(trimmed), "baton://") {
		var err error
		serverURL, pinnedPub, code, err = rpc.ParsePairURI(trimmed)
		if err != nil {
			return PairProbeResponse{}, ValidationError{Msg: err.Error()}
		}
	} else {
		var err error
		serverURL, err = rpc.NormalizeServerURL(trimmed)
		if err != nil {
			return PairProbeResponse{}, ValidationError{Msg: err.Error()}
		}
	}

	info, err := rpc.FetchServerPubKey(ctx, serverURL, httpClient)
	if err != nil {
		return PairProbeResponse{}, err
	}
	if pinnedPub != "" && pinnedPub != info.ServerPubKey {
		return PairProbeResponse{}, ValidationError{
			Msg: "邀请串内的公钥与目标服务器返回的公钥不一致，拒绝配对（请检查地址或重新生成邀请串）",
		}
	}

	host, _ := os.Hostname()
	return PairProbeResponse{
		ServerURL:    serverURL,
		ServerPubKey: info.ServerPubKey,
		Fingerprint:  info.Fingerprint,
		Code:         code,
		Hostname:     host,
		OS:           runtime.GOOS,
	}, nil
}
