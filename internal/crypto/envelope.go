package crypto

import (
	"bytes"
	"compress/gzip"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/chacha20poly1305"
)

const (
	ProtocolVersion         = 1
	MaxClockSkewSec         = 120
	DefaultTTL              = 5 * time.Minute
	DefaultMaxCache         = 10000
	responseGzipMinBytes    = 1024
	maxDecompressedRPCBytes = 16 << 20
)

var (
	ErrInvalidEnvelope  = errors.New("invalid encrypted envelope")
	ErrExpiredTimestamp = errors.New("request timestamp outside allowed window")
	ErrReplayDetected   = errors.New("replayed request id")
)

// WireEnvelope is the only structure visible on the network for /api/v1/rpc.
type WireEnvelope struct {
	V     int    `json:"v"`
	EPK   string `json:"epk,omitempty"`
	Nonce string `json:"nonce"`
	CT    string `json:"ct"`
}

// RequestPayload is the decrypted client RPC frame.
type RequestPayload struct {
	V           int             `json:"v"`
	TS          int64           `json:"ts"`
	ReqID       string          `json:"req_id"`
	DeviceToken string          `json:"device_token"`
	Op          string          `json:"op"`
	Body        json.RawMessage `json:"body,omitempty"`
	AcceptGzip  bool            `json:"accept_gzip,omitempty"`
}

// ResponsePayload is the decrypted server RPC frame.
type ResponsePayload struct {
	OK    bool            `json:"ok"`
	Data  json.RawMessage `json:"data,omitempty"`
	Error string          `json:"error,omitempty"`
}

// SessionKeys holds per-request forward-secret symmetric keys derived via X25519 + HKDF.
type SessionKeys struct {
	ReqKey     []byte
	RespKey    []byte
	EPK        []byte
	AcceptGzip bool
}

// ReplayCache tracks seen request IDs within a sliding TTL window.
type ReplayCache struct {
	mu         sync.Mutex
	ttl        time.Duration
	maxEntries int
	lastSweep  time.Time
	entries    map[string]time.Time
}

// NewReplayCache constructs a bounded replay-prevention cache.
func NewReplayCache(ttl time.Duration, maxEntries int) *ReplayCache {
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	if maxEntries <= 0 {
		maxEntries = DefaultMaxCache
	}
	return &ReplayCache{
		ttl:        ttl,
		maxEntries: maxEntries,
		entries:    make(map[string]time.Time),
	}
}

// SeenOrAdd reports whether reqID was already seen and valid at now, otherwise records it.
func (c *ReplayCache) SeenOrAdd(reqID string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	if now.Sub(c.lastSweep) >= 30*time.Second || len(c.entries) >= c.maxEntries {
		for id, exp := range c.entries {
			if !exp.After(now) {
				delete(c.entries, id)
			}
		}
		c.lastSweep = now
	}
	if exp, ok := c.entries[reqID]; ok && exp.After(now) {
		return true
	}
	if len(c.entries) >= c.maxEntries {
		// Evict earliest-expiring entry to cap memory deterministically.
		var oldestID string
		var oldestExp time.Time
		for id, exp := range c.entries {
			if oldestID == "" || exp.Before(oldestExp) {
				oldestID = id
				oldestExp = exp
			}
		}
		if oldestID != "" {
			delete(c.entries, oldestID)
		}
	}
	c.entries[reqID] = now.Add(c.ttl)
	return false
}

// LoadOrCreateServerKey reads the long-term X25519 private key or creates one at path (mode 0600).
func LoadOrCreateServerKey(path string) (*ecdh.PrivateKey, error) {
	data, err := os.ReadFile(path)
	if err == nil {
		raw, decErr := base64.StdEncoding.DecodeString(strings.TrimSpace(string(data)))
		if decErr != nil {
			return nil, fmt.Errorf("decode server key: %w", decErr)
		}
		priv, keyErr := ecdh.X25519().NewPrivateKey(raw)
		if keyErr != nil {
			return nil, fmt.Errorf("parse X25519 private key: %w", keyErr)
		}
		return priv, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read server key: %w", err)
	}

	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate X25519 key: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create key directory: %w", err)
	}
	encoded := base64.StdEncoding.EncodeToString(priv.Bytes()) + "\n"
	if err := os.WriteFile(path, []byte(encoded), 0o600); err != nil {
		return nil, fmt.Errorf("write server key: %w", err)
	}
	return priv, nil
}

// EncodePublicKey encodes an X25519 public key as standard base64.
func EncodePublicKey(pub *ecdh.PublicKey) string {
	return base64.StdEncoding.EncodeToString(pub.Bytes())
}

// DecodePublicKey decodes a base64-encoded X25519 public key.
func DecodePublicKey(b64 string) (*ecdh.PublicKey, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
	if err != nil {
		return nil, fmt.Errorf("decode public key: %w", err)
	}
	pub, err := ecdh.X25519().NewPublicKey(raw)
	if err != nil {
		return nil, fmt.Errorf("parse X25519 public key: %w", err)
	}
	return pub, nil
}

// DeriveKeys derives independent 32-byte request and response keys via HKDF-SHA256.
func DeriveKeys(shared, ePub, serverPub []byte) (reqKey, respKey []byte, err error) {
	salt := make([]byte, 0, len(ePub)+len(serverPub))
	salt = append(salt, ePub...)
	salt = append(salt, serverPub...)

	reqKey, err = hkdf.Key(sha256.New, shared, salt, "baton-v1-req", chacha20poly1305.KeySize)
	if err != nil {
		return nil, nil, err
	}
	respKey, err = hkdf.Key(sha256.New, shared, salt, "baton-v1-resp", chacha20poly1305.KeySize)
	if err != nil {
		return nil, nil, err
	}
	return reqKey, respKey, nil
}

// SealRequest encrypts an RPC request payload under an ephemeral X25519 key pinned to serverPub.
func SealRequest(serverPub *ecdh.PublicKey, payload RequestPayload) (WireEnvelope, SessionKeys, error) {
	if serverPub == nil {
		return WireEnvelope{}, SessionKeys{}, fmt.Errorf("%w: missing server public key", ErrInvalidEnvelope)
	}
	if strings.TrimSpace(payload.ReqID) == "" {
		return WireEnvelope{}, SessionKeys{}, fmt.Errorf("%w: missing req_id", ErrInvalidEnvelope)
	}
	if payload.V == 0 {
		payload.V = ProtocolVersion
	}
	payload.AcceptGzip = true

	ePriv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return WireEnvelope{}, SessionKeys{}, err
	}
	shared, err := ePriv.ECDH(serverPub)
	if err != nil {
		return WireEnvelope{}, SessionKeys{}, err
	}
	ePubBytes := ePriv.PublicKey().Bytes()
	reqKey, respKey, err := DeriveKeys(shared, ePubBytes, serverPub.Bytes())
	if err != nil {
		return WireEnvelope{}, SessionKeys{}, err
	}

	aead, err := chacha20poly1305.NewX(reqKey)
	if err != nil {
		return WireEnvelope{}, SessionKeys{}, err
	}
	nonce := make([]byte, chacha20poly1305.NonceSizeX)
	if _, err := rand.Read(nonce); err != nil {
		return WireEnvelope{}, SessionKeys{}, err
	}
	plain, err := json.Marshal(payload)
	if err != nil {
		return WireEnvelope{}, SessionKeys{}, err
	}
	ct := aead.Seal(nil, nonce, plain, reqAAD(ePubBytes))

	env := WireEnvelope{
		V:     ProtocolVersion,
		EPK:   base64.StdEncoding.EncodeToString(ePubBytes),
		Nonce: base64.StdEncoding.EncodeToString(nonce),
		CT:    base64.StdEncoding.EncodeToString(ct),
	}
	keys := SessionKeys{ReqKey: reqKey, RespKey: respKey, EPK: ePubBytes, AcceptGzip: payload.AcceptGzip}
	return env, keys, nil
}

// OpenRequest decrypts and authenticates an inbound RPC request and checks freshness + replay.
func OpenRequest(serverPriv *ecdh.PrivateKey, env WireEnvelope, now time.Time, replay *ReplayCache) (RequestPayload, SessionKeys, error) {
	if serverPriv == nil || env.V != ProtocolVersion {
		return RequestPayload{}, SessionKeys{}, ErrInvalidEnvelope
	}
	epkBytes, err := base64.StdEncoding.DecodeString(env.EPK)
	if err != nil || len(epkBytes) != 32 {
		return RequestPayload{}, SessionKeys{}, fmt.Errorf("%w: invalid epk", ErrInvalidEnvelope)
	}
	nonce, err := base64.StdEncoding.DecodeString(env.Nonce)
	if err != nil || len(nonce) != chacha20poly1305.NonceSizeX {
		return RequestPayload{}, SessionKeys{}, fmt.Errorf("%w: invalid nonce", ErrInvalidEnvelope)
	}
	ct, err := base64.StdEncoding.DecodeString(env.CT)
	if err != nil || len(ct) == 0 {
		return RequestPayload{}, SessionKeys{}, fmt.Errorf("%w: invalid ciphertext", ErrInvalidEnvelope)
	}

	ePub, err := ecdh.X25519().NewPublicKey(epkBytes)
	if err != nil {
		return RequestPayload{}, SessionKeys{}, fmt.Errorf("%w: %v", ErrInvalidEnvelope, err)
	}
	shared, err := serverPriv.ECDH(ePub)
	if err != nil {
		return RequestPayload{}, SessionKeys{}, fmt.Errorf("%w: %v", ErrInvalidEnvelope, err)
	}
	reqKey, respKey, err := DeriveKeys(shared, epkBytes, serverPriv.PublicKey().Bytes())
	if err != nil {
		return RequestPayload{}, SessionKeys{}, err
	}

	aead, err := chacha20poly1305.NewX(reqKey)
	if err != nil {
		return RequestPayload{}, SessionKeys{}, err
	}
	plain, err := aead.Open(nil, nonce, ct, reqAAD(epkBytes))
	if err != nil {
		return RequestPayload{}, SessionKeys{}, fmt.Errorf("%w: decryption failed", ErrInvalidEnvelope)
	}

	var payload RequestPayload
	if err := json.Unmarshal(plain, &payload); err != nil {
		return RequestPayload{}, SessionKeys{}, fmt.Errorf("%w: invalid payload json", ErrInvalidEnvelope)
	}
	if payload.V != ProtocolVersion || strings.TrimSpace(payload.ReqID) == "" {
		return RequestPayload{}, SessionKeys{}, fmt.Errorf("%w: malformed request payload", ErrInvalidEnvelope)
	}
	skew := now.Unix() - payload.TS
	if skew < -MaxClockSkewSec || skew > MaxClockSkewSec {
		return RequestPayload{}, SessionKeys{}, ErrExpiredTimestamp
	}
	if replay != nil && replay.SeenOrAdd(payload.ReqID, now) {
		return RequestPayload{}, SessionKeys{}, ErrReplayDetected
	}
	return payload, SessionKeys{ReqKey: reqKey, RespKey: respKey, EPK: epkBytes, AcceptGzip: payload.AcceptGzip}, nil
}

// SealResponse encrypts an RPC response using the per-request derived response key and AAD.
func SealResponse(keys SessionKeys, reqID string, resp ResponsePayload) (WireEnvelope, error) {
	aead, err := chacha20poly1305.NewX(keys.RespKey)
	if err != nil {
		return WireEnvelope{}, err
	}
	nonce := make([]byte, chacha20poly1305.NonceSizeX)
	if _, err := rand.Read(nonce); err != nil {
		return WireEnvelope{}, err
	}
	plain, err := json.Marshal(resp)
	if err != nil {
		return WireEnvelope{}, err
	}
	if keys.AcceptGzip && len(plain) >= responseGzipMinBytes {
		if gz, gzErr := gzipBytes(plain); gzErr == nil && len(gz) < len(plain) {
			plain = gz
		}
	}
	ct := aead.Seal(nil, nonce, plain, respAAD(keys.EPK, reqID))
	return WireEnvelope{
		V:     ProtocolVersion,
		Nonce: base64.StdEncoding.EncodeToString(nonce),
		CT:    base64.StdEncoding.EncodeToString(ct),
	}, nil
}

// OpenResponse decrypts and authenticates the server response against the request's keys and reqID.
func OpenResponse(keys SessionKeys, reqID string, env WireEnvelope) (ResponsePayload, error) {
	if env.V != ProtocolVersion {
		return ResponsePayload{}, ErrInvalidEnvelope
	}
	nonce, err := base64.StdEncoding.DecodeString(env.Nonce)
	if err != nil || len(nonce) != chacha20poly1305.NonceSizeX {
		return ResponsePayload{}, fmt.Errorf("%w: invalid response nonce", ErrInvalidEnvelope)
	}
	ct, err := base64.StdEncoding.DecodeString(env.CT)
	if err != nil || len(ct) == 0 {
		return ResponsePayload{}, fmt.Errorf("%w: invalid response ciphertext", ErrInvalidEnvelope)
	}
	aead, err := chacha20poly1305.NewX(keys.RespKey)
	if err != nil {
		return ResponsePayload{}, err
	}
	plain, err := aead.Open(nil, nonce, ct, respAAD(keys.EPK, reqID))
	if err != nil {
		return ResponsePayload{}, fmt.Errorf("%w: response authentication failed", ErrInvalidEnvelope)
	}
	if len(plain) >= 2 && plain[0] == 0x1f && plain[1] == 0x8b {
		var decErr error
		plain, decErr = gunzipBytes(plain, maxDecompressedRPCBytes)
		if decErr != nil {
			return ResponsePayload{}, fmt.Errorf("%w: %v", ErrInvalidEnvelope, decErr)
		}
	}
	var resp ResponsePayload
	if err := json.Unmarshal(plain, &resp); err != nil {
		return ResponsePayload{}, fmt.Errorf("%w: invalid response json", ErrInvalidEnvelope)
	}
	return resp, nil
}

func gzipBytes(src []byte) ([]byte, error) {
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(src); err != nil {
		_ = gw.Close()
		return nil, err
	}
	if err := gw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func gunzipBytes(src []byte, maxBytes int64) ([]byte, error) {
	gr, err := gzip.NewReader(bytes.NewReader(src))
	if err != nil {
		return nil, err
	}
	defer gr.Close()
	out, err := io.ReadAll(io.LimitReader(gr, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(out)) > maxBytes {
		return nil, fmt.Errorf("decompressed response exceeds %d bytes", maxBytes)
	}
	return out, nil
}

func reqAAD(ePub []byte) []byte {
	const prefix = "baton-v1-req|"
	aad := make([]byte, 0, len(prefix)+len(ePub))
	aad = append(aad, prefix...)
	aad = append(aad, ePub...)
	return aad
}

func respAAD(ePub []byte, reqID string) []byte {
	const prefix = "baton-v1-resp|"
	aad := make([]byte, 0, len(prefix)+len(ePub)+len(reqID))
	aad = append(aad, prefix...)
	aad = append(aad, ePub...)
	aad = append(aad, reqID...)
	return aad
}
