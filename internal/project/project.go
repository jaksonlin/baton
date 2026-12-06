package project

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
)

var (
	containerSegments = map[string]bool{
		"workspace":  true,
		"workspaces": true,
		"github":     true,
		"repos":      true,
		"repo":       true,
		"projects":   true,
		"project":    true,
		"code":       true,
		"dev":        true,
		"work":       true,
		"src":        true,
	}
	genericSkipSegments = map[string]bool{
		"workspace":         true,
		"workspaces":        true,
		"default-workspace": true,
		"github":            true,
		"repos":             true,
		"repo":              true,
		"projects":          true,
		"project":           true,
		"home":              true,
		"users":             true,
		"tmp":               true,
		"temp":              true,
		"root":              true,
	}
	genericSubdirs = map[string]bool{
		"scripts":  true,
		"script":   true,
		"src":      true,
		"docs":     true,
		"doc":      true,
		"web":      true,
		"cmd":      true,
		"internal": true,
		"pkg":      true,
		"tests":    true,
		"test":     true,
	}
)

// NormalizeProjectName canonicalizes a raw task.project or memory scope suffix into a compact slug.
func NormalizeProjectName(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if len(s) > 8 && strings.EqualFold(s[:8], "project:") {
		s = strings.TrimSpace(s[8:])
	}
	if strings.ContainsAny(s, `/\`) {
		return NormalizePath(s)
	}
	s = stripEncodedSlugPrefixes(s)
	if genericSkipSegments[strings.ToLower(s)] {
		return ""
	}
	return cleanSlug(s)
}

// NormalizePath derives a canonical project slug from cross-OS / cross-IDE workspace strings.
func NormalizePath(workspace string) string {
	s := strings.TrimSpace(workspace)
	if s == "" || s == "[REDACTED]" {
		return ""
	}
	norm := strings.ReplaceAll(s, `\`, `/`)
	lower := strings.ToLower(norm)

	// Ephemeral scratch directories do not belong to a stable project.
	if strings.Contains(lower, "/.minimax/sessions/") || strings.Contains(lower, "/deepseek-harness/default-workspace") {
		return ""
	}

	// Encoded single-segment Cursor workspace folder names (without slashes).
	if !strings.Contains(norm, "/") {
		return NormalizeProjectName(norm)
	}

	// Strip WSL UNC prefixes (//wsl.localhost/<distro>/... or //wsl$/<distro>/...).
	if strings.HasPrefix(lower, "//wsl.localhost/") {
		norm = stripFirstTwoSegments(strings.TrimPrefix(norm, "//wsl.localhost/"))
	} else if strings.HasPrefix(lower, "//wsl$/") {
		norm = stripFirstTwoSegments(strings.TrimPrefix(norm, "//wsl$/"))
	}

	parts := splitNonEmpty(norm, '/')
	if len(parts) == 0 {
		return ""
	}
	// Drop Windows drive letter segment like "e:" or "C:".
	if len(parts[0]) == 2 && parts[0][1] == ':' {
		parts = parts[1:]
	}
	if len(parts) == 0 {
		return ""
	}

	// Drop OS home prefix: /home/<user>/... or /Users/<user>/...
	if len(parts) >= 2 && (strings.EqualFold(parts[0], "home") || strings.EqualFold(parts[0], "users")) {
		parts = parts[2:]
	}
	if len(parts) == 0 {
		return ""
	}

	// Prefer the repository segment right after a known workspace container:
	// e.g. /home/alan/workspace/omni-base-kb/scripts/foo -> omni-base-kb.
	for i := len(parts) - 2; i >= 0; i-- {
		seg := strings.ToLower(parts[i])
		if containerSegments[seg] {
			cand := parts[i+1]
			if !genericSkipSegments[strings.ToLower(cand)] {
				return cleanSlug(cand)
			}
		}
	}

	// Walk back past generic subdirectories (e.g. .../myproj/scripts -> myproj).
	for i := len(parts) - 1; i >= 0; i-- {
		seg := strings.ToLower(parts[i])
		if i > 0 && genericSubdirs[seg] {
			continue
		}
		if genericSkipSegments[seg] {
			return ""
		}
		return cleanSlug(parts[i])
	}
	return ""
}

// ResolveGitRoot climbs up to 6 parent directories from dir to find the enclosing .git directory.
// It avoids UNC/WSL network mounts so collection never stalls.
func ResolveGitRoot(dir string) string {
	s := strings.TrimSpace(dir)
	if s == "" {
		return ""
	}
	normLower := strings.ToLower(strings.ReplaceAll(s, `\`, `/`))
	if strings.HasPrefix(normLower, "//wsl") || strings.HasPrefix(normLower, `\\`) {
		return ""
	}
	cur := filepath.Clean(s)
	for depth := 0; depth < 6; depth++ {
		gitPath := filepath.Join(cur, ".git")
		if _, err := os.Stat(gitPath); err == nil {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur || parent == "" {
			break
		}
		cur = parent
	}
	return ""
}

// FromLocalDir returns a canonical project slug from the enclosing git origin remote or normalized path.
func FromLocalDir(dir string) string {
	if root := ResolveGitRoot(dir); root != "" {
		if repo := repoNameFromGitConfig(filepath.Join(root, ".git", "config")); repo != "" {
			return repo
		}
		if slug := NormalizePath(root); slug != "" {
			return slug
		}
	}
	return NormalizePath(dir)
}

// MatchProjectScope resolves a memory's scope (e.g. "project:vericanon-ui-redesign") against knownProjects,
// collapsing sub-feature suffixes onto the canonical parent project when a known prefix matches.
func MatchProjectScope(scope string, knownProjects map[string]bool) string {
	trimmed := strings.TrimSpace(scope)
	if len(trimmed) <= 8 || !strings.EqualFold(trimmed[:8], "project:") {
		return ""
	}
	raw := NormalizeProjectName(trimmed[8:])
	if raw == "" {
		return ""
	}
	if knownProjects[raw] {
		return raw
	}
	best := ""
	for cand := range knownProjects {
		if cand == "" || cand == "general" {
			continue
		}
		if strings.HasPrefix(raw, cand+"-") && len(cand) > len(best) {
			best = cand
		}
	}
	if best != "" {
		return best
	}
	return raw
}

func repoNameFromGitConfig(cfgPath string) string {
	f, err := os.Open(cfgPath)
	if err != nil {
		return ""
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	inOrigin := false
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			inOrigin = strings.EqualFold(line, `[remote "origin"]`)
			continue
		}
		if !inOrigin {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok && strings.EqualFold(strings.TrimSpace(k), "url") {
			return repoNameFromURL(strings.TrimSpace(v))
		}
	}
	return ""
}

func repoNameFromURL(rawURL string) string {
	u := strings.TrimSpace(rawURL)
	if u == "" {
		return ""
	}
	if idx := strings.IndexAny(u, "?#"); idx >= 0 {
		u = u[:idx]
	}
	u = strings.ReplaceAll(u, `\`, `/`)
	u = strings.TrimRight(u, `/`)
	if colon := strings.LastIndexByte(u, ':'); colon >= 0 && !strings.Contains(u[colon:], "://") {
		if !strings.Contains(u[:colon], "/") {
			u = u[colon+1:]
		}
	}
	if slash := strings.LastIndexByte(u, '/'); slash >= 0 {
		u = u[slash+1:]
	}
	u = strings.TrimSuffix(u, ".git")
	return cleanSlug(u)
}

func stripEncodedSlugPrefixes(s string) string {
	lower := strings.ToLower(s)
	if idx := strings.LastIndex(lower, "-projects-"); idx >= 0 {
		return s[idx+len("-projects-"):]
	}
	// Cursor Windows root slug like "d-dream-eater" or "e-workspace-omni-base".
	if len(s) > 2 && ((s[0] >= 'a' && s[0] <= 'z') || (s[0] >= 'A' && s[0] <= 'Z')) && s[1] == '-' {
		rest := s[2:]
		restLower := strings.ToLower(rest)
		if strings.HasPrefix(restLower, "users-") {
			for _, sep := range []string{"-workspace-", "-workspaces-", "-github-", "-repos-", "-repo-", "-projects-"} {
				if idx := strings.LastIndex(restLower, sep); idx >= 0 {
					return rest[idx+len(sep):]
				}
			}
		}
		for _, prefix := range []string{"workspace-", "workspaces-", "github-", "repos-", "projects-"} {
			if strings.HasPrefix(restLower, prefix) && len(rest) > len(prefix) {
				return rest[len(prefix):]
			}
		}
		return rest
	}
	return s
}

func stripFirstTwoSegments(rest string) string {
	// Used after stripping //wsl.localhost/ to drop the <distro> segment.
	idx := strings.IndexByte(rest, '/')
	if idx < 0 {
		return ""
	}
	return rest[idx:]
}

func splitNonEmpty(s string, sep byte) []string {
	raw := strings.Split(s, string(sep))
	out := make([]string, 0, len(raw))
	for _, p := range raw {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func cleanSlug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	b.Grow(len(s))
	prevDash := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '_' || ch == '.' {
			b.WriteByte(ch)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	return strings.Trim(b.String(), "-.")
}
