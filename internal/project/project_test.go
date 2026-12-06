package project

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNormalizePathRealWorkspaces(t *testing.T) {
	t.Parallel()

	cases := []struct {
		in   string
		want string
	}{
		{`/home/alan/workspace/omni-base`, "omni-base"},
		{`e:\workspace\omni-base`, "omni-base"},
		{`E:\workspace\omni-base`, "omni-base"},
		{`/home/alan/github/omni-base`, "omni-base"},
		{`/home/alan/workspace/omni-base-kb/scripts/cangqiong_glossary`, "omni-base-kb"},
		{`e:\Vericanon`, "vericanon"},
		{`d:\nvnote`, "nvnote"},
		{`e:\baton`, "baton"},
		{`D:\vvparty`, "vvparty"},
		{`d-dream-eater`, "dream-eater"},
		{`e-workspace-omni-base`, "omni-base"},
		{`C-Users-zhisl-AppData-Roaming-Open-Design-namespaces-release-stable-win-data-projects-vericanon-ui-redesign`, "vericanon-ui-redesign"},
		{`\\wsl.localhost\Ubuntu-26.04\home\alan\workspace\omni-base`, "omni-base"},
		{`/home/alan/workspace`, ""},
		{`C:\Users\zhisl\Documents\deepseek-harness\default-workspace`, ""},
		{`C:\Users\zhisl\.minimax\sessions\mvs_1132a43c43f54ece990a987f5f29c6df\workspace`, ""},
		{`[REDACTED]`, ""},
	}
	for _, tc := range cases {
		if got := NormalizePath(tc.in); got != tc.want {
			t.Errorf("NormalizePath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestFromLocalDirGitConfigAndSubdir(t *testing.T) {
	t.Parallel()

	repoDir := t.TempDir()
	gitDir := filepath.Join(repoDir, ".git")
	subDir := filepath.Join(repoDir, "scripts", "nested")
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := `[core]
	repositoryformatversion = 0
[remote "origin"]
	url = git@git.kingdee.internal:qa/auto-runner.git
`
	if err := os.WriteFile(filepath.Join(gitDir, "config"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	if got := ResolveGitRoot(subDir); got != repoDir {
		t.Fatalf("ResolveGitRoot(%q) = %q, want %q", subDir, got, repoDir)
	}
	// Hostname git.kingdee.internal must NEVER leak into the canonical project slug.
	if got := FromLocalDir(subDir); got != "auto-runner" {
		t.Fatalf("FromLocalDir(%q) = %q, want auto-runner", subDir, got)
	}
}

func TestMatchProjectScopePrefixRollup(t *testing.T) {
	t.Parallel()

	known := map[string]bool{
		"vericanon": true,
		"omni-base": true,
		"baton":     true,
	}
	cases := []struct {
		scope string
		want  string
	}{
		{"project:vericanon", "vericanon"},
		{"project:vericanon-ui-redesign", "vericanon"},
		{"project:vericanon-h2-cognition-surfaces", "vericanon"},
		{"project:nvnote", "nvnote"},
		{"global", ""},
		{"device:alan-desktop", ""},
	}
	for _, tc := range cases {
		if got := MatchProjectScope(tc.scope, known); got != tc.want {
			t.Errorf("MatchProjectScope(%q) = %q, want %q", tc.scope, got, tc.want)
		}
	}
}
