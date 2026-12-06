package crypto

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestEnvelopeRoundTripAndPersistence(t *testing.T) {
	t.Parallel()
	keyPath := filepath.Join(t.TempDir(), "nested", "server.key")

	priv1, err := LoadOrCreateServerKey(keyPath)
	if err != nil {
		t.Fatalf("create server key: %v", err)
	}
	priv2, err := LoadOrCreateServerKey(keyPath)
	if err != nil {
		t.Fatalf("reload server key: %v", err)
	}
	if EncodePublicKey(priv1.PublicKey()) != EncodePublicKey(priv2.PublicKey()) {
		t.Fatal("reloaded key does not match created key")
	}

	pub, err := DecodePublicKey(EncodePublicKey(priv1.PublicKey()))
	if err != nil {
		t.Fatalf("decode pubkey: %v", err)
	}

	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	replay := NewReplayCache(5*time.Minute, 100)

	req := RequestPayload{
		V:           1,
		TS:          now.Unix(),
		ReqID:       "req-001",
		DeviceToken: "bt_dev_secret_token",
		Op:          "briefing.get",
		Body:        json.RawMessage(`{"limit":5}`),
	}
	env, clientKeys, err := SealRequest(pub, req)
	if err != nil {
		t.Fatalf("seal request: %v", err)
	}

	gotReq, serverKeys, err := OpenRequest(priv2, env, now, replay)
	if err != nil {
		t.Fatalf("open request: %v", err)
	}
	if gotReq.Op != req.Op || gotReq.DeviceToken != req.DeviceToken || string(gotReq.Body) != string(req.Body) {
		t.Fatalf("decrypted request mismatch: %+v", gotReq)
	}

	resp := ResponsePayload{OK: true, Data: json.RawMessage(`{"briefing":"ok"}`)}
	respEnv, err := SealResponse(serverKeys, gotReq.ReqID, resp)
	if err != nil {
		t.Fatalf("seal response: %v", err)
	}
	gotResp, err := OpenResponse(clientKeys, req.ReqID, respEnv)
	if err != nil {
		t.Fatalf("open response: %v", err)
	}
	if !gotResp.OK || string(gotResp.Data) != string(resp.Data) {
		t.Fatalf("decrypted response mismatch: %+v", gotResp)
	}
}

func TestEnvelopeSecurityGuards(t *testing.T) {
	t.Parallel()
	serverPriv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	roguePriv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	replay := NewReplayCache(5*time.Minute, 100)

	req := RequestPayload{
		V:           1,
		TS:          now.Unix(),
		ReqID:       "req-guard-1",
		DeviceToken: "bt_dev_abc",
		Op:          "recall.query",
	}
	env, clientKeys, err := SealRequest(serverPriv.PublicKey(), req)
	if err != nil {
		t.Fatal(err)
	}

	// Wrong server private key (MITM) must fail.
	if _, _, err := OpenRequest(roguePriv, env, now, replay); !errors.Is(err, ErrInvalidEnvelope) {
		t.Fatalf("expected ErrInvalidEnvelope for wrong key, got %v", err)
	}

	// Tampered ciphertext must fail.
	tampered := env
	ctBytes, _ := base64.StdEncoding.DecodeString(tampered.CT)
	ctBytes[0] ^= 0xFF
	tampered.CT = base64.StdEncoding.EncodeToString(ctBytes)
	if _, _, err := OpenRequest(serverPriv, tampered, now, replay); !errors.Is(err, ErrInvalidEnvelope) {
		t.Fatalf("expected ErrInvalidEnvelope for tampered ct, got %v", err)
	}

	// Valid open populates replay cache.
	_, serverKeys, err := OpenRequest(serverPriv, env, now, replay)
	if err != nil {
		t.Fatalf("unexpected open error: %v", err)
	}
	// Replay must be rejected.
	if _, _, err := OpenRequest(serverPriv, env, now.Add(10*time.Second), replay); !errors.Is(err, ErrReplayDetected) {
		t.Fatalf("expected ErrReplayDetected, got %v", err)
	}

	// Expired timestamp (>120s) must be rejected.
	oldReq := req
	oldReq.ReqID = "req-guard-old"
	oldReq.TS = now.Add(-121 * time.Second).Unix()
	oldEnv, _, err := SealRequest(serverPriv.PublicKey(), oldReq)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := OpenRequest(serverPriv, oldEnv, now, replay); !errors.Is(err, ErrExpiredTimestamp) {
		t.Fatalf("expected ErrExpiredTimestamp, got %v", err)
	}

	// Response bound to another req_id must fail AAD check.
	respEnv, err := SealResponse(serverKeys, req.ReqID, ResponsePayload{OK: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenResponse(clientKeys, "different-req-id", respEnv); !errors.Is(err, ErrInvalidEnvelope) {
		t.Fatalf("expected ErrInvalidEnvelope on swapped req_id, got %v", err)
	}
}
