package note

import (
	"regexp"
	"sort"
	"strconv"
	"strings"

	"baton/internal/redact"
)

var (
	reWinWSLPath   = regexp.MustCompile(`(?i)(?:\\\\|//)wsl(?:\.localhost|\$)(?:\\|/)+[^\\/\s"'` + "`" + `<>|]+(?:(?:\\|/)+(?:home(?:\\|/)+[^\\/\s"'` + "`" + `<>|]+|root))?`)
	reWinUserPath  = regexp.MustCompile(`(?i)\b[a-z]:[\\/]users[\\/][^\\/\s"'` + "`" + `<>|]+`)
	reUnixUserHome = regexp.MustCompile(`(?:/Users/|/home/)[^/\s"'` + "`" + `<>|]+`)
	reWinDrive     = regexp.MustCompile(`(?i)[a-z]:\\`)
	rePrivateIP    = regexp.MustCompile(`\b(?:10\.\d{1,3}|172\.(?:1[6-9]|2\d|3[01])|192\.168)\.\d{1,3}\.\d{1,3}\b`)
	reInternalHost = regexp.MustCompile(`(?i)\b(?:[a-z0-9-]+\.)+(?:internal|corp|local|lan|intranet)\b`)
	reEmail        = regexp.MustCompile(`\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b`)
	reRawSecret    = regexp.MustCompile(`(?:-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----|\b(?:bt_dev_|sk-(?:proj-|ant-|svcacct-|admin-)?|AIza|gh[pousr]_|github_pat_|AKIA|ASIA|xox[baprs]-|eyJ[A-Za-z0-9_-]{8,}\.))`)
)

// SanitizeForDistill scrubs secrets, custom blacklist terms, OS user/WSL paths, private IPs, and internal hosts.
func SanitizeForDistill(text string, extraTerms []string) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	s := redact.TextWithTerms(text, extraTerms)
	s = reWinWSLPath.ReplaceAllString(s, "<wsl>")
	s = reWinUserPath.ReplaceAllString(s, "<home>")
	s = reUnixUserHome.ReplaceAllString(s, "<home>")
	s = scrubWinDrivePrefixes(s)
	s = scrubPrivateIPs(s)
	s = reInternalHost.ReplaceAllString(s, "[INTERNAL_HOST]")
	return s
}

// ScanWarnings checks rendered Markdown for residual blacklist terms, paths, IPs, emails, or secret prefixes.
func ScanWarnings(content string, extraTerms []string) []string {
	var out []string
	seen := make(map[string]struct{})
	add := func(w string) {
		if _, ok := seen[w]; ok {
			return
		}
		seen[w] = struct{}{}
		out = append(out, w)
	}

	lower := strings.ToLower(content)
	for _, term := range extraTerms {
		t := strings.TrimSpace(term)
		if t != "" && strings.Contains(lower, strings.ToLower(t)) {
			add("命中黑名单词:" + t)
		}
	}
	if reRawSecret.MatchString(content) {
		add("疑似密钥或Token前缀")
	}
	if scrubPrivateIPs(content) != content {
		add("疑似内网IP")
	}
	if reInternalHost.MatchString(content) {
		add("疑似内网域名")
	}
	if scrubWinDrivePrefixes(content) != content || reWinUserPath.MatchString(content) ||
		reUnixUserHome.MatchString(content) || reWinWSLPath.MatchString(content) {
		add("疑似本地绝对路径")
	}
	if reEmail.MatchString(content) {
		add("疑似邮箱地址")
	}
	sort.Strings(out)
	return out
}

func scrubWinDrivePrefixes(s string) string {
	locs := reWinDrive.FindAllStringIndex(s, -1)
	if len(locs) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	for _, loc := range locs {
		start, end := loc[0], loc[1]
		if start > 0 && isIdentChar(s[start-1]) {
			continue
		}
		b.WriteString(s[last:start])
		b.WriteString(`<drive>\`)
		last = end
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

func isIdentChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_'
}

func scrubPrivateIPs(s string) string {
	locs := rePrivateIP.FindAllStringIndex(s, -1)
	if len(locs) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	for _, loc := range locs {
		start, end := loc[0], loc[1]
		if (start > 0 && s[start-1] == '.') || (end < len(s) && s[end] == '.') {
			continue
		}
		if !validIPv4Octets(s[start:end]) {
			continue
		}
		b.WriteString(s[last:start])
		b.WriteString("[PRIVATE_IP]")
		last = end
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

func validIPv4Octets(ip string) bool {
	parts := strings.Split(ip, ".")
	if len(parts) != 4 {
		return false
	}
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || n > 255 {
			return false
		}
	}
	return true
}
