package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"baton/internal/rpc"
)

// Server exposes Baton's 6 cross-device cognitive tools over stdio JSON-RPC 2.0 (MCP).
type Server struct {
	client  *rpc.Client
	version string
	outMu   sync.Mutex
}

// NewServer constructs a stdio MCP server backed by an encrypted rpc.Client.
func NewServer(client *rpc.Client, version string) *Server {
	if strings.TrimSpace(version) == "" {
		version = "dev"
	}
	return &Server{client: client, version: version}
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Serve reads newline-delimited JSON-RPC 2.0 requests from r and writes responses to w until EOF or ctx cancellation.
func (s *Server) Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	reader := bufio.NewReaderSize(r, 64*1024)
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := strings.TrimSpace(string(line))
			if trimmed != "" {
				s.handleLine(ctx, []byte(trimmed), w)
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func (s *Server) handleLine(ctx context.Context, line []byte, w io.Writer) {
	var req rpcRequest
	if err := json.Unmarshal(line, &req); err != nil {
		s.writeResp(w, rpcResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &rpcError{Code: -32700, Message: "parse error: " + err.Error()},
		})
		return
	}
	if resp := s.processRequest(ctx, req); resp != nil {
		s.writeResp(w, *resp)
	}
}

func (s *Server) processRequest(ctx context.Context, req rpcRequest) *rpcResponse {
	isNotification := len(req.ID) == 0 || string(req.ID) == "null"

	switch req.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &params)
		proto := params.ProtocolVersion
		if proto == "" {
			proto = "2024-11-05"
		}
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": proto,
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]string{"name": "baton", "version": s.version},
			},
		}
	case "notifications/initialized", "initialized":
		if !isNotification {
			return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
		}
		return nil
	case "ping":
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "tools/list":
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": toolDefinitions()},
		}
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return &rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: -32602, Message: "invalid params: " + err.Error()},
			}
		}
		text, isErr := s.callTool(ctx, params.Name, params.Arguments)
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"content": []map[string]string{{"type": "text", "text": text}},
				"isError": isErr,
			},
		}
	default:
		if isNotification {
			return nil
		}
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: "method not found: " + req.Method},
		}
	}
}

func (s *Server) writeResp(w io.Writer, resp rpcResponse) {
	b, err := json.Marshal(resp)
	if err != nil {
		return
	}
	s.outMu.Lock()
	defer s.outMu.Unlock()
	_, _ = w.Write(append(b, '\n'))
}

func (s *Server) callTool(ctx context.Context, name string, args json.RawMessage) (string, bool) {
	switch name {
	case "baton_briefing":
		var in rpc.BriefingGetRequest
		if err := unmarshalArgs(args, &in); err != nil {
			return err.Error(), true
		}
		res, err := s.client.Briefing(ctx, in.MaxRunes)
		if err != nil {
			return err.Error(), true
		}
		return res.Briefing, false

	case "baton_resume_task":
		var in rpc.TaskResumeRequest
		if err := unmarshalArgs(args, &in); err != nil {
			return err.Error(), true
		}
		res, err := s.client.ResumeTask(ctx, in)
		if err != nil {
			return err.Error(), true
		}
		return formatTaskResume(res), false

	case "baton_recall":
		var in rpc.RecallQueryRequest
		if err := unmarshalArgs(args, &in); err != nil {
			return err.Error(), true
		}
		res, err := s.client.Recall(ctx, in)
		if err != nil {
			return err.Error(), true
		}
		return formatRecallHits(res), false

	case "baton_checkpoint":
		var in rpc.CheckpointAddRequest
		if err := unmarshalArgs(args, &in); err != nil {
			return err.Error(), true
		}
		res, err := s.client.AddCheckpoint(ctx, in)
		if err != nil {
			return err.Error(), true
		}
		return fmt.Sprintf("Checkpoint recorded (%s) on task %q [%s] (device=%s).",
			res.Checkpoint.ID, res.Task.Title, res.Task.ID, res.Checkpoint.DeviceID), false

	case "baton_remember":
		var in rpc.MemoryRememberRequest
		if err := unmarshalArgs(args, &in); err != nil {
			return err.Error(), true
		}
		res, err := s.client.Remember(ctx, in)
		if err != nil {
			return err.Error(), true
		}
		msg := fmt.Sprintf("Saved memory %s [%s/%s]: %s", res.Memory.ID, res.Memory.Kind, res.Memory.Scope, res.Memory.Content)
		if in.SupersedesID != "" {
			msg += fmt.Sprintf(" (superseded %s)", in.SupersedesID)
		}
		return msg, false

	case "baton_forget":
		var in rpc.ForgetRequest
		if err := unmarshalArgs(args, &in); err != nil {
			return err.Error(), true
		}
		res, err := s.client.Forget(ctx, in)
		if err != nil {
			return err.Error(), true
		}
		return fmt.Sprintf("Updated %s %s -> status=%s.", in.TargetType, in.ID, res.Status), false

	default:
		return "unknown tool: " + name, true
	}
}

func unmarshalArgs(raw json.RawMessage, dst any) error {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	return json.Unmarshal(raw, dst)
}

func formatTaskResume(res rpc.TaskResumeResponse) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## Task: %s (`%s`)\n", res.Task.Title, res.Task.ID)
	fmt.Fprintf(&b, "- Status: %s | Project: %s | Last Device: %s\n", res.Task.Status, res.Task.Project, res.Task.LastDeviceID)
	if res.Task.Goal != "" {
		fmt.Fprintf(&b, "- Goal: %s\n", res.Task.Goal)
	}
	if res.Task.CurrentState != "" {
		fmt.Fprintf(&b, "- Current State: %s\n", res.Task.CurrentState)
	}
	if len(res.Task.NextSteps) > 0 {
		fmt.Fprintf(&b, "- Next Steps: %s\n", strings.Join(res.Task.NextSteps, "; "))
	}
	if len(res.Checkpoints) > 0 {
		b.WriteString("\n### Recent Checkpoints\n")
		for _, cp := range res.Checkpoints {
			fmt.Fprintf(&b, "- [%s | %s | %s] %s", cp.CreatedAt.Format("2006-01-02 15:04"), cp.DeviceID, cp.Workspace, cp.Summary)
			if len(cp.Decisions) > 0 {
				fmt.Fprintf(&b, " (decisions: %s)", strings.Join(cp.Decisions, "; "))
			}
			if len(cp.Blockers) > 0 {
				fmt.Fprintf(&b, " (blockers: %s)", strings.Join(cp.Blockers, "; "))
			}
			b.WriteByte('\n')
		}
	}
	if len(res.Memories) > 0 {
		b.WriteString("\n### Related Active Memories\n")
		for _, m := range res.Memories {
			fmt.Fprintf(&b, "- [%s | %s | %s] %s\n", m.ID, m.Kind, m.Scope, m.Content)
		}
	}
	return strings.TrimSpace(b.String())
}

func formatRecallHits(res rpc.RecallQueryResponse) string {
	if len(res.Hits) == 0 {
		return "No matching cross-device records found."
	}
	var b strings.Builder
	for i, h := range res.Hits {
		fmt.Fprintf(&b, "%d. [%s:%s | device=%s | project=%s | %s] %s\n   %s\n",
			i+1, h.EntityType, h.EntityID, h.DeviceID, h.Project, h.Kind, h.Title, h.Snippet)
	}
	return strings.TrimSpace(b.String())
}

func toolDefinitions() []map[string]any {
	return []map[string]any{
		{
			"name":        "baton_briefing",
			"description": "Fetch the latest concise cross-device briefing (active devices, tasks, and key memories).",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"max_runes": map[string]any{"type": "integer", "description": "Optional max length in characters (default 350)."},
				},
			},
		},
		{
			"name":        "baton_resume_task",
			"description": "Resume a cross-device task by task_id or keyword query, returning goal, timeline checkpoints, decisions, blockers, and related memories.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"task_id":          map[string]any{"type": "string"},
					"query":            map[string]any{"type": "string", "description": "Task title or keyword if task_id is unknown."},
					"checkpoint_limit": map[string]any{"type": "integer"},
				},
			},
		},
		{
			"name":        "baton_recall",
			"description": "Search cross-device tasks, checkpoints, active memories, and raw turns with optional device_id, project, kind, and since filters.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query":       map[string]any{"type": "string"},
					"device_id":   map[string]any{"type": "string"},
					"project":     map[string]any{"type": "string"},
					"kind":        map[string]any{"type": "string"},
					"entity_type": map[string]any{"type": "string", "enum": []string{"task", "checkpoint", "memory", "raw_turn"}},
					"since":       map[string]any{"type": "string", "description": "RFC3339, YYYY-MM-DD, 24h, or 7d."},
					"limit":       map[string]any{"type": "integer"},
				},
				"required": []string{"query"},
			},
		},
		{
			"name":        "baton_checkpoint",
			"description": "Record a milestone checkpoint on an existing or new task and refresh its cross-device current state.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"task_id":       map[string]any{"type": "string"},
					"task_title":    map[string]any{"type": "string"},
					"project":       map[string]any{"type": "string"},
					"status":        map[string]any{"type": "string", "enum": []string{"active", "blocked", "paused", "done", "archived"}},
					"goal":          map[string]any{"type": "string"},
					"current_state": map[string]any{"type": "string"},
					"next_steps":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"workspace":     map[string]any{"type": "string"},
					"summary":       map[string]any{"type": "string"},
					"decisions":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"blockers":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				},
				"required": []string{"summary"},
			},
		},
		{
			"name":        "baton_remember",
			"description": "Persist a preference, decision, pitfall, fact, or environment note; pass supersedes_id to replace an outdated memory.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"kind":          map[string]any{"type": "string", "enum": []string{"preference", "decision", "pitfall", "fact", "environment"}},
					"scope":         map[string]any{"type": "string", "description": "global, project:<name>, or device:<id>"},
					"content":       map[string]any{"type": "string"},
					"task_id":       map[string]any{"type": "string"},
					"supersedes_id": map[string]any{"type": "string", "description": "ID of an obsolete memory to mark superseded."},
				},
				"required": []string{"content"},
			},
		},
		{
			"name":        "baton_forget",
			"description": "Retract an incorrect memory or archive/close a task.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"target_type": map[string]any{"type": "string", "enum": []string{"memory", "task"}},
					"id":          map[string]any{"type": "string"},
					"task_status": map[string]any{"type": "string", "enum": []string{"done", "archived"}},
				},
				"required": []string{"id"},
			},
		},
	}
}
