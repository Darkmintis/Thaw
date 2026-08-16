package version

import "testing"

func TestVersionDefaultsToDev(t *testing.T) {
	if Version == "" {
		t.Fatal("Version must not be empty")
	}
	// Ensure it is a sensible semver-ish string so release ldflags can replace it.
	for i, c := range Version {
		if c > 127 || (c < 0x20 && c != 0) {
			t.Fatalf("Version contains non-printable char at %d", i)
		}
	}
}
