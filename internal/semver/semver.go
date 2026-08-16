// Package semver implements pub-style semantic version parsing and ordering.
// Pub versions are SemVer 2.0 with optional build metadata and pre-release
// identifiers; ordering follows the pub_semver spec (pre-release identifiers
// compare numerically when both are numbers, otherwise lexically).
package semver

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Version is a parsed pub version like "1.2.3" or "4.1.0-beta.1+exp.sha.123".
type Version struct {
	Major int
	Minor int
	Patch int
	// Pre holds pre-release identifiers in order ("beta", "1").
	Pre []string
	// Meta holds build metadata (ignored for ordering).
	Meta string
	orig string
}

// Parse parses a pub version string.
func Parse(s string) (Version, error) {
	orig := s
	s = strings.TrimSpace(s)
	if s == "" {
		return Version{}, fmt.Errorf("empty version")
	}
	// Strip build metadata.
	meta := ""
	if i := strings.IndexByte(s, '+'); i >= 0 {
		meta = s[i+1:]
		s = s[:i]
	}
	// Split pre-release.
	var pre []string
	if i := strings.IndexByte(s, '-'); i >= 0 {
		pre = strings.Split(s[i+1:], ".")
		s = s[:i]
	}
	parts := strings.Split(s, ".")
	if len(parts) < 1 || len(parts) > 3 {
		return Version{}, fmt.Errorf("invalid version %q: expected X, X.Y, or X.Y.Z", orig)
	}
	nums := make([]int, 3)
	for i := 0; i < 3; i++ {
		if i < len(parts) {
			n, err := strconv.Atoi(parts[i])
			if err != nil || n < 0 {
				return Version{}, fmt.Errorf("invalid version %q: malformed numeric component %q", orig, parts[i])
			}
			nums[i] = n
		}
	}
	if len(pre) == 0 {
		pre = nil
	}
	return Version{Major: nums[0], Minor: nums[1], Patch: nums[2], Pre: pre, Meta: meta, orig: orig}, nil
}

// MustParse parses s or panics. Use only for constants and tests.
func MustParse(s string) Version {
	v, err := Parse(s)
	if err != nil {
		panic(err)
	}
	return v
}

// String returns the canonical original string of the version.
func (v Version) String() string {
	if v.orig != "" {
		return v.orig
	}
	b := strings.Builder{}
	fmt.Fprintf(&b, "%d.%d.%d", v.Major, v.Minor, v.Patch)
	if len(v.Pre) > 0 {
		b.WriteByte('-')
		b.WriteString(strings.Join(v.Pre, "."))
	}
	if v.Meta != "" {
		b.WriteByte('+')
		b.WriteString(v.Meta)
	}
	return b.String()
}

// IsPreRelease reports whether the version has pre-release identifiers.
func (v Version) IsPreRelease() bool { return len(v.Pre) > 0 }

// comparePre compares two pre-release identifier lists per SemVer 2.0.
func comparePre(a, b []string) int {
	if len(a) == 0 && len(b) == 0 {
		return 0
	}
	if len(a) == 0 {
		return 1 // release > pre-release
	}
	if len(b) == 0 {
		return -1
	}
	for i := 0; i < len(a) && i < len(b); i++ {
		an, aerr := strconv.Atoi(a[i])
		bn, berr := strconv.Atoi(b[i])
		switch {
		case aerr == nil && berr == nil:
			if an != bn {
				return cmp(an, bn)
			}
		case aerr == nil:
			return -1 // numeric < alphanumeric
		case berr == nil:
			return 1
		default:
			if c := strings.Compare(a[i], b[i]); c != 0 {
				return c
			}
		}
	}
	if len(a) < len(b) {
		return -1
	}
	if len(a) > len(b) {
		return 1
	}
	return 0
}

// Compare returns -1, 0, or 1 comparing v and o (build metadata ignored).
func (v Version) Compare(o Version) int {
	if c := cmp(v.Major, o.Major); c != 0 {
		return c
	}
	if c := cmp(v.Minor, o.Minor); c != 0 {
		return c
	}
	if c := cmp(v.Patch, o.Patch); c != 0 {
		return c
	}
	return comparePre(v.Pre, o.Pre)
}

// Less reports whether v orders before o.
func (v Version) Less(o Version) bool { return v.Compare(o) < 0 }

// Equal reports whether v and o are the same version ignoring build metadata.
func (v Version) Equal(o Version) bool { return v.Compare(o) == 0 }

// AtLeast reports whether v >= o.
func (v Version) AtLeast(o Version) bool { return v.Compare(o) >= 0 }

// AtMost reports whether v <= o.
func (v Version) AtMost(o Version) bool { return v.Compare(o) <= 0 }

// GreaterThan reports whether v > o.
func (v Version) GreaterThan(o Version) bool { return v.Compare(o) > 0 }

func cmp(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

// Sort sorts versions in ascending order.
func Sort(versions []Version) {
	sort.Slice(versions, func(i, j int) bool { return versions[i].Less(versions[j]) })
}

// SortStrings sorts version strings in ascending order, skipping invalid ones.
func SortStrings(versions []string) []string {
	out := make([]string, 0, len(versions))
	for _, s := range versions {
		if _, err := Parse(s); err == nil {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		vi, _ := Parse(out[i])
		vj, _ := Parse(out[j])
		return vi.Less(vj)
	})
	return out
}
