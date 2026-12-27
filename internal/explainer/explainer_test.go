package explainer

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func loadFixture(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func links(t *testing.T, c *Conflict, want []Link) {
	t.Helper()
	for _, w := range want {
		found := false
		for _, l := range c.Chain {
			if l.From == w.From && l.To == w.To && l.ToVer == w.ToVer {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("missing chain link %+v in %+v", w, c.Chain)
		}
	}
}

func TestRealFirebaseConflict(t *testing.T) {
	c := Explain(loadFixture(t, "real_firebase_conflict.txt"))

	// The garbled "0 <4.1.1" blocker must not appear; the incompatibility
	// subject must be firebase_core.
	for _, b := range c.Blockers {
		if b.Package == "0" || b.Package == "4" {
			t.Errorf("version fragment leaked into blocker package: %+v", b)
		}
	}
	foundCore := false
	for _, b := range c.Blockers {
		if b.Package == "firebase_core" && strings.Contains(b.Reason, "firebase_auth") {
			foundCore = true
		}
	}
	if !foundCore {
		t.Errorf("expected firebase_core incompatibility blocker, got %+v", c.Blockers)
	}

	// The chain must include firebase_auth -> firebase_core -> platform interface.
	links(t, c, []Link{
		{From: "firebase_auth", To: "firebase_core", ToVer: "^3.15.2"},
		{From: "firebase_core", To: "firebase_core_platform_interface", ToVer: "^6.0.0"},
	})

	// The root "depends on both firebase_core 4.1.0 and firebase_auth" edges.
	links(t, c, []Link{
		{From: "fbase_app", To: "firebase_core", ToVer: "4.1.0"},
		{From: "fbase_app", To: "firebase_auth", ToVer: "^5.3.0"},
	})
}

func TestFirebaseConflict(t *testing.T) {
	c := Explain(loadFixture(t, "firebase_conflict.txt"))
	links(t, c, []Link{
		{From: "example", To: "firebase_auth", ToVer: "^5.3.0"},
		{From: "firebase_auth", To: "firebase_core", ToVer: "<4.0.0"},
		{From: "example", To: "firebase_core", ToVer: "^4.1.0"},
	})
	if len(c.Blockers) == 0 {
		t.Error("expected an incompatibility blocker")
	}
	if c.Blockers[0].Package != "firebase_core" {
		t.Errorf("blocker package = %q", c.Blockers[0].Package)
	}
	impl := c.Implicated()
	if !slices.Contains(impl, "firebase_auth") || !slices.Contains(impl, "firebase_core") {
		t.Errorf("implicated = %v, want firebase_auth and firebase_core", impl)
	}
	if c.HasSDKIssue() {
		t.Error("expected no SDK issue")
	}
}

func TestSDKConflict(t *testing.T) {
	c := Explain(loadFixture(t, "sdk_conflict.txt"))
	if !c.HasSDKIssue() {
		t.Fatal("expected SDK issue")
	}
	if len(c.SDK) < 2 {
		t.Fatalf("SDK = %+v", c.SDK)
	}
	// current SDK + required SDK from firebase_auth.
	hasCurrent := false
	for _, s := range c.SDK {
		if s.Current == "3.4.0" {
			hasCurrent = true
		}
		if s.Package == "firebase_auth" && s.Required == ">=3.6.0 <4.0.0" {
			hasCurrent = true
		}
	}
	if !hasCurrent {
		t.Errorf("expected current+required SDK parsing, got %+v", c.SDK)
	}
}

func TestMultiPkg(t *testing.T) {
	c := Explain(loadFixture(t, "multi_pkg.txt"))
	links(t, c, []Link{
		{From: "example", To: "foo", ToVer: "^1.0.0"},
		{From: "foo", To: "bar", ToVer: "^2.0.0"},
	})
}

func TestForbidden(t *testing.T) {
	c := Explain(loadFixture(t, "forbidden.txt"))
	links(t, c, []Link{
		{From: "example", To: "flutter_lints", ToVer: "^4.0.0"},
		{From: "flutter_lints", To: "lints", ToVer: "^4.0.0"},
	})
	// "flutter_lints is forbidden" should surface as a blocker.
	if len(c.Blockers) == 0 || c.Blockers[0].Package != "flutter_lints" {
		t.Errorf("expected flutter_lints forbidden blocker, got %+v", c.Blockers)
	}
}

func TestNoStopWordPackages(t *testing.T) {
	c := Explain(loadFixture(t, "firebase_conflict.txt"))
	for _, l := range c.Chain {
		if l.From == "which" || l.To == "which" || l.From == "both" || l.To == "both" {
			t.Errorf("stop-word leaked into chain: %+v", l)
		}
	}
}

// TestModernForbiddenConflict covers the real output modern pub emits when a
// pinned dependency blocks an upgrade: the blocker carries a version token
// ("dart_style 2.3.2 is forbidden"), which the original parser dropped.
func TestModernForbiddenConflict(t *testing.T) {
	c := Explain(loadFixture(t, "modern_forbidden_conflict.txt"))

	found := false
	for _, b := range c.Blockers {
		if b.Package == "dart_style" && b.Version == "2.3.2" && strings.Contains(b.Reason, "forbidden") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected blocker dart_style 2.3.2 is forbidden, got %+v", c.Blockers)
	}
	links(t, c, []Link{
		{From: "dart_style", To: "analyzer", ToVer: ">=5.12.0 <7.0.0"},
		{From: "smoke_app2", To: "analyzer", ToVer: "7.0.0"},
		{From: "smoke_app2", To: "dart_style", ToVer: "2.3.2"},
	})
	// The true blocker (dart_style) must be among the implicated packages so
	// the planner has a candidate to search.
	if !slices.Contains(c.Implicated(), "dart_style") {
		t.Errorf("implicated = %v, want dart_style", c.Implicated())
	}
}

// TestSDKMissingPackage covers the real output when the requested version
// depends on an SDK-provided package (macros/_macros) the installed Dart SDK
// does not ship.
func TestSDKMissingPackage(t *testing.T) {
	c := Explain(loadFixture(t, "sdk_missing_pkg.txt"))

	found := false
	for _, b := range c.Blockers {
		if b.Package == "_macros" && strings.Contains(b.Reason, "Dart SDK") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected _macros SDK-missing blocker, got %+v", c.Blockers)
	}
	links(t, c, []Link{
		{From: "analyzer", To: "_macros", ToVer: "0.3.1 from sdk"},
		{From: "smoke_app4", To: "analyzer", ToVer: "6.8.0"},
	})
	if c.HasSDKIssue() {
		t.Errorf("missing SDK package must not be mistaken for an SDK constraint bump: %+v", c.SDK)
	}
}

func TestExplainEmpty(t *testing.T) {
	c := Explain("")
	if len(c.Chain) != 0 || len(c.Blockers) != 0 || len(c.SDK) != 0 {
		t.Errorf("expected empty conflict, got %+v", c)
	}
}

func TestBlockerDescribe(t *testing.T) {
	b := Blocker{Package: "firebase_core", Version: "^4.1.0", Reason: "is incompatible with firebase_core <4.0.0"}
	if got := b.Describe(); got == "" {
		t.Error("expected describe output")
	}
}

func TestImplicatedSorted(t *testing.T) {
	c := &Conflict{
		Chain: []Link{
			{From: "zeta", To: "alpha"},
			{From: "alpha", To: "beta"},
		},
	}
	got := c.Implicated()
	want := []string{"alpha", "beta", "zeta"}
	if len(got) != len(want) {
		t.Fatalf("Implicated = %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Implicated = %v, want %v", got, want)
		}
	}
}
