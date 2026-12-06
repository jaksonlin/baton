package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"baton/internal/config"
	"baton/internal/daemon"
	"baton/internal/private"
	"baton/internal/redact"
	"baton/internal/rpc"
	"baton/internal/web"
)

func runIngest(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("ingest", flag.ContinueOnError)
	fs.SetOutput(stderr)

	cfgPath := fs.String("config", config.DefaultConfigPath(), "Client config TOML path")
	listenFlag := fs.String("listen", "", "Override local daemon listen_addr")
	fromStdin := fs.Bool("stdin", false, "Read JSON ingest payload from stdin")
	sourceFlag := fs.String("source", "", "Source tool name (e.g. codex, opencode, aider)")
	sessionFlag := fs.String("session", "", "Session identifier")
	turnFlag := fs.Int64("turn", 0, "Turn sequence number (defaults to 1)")
	wsFlag := fs.String("workspace", "", "Workspace directory path")
	branchFlag := fs.String("branch", "", "Git branch name")
	userFlag := fs.String("user", "", "User prompt text")
	assistantFlag := fs.String("assistant", "", "Assistant response text")
	if err := fs.Parse(args); err != nil {
		return err
	}

	var req web.IngestTurnRequest
	if *fromStdin {
		raw, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
		if err != nil {
			return fmt.Errorf("read stdin: %w", err)
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return fmt.Errorf("parse stdin json: %w", err)
		}
	}
	if s := strings.TrimSpace(*sourceFlag); s != "" {
		req.SourceIDE = s
	}
	if s := strings.TrimSpace(*sessionFlag); s != "" {
		req.SessionID = s
	}
	if *turnFlag > 0 {
		req.TurnSeq = *turnFlag
	}
	if s := strings.TrimSpace(*wsFlag); s != "" {
		req.Workspace = s
	}
	if s := strings.TrimSpace(*branchFlag); s != "" {
		req.GitBranch = s
	}
	if s := strings.TrimSpace(*userFlag); s != "" {
		req.UserText = s
	}
	if s := strings.TrimSpace(*assistantFlag); s != "" {
		req.AssistantText = s
	}

	req.SourceIDE = strings.ToLower(strings.TrimSpace(req.SourceIDE))
	if req.SourceIDE == "" {
		return fmt.Errorf("--source or JSON source_ide is required")
	}
	req.UserText = strings.TrimSpace(redact.TruncateRunes(redact.Text(req.UserText), 6000))
	req.AssistantText = strings.TrimSpace(redact.TruncateRunes(redact.Text(req.AssistantText), 6000))
	if req.UserText == "" && req.AssistantText == "" {
		return fmt.Errorf("--user/--assistant (or JSON user_text/assistant_text) is required")
	}
	if req.Workspace == "" {
		if cwd, err := os.Getwd(); err == nil {
			req.Workspace = cwd
		}
	}
	req.Workspace = redact.Text(strings.TrimSpace(req.Workspace))
	if req.SessionID == "" {
		req.SessionID = fmt.Sprintf("ingest-%d", time.Now().UnixNano())
	}
	if req.TurnSeq <= 0 {
		req.TurnSeq = 1
	}

	cfg, err := config.LoadClientConfig(*cfgPath)
	if err != nil {
		return err
	}
	if strings.TrimSpace(*listenFlag) != "" {
		cfg.ListenAddr = strings.TrimSpace(*listenFlag)
	}

	req.UserText = strings.TrimSpace(redact.TruncateRunes(redact.TextWithTerms(req.UserText, cfg.RedactTerms), 6000))
	req.AssistantText = strings.TrimSpace(redact.TruncateRunes(redact.TextWithTerms(req.AssistantText, cfg.RedactTerms), 6000))
	req.Workspace = redact.TextWithTerms(strings.TrimSpace(req.Workspace), cfg.RedactTerms)

	var resp rpc.SyncTurnsResponse
	if _, ok := daemon.CheckHealth(cfg.ListenAddr); ok {
		resp, err = postIngestToDaemon(ctx, cfg.ListenAddr, req)
	} else {
		resp, err = pushIngestViaRPC(ctx, cfg, req)
	}
	if err != nil {
		return err
	}

	fmt.Fprintf(stdout, "ingested source=%s session=%s inserted=%d skipped=%d\n",
		req.SourceIDE, req.SessionID, resp.Inserted, resp.Skipped)
	return nil
}

func postIngestToDaemon(ctx context.Context, listenAddr string, req web.IngestTurnRequest) (rpc.SyncTurnsResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return rpc.SyncTurnsResponse{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+listenAddr+"/api/ingest", bytes.NewReader(body))
	if err != nil {
		return rpc.SyncTurnsResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 10 * time.Second}
	res, err := client.Do(httpReq)
	if err != nil {
		return rpc.SyncTurnsResponse{}, err
	}
	defer res.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<16))
	if err != nil {
		return rpc.SyncTurnsResponse{}, err
	}
	if res.StatusCode >= 400 {
		return rpc.SyncTurnsResponse{}, fmt.Errorf("daemon ingest HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out rpc.SyncTurnsResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return rpc.SyncTurnsResponse{}, err
	}
	return out, nil
}

func pushIngestViaRPC(ctx context.Context, cfg config.ClientConfig, req web.IngestTurnRequest) (rpc.SyncTurnsResponse, error) {
	backend, _, closer, err := private.OpenBackend(cfg, nil)
	if err != nil {
		return rpc.SyncTurnsResponse{}, err
	}
	defer closer()
	createdAt := time.Now().UTC()
	if req.CreatedAt != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, req.CreatedAt); err == nil {
			createdAt = parsed.UTC()
		}
	}
	return backend.SyncTurns(ctx, rpc.SyncTurnsRequest{
		Turns: []rpc.SyncTurnInput{{
			SourceIDE:     req.SourceIDE,
			SessionID:     req.SessionID,
			TurnSeq:       req.TurnSeq,
			Workspace:     req.Workspace,
			GitBranch:     req.GitBranch,
			ChangedFiles:  req.ChangedFiles,
			UserText:      req.UserText,
			AssistantText: req.AssistantText,
			CreatedAt:     createdAt,
		}},
	})
}
