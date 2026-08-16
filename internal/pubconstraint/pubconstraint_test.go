package pubconstraint

import (
	"testing"

	"github.com/darkmintis/Thaw/internal/semver"
)

func v(t *testing.T, s string) semver.Version {
	t.Helper()
	ver, err := semver.Parse(s)
	if err != nil {
		t.Fatalf("parse %q: %v", s, err)
	}
	return ver
}

func TestParse(t *testing.T) {
	cases := []struct {
		in   string
		any  bool
		none bool
	}{
		{in: "any", any: true},
		{in: "", any: true},
		{in: ">=1.0.0"},
		{in: "^1.2.3"},
		{in: ">=1.0.0 <2.0.0"},
		{in: ">=1.0.0 || <0.5.0"},
	}
	for _, c := range cases {
		got, err := Parse(c.in)
		if err != nil {
			t.Errorf("Parse(%q): unexpected error %v", c.in, err)
			continue
		}
		if got.Any() != c.any {
			t.Errorf("Parse(%q).Any() = %v, want %v", c.in, got.Any(), c.any)
		}
	}
}

func TestAllows(t *testing.T) {
	cases := []struct {
		constraint string
		version    string
		want       bool
	}{
		{"any", "0.1.0", true},
		{"any", "99.9.9", true},

		{"1.2.3", "1.2.3", true},
		{"1.2.3", "1.2.4", false},
		{"1.2.3", "1.2.3-alpha", false},

		{"^1.2.3", "1.2.3", true},
		{"^1.2.3", "1.9.9", true},
		{"^1.2.3", "2.0.0", false},
		{"^1.2.3", "1.2.2", false},

		{"^0.2.3", "0.2.3", true},
		{"^0.2.3", "0.2.99", true},
		{"^0.2.3", "0.3.0", false},
		{"^0.2.3", "0.2.2", false},

		{"^0.0.3", "0.0.3", true},
		{"^0.0.3", "0.0.4", false},

		{">=1.0.0 <2.0.0", "1.5.0", true},
		{">=1.0.0 <2.0.0", "2.0.0", false},
		{">=1.0.0 <2.0.0", "0.9.9", false},

		{">=1.0.0", "0.9.9", false},
		{">=1.0.0", "1.0.0", true},
		{">1.0.0", "1.0.0", false},
		{">1.0.0", "1.0.1", true},
		{"<=2.0.0", "2.0.0", true},
		{"<=2.0.0", "2.0.1", false},
		{"<2.0.0", "1.9.9", true},
		{"<2.0.0", "2.0.0", false},

		{"!=1.5.0", "1.4.0", true},
		{"!=1.5.0", "1.5.0", false},

		{">=1.0.0 || <0.5.0", "0.4.0", true},
		{">=1.0.0 || <0.5.0", "0.7.0", false},
		{">=1.0.0 || <0.5.0", "1.0.0", true},

		// Impossible range matches nothing.
		{">=2.0.0 <1.0.0", "1.5.0", false},
		{">=2.0.0 <1.0.0", "2.0.0", false},

		// Prerelease gating.
		{">=1.0.0", "1.5.0-dev", false},
		{"^1.0.0", "1.0.0-beta", false},
		{">=1.0.0-beta", "1.0.0-beta", true},
		{">=1.0.0-beta", "1.0.0", true},
	}
	for _, c := range cases {
		con, err := Parse(c.constraint)
		if err != nil {
			t.Errorf("Parse(%q): unexpected error %v", c.constraint, err)
			continue
		}
		got := con.Allows(v(t, c.version))
		if got != c.want {
			t.Errorf("Parse(%q).Allows(%q) = %v, want %v", c.constraint, c.version, got, c.want)
		}
	}
}

func TestStringRoundTrip(t *testing.T) {
	for _, in := range []string{
		"^1.2.3",
		">=1.0.0 <2.0.0",
		"any",
	} {
		con, err := Parse(in)
		if err != nil {
			t.Fatalf("Parse(%q): %v", in, err)
		}
		if !con.Any() {
			if _, err := Parse(con.String()); err != nil {
				t.Errorf("reparse of %q failed: %v", con.String(), err)
			}
		}
	}
}
