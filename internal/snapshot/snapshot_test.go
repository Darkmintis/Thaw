package snapshot

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/darkmintis/thaw/internal/project"
	"gopkg.in/yaml.v3"
)

// fakeRunner success string decides what the "resolver" pretends to do.
type fakeRunner struct {
	t       *testing.T
	resolve func(pubspec string) (bool, string)
}

func (f *fakeRunner) Run(ctx context.Context, dir, name string, args ...string) (string, error) {
	data, err := os.ReadFile(filepath.Join(dir, "pubspec.yaml"))
	if err != nil {
		f.t.Fatalf("runner: %v", err)
		return "", err
	}
	if ok, stderr := f.resolve(string(data)); ok {
		return "Resolving dependencies... Got dependencies!", nil
	} else if stderr != "" {
		return "", &exitErr{stderr}
	}
	return "", &exitErr{"version solving failed."}
}

type exitErr struct{ msg string }

func (e *exitErr) Error() string { return "exit status 1: " + e.msg }

const pubspecFixture = `name: example
version: 1.0.0
environment:
  sdk: ">=3.4.0 <4.0.0"
dependencies:
  firebase_core: ^3.8.1
  firebase_auth: ^5.3.0
`

// newProject creates a project dir + a Store pointed at a temp state dir.
func newProject(t *testing.T) (*Store, *project.Info, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pubspec.yaml"), []byte(pubspecFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	lock := "sdks:\n  dart: \">=3.4.0 <4.0.0\"\npackages:\n"
	if err := os.WriteFile(filepath.Join(dir, "pubspec.lock"), []byte(lock), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	info, err := project.Load(context.Background(), &fakeRunner{t: t}, dir)
	if err != nil {
		t.Fatal(err)
	}
	return st, info, dir
}

func applyChanges(t *testing.T, st *Store, info *project.Info, changes []project.Change, resolve func(string) (bool, string)) (*ApplyResult, error) {
	t.Helper()
	rr := &fakeRunner{t: t, resolve: resolve}
	return st.Apply(context.Background(), ApplyOptions{
		Project: info, Changes: changes, Runner: rr, PubBinary: "dart", Timeout: 30 * time.Second,
	})
}

func TestApplySuccessKeepsSnapshotForUndo(t *testing.T) {
	t.Setenv("THAW_STATE_DIR", t.TempDir())
	st, info, dir := newProject(t)

	changes := []project.Change{
		{Target: project.TargetDependencies, Package: "firebase_core", From: "^3.8.1", To: "4.1.0"},
		{Target: project.TargetDependencies, Package: "firebase_auth", From: "^5.3.0", To: "6.0.0"},
	}
	res, err := applyChanges(t, st, info, changes, func(pubspec string) (bool, string) {
		deps, _ := depsOf(t, pubspec)
		if deps["firebase_core"] == "4.1.0" && deps["firebase_auth"] == "6.0.0" {
			return true, ""
		}
		return false, "version solving failed."
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !res.Applied {
		t.Fatalf("expected applied, got %+v", res)
	}
	if res.RolledBack {
		t.Fatal("unexpected rollback")
	}
	if !st.Current() {
		t.Fatal("expected snapshot to be kept")
	}
	_ = dir
}

func depsOf(t *testing.T, pubspec string) (map[string]string, string) {
	t.Helper()
	var out struct {
		Dependencies map[string]string `yaml:"dependencies"`
		Environment  struct {
			SDK string `yaml:"sdk"`
		} `yaml:"environment"`
	}
	if err := yaml.Unmarshal([]byte(pubspec), &out); err != nil {
		t.Fatalf("parsing pubspec: %v", err)
	}
	return out.Dependencies, out.Environment.SDK
}

func TestApplyVerificationFailureRollsBack(t *testing.T) {
	t.Setenv("THAW_STATE_DIR", t.TempDir())
	st, info, dir := newProject(t)

	before, _ := os.ReadFile(filepath.Join(dir, "pubspec.yaml"))
	lockBefore, _ := os.ReadFile(filepath.Join(dir, "pubspec.lock"))

	changes := []project.Change{{Target: project.TargetDependencies, Package: "firebase_core", From: "^3.8.1", To: "4.1.0"}}
	res, err := applyChanges(t, st, info, changes, func(string) (bool, string) {
		return false, "Because example depends on firebase_auth ^5.3.0 which depends on firebase_core <4.0.0, version solving failed."
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !res.RolledBack {
		t.Fatalf("expected rollback, got %+v", res)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "pubspec.yaml"))
	lockAfter, _ := os.ReadFile(filepath.Join(dir, "pubspec.lock"))
	if string(after) != string(before) {
		t.Errorf("pubspec.yaml not restored:\n%s", after)
	}
	if string(lockAfter) != string(lockBefore) {
		t.Errorf("pubspec.lock not restored")
	}
	if st.Current() {
		t.Error("rolled-back apply must not leave a snapshot to undo")
	}
}

func TestUndoRestores(t *testing.T) {
	t.Setenv("THAW_STATE_DIR", t.TempDir())
	st, info, dir := newProject(t)

	lockBefore, _ := os.ReadFile(filepath.Join(dir, "pubspec.lock"))
	changes := []project.Change{{Target: project.TargetDependencies, Package: "firebase_core", From: "^3.8.1", To: "4.1.0"}}
	res, err := applyChanges(t, st, info, changes, func(string) (bool, string) { return true, "" })
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !res.Applied {
		t.Fatal("expected applied")
	}
	// After apply the pubspec shows the new constraint.
	applied, _ := os.ReadFile(filepath.Join(dir, "pubspec.yaml"))
	if string(applied) == pubspecFixture {
		t.Fatal("apply did not modify pubspec.yaml")
	}

	ures, err := st.Undo()
	if err != nil {
		t.Fatalf("Undo: %v", err)
	}
	if !ures.Restored {
		t.Fatal("expected restored")
	}
	back, _ := os.ReadFile(filepath.Join(dir, "pubspec.yaml"))
	if string(back) != pubspecFixture {
		t.Errorf("undo did not restore pubspec.yaml:\n%s", back)
	}
	lockAfterUndo, _ := os.ReadFile(filepath.Join(dir, "pubspec.lock"))
	if string(lockAfterUndo) != string(lockBefore) {
		t.Error("undo did not restore pubspec.lock")
	}
	if st.Current() {
		t.Error("undo should clear the snapshot")
	}
}

func TestUndoDetectsDrift(t *testing.T) {
	t.Setenv("THAW_STATE_DIR", t.TempDir())
	st, info, dir := newProject(t)

	changes := []project.Change{{Target: project.TargetDependencies, Package: "firebase_core", From: "^3.8.1", To: "4.1.0"}}
	res, err := applyChanges(t, st, info, changes, func(string) (bool, string) { return true, "" })
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !res.Applied {
		t.Fatal("expected applied")
	}
	// Simulate a manual edit after the apply.
	now, _ := os.ReadFile(filepath.Join(dir, "pubspec.yaml"))
	if err := os.WriteFile(filepath.Join(dir, "pubspec.yaml"), append(now, []byte("# manual edit\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	ures, err := st.Undo()
	if err != nil {
		t.Fatalf("Undo: %v", err)
	}
	if !ures.Drifted {
		t.Error("expected drift to be detected")
	}
}

func TestUndoNothing(t *testing.T) {
	t.Setenv("THAW_STATE_DIR", t.TempDir())
	st, _, _ := newProject(t)
	_, err := st.Undo()
	if err == nil {
		t.Fatal("expected error when nothing to undo")
	}
	if msg := err.Error(); msg == "" {
		t.Fatal("expected a clear message")
	}
}

func TestLockPreventsConcurrentApply(t *testing.T) {
	t.Setenv("THAW_STATE_DIR", t.TempDir())
	st, _, _ := newProject(t)
	if err := st.AcquireLock(); err != nil {
		t.Fatalf("first lock: %v", err)
	}
	if err := st.AcquireLock(); err == nil {
		t.Fatal("expected second lock to fail")
	}
	if err := st.ReleaseLock(); err != nil {
		t.Fatalf("release: %v", err)
	}
	if err := st.AcquireLock(); err != nil {
		t.Fatalf("re-lock after release: %v", err)
	}
	_ = st.ReleaseLock()
}

func TestStateDirUsesEnvOverride(t *testing.T) {
	t.Setenv("THAW_STATE_DIR", "C:\\thaw-test-state")
	dir, err := StateDir()
	if err != nil {
		t.Fatal(err)
	}
	if dir != "C:\\thaw-test-state" {
		t.Errorf("StateDir = %q", dir)
	}
}

// TestAtomicWriteCrashInvariant simulates a process killed mid-write: a
// partial temporary file is left behind in the target directory (exactly what
// a crash between temp-write and rename leaves). The real file must stay
// byte-for-byte intact, and the next atomic write must not be confused by the
// leftover.
func TestAtomicWriteCrashInvariant(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pubspec.yaml")
	original := []byte("name: example\nversion: 1.0.0\n")

	if err := atomicWrite(path, original, 0o644); err != nil {
		t.Fatalf("initial write: %v", err)
	}

	// Simulate a crash: a partial temp file with garbage, exactly the shape
	// atomicWrite leaves on interruption (thaw-*.tmp sibling).
	if err := os.WriteFile(filepath.Join(dir, "thaw-crash-leftover.tmp"), []byte("partial data"), 0o644); err != nil {
		t.Fatal(err)
	}

	// The real file is untouched by the leftover.
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(original) {
		t.Fatalf("crash corrupted the real file: %q", got)
	}

	// A subsequent write must succeed and fully replace the content.
	updated := []byte("name: example\nversion: 2.0.0\n")
	if err := atomicWrite(path, updated, 0o644); err != nil {
		t.Fatalf("write after crash: %v", err)
	}
	got, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(updated) {
		t.Fatalf("post-crash write corrupt: %q", got)
	}
}

// lockLeakRunner mimics a resolver that writes a pubspec.lock before failing,
// so a rolled-back apply on a lockless project must clean that file up.
type lockLeakRunner struct{}

func (lockLeakRunner) Run(_ context.Context, dir, name string, args ...string) (string, error) {
	_ = os.WriteFile(filepath.Join(dir, "pubspec.lock"), []byte("packages:\n"), 0o644)
	return "", errors.New("exit status 1: version solving failed")
}

// TestApplyRollbackRemovesGeneratedLock covers a project that had no
// pubspec.lock before the apply: when verification fails, the lockfile the
// resolver created must not be left behind ("your project is unchanged").
func TestApplyRollbackRemovesGeneratedLock(t *testing.T) {
	t.Setenv("THAW_STATE_DIR", t.TempDir())
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pubspec.yaml"), []byte(pubspecFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	info, err := project.Load(context.Background(), &fakeRunner{t: t}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Lock != nil {
		t.Fatal("fixture should have no pubspec.lock")
	}

	res, err := st.Apply(context.Background(), ApplyOptions{
		Project: info,
		Changes: []project.Change{{Target: project.TargetSDK, From: ">=3.4.0 <4.0.0", To: ">=3.5.0 <4.0.0"}},
		Runner:  lockLeakRunner{}, PubBinary: "dart", Timeout: 30 * time.Second,
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !res.RolledBack {
		t.Fatalf("expected rollback, got %+v", res)
	}
	if _, err := os.Stat(filepath.Join(dir, "pubspec.lock")); !os.IsNotExist(err) {
		t.Error("rollback left a pubspec.lock behind on a lockless project")
	}
	back, _ := os.ReadFile(filepath.Join(dir, "pubspec.yaml"))
	if string(back) != pubspecFixture {
		t.Errorf("pubspec.yaml not restored:\n%s", back)
	}
}

// TestApplyCannotWriteLeavesNoState verifies the §7 apply contract: if the
// project cannot be written, fail before snapshotting anything — no partial
// state is ever created.
func TestApplyCannotWriteLeavesNoState(t *testing.T) {
	t.Setenv("THAW_STATE_DIR", t.TempDir())
	st, info, dir := newProject(t)

	// Break the project directory from underneath the store: make the path that
	// should be the directory resolve to a plain file, so reading the pubspec
	// (and writing temp files in its parent) fails cleanly.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, []byte("now a file, not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}

	changes := []project.Change{{Target: project.TargetDependencies, Package: "firebase_core", From: "^3.8.1", To: "4.1.0"}}
	_, err := st.Apply(context.Background(), ApplyOptions{
		Project: info, Changes: changes, Runner: &fakeRunner{t: t, resolve: func(string) (bool, string) { return true, "" }},
		PubBinary: "dart", Timeout: 30 * time.Second,
	})
	if err == nil {
		t.Fatal("expected Apply to fail when the project cannot be written")
	}
	if st.Current() {
		t.Error("Apply must not leave a snapshot (undo state) when it failed before writing")
	}
}
