package updater

import (
	"strconv"
	"strings"
)

type dateVersion struct {
	date   int
	hasRev bool
	rev    int
}

type semverVersion struct {
	major int
	minor int
	patch int
	pre   string
}

// isCurrentNewer reports whether current strictly outranks latest within the
// same recognized versioning scheme (YYYYMMDD[...] or SemVer).
func isCurrentNewer(current, latest string) bool {
	cur := strings.TrimSpace(current)
	lat := strings.TrimSpace(latest)
	if cur == "" || lat == "" || strings.EqualFold(cur, "dev") {
		return false
	}

	if cd, okC := parseDateVersion(cur); okC {
		if ld, okL := parseDateVersion(lat); okL {
			if cd.date != ld.date {
				return cd.date > ld.date
			}
			if cd.hasRev && ld.hasRev {
				return cd.rev > ld.rev
			}
			return false
		}
	}

	if cs, okC := parseSemver(cur); okC {
		if ls, okL := parseSemver(lat); okL {
			if cs.major != ls.major {
				return cs.major > ls.major
			}
			if cs.minor != ls.minor {
				return cs.minor > ls.minor
			}
			if cs.patch != ls.patch {
				return cs.patch > ls.patch
			}
			return cs.pre == "" && ls.pre != ""
		}
	}

	return false
}

func parseDateVersion(s string) (dateVersion, bool) {
	if len(s) < 8 {
		return dateVersion{}, false
	}
	for i := 0; i < 8; i++ {
		if s[i] < '0' || s[i] > '9' {
			return dateVersion{}, false
		}
	}
	if len(s) > 8 {
		sep := s[8]
		if sep != '-' && sep != '.' && sep != '_' && sep != '+' {
			return dateVersion{}, false
		}
	}

	year, err := strconv.Atoi(s[0:4])
	if err != nil || year < 2000 || year > 2999 {
		return dateVersion{}, false
	}
	month, err := strconv.Atoi(s[4:6])
	if err != nil || month < 1 || month > 12 {
		return dateVersion{}, false
	}
	day, err := strconv.Atoi(s[6:8])
	if err != nil || day < 1 || day > 31 {
		return dateVersion{}, false
	}

	out := dateVersion{date: year*10000 + month*100 + day}
	if len(s) > 9 {
		sep := s[8]
		rest := s[9:]
		if (sep == '-' || sep == '.') && rest != "" {
			numPart := rest
			if strings.HasPrefix(numPart, "v") || strings.HasPrefix(numPart, "V") {
				numPart = numPart[1:]
			}
			if isAllASCIIUnsignedDigits(numPart) {
				if rev, err := strconv.Atoi(numPart); err == nil {
					out.hasRev = true
					out.rev = rev
				}
			}
		}
	}
	return out, true
}

func parseSemver(s string) (semverVersion, bool) {
	if strings.HasPrefix(s, "v") || strings.HasPrefix(s, "V") {
		s = s[1:]
	}
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	var pre string
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		pre = s[idx+1:]
		if pre == "" {
			return semverVersion{}, false
		}
		s = s[:idx]
	}

	parts := strings.Split(s, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return semverVersion{}, false
	}
	nums := [3]int{}
	for i, p := range parts {
		if !isAllASCIIUnsignedDigits(p) {
			return semverVersion{}, false
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return semverVersion{}, false
		}
		nums[i] = n
	}
	return semverVersion{
		major: nums[0],
		minor: nums[1],
		patch: nums[2],
		pre:   pre,
	}, true
}

func isAllASCIIUnsignedDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
