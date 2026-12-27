//go:build integration

package snapshot

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	execx "github.com/darkmintis/thaw/internal/exec"
	"github.com/darkmintis/thaw/internal/project"
)

func TestRealDartApplyUndoRoundTrip(t *testing.T) {
	bin, err := execx.LookPath("dart")
	if err != nil {
		t.Skip("dart not on PATH; skipping real-toolchain integration test")
	}

	t.Setenv("THAW_STATE_DIR", filepath.Join(t.TempDir(), "state"))
	dir := t.TempDir()
	pubspec := "name: app\nenvironment:\n  sdk: \">=3.4.0 <4.0.0\"\n"
	if err := os.WriteFile(filepath.Join(dir, "pubspec.yaml"), []byte(pubspec), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := project.Load(context.Background(), &execx.RealRunner{}, dir)
	if err != nil {
		t.Fatal(err)
	}

	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	// Apply an SDK-constraint change that a real `dart pub get` accepts.
	changes := []project.Change{{Target: project.TargetSDK, Package: "", From: ">=3.4.0 <4.0.0", To: ">=3.5.0 <4.0.0"}}
	res, err := st.Apply(context.Background(), ApplyOptions{
		Project: info, Changes: changes, Runner: &execx.RealRunner{}, PubBinary: bin, Timeout: 3 * time.Minute,
	})
	if err != nil {
		t.Fatalf("Apply (real dart): %v", err)
	}
	if !res.Applied {
		t.Fatalf("expected applied, got %+v", res)
	}
	if !st.Current() {
		t.Fatal("expected a snapshot to be kept for undo")
	}

	ur, err := st.Undo()
	if err != nil {
		t.Fatalf("Undo: %v", err)
	}
	if !ur.Restored {
		t.Fatal("expected restore")
	}
	got, _ := os.ReadFile(filepath.Join(dir, "pubspec.yaml"))
	if string(got) != pubspec {
		t.Errorf("undo did not restore original pubspec:\n%s", got)
	}
}
