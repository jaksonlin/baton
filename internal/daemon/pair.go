package daemon

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"

	"baton/internal/config"
	"baton/internal/crypto"
	"baton/internal/mcp"
	"baton/internal/private"
	"baton/internal/rpc"
	"baton/internal/syncer"
	"baton/internal/web"
)

// ProbeServer implements web.PairManager: resolves a server URL or baton://pair URI and checks its public key.
func (d *Daemon) ProbeServer(ctx context.Context, rawInput string) (web.PairProbeResponse, error) {
	return web.ProbeServerInput(ctx, rawInput, d.httpClient)
}

// CompletePairing implements web.PairManager: claims a one-time code over encrypted RPC, saves config.toml, and activates sync without restart.
func (d *Daemon) CompletePairing(ctx context.Context, req web.PairCompleteRequest) (web.PairCompleteResponse, error) {
	serverURL := strings.TrimSpace(req.ServerURL)
	serverPubKey := strings.TrimSpace(req.ServerPubKey)
	code := strings.TrimSpace(req.Code)

	if inv := strings.TrimSpace(req.Invite); inv != "" {
		u, pub, c, err := rpc.ParsePairURI(inv)
		if err != nil {
			return web.PairCompleteResponse{}, web.ValidationError{Msg: err.Error()}
		}
		if serverURL == "" {
			serverURL = u
		}
		if serverPubKey == "" {
			serverPubKey = pub
		}
		if code == "" {
			code = c
		}
	}

	if code == "" {
		return web.PairCompleteResponse{}, web.ValidationError{Msg: "请填写一次性配对码"}
	}
	normURL, err := rpc.NormalizeServerURL(serverURL)
	if err != nil {
		return web.PairCompleteResponse{}, web.ValidationError{Msg: err.Error()}
	}
	serverURL = normURL

	if serverPubKey == "" {
		info, err := rpc.FetchServerPubKey(ctx, serverURL, d.httpClient)
		if err != nil {
			return web.PairCompleteResponse{}, web.ValidationError{Msg: fmt.Sprintf("连接服务器失败: %v", err)}
		}
		serverPubKey = info.ServerPubKey
	} else if _, err := crypto.DecodePublicKey(serverPubKey); err != nil {
		return web.PairCompleteResponse{}, web.ValidationError{Msg: fmt.Sprintf("无效的服务器公钥: %v", err)}
	}

	devName := strings.TrimSpace(req.DeviceName)
	if devName == "" {
		if h, err := os.Hostname(); err == nil && strings.TrimSpace(h) != "" {
			devName = h
		}
	}
	defaultClient := strings.TrimSpace(req.DefaultClient)
	if defaultClient == "" {
		defaultClient = "mixed"
	}

	claimed, err := rpc.ClaimPairing(ctx, serverURL, serverPubKey, rpc.PairClaimRequest{
		Code:          code,
		DeviceID:      strings.TrimSpace(req.DeviceID),
		DeviceName:    devName,
		OS:            runtime.GOOS,
		DefaultClient: defaultClient,
	}, d.httpClient)
	if err != nil {
		return web.PairCompleteResponse{}, web.ValidationError{Msg: err.Error()}
	}

	d.cfgMu.Lock()
	nextCfg := cloneClientConfig(d.cfg)
	nextCfg.ServerURL = serverURL
	nextCfg.ServerPubKey = serverPubKey
	nextCfg.DeviceToken = claimed.Token
	nextCfg.ApplyDefaults()

	backend, localSt, closer, err := private.OpenBackend(nextCfg, d.httpClient)
	if err != nil {
		d.cfgMu.Unlock()
		return web.PairCompleteResponse{}, err
	}
	if d.cfgPath != "" {
		if err := config.SaveClientConfig(d.cfgPath, nextCfg); err != nil {
			d.cfgMu.Unlock()
			closer()
			return web.PairCompleteResponse{}, err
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
	})
	d.rebuildHandler()
	rep := d.DiscoverSources()
	d.logger.Printf("paired device=%s server=%s", claimed.Device.ID, serverURL)

	d.bgMu.Lock()
	loopCtx := d.bgCtx
	d.bgMu.Unlock()

	d.pairOnce.Do(func() { close(d.pairedCh) })
	if loopCtx == nil {
		d.bgWG.Add(1)
		go func() {
			defer d.bgWG.Done()
			_, _ = d.TriggerSync(context.Background())
		}()
	}

	return web.PairCompleteResponse{
		Status:    d.Status(),
		Device:    claimed.Device,
		Discovery: rep,
	}, nil
}

// CreateInvite implements web.PairManager: mints a single-use pairing code & URI via the paired server.
func (d *Daemon) CreateInvite(ctx context.Context, ttlSeconds int) (web.PairInviteResponse, error) {
	d.cfgMu.RLock()
	client := d.client
	cfg := cloneClientConfig(d.cfg)
	d.cfgMu.RUnlock()

	if client == nil {
		return web.PairInviteResponse{}, web.ValidationError{Msg: "本机尚未配对服务器"}
	}
	res, err := client.CreatePairing(ctx, rpc.PairCreateRequest{TTLSeconds: ttlSeconds})
	if err != nil {
		return web.PairInviteResponse{}, err
	}
	return web.PairInviteResponse{
		Code:         res.Code,
		ExpiresAt:    res.ExpiresAt,
		ServerURL:    cfg.ServerURL,
		ServerPubKey: cfg.ServerPubKey,
		Fingerprint:  res.Fingerprint,
		PairURI:      rpc.BuildPairURI(cfg.ServerURL, cfg.ServerPubKey, res.Code),
	}, nil
}
