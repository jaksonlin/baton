package updater

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"baton/internal/crypto"
	"baton/internal/rpc"
	"baton/internal/store"
)

func setupTestServerAndClient(t *testing.T, releasesDir string, readOnly bool) (*rpc.Server, *rpc.Client) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "srv.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	_, tok, err := st.CreateDeviceToken(ctx, "dev-1", "Test PC", runtime.GOOS, "antigravity")
	if err != nil {
		t.Fatal(err)
	}
	priv, err := crypto.LoadOrCreateServerKey(filepath.Join(t.TempDir(), "server.key"))
	if err != nil {
		t.Fatal(err)
	}
	srv := rpc.NewServer(st, priv, nil, nil)
	srv.SetReleasesDir(releasesDir)

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	client, err := rpc.NewClient(ts.URL, crypto.EncodePublicKey(priv.PublicKey()), tok, &http.Client{})
	if err != nil {
		t.Fatal(err)
	}
	client.SetReadOnly(readOnly)
	return srv, client
}

func TestEndToEndMultiChunkEncryptedUpdateAndAntiLoop(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	relDir := t.TempDir()
	// > 2.2 MiB synthetic payload spans 3 chunks (> 2 * MaxUpdateChunkBytes).
	payload := bytes.Repeat([]byte("BATON-RELEASE-CHUNK-0123456789ABCDEF"), 68000)

	var matchingFile string
	target := TargetName("baton", runtime.GOOS, runtime.GOARCH)
	for fn, tg := range KnownReleaseFiles {
		if tg == target {
			matchingFile = fn
			break
		}
	}
	if matchingFile == "" {
		// Fall back to known file if test runs on an uncommon GOARCH.
		matchingFile = "baton-windows-amd64.exe"
		target = "baton-windows-amd64"
	}
	if err := os.WriteFile(filepath.Join(relDir, matchingFile), payload, 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := GenerateManifest(relDir, "20261206-v2", "Support client auto-update")
	if err != nil {
		t.Fatalf("GenerateManifest: %v", err)
	}
	wantArt := m.Artifacts[target]

	// Read-only clients MUST be allowed to check & download updates over encrypted RPC.
	_, roClient := setupTestServerAndClient(t, relDir, true)
	gzChunk, err := roClient.FetchUpdateChunk(ctx, rpc.UpdateChunkRequest{
		Target:     target,
		Offset:     0,
		Limit:      rpc.DefaultUpdateChunkBytes,
		AcceptGzip: true,
	})
	if err != nil || gzChunk.Encoding != "gzip" || gzChunk.RawLen != rpc.DefaultUpdateChunkBytes || len(gzChunk.Data) >= gzChunk.RawLen {
		t.Fatalf("expected compressed gzip chunk smaller than %d bytes, got enc=%q raw=%d wire=%d err=%v",
			rpc.DefaultUpdateChunkBytes, gzChunk.Encoding, gzChunk.RawLen, len(gzChunk.Data), err)
	}
	rawChunk, err := roClient.FetchUpdateChunk(ctx, rpc.UpdateChunkRequest{
		Target:     target,
		Offset:     0,
		Limit:      rpc.DefaultUpdateChunkBytes,
		AcceptGzip: false,
	})
	if err != nil || rawChunk.Encoding != "" || len(rawChunk.Data) != rpc.DefaultUpdateChunkBytes {
		t.Fatalf("expected legacy raw chunk when AcceptGzip=false, got enc=%q len=%d err=%v",
			rawChunk.Encoding, len(rawChunk.Data), err)
	}

	checkResp, err := roClient.CheckUpdate(ctx)
	if err != nil {
		t.Fatalf("CheckUpdate (readOnly=true): %v", err)
	}
	if !checkResp.Available || checkResp.Version != "20261206-v2" {
		t.Fatalf("unexpected CheckUpdate response: %+v", checkResp)
	}

	res := Evaluate(checkResp, "20261205-v1", "different-sha", target)
	if !res.Available || res.LatestVersion != "20261206-v2" || res.Notes != "Support client auto-update" {
		t.Fatalf("expected upgrade available, got %+v", res)
	}

	destDir := t.TempDir()
	targetBin := filepath.Join(destDir, matchingFile)
	if err := os.WriteFile(targetBin, []byte("old-binary-bytes"), 0o755); err != nil {
		t.Fatal(err)
	}

	var lastDone int64
	tmpPath, err := DownloadToTemp(ctx, roClient, res.Artifact, destDir, func(done, total int64) {
		lastDone = done
	})
	if err != nil {
		t.Fatalf("DownloadToTemp: %v", err)
	}
	if lastDone != int64(len(payload)) {
		t.Fatalf("progress done=%d, want %d", lastDone, len(payload))
	}
	if err := ReplaceBinary(tmpPath, targetBin); err != nil {
		t.Fatalf("ReplaceBinary: %v", err)
	}

	gotBytes, err := os.ReadFile(targetBin)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotBytes, payload) {
		t.Fatalf("replaced binary mismatch (len=%d vs %d)", len(gotBytes), len(payload))
	}
	newSHA, _, err := FileSHA256(targetBin)
	if err != nil {
		t.Fatal(err)
	}
	if newSHA != wantArt.SHA256 {
		t.Fatalf("SHA mismatch: got %s, want %s", newSHA, wantArt.SHA256)
	}

	// Anti-loop guard: matching SHA-256 or matching version must NOT re-prompt.
	if evSHA := Evaluate(checkResp, "dev", newSHA, target); evSHA.Available {
		t.Fatalf("same SHA-256 should not trigger update: %+v", evSHA)
	}
	if evVer := Evaluate(checkResp, "20261206-v2", "other-sha", target); evVer.Available {
		t.Fatalf("same version should not trigger update: %+v", evVer)
	}

	// CleanupOldBinary should delete .old files without error.
	if _, err := os.Stat(targetBin + ".old"); err == nil {
		CleanupOldBinary(targetBin)
		if _, err2 := os.Stat(targetBin + ".old"); !os.IsNotExist(err2) {
			t.Fatalf("expected .old file removed, stat err=%v", err2)
		}
	} else {
		oldDummy := targetBin + ".old"
		_ = os.WriteFile(oldDummy, []byte("old"), 0o644)
		CleanupOldBinary(targetBin)
		if _, err2 := os.Stat(oldDummy); !os.IsNotExist(err2) {
			t.Fatalf("expected .old file removed, stat err=%v", err2)
		}
	}
}

func TestUpdateRejectsCorruptSHAAndPathTraversal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// 1. Corrupt binary bytes with stale manifest SHA256 must fail before replacing binary.
	relDir := t.TempDir()
	binFile := filepath.Join(relDir, "baton-linux-amd64")
	if err := os.WriteFile(binFile, []byte("legit-release-v2"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := GenerateManifest(relDir, "v2", "")
	if err != nil {
		t.Fatal(err)
	}
	// Replace disk bytes with same length so size matches, but SHA-256 differs from manifest.json.
	if err := os.WriteFile(binFile, []byte("tamper-bytes-v2!"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, client := setupTestServerAndClient(t, relDir, false)
	checkResp, err := client.CheckUpdate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	destDir := t.TempDir()
	_, dlErr := DownloadToTemp(ctx, client, m.Artifacts["baton-linux-amd64"], destDir, nil)
	if dlErr == nil || !strings.Contains(dlErr.Error(), "SHA-256 mismatch") {
		t.Fatalf("expected SHA-256 mismatch error, got %v", dlErr)
	}
	if checkResp.Version != "v2" {
		t.Fatalf("unexpected version %s", checkResp.Version)
	}

	// 2. Path traversal in manifest.json must be rejected by server.
	travDir := t.TempDir()
	secretFile := filepath.Join(filepath.Dir(travDir), "secret.key")
	_ = os.WriteFile(secretFile, []byte("TOP-SECRET"), 0o600)
	badManifest := rpc.ReleaseManifest{
		Version: "evil",
		Artifacts: map[string]rpc.ReleaseArtifact{
			"baton-linux-amd64": {
				Target:   "baton-linux-amd64",
				Filename: "../" + filepath.Base(secretFile),
				Version:  "evil",
				SHA256:   "0000",
				Size:     10,
			},
		},
	}
	raw, _ := json.Marshal(badManifest)
	_ = os.WriteFile(filepath.Join(travDir, "manifest.json"), raw, 0o644)

	_, travClient := setupTestServerAndClient(t, travDir, true)
	if _, err := travClient.CheckUpdate(ctx); err == nil || !strings.Contains(err.Error(), "invalid release artifact filename") {
		t.Fatalf("expected path traversal rejection on CheckUpdate, got %v", err)
	}
	if _, err := travClient.FetchUpdateChunk(ctx, rpc.UpdateChunkRequest{Target: "baton-linux-amd64"}); err == nil {
		t.Fatal("expected path traversal rejection on FetchUpdateChunk")
	}

	// 3. Unconfigured releasesDir returns Available=false cleanly.
	_, emptyClient := setupTestServerAndClient(t, "", true)
	emptyResp, err := emptyClient.CheckUpdate(ctx)
	if err != nil || emptyResp.Available {
		t.Fatalf("expected clean empty update response, got resp=%+v err=%v", emptyResp, err)
	}
}

type flakyChunkBackend struct {
	rpc.Backend
	failuresLeft atomic.Int32
}

func (f *flakyChunkBackend) FetchUpdateChunk(ctx context.Context, req rpc.UpdateChunkRequest) (rpc.UpdateChunkResponse, error) {
	if req.Offset > 0 && f.failuresLeft.Add(-1) >= 0 {
		return rpc.UpdateChunkResponse{}, context.DeadlineExceeded
	}
	return f.Backend.FetchUpdateChunk(ctx, req)
}

func TestDownloadRetriesTransientChunkFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	relDir := t.TempDir()
	// > 400 KiB spans multiple 256 KiB chunks so offset > 0 triggers flaky failures.
	payload := bytes.Repeat([]byte("RETRY-CHUNK-PAYLOAD-0123456789ABCDEF"), 13000)
	if err := os.WriteFile(filepath.Join(relDir, "baton-linux-amd64"), payload, 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := GenerateManifest(relDir, "v-retry", "")
	if err != nil {
		t.Fatal(err)
	}
	_, client := setupTestServerAndClient(t, relDir, true)
	fb := &flakyChunkBackend{Backend: client}
	fb.failuresLeft.Store(2)

	destDir := t.TempDir()
	tmpPath, err := DownloadToTemp(ctx, fb, m.Artifacts["baton-linux-amd64"], destDir, nil)
	if err != nil {
		t.Fatalf("DownloadToTemp should succeed after transient chunk retries: %v", err)
	}
	defer os.Remove(tmpPath)

	got, err := os.ReadFile(tmpPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("recovered payload mismatch: len=%d want=%d", len(got), len(payload))
	}
}

func TestEvaluatePreventsDowngrade(t *testing.T) {
	t.Parallel()

	const target = "baton-tray-windows-amd64"
	makeManifest := func(ver string) rpc.UpdateCheckResponse {
		return rpc.UpdateCheckResponse{
			Available:   true,
			Version:     ver,
			Notes:       "release notes",
			PublishedAt: "2026-12-07T00:00:00Z",
			Artifacts: map[string]rpc.ReleaseArtifact{
				target: {
					Target:  target,
					Version: ver,
					SHA256:  "server-sha256",
					Size:    1024,
				},
			},
		}
	}

	cases := []struct {
		name      string
		current   string
		latest    string
		wantAvail bool
	}{
		{
			name:      "local newer date than server prevents downgrade",
			current:   "20261213-8f66e6b",
			latest:    "20261207-663bc44",
			wantAvail: false,
		},
		{
			name:      "local older date than server offers upgrade",
			current:   "20261207-663bc44",
			latest:    "20261213-8f66e6b",
			wantAvail: true,
		},
		{
			name:      "same date newer numeric rev prevents downgrade",
			current:   "20261206-v2",
			latest:    "20261206-v1",
			wantAvail: false,
		},
		{
			name:      "same date older numeric rev offers upgrade",
			current:   "20261206-v1",
			latest:    "20261206-v2",
			wantAvail: true,
		},
		{
			name:      "same date different git hashes allows hotfix upgrade",
			current:   "20261213-8f66e6b",
			latest:    "20261213-9a1b2c3",
			wantAvail: true,
		},
		{
			name:      "local newer semver prevents downgrade",
			current:   "v0.6.0",
			latest:    "v0.5.9",
			wantAvail: false,
		},
		{
			name:      "final semver newer than prerelease prevents downgrade",
			current:   "v0.5.0",
			latest:    "v0.5.0-rc1",
			wantAvail: false,
		},
		{
			name:      "local older semver offers upgrade",
			current:   "v0.5.0",
			latest:    "v0.5.1",
			wantAvail: true,
		},
		{
			name:      "prerelease semver older than final offers upgrade",
			current:   "v0.5.0-rc1",
			latest:    "v0.5.0",
			wantAvail: true,
		},
		{
			name:      "dev build with mismatched sha still offers upgrade",
			current:   "dev",
			latest:    "20261207-663bc44",
			wantAvail: true,
		},
		{
			name:      "mismatched schemes do not block scheme migration",
			current:   "v0.5.0",
			latest:    "20261207-663bc44",
			wantAvail: true,
		},
		{
			name:      "9-digit number is not treated as YYYYMMDD",
			current:   "202612130-abc",
			latest:    "20261207-663bc44",
			wantAvail: true,
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ev := Evaluate(makeManifest(tc.latest), tc.current, "local-sha256", target)
			if ev.Available != tc.wantAvail {
				t.Fatalf("Evaluate(%q vs %q).Available = %v, want %v (res=%+v)",
					tc.current, tc.latest, ev.Available, tc.wantAvail, ev)
			}
			if ev.LatestVersion != tc.latest {
				t.Fatalf("LatestVersion = %q, want %q", ev.LatestVersion, tc.latest)
			}
		})
	}
}
