package rpc

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"baton/internal/crypto"
)

// NormalizeServerURL cleans user-supplied server addresses and validates http/https scheme.
func NormalizeServerURL(raw string) (string, error) {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	if s == "" {
		return "", fmt.Errorf("server_url is required")
	}
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || strings.TrimSpace(u.Host) == "" {
		return "", fmt.Errorf("invalid server_url %q (expected http://host:port or https://domain)", raw)
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// FetchServerPubKey retrieves and validates the server's public key from GET /api/v1/pubkey.
func FetchServerPubKey(ctx context.Context, serverURL string, httpClient *http.Client) (PubKeyInfo, error) {
	normURL, err := NormalizeServerURL(serverURL)
	if err != nil {
		return PubKeyInfo{}, err
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, normURL+"/api/v1/pubkey", nil)
	if err != nil {
		return PubKeyInfo{}, err
	}
	res, err := httpClient.Do(req)
	if err != nil {
		return PubKeyInfo{}, fmt.Errorf("connect %s: %w", normURL, err)
	}
	defer res.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<16))
	if err != nil {
		return PubKeyInfo{}, err
	}
	if res.StatusCode != http.StatusOK {
		return PubKeyInfo{}, fmt.Errorf("server /api/v1/pubkey HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(raw)))
	}
	var info PubKeyInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		return PubKeyInfo{}, fmt.Errorf("decode pubkey info: %w", err)
	}
	pub, err := crypto.DecodePublicKey(info.ServerPubKey)
	if err != nil {
		return PubKeyInfo{}, fmt.Errorf("invalid server_pubkey: %w", err)
	}
	info.Fingerprint = PubKeyFingerprint(pub)
	return info, nil
}

// BuildPairURI encodes server URL, pinned public key, and one-time pairing code into a shareable invite string.
func BuildPairURI(serverURL, serverPubKey, code string) string {
	normURL, err := NormalizeServerURL(serverURL)
	if err != nil {
		normURL = strings.TrimRight(strings.TrimSpace(serverURL), "/")
	}
	v := url.Values{}
	v.Set("url", normURL)
	if strings.TrimSpace(serverPubKey) != "" {
		v.Set("pub", strings.TrimSpace(serverPubKey))
	}
	v.Set("code", strings.TrimSpace(code))
	return "baton://pair?" + v.Encode()
}

// ParsePairURI parses a baton://pair?url=...&pub=...&code=... invite string.
func ParsePairURI(raw string) (serverURL, serverPubKey, code string, err error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "baton" || u.Host != "pair" {
		return "", "", "", fmt.Errorf("invalid baton pairing URI")
	}
	q := u.Query()
	serverURL, err = NormalizeServerURL(q.Get("url"))
	if err != nil {
		return "", "", "", fmt.Errorf("pairing URI url: %w", err)
	}
	serverPubKey = strings.TrimSpace(q.Get("pub"))
	if serverPubKey != "" {
		if _, err := crypto.DecodePublicKey(serverPubKey); err != nil {
			return "", "", "", fmt.Errorf("pairing URI pub: %w", err)
		}
	}
	code = strings.TrimSpace(q.Get("code"))
	if code == "" {
		return "", "", "", fmt.Errorf("pairing URI missing code")
	}
	return serverURL, serverPubKey, code, nil
}

// ClaimPairing exchanges a one-time pairing code for a per-device bearer token over full X25519+XChaCha20 encryption.
func ClaimPairing(
	ctx context.Context,
	serverURL, serverPubB64 string,
	req PairClaimRequest,
	httpClient *http.Client,
) (PairClaimResponse, error) {
	normURL, err := NormalizeServerURL(serverURL)
	if err != nil {
		return PairClaimResponse{}, err
	}
	pub, err := crypto.DecodePublicKey(serverPubB64)
	if err != nil {
		return PairClaimResponse{}, err
	}
	var out PairClaimResponse
	err = callEncryptedRPC(ctx, normURL, pub, "", OpPairClaim, req, &out, httpClient, nil)
	return out, err
}

// CreatePairing requests a single-use pairing code from an authenticated Baton server.
func (c *Client) CreatePairing(ctx context.Context, req PairCreateRequest) (PairCreateResponse, error) {
	var out PairCreateResponse
	err := c.Call(ctx, OpPairCreate, req, &out)
	return out, err
}
