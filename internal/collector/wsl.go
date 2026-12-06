package collector

import (
	"bytes"
	"context"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// DiscoverRunningWSLDistros returns currently running non-infrastructure WSL distro names on Windows.
func DiscoverRunningWSLDistros() []string {
	if runtime.GOOS != "windows" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "wsl.exe", "-l", "--running", "-q")
	hideCmdWindow(cmd)
	cmd.Env = append(os.Environ(), "WSL_UTF8=1")
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	return parseWSLListOutput(out)
}

func parseWSLListOutput(raw []byte) []string {
	// Defensive strip of UTF-8/UTF-16 BOMs and NUL bytes in case older Windows builds emit UTF-16LE.
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	raw = bytes.TrimPrefix(raw, []byte{0xFF, 0xFE})
	raw = bytes.TrimPrefix(raw, []byte{0xFE, 0xFF})
	clean := make([]byte, 0, len(raw))
	for _, b := range raw {
		if b != 0 {
			clean = append(clean, b)
		}
	}

	var distros []string
	for _, line := range strings.Split(string(clean), "\n") {
		name := strings.TrimSpace(strings.TrimRight(line, "\r"))
		if name == "" {
			continue
		}
		lower := strings.ToLower(name)
		if lower == "docker-desktop" || lower == "docker-desktop-data" {
			continue
		}
		distros = append(distros, name)
	}
	return distros
}

// DiscoverWSLIDEPaths discovers existing Antigravity & Cursor directories inside running WSL distros without waking stopped ones.
func DiscoverWSLIDEPaths(distros []string) (agDirs []string, cursorProjDirs []string) {
	for _, distro := range distros {
		homeRoot := filepath.Join(`\\wsl.localhost\`+distro, "home")
		users, err := os.ReadDir(homeRoot)
		if err != nil {
			continue
		}
		for _, u := range users {
			if !u.IsDir() {
				continue
			}
			userHome := filepath.Join(homeRoot, u.Name())
			ag := filepath.Join(userHome, ".gemini", "antigravity")
			if info, err := os.Stat(ag); err == nil && info.IsDir() {
				agDirs = append(agDirs, ag)
			}
			cur := filepath.Join(userHome, ".cursor", "projects")
			if info, err := os.Stat(cur); err == nil && info.IsDir() {
				cursorProjDirs = append(cursorProjDirs, cur)
			}
		}
	}
	return agDirs, cursorProjDirs
}

// ParseWSLRemoteURI parses vscode-remote://wsl+distro/path URIs from Cursor workspace.json.
func ParseWSLRemoteURI(uri string) (distro, linuxPath string, ok bool) {
	uri = strings.TrimSpace(uri)
	if !strings.HasPrefix(uri, "vscode-remote://") {
		return "", "", false
	}
	rest := strings.TrimPrefix(uri, "vscode-remote://")
	slash := strings.IndexByte(rest, '/')
	if slash <= 0 {
		return "", "", false
	}
	rawHost, rawPath := rest[:slash], rest[slash:]
	host, err := url.PathUnescape(rawHost)
	if err != nil {
		host = rawHost
	}
	if !strings.HasPrefix(strings.ToLower(host), "wsl+") {
		return "", "", false
	}
	distro = strings.TrimSpace(host[4:])
	if pathUnescaped, err := url.PathUnescape(rawPath); err == nil {
		linuxPath = pathUnescaped
	} else {
		linuxPath = rawPath
	}
	if distro == "" || linuxPath == "" {
		return "", "", false
	}
	return distro, linuxPath, true
}

// IsWSLUNCPath reports whether p points into Windows' \\wsl.localhost\ or \\wsl$\ filesystem bridge.
func IsWSLUNCPath(p string) bool {
	lower := strings.ToLower(strings.TrimSpace(p))
	return strings.HasPrefix(lower, `\\wsl.localhost\`) ||
		strings.HasPrefix(lower, `\\wsl$\`) ||
		strings.HasPrefix(lower, `//wsl.localhost/`)
}

// WSLDistroFromUNC extracts the distro name from a \\wsl.localhost\<distro>\... path.
func WSLDistroFromUNC(p string) (string, bool) {
	norm := strings.ReplaceAll(strings.TrimSpace(p), "/", `\`)
	lower := strings.ToLower(norm)
	var rest string
	switch {
	case strings.HasPrefix(lower, `\\wsl.localhost\`):
		rest = norm[len(`\\wsl.localhost\`):]
	case strings.HasPrefix(lower, `\\wsl$\`):
		rest = norm[len(`\\wsl$\`):]
	default:
		return "", false
	}
	distro, _, _ := strings.Cut(rest, `\`)
	distro = strings.TrimSpace(distro)
	if distro == "" {
		return "", false
	}
	return distro, true
}

// ReadGitBranchFromHeadFile reads .git/HEAD directly without invoking git.exe over 9P UNC mounts.
func ReadGitBranchFromHeadFile(dir string) string {
	if strings.TrimSpace(dir) == "" {
		return ""
	}
	f, err := os.Open(filepath.Join(dir, ".git", "HEAD"))
	if err != nil {
		return ""
	}
	defer f.Close()

	var buf [256]byte
	n, _ := f.Read(buf[:])
	line := strings.TrimSpace(string(buf[:n]))
	if strings.HasPrefix(line, "ref: refs/heads/") {
		return strings.TrimSpace(strings.TrimPrefix(line, "ref: refs/heads/"))
	}
	return ""
}
