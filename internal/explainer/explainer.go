// Package explainer converts Dart's real version-solver failure text into
// structured data (blocking packages, dependency chain, SDK constraints).
// It never re-derives the solver's reasoning — it parses the toolchain's own
// message into a shape the planner and report can consume.
package explainer

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Blocker is a directly-conflicting package.
type Blocker struct {
	Package string
	Version string
	Reason  string
}

// Describe renders a human-readable blocker line.
func (b Blocker) Describe() string {
	if b.Version != "" {
		return fmt.Sprintf("%s %s %s", b.Package, b.Version, b.Reason)
	}
	return fmt.Sprintf("%s %s", b.Package, b.Reason)
}

// Link is one dependency edge in the chain the solver implicated.
type Link struct {
	From    string
	FromVer string
	To      string
	ToVer   string
}

// SDKIssue is an SDK constraint mismatch reported by the solver.
type SDKIssue struct {
	// Package is the package requiring the constraint (may be empty when the
	// root package itself requires it).
	Package  string
	Required string
	Current  string
}

// Conflict is the structured shape of a failed resolution.
type Conflict struct {
	Blockers []Blocker
	Chain    []Link
	SDK      []SDKIssue
	Raw      string
}

// Implicated returns the unique package names the solver implicated, sorted.
func (c *Conflict) Implicated() []string {
	set := map[string]bool{}
	for _, b := range c.Blockers {
		set[b.Package] = true
	}
	for _, l := range c.Chain {
		set[l.From] = true
		set[l.To] = true
	}
	for _, s := range c.SDK {
		if s.Package != "" {
			set[s.Package] = true
		}
	}
	out := make([]string, 0, len(set))
	for name := range set {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// HasSDKIssue reports whether the conflict involves an SDK constraint.
func (c *Conflict) HasSDKIssue() bool { return len(c.SDK) > 0 }

// stopWords are connector tokens that appear before "depends on" in chains
// ("which depends on", "and X depends on") and must not be parsed as packages.
var stopWords = map[string]bool{
	"which": true, "and": true, "but": true, "so": true,
	"because": true, "both": true, "it": true, "they": true, "on": true,
	"however": true, "since": true,
}

// pkgRe matches pub package names: lowercase words with underscores/hyphens.
const pkgRe = `[A-Za-z0-9_\-]+`

// verTok matches a single version token (no letters), e.g. "^3.15.2",
// ">=5.3.0", "<5.3.4", "4.1.0". Excluding letters means the greedy run stops
// at the keyword that follows (depends, which, is, requires...).
const verTok = `[0-9^~<>=.+\-]+`

// verRe matches a sequence of whitespace-prefixed version tokens; a range may
// span several (">=5.3.0 <5.3.4").
const verRe = `(?:\s+` + verTok + `)+`

var (
	dependsOnRe = regexp.MustCompile(`(` + pkgRe + `)(` + verRe + `)?\s+depends\s+on\s+(` + pkgRe + `)(` + verRe + `)?`)
	whichDepRe  = regexp.MustCompile(`\s+which\s+depends\s+on\s+(` + pkgRe + `)(` + verRe + `)?`)
	bothRe      = regexp.MustCompile(`(` + pkgRe + `)(` + verRe + `)?\s+depends\s+on\s+both\s+([^,]+?) and ([^,;]+)`)
	incompatRe  = regexp.MustCompile(`(` + pkgRe + `)(` + verRe + `)?\s+is\s+incompatible\s+with\s+(` + pkgRe + `)(` + verRe + `)?`)
	notDepRe    = regexp.MustCompile(`(` + pkgRe + `)(` + verRe + `)?\s+(?:which\s+)?doesn'?t\s+depend\s+on\s+(?:any\s+version\s+of\s+)?(` + pkgRe + `)`)
	// forbiddenRe matches both "dart_style 2.3.2 is forbidden" and
	// "flutter_lints from sdk is forbidden" (the solver's modern phrasing
	// usually carries a version token before "is forbidden").
	forbiddenRe = regexp.MustCompile(`(` + pkgRe + `)(` + verRe + `)?(?:\s+from\s+(` + pkgRe + `))?\s+is\s+forbidden`)
	// sdkMissingRe matches "_macros from sdk doesn't exist".
	sdkMissingRe = regexp.MustCompile(`(` + pkgRe + `)\s+from\s+sdk\s+doesn'?t\s+exist`)
	// requiresFromSDKRe matches "X 1.0.0 requires Y 1.0.0 from sdk".
	requiresFromSDKRe = regexp.MustCompile(`(` + pkgRe + `)(` + verRe + `)?\s+requires\s+(` + pkgRe + `)(` + verRe + `)?\s+from\s+sdk`)
	sdkReqRe          = regexp.MustCompile(`(` + pkgRe + `)(?:\s+[\w.+-]+)?(?:\s+which)?\s+requires\s+SDK\s+version\s+([^,;]+)`)
	currentSDK        = regexp.MustCompile(`(?i)current\s+(?:dart\s+)?sdk\s+version\s+is\s+([\d][\w.+-]*)`)
)

// Explain parses raw solver failure output into a Conflict.
func Explain(raw string) *Conflict {
	c := &Conflict{Raw: raw}

	if m := currentSDK.FindStringSubmatch(raw); m != nil {
		c.SDK = append(c.SDK, SDKIssue{Current: cleanVer(m[1])})
	}
	for _, m := range sdkReqRe.FindAllStringSubmatch(raw, -1) {
		c.SDK = append(c.SDK, SDKIssue{Package: m[1], Required: cleanVer(m[2])})
	}

	// "X depends on both A and B" produces two direct links.
	for _, m := range bothRe.FindAllStringSubmatch(raw, -1) {
		from, fromVer := subject(m[1], m[2])
		if from == "" {
			continue
		}
		for _, side := range []string{m[3], m[4]} {
			pkg, ver := splitPkgVer(side)
			c.addLink(Link{From: from, FromVer: fromVer, To: pkg, ToVer: ver})
		}
	}

	// "X depends on Y [which depends on Z ...]".
	for _, idx := range dependsOnRe.FindAllStringSubmatchIndex(raw, -1) {
		from, fromVer := subject(at(raw, idx[2], idx[3]), at(raw, idx[4], idx[5]))
		fromVer = cleanVer(fromVer)
		to := at(raw, idx[6], idx[7])
		toVer := cleanVer(at(raw, idx[8], idx[9]))
		if from == "" || isStopWord(to) {
			continue
		}
		c.addLink(Link{From: from, FromVer: fromVer, To: to, ToVer: toVer})
		// Follow "which depends on" chains from this link.
		rest := raw[idx[1]:]
		if m := whichDepRe.FindStringSubmatch(rest); m != nil && !isStopWord(m[1]) {
			c.addLink(Link{From: to, FromVer: toVer, To: m[1], ToVer: cleanVer(m[2])})
		}
	}

	// "X is incompatible with Y".
	for _, m := range incompatRe.FindAllStringSubmatch(raw, -1) {
		reason := fmt.Sprintf("is incompatible with %s %s", m[3], cleanVer(m[4]))
		c.addBlocker(Blocker{Package: m[1], Version: cleanVer(m[2]), Reason: strings.TrimSpace(reason)})
	}

	// "X doesn't depend on any version of Y".
	for _, m := range notDepRe.FindAllStringSubmatch(raw, -1) {
		from, fromVer := subject(m[1], m[2])
		if from == "" || isStopWord(m[3]) {
			continue
		}
		c.addLink(Link{From: from, FromVer: fromVer, To: m[3], ToVer: "none"})
	}

	// "X <version> is forbidden" / "X from sdk is forbidden".
	for _, m := range forbiddenRe.FindAllStringSubmatch(raw, -1) {
		if isStopWord(m[1]) {
			continue
		}
		reason := "is forbidden"
		if m[3] != "" {
			reason = "from " + m[3] + " is forbidden"
		}
		c.addBlocker(Blocker{Package: m[1], Version: cleanVer(m[2]), Reason: reason})
	}

	// "_macros from sdk doesn't exist" — a package the solver expected from
	// the installed SDK is not present in this Dart SDK.
	for _, m := range sdkMissingRe.FindAllStringSubmatch(raw, -1) {
		if isStopWord(m[1]) {
			continue
		}
		c.addBlocker(Blocker{
			Package: m[1],
			Reason:  "is an SDK-provided package that does not exist in the installed Dart SDK",
		})
	}

	// "X <version> requires Y <version> from sdk" — records the dependency
	// edge so the report/planner can see which package pulls the SDK package.
	for _, m := range requiresFromSDKRe.FindAllStringSubmatch(raw, -1) {
		from, fromVer := subject(m[1], m[2])
		to := m[3]
		if from == "" || to == "" || isStopWord(to) {
			continue
		}
		toVer := strings.TrimSpace(cleanVer(m[4]) + " from sdk")
		c.addLink(Link{From: from, FromVer: cleanVer(fromVer), To: to, ToVer: toVer})
	}

	return c
}

// subject resolves a match subject. A match like "Because example depends on"
// captures the connector as the package and the real subject as its "version"
// token; subject() swaps them so "example" is the package. Stopword matching
// is case-insensitive ("Because", "SO," etc.).
func subject(pkg, ver string) (outPkg, outVer string) {
	if isStopWord(pkg) {
		return ver, ""
	}
	if !validPkg(pkg) {
		return "", ""
	}
	return pkg, ver
}

// validPkg rejects tokens that are not pub package names. The solver's
// messages contain version fragments (">=4.0.0", "0", "<4.1.1") that reuse the
// same character set, but pub package names always start with a letter or an
// underscore (SDK-private packages such as _macros do), so a leading digit or
// operator disqualifies a token (e.g. the "0" in "<4.0.0 is incompatible").
func validPkg(s string) bool {
	if s == "" {
		return false
	}
	c := s[0]
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
}

func isStopWord(s string) bool {
	return stopWords[strings.ToLower(strings.TrimSpace(s))]
}

func (c *Conflict) addLink(l Link) {
	if l.From == "" || l.To == "" || !validPkg(l.From) || !validPkg(l.To) {
		return
	}
	for _, existing := range c.Chain {
		if existing.From == l.From && existing.To == l.To && existing.ToVer == l.ToVer {
			return
		}
	}
	c.Chain = append(c.Chain, l)
}

func (c *Conflict) addBlocker(b Blocker) {
	if b.Package == "" || !validPkg(b.Package) {
		return
	}
	for _, existing := range c.Blockers {
		if existing.Package == b.Package && existing.Version == b.Version && existing.Reason == b.Reason {
			return
		}
	}
	c.Blockers = append(c.Blockers, b)
}

// splitPkgVer splits "firebase_auth ^5.3.0" into ("firebase_auth", "^5.3.0").
func splitPkgVer(s string) (pkg, ver string) {
	s = strings.TrimSpace(s)
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return "", ""
	}
	pkg = fields[0]
	if !validPkg(pkg) {
		return "", ""
	}
	if len(fields) > 1 {
		ver = strings.Join(fields[1:], " ")
	}
	return pkg, ver
}

// cleanVer trims trailing punctuation that regex captures past a token.
func cleanVer(s string) string {
	return strings.TrimRight(strings.TrimSpace(s), ",.;:)")
}

func at(s string, lo, hi int) string {
	if lo < 0 || hi < 0 || hi > len(s) {
		return ""
	}
	return s[lo:hi]
}
