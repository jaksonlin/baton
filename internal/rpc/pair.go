package rpc

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"baton/internal/crypto"
)

const (
	OpPairClaim  = "pair.claim"
	OpPairCreate = "pair.create"

	defaultPairTTL     = 10 * time.Minute
	maxPairFailGuesses = 5
	pairAlphabet       = "23456789ABCDEFGHJKLMNPQRSTUVWXYZ"
)

// PubKeyInfo exposes the server's public X25519 key and visual short fingerprint for initial pairing.
type PubKeyInfo struct {
	ProtocolVersion int    `json:"protocol_version"`
	ServerPubKey    string `json:"server_pubkey"`
	Fingerprint     string `json:"fingerprint"`
}

// PairCreateRequest requests a new short-lived, single-use pairing code from an already authenticated device.
type PairCreateRequest struct {
	TTLSeconds int `json:"ttl_seconds,omitempty"`
}

// PairCreateResponse returns a newly issued single-use pairing code and expiration timestamp.
type PairCreateResponse struct {
	Code        string    `json:"code"`
	ExpiresAt   time.Time `json:"expires_at"`
	Fingerprint string    `json:"fingerprint"`
}

// PairClaimRequest is sent encrypted via POST /api/v1/rpc (before obtaining a device token).
type PairClaimRequest struct {
	Code          string `json:"code"`
	DeviceID      string `json:"device_id,omitempty"`
	DeviceName    string `json:"device_name,omitempty"`
	OS            string `json:"os,omitempty"`
	DefaultClient string `json:"default_client,omitempty"`
}

// PairClaimResponse returns the newly minted device record and raw bearer token over the encrypted response channel.
type PairClaimResponse struct {
	Device DeviceView `json:"device"`
	Token  string     `json:"token"`
}

type pairingSlot struct {
	canonical  string
	display    string
	expiresAt  time.Time
	failCount  int
}

// PairingManager manages single-use, time-limited pairing codes strictly in memory.
type PairingManager struct {
	mu    sync.Mutex
	slots map[string]*pairingSlot
}

// NewPairingManager constructs an empty in-memory pairing manager.
func NewPairingManager() *PairingManager {
	return &PairingManager{slots: make(map[string]*pairingSlot)}
}

// PubKeyFingerprint formats the first 8 SHA-256 bytes of pub as xxxx:xxxx:xxxx:xxxx.
func PubKeyFingerprint(pub *ecdh.PublicKey) string {
	if pub == nil {
		return ""
	}
	sum := sha256.Sum256(pub.Bytes())
	return fmt.Sprintf("%02x%02x:%02x%02x:%02x%02x:%02x%02x",
		sum[0], sum[1], sum[2], sum[3], sum[4], sum[5], sum[6], sum[7])
}

// Create generates a random unambiguous 8-character XXXX-XXXX pairing code valid for ttl.
func (m *PairingManager) Create(ttl time.Duration, now time.Time) (displayCode string, expiresAt time.Time, err error) {
	if ttl <= 0 {
		ttl = defaultPairTTL
	}
	raw := make([]byte, 8)
	for i := range raw {
		var rnd [1]byte
		if _, err := rand.Read(rnd[:]); err != nil {
			return "", time.Time{}, err
		}
		raw[i] = pairAlphabet[int(rnd[0])%len(pairAlphabet)]
	}
	canonical := string(raw)
	display := canonical[:4] + "-" + canonical[4:]
	expiresAt = now.Add(ttl).UTC()

	m.mu.Lock()
	m.sweepLocked(now)
	m.slots[canonical] = &pairingSlot{
		canonical: canonical,
		display:   display,
		expiresAt: expiresAt,
	}
	m.mu.Unlock()
	return display, expiresAt, nil
}

// RegisterExplicit registers a caller-chosen pairing code (minimum 6 normalized alphanumeric chars).
func (m *PairingManager) RegisterExplicit(code string, ttl time.Duration, now time.Time) (displayCode string, expiresAt time.Time, err error) {
	canonical := normalizePairingCode(code)
	if len(canonical) < 6 {
		return "", time.Time{}, fmt.Errorf("pairing code must contain at least 6 alphanumeric characters")
	}
	if ttl <= 0 {
		ttl = defaultPairTTL
	}
	display := strings.TrimSpace(code)
	if display == "" {
		display = canonical
	}
	expiresAt = now.Add(ttl).UTC()

	m.mu.Lock()
	m.sweepLocked(now)
	m.slots[canonical] = &pairingSlot{
		canonical: canonical,
		display:   display,
		expiresAt: expiresAt,
	}
	m.mu.Unlock()
	return display, expiresAt, nil
}

// Claim atomically validates and consumes a pairing code. Too many wrong guesses invalidate active codes.
func (m *PairingManager) Claim(code string, now time.Time) bool {
	cand := normalizePairingCode(code)
	if cand == "" {
		return false
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	m.sweepLocked(now)
	var matchedKey string
	for k, slot := range m.slots {
		if len(k) == len(cand) && subtle.ConstantTimeCompare([]byte(k), []byte(cand)) == 1 && !now.After(slot.expiresAt) {
			matchedKey = k
		}
	}
	if matchedKey != "" {
		delete(m.slots, matchedKey)
		return true
	}

	for k, slot := range m.slots {
		slot.failCount++
		if slot.failCount >= maxPairFailGuesses {
			delete(m.slots, k)
		}
	}
	return false
}

func (m *PairingManager) sweepLocked(now time.Time) {
	for k, slot := range m.slots {
		if now.After(slot.expiresAt) {
			delete(m.slots, k)
		}
	}
}

func normalizePairingCode(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, "-", "")
	s = strings.ReplaceAll(s, " ", "")
	return s
}

// PubKeyInfo returns the server's public key and visual fingerprint.
func (s *Server) PubKeyInfo() PubKeyInfo {
	pub := s.serverPriv.PublicKey()
	return PubKeyInfo{
		ProtocolVersion: crypto.ProtocolVersion,
		ServerPubKey:    crypto.EncodePublicKey(pub),
		Fingerprint:     PubKeyFingerprint(pub),
	}
}

// IssueBootstrapPairing issues an initial random pairing code valid for ttl.
func (s *Server) IssueBootstrapPairing(ttl time.Duration) (string, time.Time, error) {
	return s.pairing.Create(ttl, s.now())
}

// SetExplicitPairingCode registers an operator-supplied pairing code (e.g. via --pair-code).
func (s *Server) SetExplicitPairingCode(code string, ttl time.Duration) (string, time.Time, error) {
	return s.pairing.RegisterExplicit(code, ttl, s.now())
}

func (s *Server) opPairCreate(body json.RawMessage) (PairCreateResponse, error) {
	var in PairCreateRequest
	if err := decodeBody(body, &in); err != nil {
		return PairCreateResponse{}, err
	}
	ttl := defaultPairTTL
	if in.TTLSeconds > 0 {
		ttl = time.Duration(in.TTLSeconds) * time.Second
		if ttl > 24*time.Hour {
			ttl = 24 * time.Hour
		}
	}
	code, exp, err := s.pairing.Create(ttl, s.now())
	if err != nil {
		return PairCreateResponse{}, err
	}
	return PairCreateResponse{
		Code:        code,
		ExpiresAt:   exp,
		Fingerprint: PubKeyFingerprint(s.serverPriv.PublicKey()),
	}, nil
}

func (s *Server) opPairClaim(ctx context.Context, body json.RawMessage) (PairClaimResponse, error) {
	var in PairClaimRequest
	if err := decodeBody(body, &in); err != nil {
		return PairClaimResponse{}, err
	}
	if !s.pairing.Claim(in.Code, s.now()) {
		return PairClaimResponse{}, fmt.Errorf("invalid or expired pairing code")
	}

	devs, err := s.store.ListDevices(ctx)
	if err != nil {
		return PairClaimResponse{}, err
	}
	used := make(map[string]struct{}, len(devs))
	for _, d := range devs {
		used[d.ID] = struct{}{}
	}

	baseSlug := sanitizeDeviceSlug(in.DeviceID)
	if baseSlug == "" {
		baseSlug = sanitizeDeviceSlug(in.DeviceName)
	}
	if baseSlug == "" {
		baseSlug = "device"
	}
	devID := pickUniqueDeviceID(baseSlug, used)

	name := strings.TrimSpace(in.DeviceName)
	if name == "" {
		name = devID
	}
	osName := strings.TrimSpace(in.OS)
	if osName == "" {
		osName = "unknown"
	}
	clientName := strings.TrimSpace(in.DefaultClient)
	if clientName == "" {
		clientName = "mixed"
	}

	dev, tok, err := s.store.CreateDeviceToken(ctx, devID, name, osName, clientName)
	if err != nil {
		return PairClaimResponse{}, err
	}
	return PairClaimResponse{
		Device: toDeviceView(dev),
		Token:  tok,
	}, nil
}

func sanitizeDeviceSlug(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "" {
		return ""
	}
	var b strings.Builder
	prevDash := false
	for _, r := range raw {
		isAlnum := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		if isAlnum {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
		if b.Len() >= 28 {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

func pickUniqueDeviceID(base string, used map[string]struct{}) string {
	if _, ok := used[base]; !ok {
		return base
	}
	for i := 2; i <= 99; i++ {
		cand := fmt.Sprintf("%s-%d", base, i)
		if _, ok := used[cand]; !ok {
			return cand
		}
	}
	var buf [4]byte
	_, _ = rand.Read(buf[:])
	return fmt.Sprintf("%s-%x", base, binary.BigEndian.Uint32(buf[:]))
}
