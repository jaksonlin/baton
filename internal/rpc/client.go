package rpc

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"baton/internal/crypto"
	"baton/internal/domain"
)

// Client sends X25519+XChaCha20-Poly1305 encrypted RPC calls pinned to the server's public key.
type Client struct {
	baseURL     string
	serverPub   *ecdh.PublicKey
	deviceToken string
	httpClient  *http.Client
	now         func() time.Time
	readOnly    atomic.Bool
}

// SetReadOnly toggles the hard fail-closed outbound write guard on this client.
func (c *Client) SetReadOnly(ro bool) {
	c.readOnly.Store(ro)
}

// IsReadOnly reports whether this client blocks all non-readonly RPC calls before network I/O.
func (c *Client) IsReadOnly() bool {
	return c.readOnly.Load()
}

// NewClient constructs a pinned encrypted RPC client.
func NewClient(serverURL, serverPubB64, deviceToken string, httpClient *http.Client) (*Client, error) {
	serverURL = strings.TrimRight(strings.TrimSpace(serverURL), "/")
	if serverURL == "" {
		return nil, fmt.Errorf("server_url is required")
	}
	pub, err := crypto.DecodePublicKey(serverPubB64)
	if err != nil {
		return nil, err
	}
	deviceToken = strings.TrimSpace(deviceToken)
	if deviceToken == "" {
		return nil, fmt.Errorf("device_token is required")
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	return &Client{
		baseURL:     serverURL,
		serverPub:   pub,
		deviceToken: deviceToken,
		httpClient:  httpClient,
		now:         func() time.Time { return time.Now().UTC() },
	}, nil
}

// Call encrypts reqBody, transmits it to POST /api/v1/rpc, verifies the server's response AEAD, and decodes respOut.
func (c *Client) Call(ctx context.Context, op string, reqBody any, respOut any) error {
	if c.readOnly.Load() && !IsReadOnlyOp(op) {
		return fmt.Errorf("%w: %s", ErrReadOnlyClient, op)
	}
	return callEncryptedRPC(ctx, c.baseURL, c.serverPub, c.deviceToken, op, reqBody, respOut, c.httpClient, c.now)
}

func callEncryptedRPC(
	ctx context.Context,
	baseURL string,
	serverPub *ecdh.PublicKey,
	deviceToken string,
	op string,
	reqBody any,
	respOut any,
	httpClient *http.Client,
	nowFn func() time.Time,
) error {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	var bodyRaw json.RawMessage
	if reqBody != nil {
		b, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		bodyRaw = b
	}

	reqID := domain.NewULID()
	payload := crypto.RequestPayload{
		V:           crypto.ProtocolVersion,
		TS:          nowFn().Unix(),
		ReqID:       reqID,
		DeviceToken: deviceToken,
		Op:          op,
		Body:        bodyRaw,
	}
	env, keys, err := crypto.SealRequest(serverPub, payload)
	if err != nil {
		return err
	}
	wireBytes, err := json.Marshal(env)
	if err != nil {
		return err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(baseURL, "/")+"/api/v1/rpc", bytes.NewReader(wireBytes))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Content-Type", "application/json")

	httpResp, err := httpClient.Do(httpReq)
	if err != nil {
		return err
	}
	defer httpResp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(httpResp.Body, 4<<20))
	if err != nil {
		return err
	}
	if httpResp.StatusCode != http.StatusOK {
		return fmt.Errorf("rpc %s http %d: %s", op, httpResp.StatusCode, strings.TrimSpace(string(respBytes)))
	}

	var respEnv crypto.WireEnvelope
	if err := json.Unmarshal(respBytes, &respEnv); err != nil {
		return fmt.Errorf("decode response envelope: %w", err)
	}
	resp, err := crypto.OpenResponse(keys, reqID, respEnv)
	if err != nil {
		return err
	}
	if !resp.OK {
		return fmt.Errorf("rpc %s: %s", op, resp.Error)
	}
	if respOut != nil && len(resp.Data) > 0 {
		if err := json.Unmarshal(resp.Data, respOut); err != nil {
			return fmt.Errorf("decode %s data: %w", op, err)
		}
	}
	return nil
}

func (c *Client) SyncTurns(ctx context.Context, req SyncTurnsRequest) (SyncTurnsResponse, error) {
	var out SyncTurnsResponse
	err := c.Call(ctx, OpSyncTurns, req, &out)
	return out, err
}

func (c *Client) Briefing(ctx context.Context, maxRunes int) (BriefingGetResponse, error) {
	var out BriefingGetResponse
	err := c.Call(ctx, OpBriefingGet, BriefingGetRequest{MaxRunes: maxRunes}, &out)
	return out, err
}

func (c *Client) ResumeTask(ctx context.Context, req TaskResumeRequest) (TaskResumeResponse, error) {
	var out TaskResumeResponse
	err := c.Call(ctx, OpTaskResume, req, &out)
	return out, err
}

func (c *Client) Recall(ctx context.Context, req RecallQueryRequest) (RecallQueryResponse, error) {
	var out RecallQueryResponse
	err := c.Call(ctx, OpRecallQuery, req, &out)
	return out, err
}

func (c *Client) AddCheckpoint(ctx context.Context, req CheckpointAddRequest) (CheckpointAddResponse, error) {
	var out CheckpointAddResponse
	err := c.Call(ctx, OpCheckpointAdd, req, &out)
	return out, err
}

func (c *Client) Remember(ctx context.Context, req MemoryRememberRequest) (MemoryRememberResponse, error) {
	var out MemoryRememberResponse
	err := c.Call(ctx, OpMemoryRemember, req, &out)
	return out, err
}

func (c *Client) Forget(ctx context.Context, req ForgetRequest) (ForgetResponse, error) {
	var out ForgetResponse
	err := c.Call(ctx, OpForget, req, &out)
	return out, err
}

func (c *Client) Overview(ctx context.Context) (OverviewGetResponse, error) {
	var out OverviewGetResponse
	err := c.Call(ctx, OpOverviewGet, struct{}{}, &out)
	return out, err
}

func (c *Client) UpdateTask(ctx context.Context, req TaskUpdateRequest) (TaskUpdateResponse, error) {
	var out TaskUpdateResponse
	err := c.Call(ctx, OpTaskUpdate, req, &out)
	return out, err
}

func (c *Client) MergeTasks(ctx context.Context, req TaskMergeRequest) (TaskMergeResponse, error) {
	var out TaskMergeResponse
	err := c.Call(ctx, OpTaskMerge, req, &out)
	return out, err
}

func (c *Client) ListMemories(ctx context.Context, req MemoryListRequest) (MemoryListResponse, error) {
	var out MemoryListResponse
	err := c.Call(ctx, OpMemoryList, req, &out)
	return out, err
}

func (c *Client) RestoreMemory(ctx context.Context, id string) (MemoryRestoreResponse, error) {
	var out MemoryRestoreResponse
	err := c.Call(ctx, OpMemoryRestore, MemoryRestoreRequest{ID: id}, &out)
	return out, err
}

func (c *Client) CreateDevice(ctx context.Context, req DeviceCreateRequest) (DeviceCreateResponse, error) {
	var out DeviceCreateResponse
	err := c.Call(ctx, OpDeviceCreate, req, &out)
	return out, err
}

func (c *Client) RevokeDevice(ctx context.Context, id string) (DeviceRevokeResponse, error) {
	var out DeviceRevokeResponse
	err := c.Call(ctx, OpDeviceRevoke, DeviceRevokeRequest{ID: id}, &out)
	return out, err
}
