package report

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestUpgradeReportDirectOK(t *testing.T) {
	var buf bytes.Buffer
	err := (&UpgradeReport{
		Mode:     ModeHuman,
		Package:  "firebase_core",
		From:     "3.8.1",
		To:       "4.1.0",
		DirectOK: true,
	}).Render(&buf)
	if err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "firebase_core  3.8.1 → 4.1.0") {
		t.Errorf("header missing:\n%s", out)
	}
	if !strings.Contains(out, "No conflicts — the upgrade resolves directly") {
		t.Errorf("direct-ok message missing:\n%s", out)
	}
}

func TestUpgradeReportDirectOKListsChanges(t *testing.T) {
	var buf bytes.Buffer
	err := (&UpgradeReport{
		Mode:     ModeHuman,
		Package:  "dio",
		From:     "5.9.2",
		To:       "5.10.0",
		DirectOK: true,
		Fix: &FixBlock{
			Depth: 0,
			Changes: []Fix{
				{Target: "dependencies", Package: "dio", From: "^5.7.0", To: "5.10.0"},
			},
			Verified: true,
		},
	}).Render(&buf)
	if err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "CHANGES") {
		t.Errorf("direct-ok report should list the change to apply:\n%s", out)
	}
	if !strings.Contains(out, "1. dio") || !strings.Contains(out, "^5.7.0 → 5.10.0") {
		t.Errorf("change line missing:\n%s", out)
	}
}

func TestUpgradeReportFix(t *testing.T) {
	var buf bytes.Buffer
	err := (&UpgradeReport{
		Mode:    ModeHuman,
		Package: "firebase_core",
		From:    "3.8.1",
		To:      "4.1.0",
		Blockers: []Block{
			{Package: "firebase_auth", Version: "5.3.0", Reason: "requires firebase_core <4.0.0"},
		},
		Searched: true,
		Fix: &FixBlock{
			Depth: 1,
			Changes: []Fix{
				{Target: "dependencies", Package: "firebase_auth", From: "5.3.0", To: "6.0.0"},
				{Target: "dependencies", Package: "firebase_core", From: "3.8.1", To: "4.1.0"},
			},
			Verified: true,
		},
	}).Render(&buf)
	if err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		"✗ Cannot upgrade directly",
		"BLOCKERS",
		"• firebase_auth 5.3.0 requires firebase_core <4.0.0",
		"SMALL VERIFIED FIX",
		"1. firebase_auth      5.3.0 → 6.0.0",
		"✓ Verified: this combination resolves",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestUpgradeReportNoFix(t *testing.T) {
	var buf bytes.Buffer
	err := (&UpgradeReport{
		Mode:     ModeHuman,
		Package:  "firebase_core",
		From:     "3.8.1",
		To:       "4.1.0",
		Searched: true,
		NoFix: &NoFixBlock{
			TriedCount:   3,
			Depth:        2,
			Closest:      "upgrading firebase_auth to 6.0.0 still conflicts with cloud_firestore",
			DeepPossible: true,
		},
	}).Render(&buf)
	if err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		"No small verified fix found",
		"Tried: 3 candidate combinations, up to 2 levels deep",
		"Closest attempt:",
		"--deep-search",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestUpgradeReportJSON(t *testing.T) {
	var buf bytes.Buffer
	err := (&UpgradeReport{
		Mode:     ModeJSON,
		Package:  "firebase_core",
		From:     "3.8.1",
		To:       "4.1.0",
		DirectOK: false,
		Blockers: []Block{{Package: "firebase_auth", Version: "5.3.0", Reason: "requires firebase_core <4.0.0"}},
		Fix: &FixBlock{
			Changes:  []Fix{{Target: "dependencies", Package: "firebase_auth", From: "5.3.0", To: "6.0.0"}},
			Verified: true,
		},
	}).Render(&buf)
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(buf.Bytes(), &parsed); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, buf.String())
	}
	if parsed["package"] != "firebase_core" {
		t.Errorf("package = %v", parsed["package"])
	}
	if _, ok := parsed["fix"]; !ok {
		t.Errorf("fix missing: %v", parsed)
	}
}

func TestApplyReportHuman(t *testing.T) {
	var buf bytes.Buffer
	err := (&ApplyReport{
		Mode:    ModeHuman,
		Applied: true,
		Changes: []Fix{
			{Target: "dependencies", Package: "firebase_auth", From: "5.3.0", To: "6.0.0"},
		},
	}).Render(&buf)
	if err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "✓ Changes applied") {
		t.Errorf("missing applied line:\n%s", out)
	}
}

func TestApplyReportRolledBack(t *testing.T) {
	var buf bytes.Buffer
	err := (&ApplyReport{
		Mode:       ModeHuman,
		RolledBack: true,
		Output:     "Because example depends on firebase_auth...",
	}).Render(&buf)
	if err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "have been reverted") {
		t.Errorf("missing revert line:\n%s", out)
	}
	if !strings.Contains(out, "firebase_auth") {
		t.Errorf("missing resolver output:\n%s", out)
	}
}

func TestUndoReport(t *testing.T) {
	var buf bytes.Buffer
	err := (&UndoReport{
		Mode:     ModeHuman,
		Restored: true,
		Changes: []Fix{
			{Target: "dependencies", Package: "firebase_auth", From: "6.0.0", To: "5.3.0"},
		},
	}).Render(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "✓ Changes reverted") {
		t.Errorf("missing reverted line:\n%s", buf.String())
	}
}
