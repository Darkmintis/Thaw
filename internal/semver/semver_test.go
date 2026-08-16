package semver

import (
	"reflect"
	"testing"
)

func TestParse(t *testing.T) {
	cases := []struct {
		in      string
		wantErr bool
		want    Version
	}{
		{in: "1.2.3", want: Version{Major: 1, Minor: 2, Patch: 3}},
		{in: "4.1.0", want: Version{Major: 4, Minor: 1, Patch: 0}},
		{in: "0.0.0", want: Version{Major: 0, Minor: 0, Patch: 0}},
		{in: "1.2", want: Version{Major: 1, Minor: 2, Patch: 0}},
		{in: "1.2.3-alpha.1", want: Version{Major: 1, Minor: 2, Patch: 3, Pre: []string{"alpha", "1"}}},
		{in: "1.2.3+meta", want: Version{Major: 1, Minor: 2, Patch: 3, Meta: "meta"}},
		{in: "1.2.3-dev+exp.sha.123", want: Version{Major: 1, Minor: 2, Patch: 3, Pre: []string{"dev"}, Meta: "exp.sha.123"}},
		{in: "1.2.3.4", wantErr: true},
		{in: "abc", wantErr: true},
		{in: "1..3", wantErr: true},
		{in: "", wantErr: true},
		{in: "-1.0.0", wantErr: true},
	}
	for _, c := range cases {
		got, err := Parse(c.in)
		if c.wantErr {
			if err == nil {
				t.Errorf("Parse(%q): expected error, got %v", c.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("Parse(%q): unexpected error %v", c.in, err)
			continue
		}
		c.want.orig = c.in
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("Parse(%q) = %+v, want %+v", c.in, got, c.want)
		}
	}
}

func TestCompareOrdering(t *testing.T) {
	// Must be strictly ascending.
	seq := []string{
		"1.0.0-alpha",
		"1.0.0-alpha.1",
		"1.0.0-alpha.beta",
		"1.0.0-beta",
		"1.0.0-beta.2",
		"1.0.0-beta.11",
		"1.0.0-rc.1",
		"1.0.0",
		"1.0.1",
		"1.1.0",
		"2.0.0",
	}
	for i := 0; i < len(seq)-1; i++ {
		a := MustParse(seq[i])
		b := MustParse(seq[i+1])
		if !a.Less(b) {
			t.Errorf("expected %s < %s", seq[i], seq[i+1])
		}
		if b.Less(a) {
			t.Errorf("expected %s not < %s", seq[i+1], seq[i])
		}
		if a.Equal(b) {
			t.Errorf("expected %s != %s", seq[i], seq[i+1])
		}
	}
}

func TestEqualIgnoresMetadata(t *testing.T) {
	a := MustParse("1.2.3")
	b := MustParse("1.2.3+build.5")
	if !a.Equal(b) {
		t.Errorf("expected 1.2.3 == 1.2.3+build.5")
	}
	if a.Compare(b) != 0 {
		t.Errorf("expected equal comparison")
	}
}

func TestSortStrings(t *testing.T) {
	in := []string{"2.0.0", "1.0.0", "1.0.10", "1.0.2", "bad", "1.1.0"}
	got := SortStrings(in)
	want := []string{"1.0.0", "1.0.2", "1.0.10", "1.1.0", "2.0.0"}
	if len(got) != len(want) {
		t.Fatalf("SortStrings = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("SortStrings = %v, want %v", got, want)
		}
	}
}

func TestStringRoundTrip(t *testing.T) {
	for _, in := range []string{"1.2.3", "4.1.0", "0.0.0-0", "3.5.0-152.0.dev"} {
		v := MustParse(in)
		if v.String() != in {
			t.Errorf("String() = %q, want %q", v.String(), in)
		}
	}
}
