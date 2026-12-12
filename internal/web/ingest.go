package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"baton/internal/config"
	"baton/internal/redact"
	"baton/internal/rpc"
)

// IngestTurnRequest is the JSON payload accepted by POST /api/ingest.
type IngestTurnRequest struct {
	SourceIDE     string   `json:"source_ide"`
	SessionID     string   `json:"session_id"`
	TurnSeq       int64    `json:"turn_seq"`
	Workspace     string   `json:"workspace"`
	GitBranch     string   `json:"git_branch,omitempty"`
	ChangedFiles  []string `json:"changed_files,omitempty"`
	UserText      string   `json:"user_text"`
	AssistantText string   `json:"assistant_text"`
	CreatedAt     string   `json:"created_at,omitempty"`
}

func handleIngest(client rpc.Backend, cfg config.ClientConfig, onSuccess ...func()) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if isNilBackend(client) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "rpc client unavailable"})
			return
		}
		var req IngestTurnRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json body"})
			return
		}
		sourceIDE := strings.ToLower(strings.TrimSpace(req.SourceIDE))
		if sourceIDE == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "source_ide is required"})
			return
		}
		userClean := strings.TrimSpace(redact.TruncateRunes(redact.TextWithTerms(req.UserText, cfg.RedactTerms), 6000))
		assistantClean := strings.TrimSpace(redact.TruncateRunes(redact.TextWithTerms(req.AssistantText, cfg.RedactTerms), 6000))
		if userClean == "" && assistantClean == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "user_text or assistant_text is required"})
			return
		}

		sessionID := strings.TrimSpace(req.SessionID)
		if sessionID == "" {
			sessionID = fmt.Sprintf("ingest-%d", time.Now().UnixNano())
		}
		turnSeq := req.TurnSeq
		if turnSeq <= 0 {
			turnSeq = 1
		}
		createdAt := time.Now().UTC()
		if ts := strings.TrimSpace(req.CreatedAt); ts != "" {
			if parsed, err := time.Parse(time.RFC3339Nano, ts); err == nil {
				createdAt = parsed.UTC()
			}
		}

		resp, err := client.SyncTurns(r.Context(), rpc.SyncTurnsRequest{
			Turns: []rpc.SyncTurnInput{{
				SourceIDE:     sourceIDE,
				SessionID:     sessionID,
				TurnSeq:       turnSeq,
				Workspace:     redact.TextWithTerms(strings.TrimSpace(req.Workspace), cfg.RedactTerms),
				GitBranch:     strings.TrimSpace(req.GitBranch),
				ChangedFiles:  req.ChangedFiles,
				UserText:      userClean,
				AssistantText: assistantClean,
				CreatedAt:     createdAt,
			}},
		})
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
			return
		}
		for _, fn := range onSuccess {
			if fn != nil {
				fn()
			}
		}
		writeJSON(w, http.StatusOK, resp)
	}
}
