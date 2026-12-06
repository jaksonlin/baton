package collector

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestParseWSLListOutputAndURI(t *testing.T) {
	t.Parallel()

	// Mixed UTF-16LE NULs + docker-desktop infrastructure distros.
	raw := []byte("\xFF\xFEU\x00b\x00u\x00n\x00t\x00u\x00-\x002\x006\x00.\x000\x004\x00\r\x00\n\x00d\x00o\x00c\x00k\x00e\x00r\x00-\x00d\x00e\x00s\x00k\x00t\x00o\x00p\x00\r\x00\n\x00g\x00i\x00t\x00l\x00a\x00b\x00-\x00r\x00u\x00n\x00n\x00e\x00r\x00\r\x00\n\x00")
	got := parseWSLListOutput(raw)
	want := []string{"Ubuntu-26.04", "gitlab-runner"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseWSLListOutput got=%v want=%v", got, want)
	}

	distro, path, ok := ParseWSLRemoteURI("vscode-remote://wsl%2Bubuntu-26.04/home/alan/workspace/omni-base")
	if !ok || distro != "ubuntu-26.04" || path != "/home/alan/workspace/omni-base" {
		t.Fatalf("ParseWSLRemoteURI failed: ok=%v distro=%q path=%q", ok, distro, path)
	}
	if _, _, ok := ParseWSLRemoteURI("file:///e%3A/baton"); ok {
		t.Fatal("file:// URI should not parse as WSL remote URI")
	}

	if d, ok := WSLDistroFromUNC(`\\wsl.localhost\Ubuntu-26.04\home\alan\.cursor\projects`); !ok || d != "Ubuntu-26.04" {
		t.Fatalf("WSLDistroFromUNC failed: ok=%v d=%q", ok, d)
	}
}

func TestReadGitBranchFromHeadFileAndWSLCursorMap(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	repoDir := filepath.Join(root, "repo")
	if err := os.MkdirAll(filepath.Join(repoDir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, ".git", "HEAD"), []byte("ref: refs/heads/feat/wsl-support\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if br := ReadGitBranchFromHeadFile(repoDir); br != "feat/wsl-support" {
		t.Fatalf("expected branch feat/wsl-support, got %q", br)
	}

	// Verify CollectCursor maps vscode-remote://wsl+... workspace.json cleanly.
	projDir := filepath.Join(root, "projects")
	wsStoreDir := filepath.Join(root, "workspaceStorage")
	if err := os.MkdirAll(filepath.Join(wsStoreDir, "w1"), 0o755); err != nil {
		t.Fatal(err)
	}
	wj, _ := json.Marshal(map[string]string{"folder": "vscode-remote://wsl%2Bubuntu-26.04/home/alan/workspace/omni-base"})
	if err := os.WriteFile(filepath.Join(wsStoreDir, "w1", "workspace.json"), wj, 0o644); err != nil {
		t.Fatal(err)
	}

	sid := "f3161fab-30ab-45a4-84cb-ce68f2beaf1c"
	txFile := filepath.Join(projDir, "home-alan-workspace-omni-base", "agent-transcripts", sid, sid+".jsonl")
	if err := os.MkdirAll(filepath.Dir(txFile), 0o755); err != nil {
		t.Fatal(err)
	}
	lines := `{"role":"user","message":{"content":[{"type":"text","text":"<user_query>\n测试 WSL 采集\n</user_query>"}]}}` + "\n" +
		`{"role":"assistant","message":{"content":[{"type":"text","text":"已完成 WSL 路径解析。"}]}}` + "\n" +
		`{"type":"turn_ended","status":"success"}` + "\n"
	if err := os.WriteFile(txFile, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}

	turns, _, err := CollectCursor(projDir, wsStoreDir, &CursorState{Sessions: map[string]CursorEntry{}}, true)
	if err != nil || len(turns) != 1 {
		t.Fatalf("CollectCursor WSL failed: len=%d err=%v", len(turns), err)
	}
	if turns[0].Workspace != "/home/alan/workspace/omni-base" {
		t.Fatalf("expected linux workspace path, got %q", turns[0].Workspace)
	}
}
