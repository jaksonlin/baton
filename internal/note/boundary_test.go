package note

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestZeroSyncOrServerImports(t *testing.T) {
	t.Parallel()
	forbidden := []string{
		"baton/internal/rpc",
		"baton/internal/syncer",
		"baton/internal/daemon",
		"baton/internal/crypto",
		"baton/internal/store",
		"baton/internal/updater",
		"baton/internal/private",
		"baton/internal/config",
	}

	dirs := []string{
		".",
		filepath.Join("..", "..", "cmd", "baton-note"),
	}
	fset := token.NewFileSet()
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("readdir %q: %v", dir, err)
		}
		for _, ent := range entries {
			if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".go") || strings.HasSuffix(ent.Name(), "_test.go") {
				continue
			}
			full := filepath.Join(dir, ent.Name())
			f, err := parser.ParseFile(fset, full, nil, parser.ImportsOnly)
			if err != nil {
				t.Fatalf("parse %q: %v", full, err)
			}
			for _, imp := range f.Imports {
				p := strings.Trim(imp.Path.Value, `"`)
				for _, bad := range forbidden {
					if p == bad || strings.HasPrefix(p, bad+"/") {
						t.Fatalf("ISOLATION VIOLATION: %s imports forbidden package %q", full, p)
					}
				}
			}
		}
	}
}
