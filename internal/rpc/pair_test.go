package rpc

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"baton/internal/crypto"
	"baton/internal/store"
)

func TestPairingLifecycleAndSecurityGuards(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	st, err := store.Open(filepath.Join(t.TempDir(), "baton.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	priv, err := crypto.LoadOrCreateServerKey(filepath.Join(t.TempDir(), "server.key"))
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(st, priv, nil, nil)
	now := time.Now().UTC()
	srv.now = func() time.Time { return now }

	httpSrv := httptest.NewServer(srv.Handler())
	defer httpSrv.Close()

	// 1. Pubkey discovery matches server public key & fingerprint.
	pkInfo, err := FetchServerPubKey(ctx, httpSrv.URL, httpSrv.Client())
	if err != nil {
		t.Fatalf("FetchServerPubKey failed: %v", err)
	}
	wantPub := crypto.EncodePublicKey(priv.PublicKey())
	if pkInfo.ServerPubKey != wantPub || pkInfo.Fingerprint != PubKeyFingerprint(priv.PublicKey()) {
		t.Fatalf("unexpected pubkey info: %+v", pkInfo)
	}

	// 2. Invite URI round-trip.
	code, _, err := srv.IssueBootstrapPairing(10 * time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	uri := BuildPairURI(httpSrv.URL, pkInfo.ServerPubKey, code)
	gotURL, gotPub, gotCode, err := ParsePairURI(uri)
	if err != nil || gotURL != httpSrv.URL || gotPub != pkInfo.ServerPubKey || gotCode != code {
		t.Fatalf("ParsePairURI mismatch: url=%q pub=%q code=%q err=%v", gotURL, gotPub, gotCode, err)
	}

	// 3. Wrong code is rejected and 5 wrong guesses lock out the active code.
	for i := 0; i < 5; i++ {
		_, err := ClaimPairing(ctx, httpSrv.URL, pkInfo.ServerPubKey, PairClaimRequest{
			Code: "WRONG-CODE",
		}, httpSrv.Client())
		if err == nil {
			t.Fatal("expected error for wrong pairing code")
		}
	}
	if _, err := ClaimPairing(ctx, httpSrv.URL, pkInfo.ServerPubKey, PairClaimRequest{
		Code: code,
	}, httpSrv.Client()); err == nil {
		t.Fatal("expected locked-out code after 5 failed guesses")
	}

	// 4. Expired code fails; fresh code succeeds once and mints authenticated token.
	expCode, _, err := srv.IssueBootstrapPairing(30 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(60 * time.Second)
	if _, err := ClaimPairing(ctx, httpSrv.URL, pkInfo.ServerPubKey, PairClaimRequest{Code: expCode}, httpSrv.Client()); err == nil {
		t.Fatal("expected expired pairing code failure")
	}

	freshCode, _, err := srv.IssueBootstrapPairing(10 * time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	// Strip dash and lowercase to verify normalization.
	normalizedGuess := strings.ToLower(strings.ReplaceAll(freshCode, "-", " "))
	claimed, err := ClaimPairing(ctx, httpSrv.URL, pkInfo.ServerPubKey, PairClaimRequest{
		Code:       normalizedGuess,
		DeviceName: "My Laptop!",
		OS:         "windows",
	}, httpSrv.Client())
	if err != nil {
		t.Fatalf("ClaimPairing failed: %v", err)
	}
	if !strings.HasPrefix(claimed.Token, "bt_dev_") || claimed.Device.ID != "my-laptop" {
		t.Fatalf("unexpected claimed response: %+v", claimed)
	}

	// Single-use replay must fail.
	if _, err := ClaimPairing(ctx, httpSrv.URL, pkInfo.ServerPubKey, PairClaimRequest{Code: freshCode}, httpSrv.Client()); err == nil {
		t.Fatal("expected error re-claiming single-use code")
	}

	// 5. Authenticated device mints code for a second device with same hostname -> gets deduplicated slug.
	c1, err := NewClient(httpSrv.URL, pkInfo.ServerPubKey, claimed.Token, httpSrv.Client())
	if err != nil {
		t.Fatal(err)
	}
	invite, err := c1.CreatePairing(ctx, PairCreateRequest{TTLSeconds: 300})
	if err != nil || invite.Code == "" {
		t.Fatalf("CreatePairing failed: %v %+v", err, invite)
	}
	claimed2, err := ClaimPairing(ctx, httpSrv.URL, pkInfo.ServerPubKey, PairClaimRequest{
		Code:       invite.Code,
		DeviceName: "My Laptop!",
		OS:         "darwin",
	}, httpSrv.Client())
	if err != nil {
		t.Fatalf("2nd ClaimPairing failed: %v", err)
	}
	if claimed2.Device.ID != "my-laptop-2" {
		t.Fatalf("expected deduplicated device id my-laptop-2, got %q", claimed2.Device.ID)
	}
}
