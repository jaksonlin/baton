package syncer

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"time"

	"baton/internal/collector"
	"baton/internal/config"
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
}

// Syncer incrementally captures Antigravity/Cursor transcripts, redacts secrets, pushes encrypted RPCs, and refreshes briefing.md.
type Syncer struct {
	cfg    config.ClientConfig
	client *rpc.Client
	logger *log.Logger
}

// NewSyncer creates a local background syncer with explicit config and encrypted RPC client.
func NewSyncer(cfg config.ClientConfig, client *rpc.Client, logger *log.Logger) *Syncer {
	if logger == nil {
		logger = log.Default()
	}
	return &Syncer{cfg: cfg, client: client, logger: logger}
}

// SyncOnce collects new turns, pushes them redacted over encrypted RPC, persists cursors on ack, and refreshes briefing.md.
func (s *Syncer) SyncOnce(ctx context.Context, allowTrailingFinal bool) (SyncStats, error) {
	var stats SyncStats

	cursors, err := collector.LoadCursors(s.cfg.CursorsPath)
	if err != nil {
		return stats, err
	}

	agDirs := s.cfg.EffectiveAntigravityDirs()
	curDirs := s.cfg.EffectiveCursorProjectsDirs()
	if s.cfg.WSLDiscoveryEnabled() {
		distros := collector.DiscoverRunningWSLDistros()
		stats.WSLDistros = distros
		wslAG, wslCur := collector.DiscoverWSLIDEPaths(distros)
		agDirs = appendUniquePaths(agDirs, wslAG)
		curDirs = appendUniquePaths(curDirs, wslCur)
	}

	var all []collector.CollectedTurn
	pendingUpdates := make(map[string]collector.CursorEntry)

	for _, dir := range agDirs {
		turns, updates, err := collector.CollectAntigravity(dir, cursors)
		if err != nil {
			s.logger.Printf("baton sync antigravity (%s): %v", dir, err)
			continue
		}
		all = append(all, turns...)
		for k, v := range updates {
			pendingUpdates[k] = v
		}
	}
	for _, dir := range curDirs {
		turns, updates, err := collector.CollectCursor(dir, s.cfg.CursorWorkspaceStorageDir, cursors, allowTrailingFinal)
		if err != nil {
			s.logger.Printf("baton sync cursor (%s): %v", dir, err)
			continue
		}
		all = append(all, turns...)
		for k, v := range updates {
			pendingUpdates[k] = v
		}
	}

	stats.Collected = len(all)

	if len(all) > 0 {
		inputs := make([]rpc.SyncTurnInput, 0, len(all))
		for _, t := range all {
			inputs = append(inputs, rpc.SyncTurnInput{
				SourceIDE:     t.SourceIDE,
				SessionID:     t.SessionID,
				TurnSeq:       t.TurnSeq,
				Workspace:     redact.Text(t.Workspace),
				GitBranch:     t.GitBranch,
				ChangedFiles:  t.ChangedFiles,
				UserText:      redact.TruncateRunes(redact.Text(t.UserText), 4000),
				AssistantText: redact.TruncateRunes(redact.Text(t.AssistantText), 4000),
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
		if err := collector.SaveCursors(s.cfg.CursorsPath, cursors); err != nil {
			return stats, err
		}
	}

	briefResp, err := s.client.Briefing(ctx, 350)
	if err != nil {
		return stats, err
	}
	if err := writeAtomicFile(s.cfg.BriefingPath, []byte(briefResp.Briefing+"\n")); err != nil {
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

func appendUniquePaths(base, extra []string) []string {
	seen := make(map[string]struct{}, len(base))
	for _, p := range base {
		seen[p] = struct{}{}
	}
	for _, p := range extra {
		if _, ok := seen[p]; !ok {
			seen[p] = struct{}{}
			base = append(base, p)
		}
	}
	return base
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
