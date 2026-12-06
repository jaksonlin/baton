package mcp

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// HTTPHandler exposes Baton's 6 MCP tools over local Streamable HTTP (JSON-RPC 2.0 POST).
func (s *Server) HTTPHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isLocalOrigin(r.Header.Get("Origin")) {
			http.Error(w, "forbidden origin", http.StatusForbidden)
			return
		}

		switch r.Method {
		case http.MethodDelete:
			w.WriteHeader(http.StatusOK)
			return
		case http.MethodPost:
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
		if err != nil {
			writeMCPError(w, http.StatusBadRequest, -32700, "read error: "+err.Error())
			return
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 {
			writeMCPError(w, http.StatusBadRequest, -32600, "empty request")
			return
		}

		if trimmed[0] == '[' {
			var reqs []rpcRequest
			if err := json.Unmarshal(trimmed, &reqs); err != nil {
				writeMCPError(w, http.StatusBadRequest, -32700, "parse error: "+err.Error())
				return
			}
			var resps []rpcResponse
			for _, req := range reqs {
				if resp := s.processRequest(r.Context(), req); resp != nil {
					resps = append(resps, *resp)
				}
			}
			if len(resps) == 0 {
				w.WriteHeader(http.StatusAccepted)
				return
			}
			writeMCPJSON(w, http.StatusOK, resps)
			return
		}

		var req rpcRequest
		if err := json.Unmarshal(trimmed, &req); err != nil {
			writeMCPError(w, http.StatusBadRequest, -32700, "parse error: "+err.Error())
			return
		}
		resp := s.processRequest(r.Context(), req)
		if resp == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		writeMCPJSON(w, http.StatusOK, resp)
	})
}

func isLocalOrigin(origin string) bool {
	origin = strings.TrimSpace(origin)
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

func writeMCPError(w http.ResponseWriter, status, code int, msg string) {
	writeMCPJSON(w, status, rpcResponse{
		JSONRPC: "2.0",
		ID:      json.RawMessage("null"),
		Error:   &rpcError{Code: code, Message: msg},
	})
}

func writeMCPJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
