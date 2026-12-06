package rpc

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"

	"baton/internal/crypto"
)

type panicTransport struct {
	t *testing.T
}

func (p panicTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	p.t.Fatalf("SECURITY VIOLATION: read-only client attempted outbound HTTP request %s %s", req.Method, req.URL.String())
	return nil, errors.New("unreachable")
}

func TestEveryRPCOpIsClassifiedInReadOnlyAllowlist(t *testing.T) {
	t.Parallel()

	knownRead := map[string]bool{
		OpBriefingGet: true,
		OpTaskResume:  true,
		OpRecallQuery: true,
		OpOverviewGet: true,
		OpMemoryList:  true,
		OpUpdateCheck: true,
		OpUpdateChunk: true,
	}
	knownWriteOrPreAuth := map[string]bool{
		OpSyncTurns:      true,
		OpCheckpointAdd:  true,
		OpMemoryRemember: true,
		OpForget:         true,
		OpTaskUpdate:     true,
		OpTaskMerge:      true,
		OpMemoryRestore:  true,
		OpDeviceCreate:   true,
		OpDeviceRevoke:   true,
		OpPairClaim:      true,
		OpPairCreate:     true,
	}

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	discovered := make(map[string]string)

	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, ident := range vs.Names {
					if !strings.HasPrefix(ident.Name, "Op") || i >= len(vs.Values) {
						continue
					}
					lit, ok := vs.Values[i].(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						continue
					}
					val, err := strconv.Unquote(lit.Value)
					if err != nil {
						t.Fatal(err)
					}
					discovered[ident.Name] = val
				}
			}
		}
	}

	if len(discovered) != len(knownRead)+len(knownWriteOrPreAuth) {
		t.Fatalf("discovered %d Op constants (%v), expected %d; update read-only classification explicitly",
			len(discovered), discovered, len(knownRead)+len(knownWriteOrPreAuth))
	}
	for constName, opVal := range discovered {
		isRead := knownRead[opVal]
		isWrite := knownWriteOrPreAuth[opVal]
		if isRead == isWrite {
			t.Fatalf("RPC op %s=%q must be in exactly one of knownRead/knownWriteOrPreAuth", constName, opVal)
		}
		if got := IsReadOnlyOp(opVal); got != isRead {
			t.Fatalf("IsReadOnlyOp(%q) = %v, want %v", opVal, got, isRead)
		}
	}
}

func TestReadOnlyClientBlocksAllWritesWithoutNetworkIO(t *testing.T) {
	t.Parallel()

	priv, err := crypto.LoadOrCreateServerKey(t.TempDir() + "/server.key")
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(
		"https://baton.example.invalid",
		crypto.EncodePublicKey(priv.PublicKey()),
		"bt_dev_test_token_value",
		&http.Client{Transport: panicTransport{t: t}},
	)
	if err != nil {
		t.Fatal(err)
	}
	client.SetReadOnly(true)
	if !client.IsReadOnly() {
		t.Fatal("expected IsReadOnly() == true")
	}

	ctx := context.Background()
	writeCalls := []struct {
		name string
		fn   func() error
	}{
		{"SyncTurns", func() error { _, e := client.SyncTurns(ctx, SyncTurnsRequest{}); return e }},
		{"AddCheckpoint", func() error { _, e := client.AddCheckpoint(ctx, CheckpointAddRequest{Summary: "x"}); return e }},
		{"Remember", func() error { _, e := client.Remember(ctx, MemoryRememberRequest{Content: "x"}); return e }},
		{"Forget", func() error { _, e := client.Forget(ctx, ForgetRequest{ID: "x"}); return e }},
		{"UpdateTask", func() error { _, e := client.UpdateTask(ctx, TaskUpdateRequest{ID: "x"}); return e }},
		{"MergeTasks", func() error { _, e := client.MergeTasks(ctx, TaskMergeRequest{SourceID: "a", TargetID: "b"}); return e }},
		{"RestoreMemory", func() error { _, e := client.RestoreMemory(ctx, "x"); return e }},
		{"CreateDevice", func() error { _, e := client.CreateDevice(ctx, DeviceCreateRequest{ID: "x"}); return e }},
		{"RevokeDevice", func() error { _, e := client.RevokeDevice(ctx, "x"); return e }},
		{"CreatePairing", func() error { _, e := client.CreatePairing(ctx, PairCreateRequest{}); return e }},
		{"OpPairClaim", func() error { return client.Call(ctx, OpPairClaim, PairClaimRequest{Code: "123456"}, nil) }},
		{"UnknownOp", func() error { return client.Call(ctx, "future.write", nil, nil) }},
	}

	for _, tc := range writeCalls {
		err := tc.fn()
		if !errors.Is(err, ErrReadOnlyClient) {
			t.Fatalf("%s returned %v, want ErrReadOnlyClient", tc.name, err)
		}
	}
}
