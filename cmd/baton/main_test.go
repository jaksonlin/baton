package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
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
