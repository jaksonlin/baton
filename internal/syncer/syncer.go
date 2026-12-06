package syncer

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"baton/internal/collector"
	"baton/internal/config"
	"baton/internal/project"
	"baton/internal/redact"
	"baton/internal/rpc"
)

// SyncStats summarizes one sync pass.
type SyncStats struct {
	Collected     int
	Inserted      int
	Skipped       int
	BriefingBytes int
	WSLDistros    []string
	ActiveSources []string
}

// Syncer incrementally captures local AI transcripts, redacts secrets, pushes to Backend, and refreshes briefing.md.
type Syncer struct {
	cfgMu  sync.RWMutex
	cfg    config.ClientConfig
	client rpc.Backend
	logger *log.Logger
}

// NewSyncer creates a local background syncer with explicit config and RPC backend.
func NewSyncer(cfg config.ClientConfig, client rpc.Backend, logger *log.Logger) *Syncer {
	if logger == nil {
		logger = log.Default()
	}
	return &Syncer{cfg: cfg, client: client, logger: logger}
}

// Config returns a snapshot of the Syncer's current ClientConfig.
func (s *Syncer) Config() config.ClientConfig {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	return s.cfg
}

// UpdateConfig swaps the active ClientConfig used on subsequent sync passes.
func (s *Syncer) UpdateConfig(cfg config.ClientConfig) {
	s.cfgMu.Lock()
	s.cfg = cfg
	s.cfgMu.Unlock()
}

// BuildCollectorOptions resolves running WSL distros (when enabled) and per-source extra dirs from cfg.
func BuildCollectorOptions(cfg config.ClientConfig, allowTrailingFinal bool) (collector.Options, []string) {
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
	return collector.Options{
		DisableDefaultHomeDiscovery: cfg.DisableDefaultSources,
		AntigravityDirs:             cfg.EffectiveAntigravityDirs(),
		CursorProjectsDirs:          cfg.EffectiveCursorProjectsDirs(),
		CursorWorkspaceStorageDir:   cfg.CursorWorkspaceStorageDir,
		AllowTrailingFinal:          allowTrailingFinal,
		WSLDistros:                  distros,
		ExtraDirs:                   extraDirs,
	}, distros
}

// SyncOnce collects new turns, pushes them redacted over encrypted RPC, persists cursors on ack, and refreshes briefing.md.
func (s *Syncer) SyncOnce(ctx context.Context, allowTrailingFinal bool) (SyncStats, error) {
	var stats SyncStats
	cfg := s.Config()

	cursors, err := collector.LoadCursors(cfg.CursorsPath)
	if err != nil {
		return stats, err
	}

	opts, distros := BuildCollectorOptions(cfg, allowTrailingFinal)
	stats.WSLDistros = distros

	var all []collector.CollectedTurn
	pendingUpdates := make(map[string]collector.CursorEntry)

	for _, src := range collector.DefaultSources() {
		if !cfg.SourceEnabled(src.Name()) {
			continue
		}
		dirs := src.DiscoverDirs(opts)
		if len(dirs) == 0 {
			continue
		}
		stats.ActiveSources = append(stats.ActiveSources, src.Name())
		for _, dir := range dirs {
			turns, updates, err := src.CollectDir(dir, opts, cursors)
			if err != nil {
				s.logger.Printf("baton sync %s (%s): %v", src.Name(), dir, err)
				continue
			}
			all = append(all, turns...)
			for k, v := range updates {
				pendingUpdates[k] = v
			}
		}
	}

	stats.Collected = len(all)

	if len(all) > 0 {
		inputs := make([]rpc.SyncTurnInput, 0, len(all))
		for _, t := range all {
			ws := t.Workspace
			if gitRoot := project.ResolveGitRoot(ws); gitRoot != "" {
				ws = gitRoot
			}
			inputs = append(inputs, rpc.SyncTurnInput{
				SourceIDE:     t.SourceIDE,
				SessionID:     t.SessionID,
				TurnSeq:       t.TurnSeq,
				Workspace:     redact.TextWithTerms(ws, cfg.RedactTerms),
				GitBranch:     t.GitBranch,
				ChangedFiles:  t.ChangedFiles,
				UserText:      redact.TruncateRunes(redact.TextWithTerms(t.UserText, cfg.RedactTerms), 4000),
				AssistantText: redact.TruncateRunes(redact.TextWithTerms(t.AssistantText, cfg.RedactTerms), 4000),
				CreatedAt:     t.CreatedAt,
			})
		}
		const batchSize = 20
		for i := 0; i < len(inputs); i += batchSize {
			end := i + batchSize
			if end > len(inputs) {
				end = len(inputs)
			}
			res, err := s.client.SyncTurns(ctx, rpc.SyncTurnsRequest{Turns: inputs[i:end]})
			if err != nil {
				return stats, err
			}
			stats.Inserted += res.Inserted
			stats.Skipped += res.Skipped
		}
	}

	if len(pendingUpdates) > 0 {
		for k, v := range pendingUpdates {
			cursors.Sessions[k] = v
		}
		if err := collector.SaveCursors(cfg.CursorsPath, cursors); err != nil {
			return stats, err
		}
	}

	briefResp, err := s.client.Briefing(ctx, 350)
	if err != nil {
		return stats, err
	}
	if err := writeAtomicFile(cfg.BriefingPath, []byte(briefResp.Briefing+"\n")); err != nil {
		return stats, err
	}
	stats.BriefingBytes = len(briefResp.Briefing)
	return stats, nil
}

// Run executes SyncOnce immediately and then periodically on interval until ctx is cancelled.
func (s *Syncer) Run(ctx context.Context, interval time.Duration) error {
	if interval <= 0 {
		interval = 15 * time.Second
	}
	if st, err := s.SyncOnce(ctx, false); err != nil {
		s.logger.Printf("baton sync error: %v", err)
	} else if st.Inserted > 0 {
		s.logger.Printf("baton sync: pushed %d new turn(s)", st.Inserted)
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			st, err := s.SyncOnce(ctx, false)
			if err != nil {
				s.logger.Printf("baton sync error: %v", err)
				continue
			}
			if st.Inserted > 0 {
				s.logger.Printf("baton sync: pushed %d new turn(s)", st.Inserted)
			}
		}
	}
}

func writeAtomicFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".baton-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}
