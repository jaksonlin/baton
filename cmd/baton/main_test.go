package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"baton/internal/config"
	"baton/internal/crypto"
	"baton/internal/rpc"
	"baton/internal/store"
)

func TestTokenCLILifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "baton.db")

	var out, errBuf bytes.Buffer
	code := run(ctx, []string{"token", "create", "--db", dbPath, "--id", "office-win", "--name", "Office PC", "--os", "windows", "--client", "cursor"}, nil, &out, &errBuf)
	if code != 0 {
		t.Fatalf("token create failed (code=%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "device_id=office-win") || !strings.Contains(out.String(), "token=bt_dev_") {
		t.Fatalf("unexpected token create output: %s", out.String())
	}

	out.Reset()
	errBuf.Reset()
	code = run(ctx, []string{"token", "list", "--db", dbPath}, nil, &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "office-win") || !strings.Contains(out.String(), "active") {
		t.Fatalf("token list failed (code=%d): out=%s err=%s", code, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	code = run(ctx, []string{"token", "revoke", "--db", dbPath, "--id", "office-win"}, nil, &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "revoked device office-win") {
		t.Fatalf("token revoke failed (code=%d): out=%s err=%s", code, out.String(), errBuf.String())
	}

	out.Reset()
	code = run(ctx, []string{"token", "list", "--db", dbPath}, nil, &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "revoked") {
		t.Fatalf("expected revoked status in list, got: %s", out.String())
	}

	// Verify version and planned subcommand exit codes.
	out.Reset()
	if code := run(ctx, []string{"version"}, nil, &out, &errBuf); code != 0 || !strings.Contains(out.String(), "baton ") {
		t.Fatalf("unexpected version output: code=%d out=%s", code, out.String())
	}
	errBuf.Reset()
	if code := run(ctx, []string{"backup"}, nil, &out, &errBuf); code != 2 {
		t.Fatalf("expected exit 2 for unimplemented backup, got %d", code)
	}
}

func TestIngestCLIAndHelp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	var out, errBuf bytes.Buffer
	if code := run(ctx, []string{"help"}, nil, &out, &errBuf); code != 0 || !strings.Contains(out.String(), "ingest") {
		t.Fatalf("expected ingest in baton help, code=%d out=%s", code, out.String())
	}

	tmp := t.TempDir()
	st, err := store.Open(filepath.Join(tmp, "baton.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	priv, err := crypto.LoadOrCreateServerKey(filepath.Join(tmp, "server.key"))
	if err != nil {
		t.Fatal(err)
	}
	_, tok, err := st.CreateDeviceToken(ctx, "cli-test", "CLI Test", "windows", "codex")
	if err != nil {
		t.Fatal(err)
	}
	rpcSrv := httptest.NewServer(rpc.NewServer(st, priv, nil, nil).Handler())
	defer rpcSrv.Close()

	cfgPath := filepath.Join(tmp, "config.toml")
	cfgRaw := fmt.Sprintf("server_url = %q\nserver_pubkey = %q\ndevice_token = %q\nlisten_addr = \"127.0.0.1:0\"\n",
		rpcSrv.URL, crypto.EncodePublicKey(priv.PublicKey()), tok)
	if err := os.WriteFile(cfgPath, []byte(cfgRaw), 0o600); err != nil {
		t.Fatal(err)
	}

	// Flag-driven ingest (with secret redaction).
	out.Reset()
	errBuf.Reset()
	code := run(ctx, []string{
		"ingest",
		"--config", cfgPath,
		"--source", "codex",
		"--session", "cx-1",
		"--turn", "1",
		"--workspace", `E:\baton`,
		"--user", "INGEST_CLI_MARKER token ghp_1234567890abcdef1234567890abcdef1234",
		"--assistant", "INGEST_CLI_MARKER saved",
	}, nil, &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "inserted=1") {
		t.Fatalf("baton ingest flags failed (code=%d): out=%s err=%s", code, out.String(), errBuf.String())
	}

	// Stdin JSON ingest.
	out.Reset()
	errBuf.Reset()
	stdinJSON := strings.NewReader(`{"source_ide":"opencode","session_id":"oc-2","turn_seq":1,"user_text":"STDIN_MARKER hi","assistant_text":"STDIN_MARKER done"}`)
	code = run(ctx, []string{"ingest", "--config", cfgPath, "--stdin"}, stdinJSON, &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "inserted=1") {
		t.Fatalf("baton ingest --stdin failed (code=%d): out=%s err=%s", code, out.String(), errBuf.String())
	}

	hits, err := st.Recall(ctx, store.RecallQuery{Query: "INGEST_CLI_MARKER", Limit: 5})
	if err != nil || len(hits) == 0 {
		t.Fatalf("expected INGEST_CLI_MARKER in store, hits=%d err=%v", len(hits), err)
	}
	for _, h := range hits {
		if strings.Contains(h.Snippet, "ghp_1234567890") {
			t.Fatalf("secret ghp_ token leaked into store snippet: %q", h.Snippet)
		}
	}
}

func TestPairCLIFromServerAndInvite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	tmp := t.TempDir()
	st, err := store.Open(filepath.Join(tmp, "baton.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	priv, err := crypto.LoadOrCreateServerKey(filepath.Join(tmp, "server.key"))
	if err != nil {
		t.Fatal(err)
	}
	srv := rpc.NewServer(st, priv, nil, nil)
	httpSrv := httptest.NewServer(srv.Handler())
	defer httpSrv.Close()

	// 1. Pair using --server + --code (auto-fetches pubkey over /api/v1/pubkey).
	code1, _, err := srv.SetExplicitPairingCode("CUSTOM-99", 0)
	if err != nil {
		t.Fatal(err)
	}
	cfg1 := filepath.Join(tmp, "c1.toml")
	var out, errBuf bytes.Buffer
	exitCode := run(ctx, []string{"pair", "--config", cfg1, "--server", httpSrv.URL, "--code", code1, "--id", "wsl-ubuntu", "--name", "WSL"}, nil, &out, &errBuf)
	if exitCode != 0 || !strings.Contains(out.String(), "paired device_id=wsl-ubuntu") {
		t.Fatalf("baton pair --server/--code failed (exit=%d): out=%s err=%s", exitCode, out.String(), errBuf.String())
	}
	loaded1, err := config.LoadClientConfig(cfg1)
	if err != nil || loaded1.ServerURL != httpSrv.URL || !strings.HasPrefix(loaded1.DeviceToken, "bt_dev_") {
		t.Fatalf("unexpected c1 config: err=%v cfg=%+v", err, loaded1)
	}

	// 2. Pair using --invite URI.
	code2, _, err := srv.SetExplicitPairingCode("INVITE-88", 0)
	if err != nil {
		t.Fatal(err)
	}
	uri := rpc.BuildPairURI(httpSrv.URL, crypto.EncodePublicKey(priv.PublicKey()), code2)
	cfg2 := filepath.Join(tmp, "c2.toml")
	out.Reset()
	errBuf.Reset()
	exitCode = run(ctx, []string{"pair", "--config", cfg2, "--invite", uri, "--name", "Mac Studio"}, nil, &out, &errBuf)
	if exitCode != 0 || !strings.Contains(out.String(), "paired device_id=mac-studio") {
		t.Fatalf("baton pair --invite failed (exit=%d): out=%s err=%s", exitCode, out.String(), errBuf.String())
	}
}

func TestExportAndImportCLIInPrivateMode(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "config.toml")
	privDB := filepath.Join(tmp, "private.db")
	mdPath := filepath.Join(tmp, "notes.md")

	cfgRaw := fmt.Sprintf("mode = %q\nprivate_db_path = %q\nredact_terms = [\"SecretProj\"]\n",
		config.ModeReadOnlyPrivate, privDB)
	if err := os.WriteFile(cfgPath, []byte(cfgRaw), 0o600); err != nil {
		t.Fatal(err)
	}

	seedMD := "# Notes\n- **[decision | global]** Use clean helper in SecretProj\n- Portable test technique\n"
	if err := os.WriteFile(mdPath, []byte(seedMD), 0o600); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	if code := run(ctx, []string{"import", "--config", cfgPath, "--file", mdPath}, nil, &out, &errBuf); code != 0 || !strings.Contains(out.String(), "imported=2") {
		t.Fatalf("baton import failed (code=%d): out=%s err=%s", code, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	exportOutPath := filepath.Join(tmp, "exported.md")
	if code := run(ctx, []string{"export", "--config", cfgPath, "--out", exportOutPath}, nil, &out, &errBuf); code != 0 || !strings.Contains(out.String(), "exported=2") {
		t.Fatalf("baton export failed (code=%d): out=%s err=%s", code, out.String(), errBuf.String())
	}
	b, err := os.ReadFile(exportOutPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "SecretProj") || !strings.Contains(string(b), "Portable test technique") {
		t.Fatalf("unexpected exported file content:\n%s", string(b))
	}
}

func TestReleaseManifestCLIAndHelp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	var out, errBuf bytes.Buffer
	if code := run(ctx, []string{"help"}, nil, &out, &errBuf); code != 0 {
		t.Fatalf("baton help failed: %d %s", code, errBuf.String())
	}
	for _, cmd := range []string{"update", "release"} {
		if !strings.Contains(out.String(), cmd) {
			t.Fatalf("help missing %q:\n%s", cmd, out.String())
		}
	}

	relDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(relDir, "baton-linux-amd64"), []byte("linux-elf-mock"), 0o755)
	_ = os.WriteFile(filepath.Join(relDir, "baton-windows-amd64.exe"), []byte("win-pe-mock"), 0o644)

	out.Reset()
	errBuf.Reset()
	code := run(ctx, []string{"release", "manifest", "--dir", relDir, "--version", "20261206-v3", "--notes", "Auto update"}, nil, &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "targets=2") {
		t.Fatalf("baton release manifest failed (code=%d): out=%s err=%s", code, out.String(), errBuf.String())
	}
	if _, err := os.Stat(filepath.Join(relDir, "manifest.json")); err != nil {
		t.Fatalf("manifest.json missing: %v", err)
	}
}
