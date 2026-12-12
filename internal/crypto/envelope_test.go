package crypto

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/chacha20poly1305"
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

func TestEnvelopeResponseGzipAndBackwardCompat(t *testing.T) {
	t.Parallel()
	serverPriv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	replay := NewReplayCache(5*time.Minute, 100)

	// 1. Large repetitive response (~64 KB) compresses dramatically when client supports gzip.
	req := RequestPayload{
		V:           1,
		TS:          now.Unix(),
		ReqID:       "req-gzip-large",
		DeviceToken: "bt_dev_gzip",
		Op:          "overview.get",
	}
	env, clientKeys, err := SealRequest(serverPriv.PublicKey(), req)
	if err != nil {
		t.Fatalf("seal request: %v", err)
	}
	_, serverKeys, err := OpenRequest(serverPriv, env, now, replay)
	if err != nil {
		t.Fatalf("open request: %v", err)
	}
	if !serverKeys.AcceptGzip {
		t.Fatal("expected serverKeys.AcceptGzip=true from SealRequest")
	}

	largePayload := map[string]string{
		"blob": strings.Repeat(`{"project":"baton","status":"active","title":"sync"},`, 1200),
	}
	largeRaw, _ := json.Marshal(largePayload)
	respLarge := ResponsePayload{OK: true, Data: largeRaw}
	respEnvLarge, err := SealResponse(serverKeys, req.ReqID, respLarge)
	if err != nil {
		t.Fatalf("seal large response: %v", err)
	}
	if len(respEnvLarge.CT) >= 10240 {
		t.Fatalf("expected compressed CT < 10KB for %d-byte JSON, got %d chars", len(largeRaw), len(respEnvLarge.CT))
	}
	gotLarge, err := OpenResponse(clientKeys, req.ReqID, respEnvLarge)
	if err != nil {
		t.Fatalf("open compressed response: %v", err)
	}
	if !gotLarge.OK || !bytes.Equal(gotLarge.Data, largeRaw) {
		t.Fatalf("decompressed response mismatch (len=%d vs %d)", len(gotLarge.Data), len(largeRaw))
	}

	// 2. Legacy client compatibility (AcceptGzip=false) keeps plaintext JSON uncompressed.
	legacyServerKeys := serverKeys
	legacyServerKeys.AcceptGzip = false
	respEnvLegacy, err := SealResponse(legacyServerKeys, req.ReqID, respLarge)
	if err != nil {
		t.Fatalf("seal legacy response: %v", err)
	}
	nonce, _ := base64.StdEncoding.DecodeString(respEnvLegacy.Nonce)
	ct, _ := base64.StdEncoding.DecodeString(respEnvLegacy.CT)
	aead, err := chacha20poly1305.NewX(legacyServerKeys.RespKey)
	if err != nil {
		t.Fatal(err)
	}
	plainLegacy, err := aead.Open(nil, nonce, ct, respAAD(legacyServerKeys.EPK, req.ReqID))
	if err != nil {
		t.Fatalf("raw open legacy response: %v", err)
	}
	if len(plainLegacy) == 0 || plainLegacy[0] != '{' {
		t.Fatalf("expected legacy plaintext starting with '{', got prefix %x", plainLegacy[:min(4, len(plainLegacy))])
	}
	gotLegacy, err := OpenResponse(clientKeys, req.ReqID, respEnvLegacy)
	if err != nil || !bytes.Equal(gotLegacy.Data, largeRaw) {
		t.Fatalf("OpenResponse on legacy uncompressed frame failed: err=%v", err)
	}

	// 3. Small response (<1024 bytes) stays uncompressed even with AcceptGzip=true.
	smallResp := ResponsePayload{OK: true, Data: json.RawMessage(`{"ok":true}`)}
	smallEnv, err := SealResponse(serverKeys, req.ReqID, smallResp)
	if err != nil {
		t.Fatal(err)
	}
	sNonce, _ := base64.StdEncoding.DecodeString(smallEnv.Nonce)
	sCT, _ := base64.StdEncoding.DecodeString(smallEnv.CT)
	plainSmall, err := aead.Open(nil, sNonce, sCT, respAAD(serverKeys.EPK, req.ReqID))
	if err != nil {
		t.Fatal(err)
	}
	if len(plainSmall) == 0 || plainSmall[0] != '{' {
		t.Fatalf("expected small response uncompressed, got prefix %x", plainSmall[:min(4, len(plainSmall))])
	}
	gotSmall, err := OpenResponse(clientKeys, req.ReqID, smallEnv)
	if err != nil || !gotSmall.OK || string(gotSmall.Data) != `{"ok":true}` {
		t.Fatalf("small response roundtrip failed: %+v err=%v", gotSmall, err)
	}
}
