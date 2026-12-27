// Package report turns planner/snapshot results into the exact CLI output
// defined in the design: a human-readable block layout, or one JSON document
// for scripting/CI.
package report

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// Mode selects human or machine-readable output.
type Mode string

const (
	ModeHuman Mode = "human"
	ModeJSON  Mode = "json"
)

// Block is one parsed blocker (e.g. "firebase_auth 5.3.0 requires
// firebase_core <4.0.0").
type Block struct {
	Package string `json:"package,omitempty"`
	Version string `json:"version,omitempty"`
	Reason  string `json:"reason"`
}

// Fix is a single constraint change in a proposed fix.
type Fix struct {
	// Target is "environment.sdk", "dependencies", "dev_dependencies" or
	// "dependency_overrides".
	Target  string `json:"target,omitempty"`
	Package string `json:"package,omitempty"`
	From    string `json:"from"`
	To      string `json:"to"`
}

// FixBlock is a verified fix.
type FixBlock struct {
	Changes  []Fix `json:"changes"`
	Verified bool  `json:"verified"`
	Depth    int   `json:"depth"`
}

// NoFixBlock describes an exhausted search.
type NoFixBlock struct {
	TriedCount   int    `json:"tried_count,omitempty"`
	Depth        int    `json:"depth,omitempty"`
	Closest      string `json:"closest,omitempty"`
	DeepPossible bool   `json:"deep_possible,omitempty"`
}

// UpgradeReport renders `thaw <package>@<version>`.
type UpgradeReport struct {
	Mode Mode `json:"-"`

	Package string `json:"package"`
	From    string `json:"from"`
	To      string `json:"to"`

	DirectOK bool    `json:"direct_ok"`
	Blockers []Block `json:"blockers,omitempty"`

	Searched bool        `json:"searched,omitempty"`
	Fix      *FixBlock   `json:"fix,omitempty"`
	NoFix    *NoFixBlock `json:"no_fix,omitempty"`
	Tried    []string    `json:"tried,omitempty"`
}

func FmtFix(target, pkg, from, to string) Fix {
	return Fix{Target: target, Package: pkg, From: from, To: to}
}

func (r *UpgradeReport) Render(w io.Writer) error {
	if r.Mode == ModeJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(r)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%s  %s → %s\n", r.Package, r.From, r.To)
	if r.DirectOK {
		b.WriteString("\n✓ No conflicts — the upgrade resolves directly\n")
		if r.Fix != nil && len(r.Fix.Changes) > 0 {
			b.WriteString("\nCHANGES\n")
			for i, f := range r.Fix.Changes {
				display := targetLabel(f)
				human := display
				if human == "" {
					human = f.Package
				}
				fmt.Fprintf(&b, "  %d. %s %10s → %s\n", i+1, human, f.From, f.To)
			}
		}
		_, err := io.WriteString(w, b.String())
		return err
	}

	b.WriteString("\n✗ Cannot upgrade directly\n")
	if len(r.Blockers) > 0 {
		b.WriteString("\nBLOCKERS\n")
		for _, bl := range r.Blockers {
			who := bl.Package
			if bl.Version != "" {
				who += " " + bl.Version
			}
			fmt.Fprintf(&b, "  • %s %s\n", who, bl.Reason)
		}
	}
	if r.Searched {
		b.WriteString("\nSearching for a verified fix...\n")
	}
	if r.Fix != nil {
		// Plan §15: never imply mathematical minimality — this is a bounded
		// search result, so say "a small verified fix", not "the minimum fix".
		b.WriteString("\nSMALL VERIFIED FIX\n")
		for i, f := range r.Fix.Changes {
			display := targetLabel(f)
			human := display
			if human == "" {
				human = f.Package
			}
			fmt.Fprintf(&b, "  %d. %s %10s → %s\n", i+1, human, f.From, f.To)
		}
		fmt.Fprintf(&b, "\n✓ Verified: this combination resolves with the real Dart resolver (depth %d)\n", r.Fix.Depth)
		_, err := io.WriteString(w, b.String())
		return err
	}
	if r.NoFix != nil {
		b.WriteString("\n✗ No small verified fix found automatically\n")
		if r.NoFix.TriedCount > 0 {
			fmt.Fprintf(&b, "  Tried: %d candidate combinations, up to %d levels deep\n", r.NoFix.TriedCount, r.NoFix.Depth)
		} else {
			b.WriteString("  No candidate constraint changes could be derived from the resolver's message.\n")
		}
		if r.NoFix.Closest != "" {
			fmt.Fprintf(&b, "  Closest attempt: %s\n", r.NoFix.Closest)
		}
		if r.NoFix.DeepPossible {
			b.WriteString("\nThis may require a larger manual upgrade. Re-run with --deep-search to try harder (slower, may still not find one).\n")
		}
		_, err := io.WriteString(w, b.String())
		return err
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func targetLabel(f Fix) string {
	switch f.Target {
	case "environment.sdk":
		return "Dart SDK"
	case "dependencies":
		return f.Package
	case "dev_dependencies":
		return f.Package + " (dev)"
	case "dependency_overrides":
		return f.Package + " (override)"
	}
	return f.Package
}

// ApplyReport renders the outcome of an apply.
type ApplyReport struct {
	Mode       Mode   `json:"-"`
	Applied    bool   `json:"applied"`
	RolledBack bool   `json:"rolled_back"`
	Changes    []Fix  `json:"changes,omitempty"`
	Output     string `json:"-"`
}

func (r *ApplyReport) Render(w io.Writer) error {
	if r.Mode == ModeJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(r)
	}
	var b strings.Builder
	switch {
	case r.Applied:
		b.WriteString("✓ Changes applied\n")
		for _, f := range r.Changes {
			fmt.Fprintf(&b, "  • %s  %s → %s\n", targetLabel(f), f.From, f.To)
		}
		b.WriteString("\nRun `thaw undo` to revert these changes if needed.\n")
	case r.RolledBack:
		b.WriteString("✗ Changes were applied but failed verification and have been reverted.\n")
		b.WriteString("  Your project is unchanged. See output below.\n\n")
		b.WriteString(strings.TrimSpace(r.Output))
		b.WriteString("\n")
	default:
		b.WriteString("No changes applied.\n")
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// UndoReport renders the outcome of an undo.
type UndoReport struct {
	Mode     Mode  `json:"-"`
	Restored bool  `json:"restored"`
	Drifted  bool  `json:"drifted"`
	Changes  []Fix `json:"changes,omitempty"`
}

func (r *UndoReport) Render(w io.Writer) error {
	if r.Mode == ModeJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(r)
	}
	var b strings.Builder
	if r.Drifted {
		b.WriteString("⚠ Your pubspec.yaml had been edited since the last Thaw apply; those edits were discarded.\n")
	}
	b.WriteString("✓ Changes reverted\n")
	for _, f := range r.Changes {
		fmt.Fprintf(&b, "  • %s  %s → %s\n", targetLabel(f), f.From, f.To)
	}
	_, err := io.WriteString(w, b.String())
	return err
}
