package note

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type openaiRunner struct {
	cfg Config
}

func (r *openaiRunner) Name() string { return "openai" }

func (r *openaiRunner) Distill(ctx context.Context, req DistillRequest) (DistillResult, error) {
	model := strings.TrimSpace(r.cfg.Model)
	if model == "" {
		model = "llama3.2"
	}
	payload := map[string]any{
		"model":       model,
		"temperature": 0.2,
		"messages": []map[string]string{
			{"role": "user", "content": BuildDistillPrompt(req)},
		},
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return DistillResult{}, err
	}

	runCtx, cancel := context.WithTimeout(ctx, time.Duration(r.cfg.TimeoutSeconds)*time.Second)
	defer cancel()

	httpReq, err := http.NewRequestWithContext(runCtx, http.MethodPost, r.cfg.OpenAIBaseURL+"/chat/completions", bytes.NewReader(bodyBytes))
	if err != nil {
		return DistillResult{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if key := strings.TrimSpace(os.Getenv(r.cfg.OpenAIAPIKeyEnv)); key != "" {
		httpReq.Header.Set("Authorization", "Bearer "+key)
	}

	client := &http.Client{Timeout: time.Duration(r.cfg.TimeoutSeconds) * time.Second}
	res, err := client.Do(httpReq)
	if err != nil {
		return DistillResult{}, fmt.Errorf("openai request failed: %w", err)
	}
	defer res.Body.Close()

	rawResp, _ := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if res.StatusCode != http.StatusOK {
		return DistillResult{}, fmt.Errorf("openai HTTP %d: %s", res.StatusCode, snippetForErr(string(rawResp), 240))
	}

	var decoded struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(rawResp, &decoded); err != nil || len(decoded.Choices) == 0 {
		return DistillResult{}, fmt.Errorf("invalid openai response: %s", snippetForErr(string(rawResp), 240))
	}
	content := decoded.Choices[0].Message.Content
	notes, err := ParseDistillJSON(content)
	if err != nil {
		return DistillResult{RawOutput: content}, err
	}
	return DistillResult{Notes: notes, RawOutput: content}, nil
}

type promptRunner struct {
	cfg Config
}

func (r *promptRunner) Name() string { return "prompt" }

func (r *promptRunner) Distill(_ context.Context, req DistillRequest) (DistillResult, error) {
	draftsDir := filepath.Join(r.cfg.VaultDir, "_drafts")
	if err := os.MkdirAll(draftsDir, 0o755); err != nil {
		return DistillResult{}, err
	}
	stamp := time.Now().Format("20060102-150405")
	name := fmt.Sprintf("prompt-%s-b%02d-%s.md", stamp, req.Batch.BatchIndex, NormalizeSlug(req.Batch.SourceIDE))
	outPath := filepath.Join(draftsDir, name)
	if err := writeFileAtomic(outPath, []byte(BuildDistillPrompt(req))); err != nil {
		return DistillResult{}, err
	}
	return DistillResult{PromptFile: outPath}, nil
}

func resolveCursorCmdForConfig(cfg Config) (bin string, prefix []string, ok bool) {
	if explicit := cfg.RunnerBinIf("cursor"); explicit != "" {
		return explicit, nil, true
	}
	if bin, prefix, ok := resolveCursorAgentCommand(); ok {
		return bin, prefix, true
	}
	for _, cand := range []string{"agent", "cursor-agent"} {
		if p, err := exec.LookPath(cand); err == nil {
			return p, nil, true
		}
	}
	return "", nil, false
}

func firstFoundBinary(explicit string, names ...string) string {
	if strings.TrimSpace(explicit) != "" {
		return explicit
	}
	for _, n := range names {
		if p, err := exec.LookPath(n); err == nil {
			return p
		}
	}
	return ""
}

func isLocalOpenAIReachable(baseURL string) bool {
	if strings.TrimSpace(baseURL) == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/models", nil)
	if err != nil {
		return false
	}
	res, err := (&http.Client{Timeout: 600 * time.Millisecond}).Do(req)
	if err != nil {
		return false
	}
	_ = res.Body.Close()
	return res.StatusCode < 500
}

func availMsg(ok bool, yes, no string) string {
	if ok {
		return yes
	}
	return no
}
