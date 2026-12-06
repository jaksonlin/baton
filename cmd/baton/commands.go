package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"baton/internal/config"
	"baton/internal/crypto"
	"baton/internal/daemon"
	"baton/internal/digest"
	"baton/internal/mcp"
	"baton/internal/private"
	"baton/internal/rpc"
	"baton/internal/store"
	"baton/internal/syncer"
	"baton/internal/updater"
	"baton/internal/web"
)

func runServe(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)

	listenAddr := fs.String("listen", envOr("BATON_LISTEN", ":8080"), "HTTP listen address")
	dbPath := fs.String("db", envOr("BATON_DB", "./baton.db"), "SQLite database path")
	keyPath := fs.String("key", envOr("BATON_KEY", "./server.key"), "X25519 private key path")
	llmBase := fs.String("llm-base-url", envOr("BATON_LLM_BASE_URL", "https://api.openai.com/v1"), "OpenAI-compatible base URL")
	llmKey := fs.String("llm-api-key", os.Getenv("BATON_LLM_API_KEY"), "Optional LLM API key for async digest")
	llmModel := fs.String("llm-model", envOr("BATON_LLM_MODEL", "gpt-4o-mini"), "Model name for async digest")
	debounceStr := fs.String("digest-debounce", envOr("BATON_DIGEST_DEBOUNCE", "60s"), "Idle debounce duration per session")
	pairCodeFlag := fs.String("pair-code", envOr("BATON_PAIR_CODE", ""), "Optional initial one-time pairing code (min 6 chars)")
	pairTTLStr := fs.String("pair-ttl", envOr("BATON_PAIR_TTL", "10m"), "TTL for auto-issued pairing code")
	releasesDirFlag := fs.String("releases-dir", envOr("BATON_RELEASES_DIR", ""), "Directory with manifest.json for client auto-updates (default: <db-dir>/releases)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	releasesDir := strings.TrimSpace(*releasesDirFlag)
	if releasesDir == "" {
		releasesDir = filepath.Join(filepath.Dir(*dbPath), "releases")
	}

	debounce, err := time.ParseDuration(*debounceStr)
	if err != nil || debounce <= 0 {
		debounce = 60 * time.Second
	}
	pairTTL, err := time.ParseDuration(*pairTTLStr)
	if err != nil || pairTTL <= 0 {
		pairTTL = 10 * time.Minute
	}

	priv, err := crypto.LoadOrCreateServerKey(*keyPath)
	if err != nil {
		return err
	}
	st, err := store.Open(*dbPath)
	if err != nil {
		return err
	}
	defer st.Close()

	logger := log.New(stderr, "", log.LstdFlags)
	worker := digest.NewWorker(st, digest.Config{
		BaseURL:  *llmBase,
		APIKey:   *llmKey,
		Model:    *llmModel,
		Debounce: debounce,
		Logger:   logger,
	})
	worker.Start(ctx)
	defer worker.Stop()

	rpcSrv := rpc.NewServer(st, priv, nil, worker)
	rpcSrv.SetReleasesDir(releasesDir)
	ln, err := net.Listen("tcp", *listenAddr)
	if err != nil {
		return err
	}

	pubKeyB64 := crypto.EncodePublicKey(priv.PublicKey())
	pubFP := rpc.PubKeyFingerprint(priv.PublicKey())

	var issuedCode string
	var issuedExp time.Time
	if strings.TrimSpace(*pairCodeFlag) != "" {
		issuedCode, issuedExp, err = rpcSrv.SetExplicitPairingCode(*pairCodeFlag, pairTTL)
		if err != nil {
			return err
		}
	} else if devs, err := st.ListDevices(ctx); err == nil {
		activeCount := 0
		for _, d := range devs {
			if !d.IsRevoked() {
				activeCount++
			}
		}
		if activeCount == 0 {
			issuedCode, issuedExp, _ = rpcSrv.IssueBootstrapPairing(pairTTL)
		}
	}

	llmState := "disabled (FTS5-only fallback)"
	if strings.TrimSpace(*llmKey) != "" {
		llmState = "enabled (" + *llmModel + ")"
	}
	fmt.Fprintf(stdout, "baton serve listening on %s\n", ln.Addr().String())
	fmt.Fprintf(stdout, "server_pubkey=%s\npubkey_fp=%s\n", pubKeyB64, pubFP)
	if issuedCode != "" {
		fmt.Fprintf(stdout, "pair_code=%s (expires %s)\n", issuedCode, issuedExp.Format(time.RFC3339))
		if host, port, err := net.SplitHostPort(ln.Addr().String()); err == nil {
			if host != "" && host != "0.0.0.0" && host != "::" && host != "[::]" {
				fmt.Fprintf(stdout, "pair_uri=%s\n", rpc.BuildPairURI("http://"+net.JoinHostPort(host, port), pubKeyB64, issuedCode))
			}
		}
	}
	fmt.Fprintf(stdout, "db=%s digest_llm=%s releases_dir=%s\n", *dbPath, llmState, releasesDir)

	httpSrv := &http.Server{
		Handler:           rpcSrv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
	}()

	err = httpSrv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func runSync(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("sync", flag.ContinueOnError)
	fs.SetOutput(stderr)

	cfgPath := fs.String("config", config.DefaultConfigPath(), "Client config TOML path")
	once := fs.Bool("once", false, "Run a single sync pass and exit")
	intervalFlag := fs.String("interval", "", "Override sync_interval from config")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := config.LoadClientConfig(*cfgPath)
	if err != nil {
		return err
	}
	if strings.TrimSpace(*intervalFlag) != "" {
		cfg.SyncInterval = *intervalFlag
	}

	backend, _, closeBackend, err := private.OpenBackend(cfg, nil)
	if err != nil {
		return err
	}
	defer closeBackend()
	logger := log.New(stderr, "", log.LstdFlags)
	s := syncer.NewSyncer(cfg, backend, logger)

	if *once {
		stats, err := s.SyncOnce(ctx, true)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "collected=%d inserted=%d skipped=%d briefing_bytes=%d\n",
			stats.Collected, stats.Inserted, stats.Skipped, stats.BriefingBytes)
		return nil
	}
	return s.Run(ctx, cfg.ParseSyncInterval())
}

func runMCP(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	fs.SetOutput(stderr)

	cfgPath := fs.String("config", config.DefaultConfigPath(), "Client config TOML path")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := config.LoadClientConfig(*cfgPath)
	if err != nil {
		return err
	}
	if cfg.AutoWakeEnabled() {
		go daemon.EnsureRunning(cfg, *cfgPath)
	}
	backend, _, closeBackend, err := private.OpenBackend(cfg, nil)
	if err != nil {
		return err
	}
	defer closeBackend()
	return mcp.NewServer(backend, version).Serve(ctx, stdin, stdout)
}

func runDaemon(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("daemon", flag.ContinueOnError)
	fs.SetOutput(stderr)

	cfgPath := fs.String("config", config.DefaultConfigPath(), "Client config TOML path")
	listenFlag := fs.String("listen", "", "Override listen_addr from config")
	intervalFlag := fs.String("interval", "", "Override sync_interval from config")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, configured, err := config.LoadClientConfigOptional(*cfgPath)
	if err != nil {
		return err
	}
	if strings.TrimSpace(*listenFlag) != "" {
		cfg.ListenAddr = strings.TrimSpace(*listenFlag)
	}
	if strings.TrimSpace(*intervalFlag) != "" {
		cfg.SyncInterval = *intervalFlag
	}
	if _, ok := daemon.CheckHealth(cfg.ListenAddr); ok {
		fmt.Fprintf(stdout, "baton daemon already running on http://%s\n", cfg.ListenAddr)
		return nil
	}

	exePath, _ := updater.CurrentExePath()
	updater.CleanupOldBinary(exePath)

	var (
		backend      rpc.Backend
		localSt      *store.Store
		closeBackend func()
	)
	if configured {
		backend, localSt, closeBackend, err = private.OpenBackend(cfg, nil)
		if err != nil {
			return err
		}
	}
	var logWriter io.Writer = stderr
	logFile, logPath, logErr := daemon.OpenLogFile(config.DefaultLogPath())
	if logErr == nil {
		logWriter = io.MultiWriter(stderr, logFile)
	}
	logger := log.New(logWriter, "", log.LstdFlags)
	d := daemon.New(cfg, backend, version, logger)
	d.SetBinaryName("baton")
	if closeBackend != nil {
		d.SetLocalBackend(localSt, closeBackend)
	}
	d.SetConfigPath(*cfgPath)
	if logPath != "" {
		d.SetLogPath(logPath)
	}

	daemonCtx, cancelDaemon := context.WithCancel(ctx)
	defer cancelDaemon()
	var wantRestart atomic.Bool
	d.SetOnRestartRequired(func() {
		wantRestart.Store(true)
		cancelDaemon()
	})

	if configured {
		fmt.Fprintf(stdout, "baton daemon listening on http://%s (UI + /mcp + /health + sync)\n", cfg.ListenAddr)
	} else {
		fmt.Fprintf(stdout, "baton daemon waiting for initial pairing on http://%s/#setup\n", cfg.ListenAddr)
	}
	runErr := d.Run(daemonCtx)
	d.Close()
	if logFile != nil {
		_ = logFile.Close()
	}
	if wantRestart.Load() && exePath != "" {
		_ = exec.Command(exePath, os.Args[1:]...).Start()
		return nil
	}
	return runErr
}

func runUI(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("ui", flag.ContinueOnError)
	fs.SetOutput(stderr)

	cfgPath := fs.String("config", config.DefaultConfigPath(), "Client config TOML path")
	listenFlag := fs.String("listen", "", "Override listen_addr from config")
	noBrowser := fs.Bool("no-browser", false, "Do not open system browser automatically")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := config.LoadClientConfig(*cfgPath)
	if err != nil {
		return err
	}
	if strings.TrimSpace(*listenFlag) != "" {
		cfg.ListenAddr = strings.TrimSpace(*listenFlag)
	}
	urlStr := "http://" + cfg.ListenAddr

	if _, ok := daemon.CheckHealth(cfg.ListenAddr); ok {
		fmt.Fprintf(stdout, "baton ui: connected to running daemon at %s\n", urlStr)
		if !*noBrowser {
			_ = daemon.OpenBrowser(urlStr)
		}
		return nil
	}

	backend, _, closeBackend, err := private.OpenBackend(cfg, nil)
	if err != nil {
		return err
	}
	defer closeBackend()
	ln, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		return err
	}
	actualURL := "http://" + ln.Addr().String()
	fmt.Fprintf(stdout, "baton ui listening on %s\n", actualURL)
	if !*noBrowser {
		_ = daemon.OpenBrowser(actualURL)
	}

	srv := &http.Server{
		Handler:           web.NewHandler(backend, cfg, nil),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()
	err = srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func runToken(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: baton token <create|list|revoke> [flags]")
	}
	sub := args[0]
	rest := args[1:]

	switch sub {
	case "create":
		fs := flag.NewFlagSet("token create", flag.ContinueOnError)
		fs.SetOutput(stderr)
		dbPath := fs.String("db", envOr("BATON_DB", "./baton.db"), "SQLite database path")
		id := fs.String("id", "", "Unique device slug (e.g. office-win, home-mac)")
		name := fs.String("name", "", "Human-readable device name")
		osName := fs.String("os", runtime.GOOS, "Device OS (windows/darwin/linux)")
		clientName := fs.String("client", "mixed", "Default IDE client (antigravity/cursor/mixed)")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		st, err := store.Open(*dbPath)
		if err != nil {
			return err
		}
		defer st.Close()
		dev, rawTok, err := st.CreateDeviceToken(ctx, *id, *name, *osName, *clientName)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "device_id=%s\ntoken=%s\n", dev.ID, rawTok)
		return nil

	case "list":
		fs := flag.NewFlagSet("token list", flag.ContinueOnError)
		fs.SetOutput(stderr)
		dbPath := fs.String("db", envOr("BATON_DB", "./baton.db"), "SQLite database path")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		st, err := store.Open(*dbPath)
		if err != nil {
			return err
		}
		defer st.Close()
		devices, err := st.ListDevices(ctx)
		if err != nil {
			return err
		}
		for _, d := range devices {
			status := "active"
			if d.IsRevoked() {
				status = "revoked"
			}
			lastSeen := "-"
			if d.LastSeenAt != nil {
				lastSeen = d.LastSeenAt.Format(time.RFC3339)
			}
			fmt.Fprintf(stdout, "%s\t%s\t%s\t%s\t%s\t%s\n",
				d.ID, d.Name, d.OS, status, lastSeen, d.LastWorkspace)
		}
		return nil

	case "revoke":
		fs := flag.NewFlagSet("token revoke", flag.ContinueOnError)
		fs.SetOutput(stderr)
		dbPath := fs.String("db", envOr("BATON_DB", "./baton.db"), "SQLite database path")
		id := fs.String("id", "", "Device slug to revoke")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if strings.TrimSpace(*id) == "" {
			return fmt.Errorf("--id is required")
		}
		st, err := store.Open(*dbPath)
		if err != nil {
			return err
		}
		defer st.Close()
		if err := st.RevokeDevice(ctx, *id); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "revoked device %s\n", *id)
		return nil

	default:
		return fmt.Errorf("unknown token subcommand %q (expected create, list, or revoke)", sub)
	}
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
