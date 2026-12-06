package redact

import (
	"regexp"
	"sort"
	"strings"
)

var (
	rePEM        = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	reBatonToken = regexp.MustCompile(`\bbt_dev_[A-Za-z0-9_-]{16,}`)
	reOpenAIKey  = regexp.MustCompile(`\bsk-(?:proj-|ant-|svcacct-|admin-)?[A-Za-z0-9_-]{16,}`)
	reGoogleKey  = regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{20,}`)
	reGitHubTok  = regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9_]{20,}|github_pat_[A-Za-z0-9_]{20,})`)
	reAWSKey     = regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)
	reSlackTok   = regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}`)
	reJWT        = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`)
	reBearer     = regexp.MustCompile(`(?i)\b(Bearer\s+)[A-Za-z0-9._~+/-]{12,}=*`)
	reEnvSecret  = regexp.MustCompile(`(?im)^(\s*(?:export\s+)?(?:[A-Za-z0-9_]+_)?(?:SECRET|TOKEN|PASSWORD|PASSWD|API_KEY|ACCESS_KEY|PRIVATE_KEY)\s*[=:]\s*)([^\r\n]+)$`)
)

// Text scrubs common API keys, private keys, JWTs, Bearer tokens, and .env secrets before upload.
func Text(s string) string {
	if s == "" {
		return ""
	}
	s = rePEM.ReplaceAllString(s, "[REDACTED_PRIVATE_KEY]")
	s = reBatonToken.ReplaceAllString(s, "[REDACTED_BATON_TOKEN]")
	s = reOpenAIKey.ReplaceAllString(s, "[REDACTED_API_KEY]")
	s = reGoogleKey.ReplaceAllString(s, "[REDACTED_GOOGLE_KEY]")
	s = reGitHubTok.ReplaceAllString(s, "[REDACTED_GITHUB_TOKEN]")
	s = reAWSKey.ReplaceAllString(s, "[REDACTED_AWS_KEY]")
	s = reSlackTok.ReplaceAllString(s, "[REDACTED_SLACK_TOKEN]")
	s = reJWT.ReplaceAllString(s, "[REDACTED_JWT]")
	s = reBearer.ReplaceAllString(s, "${1}[REDACTED_BEARER]")
	s = reEnvSecret.ReplaceAllStringFunc(s, func(line string) string {
		sub := reEnvSecret.FindStringSubmatch(line)
		if len(sub) != 3 {
			return line
		}
		prefix, val := sub[1], strings.TrimSpace(sub[2])
		if val == "" || val == `""` || val == `''` || strings.HasPrefix(val, "[REDACTED_") {
			return line
		}
		if strings.HasPrefix(val, "${") && strings.HasSuffix(val, "}") {
			return line
		}
		return prefix + "[REDACTED_SECRET]"
	})
	return s
}

// TruncateRunes truncates s to at most max Unicode code points without splitting UTF-8 characters.
func TruncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 1 {
		return string(r[:max])
	}
	return string(r[:max-1]) + "…"
}

// TextWithTerms applies standard secret scrubbing plus case-insensitive custom redaction terms
// (longest terms matched first so sub-domain/sub-path suffixes never survive partially).
func TextWithTerms(s string, extraTerms []string) string {
	s = Text(s)
	if s == "" || len(extraTerms) == 0 {
		return s
	}
	terms := make([]string, 0, len(extraTerms))
	seen := make(map[string]struct{}, len(extraTerms))
	for _, t := range extraTerms {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		lower := strings.ToLower(t)
		if _, ok := seen[lower]; ok {
			continue
		}
		seen[lower] = struct{}{}
		terms = append(terms, t)
	}
	sort.SliceStable(terms, func(i, j int) bool {
		return len(terms[i]) > len(terms[j])
	})
	for _, term := range terms {
		re := regexp.MustCompile("(?i)" + regexp.QuoteMeta(term))
		s = re.ReplaceAllString(s, "[REDACTED]")
	}
	return s
}
