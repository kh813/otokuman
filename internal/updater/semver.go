package updater

import (
	"fmt"
	"strconv"
	"strings"
)

type SemVer struct {
	Major      int
	Minor      int
	Patch      int
	Prerelease string
	Raw        string
}

// ParseSemVer parses tags of the form vMAJOR.MINOR.PATCH[-prerelease].
func ParseSemVer(tag string) (SemVer, error) {
	raw := strings.TrimSpace(tag)
	if raw == "" {
		return SemVer{}, fmt.Errorf("バージョン文字列が空です")
	}
	s := strings.TrimPrefix(raw, "v")
	var pre string
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		pre = s[idx+1:]
		s = s[:idx]
	}
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return SemVer{}, fmt.Errorf("SemVer 形式ではありません: %q", tag)
	}
	maj, err := strconv.Atoi(parts[0])
	if err != nil || maj < 0 {
		return SemVer{}, fmt.Errorf("Major バージョンが不正です: %q", tag)
	}
	min, err := strconv.Atoi(parts[1])
	if err != nil || min < 0 {
		return SemVer{}, fmt.Errorf("Minor バージョンが不正です: %q", tag)
	}
	pat, err := strconv.Atoi(parts[2])
	if err != nil || pat < 0 {
		return SemVer{}, fmt.Errorf("Patch バージョンが不正です: %q", tag)
	}
	return SemVer{
		Major:      maj,
		Minor:      min,
		Patch:      pat,
		Prerelease: pre,
		Raw:        raw,
	}, nil
}

func (v SemVer) IsPrerelease() bool {
	return v.Prerelease != ""
}

// CompareSemVer returns -1 if a < b, 0 if a == b, +1 if a > b (SemVer 2.0.0).
func CompareSemVer(a, b SemVer) int {
	if a.Major != b.Major {
		if a.Major < b.Major {
			return -1
		}
		return 1
	}
	if a.Minor != b.Minor {
		if a.Minor < b.Minor {
			return -1
		}
		return 1
	}
	if a.Patch != b.Patch {
		if a.Patch < b.Patch {
			return -1
		}
		return 1
	}
	if a.Prerelease == b.Prerelease {
		return 0
	}
	// Release > prerelease
	if a.Prerelease == "" {
		return 1
	}
	if b.Prerelease == "" {
		return -1
	}
	if a.Prerelease < b.Prerelease {
		return -1
	}
	return 1
}

// IsNewer reports whether candidateTag is strictly newer than currentTag.
func IsNewer(candidateTag, currentTag string) (bool, error) {
	cand, err := ParseSemVer(candidateTag)
	if err != nil {
		return false, err
	}
	cur, err := ParseSemVer(currentTag)
	if err != nil {
		return false, err
	}
	return CompareSemVer(cand, cur) > 0, nil
}
