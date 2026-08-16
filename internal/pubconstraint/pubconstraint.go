// Package pubconstraint parses and evaluates pub-style version constraints
// (the Dart package manager's constraint syntax) so Thaw can reason about
// whether a given package version satisfies a declared constraint without
// guessing. The real resolver remains the final oracle; this package is only
// used to prune and order candidate fixes during the search.
package pubconstraint

import (
	"fmt"
	"strings"

	"github.com/darkmintis/Thaw/internal/semver"
)

type opKind int

const (
	opExact opKind = iota
	opCaret
	opGreater
	opGreaterEq
	opLess
	opLessEq
	opNotEqual
)

// term is a single comparison applied to a version.
type term struct {
	op  opKind
	ver semver.Version
}

// group is a set of AND-ed terms.
type group struct {
	terms []term
}

// Constraint is a pub version constraint: an OR of AND groups.
type Constraint struct {
	groups []group
	any    bool
	none   bool
}

// Parse parses a pub version constraint string. The empty string and "any"
// match every version.
func Parse(s string) (*Constraint, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "any" {
		return &Constraint{any: true}, nil
	}
	c := &Constraint{}
	parts := strings.Split(s, "||")
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		tokens := strings.Fields(part)
		if len(tokens) == 0 {
			continue
		}
		g := group{}
		for _, tok := range tokens {
			t, err := parseTerm(tok)
			if err != nil {
				return nil, err
			}
			g.terms = append(g.terms, t)
		}
		if len(g.terms) == 0 {
			// An empty alternative matches nothing; ignore it.
			continue
		}
		c.groups = append(c.groups, g)
	}
	if len(c.groups) == 0 {
		// e.g. ">=2.0.0 <1.0.0" after term parsing is still one group, but an
		// all-empty constraint matches nothing.
		c.none = true
	}
	return c, nil
}

func parseTerm(tok string) (term, error) {
	var t term
	switch {
	case strings.HasPrefix(tok, ">="):
		t.op = opGreaterEq
		tok = strings.TrimPrefix(tok, ">=")
	case strings.HasPrefix(tok, "<="):
		t.op = opLessEq
		tok = strings.TrimPrefix(tok, "<=")
	case strings.HasPrefix(tok, "!="):
		t.op = opNotEqual
		tok = strings.TrimPrefix(tok, "!=")
	case strings.HasPrefix(tok, ">"):
		t.op = opGreater
		tok = strings.TrimPrefix(tok, ">")
	case strings.HasPrefix(tok, "<"):
		t.op = opLess
		tok = strings.TrimPrefix(tok, "<")
	case strings.HasPrefix(tok, "^"):
		t.op = opCaret
		tok = strings.TrimPrefix(tok, "^")
	default:
		t.op = opExact
	}
	v, err := semver.Parse(tok)
	if err != nil {
		return term{}, fmt.Errorf("invalid version constraint term %q", tok)
	}
	t.ver = v
	return t, nil
}

// Any reports whether the constraint matches every version.
func (c *Constraint) Any() bool { return c.any }

// None reports whether the constraint matches no version.
func (c *Constraint) None() bool { return c.none }

// Allows reports whether v satisfies the constraint.
func (c *Constraint) Allows(v semver.Version) bool {
	if c.any {
		return true
	}
	if c.none {
		return false
	}
	// Prerelease gating: pub only considers prerelease versions when the
	// constraint explicitly references a prerelease of the same core version.
	if v.IsPreRelease() && !c.gatesPrerelease(v) {
		return false
	}
	for _, g := range c.groups {
		if groupAllows(g, v) {
			return true
		}
	}
	return false
}

// AllowsVersion parses version and checks membership.
func (c *Constraint) AllowsVersion(version string) (bool, error) {
	v, err := semver.Parse(version)
	if err != nil {
		return false, err
	}
	return c.Allows(v), nil
}

// LowerBound returns the smallest version the constraint allows (used by the
// planner to compare SDK requirements). It reports false for "any"/"none".
func (c *Constraint) LowerBound() (semver.Version, bool) {
	if c.any || c.none || len(c.groups) == 0 {
		return semver.Version{}, false
	}
	// The overall lower bound is the lowest lower bound across OR groups.
	best := semver.Version{}
	ok := false
	for _, g := range c.groups {
		lo, lok := groupLowerBound(g)
		if !lok {
			continue
		}
		if !ok || lo.Less(best) {
			best, ok = lo, true
		}
	}
	return best, ok
}

func groupLowerBound(g group) (semver.Version, bool) {
	lo := semver.Version{}
	ok := false
	for _, t := range g.terms {
		switch t.op {
		case opGreater, opGreaterEq, opCaret, opExact:
			if !ok || t.ver.GreaterThan(lo) {
				lo, ok = t.ver, true
			}
		}
	}
	return lo, ok
}

func (c *Constraint) gatesPrerelease(v semver.Version) bool {
	for _, g := range c.groups {
		for _, t := range g.terms {
			if t.ver.Major == v.Major && t.ver.Minor == v.Minor && t.ver.Patch == v.Patch && t.ver.IsPreRelease() {
				return true
			}
		}
	}
	return false
}

func groupAllows(g group, v semver.Version) bool {
	for _, t := range g.terms {
		if !termAllows(t, v) {
			return false
		}
	}
	return true
}

func termAllows(t term, v semver.Version) bool {
	switch t.op {
	case opExact:
		return v.Equal(t.ver)
	case opCaret:
		lo := t.ver
		hi := caretUpper(t.ver)
		return v.AtLeast(lo) && v.Less(hi)
	case opGreater:
		return v.GreaterThan(t.ver)
	case opGreaterEq:
		return v.AtLeast(t.ver)
	case opLess:
		return v.Less(t.ver)
	case opLessEq:
		return v.AtMost(t.ver)
	case opNotEqual:
		return !v.Equal(t.ver)
	default:
		return false
	}
}

// caretUpper returns the exclusive upper bound for a pub caret constraint.
func caretUpper(v semver.Version) semver.Version {
	switch {
	case v.Major > 0:
		return semver.Version{Major: v.Major + 1, Minor: 0, Patch: 0}
	case v.Minor > 0:
		return semver.Version{Major: 0, Minor: v.Minor + 1, Patch: 0}
	default:
		return semver.Version{Major: 0, Minor: 0, Patch: v.Patch + 1}
	}
}

// String renders the constraint back to pub syntax.
func (c *Constraint) String() string {
	if c.any {
		return "any"
	}
	if c.none {
		return ""
	}
	parts := make([]string, 0, len(c.groups))
	for _, g := range c.groups {
		terms := make([]string, 0, len(g.terms))
		for _, t := range g.terms {
			terms = append(terms, t.String())
		}
		parts = append(parts, strings.Join(terms, " "))
	}
	return strings.Join(parts, " || ")
}

func (t term) String() string {
	prefix := map[opKind]string{
		opExact:     "",
		opCaret:     "^",
		opGreater:   ">",
		opGreaterEq: ">=",
		opLess:      "<",
		opLessEq:    "<=",
		opNotEqual:  "!=",
	}[t.op]
	return prefix + t.ver.String()
}
