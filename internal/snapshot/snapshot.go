// Package snapshot implements the apply/undo safety layer: pre-apply backups
// stored outside the project, atomic writes for every mutation of real
// project files, automatic rollback on verification failure, and single-level
// undo.
package snapshot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	thawerrors "github.com/darkmintis/thaw/internal/errors"
	execx "github.com/darkmintis/thaw/internal/exec"
	"github.com/darkmintis/thaw/internal/project"
)

// StateDir returns Thaw's state directory (~/.thaw, or $THAW_STATE_DIR for
// tests). Snapshots never live inside the project they describe, so they can
// never be committed or carried into a fresh checkout by accident.
func StateDir() (string, error) {
	if override := os.Getenv("THAW_STATE_DIR"); override != "" {
		return override, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", thawerrors.Wrap(thawerrors.ClassEnv, "could not determine home directory", err)
	}
	return filepath.Join(home, ".thaw"), nil
}

// Store manages lock and snapshot state for one project.
type Store struct {
	projectDir string
	hash       string
	snapDir    string
	lockPath   string
}

const snapshotFile = "snapshot.json"

// Open prepares the state locations for a project. A short content hash of the
// absolute project path keys its snapshot directory.
func Open(projectDir string) (*Store, error) {
	root, err := StateDir()
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(projectDir)
	if err != nil {
		return nil, thawerrors.Wrap(thawerrors.ClassProject, "resolving project path", err)
	}
	sum := sha256.Sum256([]byte(abs))
	hash := hex.EncodeToString(sum[:])[:12]
	s := &Store{
		projectDir: projectDir,
		hash:       hash,
		snapDir:    filepath.Join(root, "snapshots", hash),
		lockPath:   filepath.Join(root, "locks", hash+".lock"),
	}
	if err := os.MkdirAll(s.snapDir, 0o755); err != nil {
		return nil, thawerrors.WrapHint(thawerrors.ClassProject,
			fmt.Sprintf("creating state directory %s: %v", s.snapDir, err),
			"check permissions on THAW_STATE_DIR or ~/.thaw", err)
	}
	if err := os.MkdirAll(filepath.Dir(s.lockPath), 0o755); err != nil {
		return nil, thawerrors.Wrap(thawerrors.ClassProject, "creating lock directory", err)
	}
	return s, nil
}

// AcquireLock claims the per-project lock; fails clearly if another thaw apply
// holds it (or a crashed one left it behind).
func (s *Store) AcquireLock() error {
	f, err := os.OpenFile(s.lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		if os.IsExist(err) {
			return thawerrors.WrapHint(thawerrors.ClassProject,
				"another Thaw apply is already in progress",
				"delete "+s.lockPath+" if no apply is running", err)
		}
		return thawerrors.Wrap(thawerrors.ClassProject, "acquiring lock", err)
	}
	_, _ = fmt.Fprintf(f, "pid=%d\ncreated=%s\n", os.Getpid(), time.Now().Format(time.RFC3339))
	_ = f.Close()
	return nil
}

// ReleaseLock removes the lock file.
func (s *Store) ReleaseLock() error {
	if err := os.Remove(s.lockPath); err != nil && !os.IsNotExist(err) {
		return thawerrors.Wrap(thawerrors.ClassProject, "releasing lock", err)
	}
	return nil
}

// snapshotPath points at the JSON metadata describing the last apply.
func (s *Store) snapshotPath() string { return filepath.Join(s.snapDir, snapshotFile) }

// Current reports whether a snapshot exists (i.e. undo has something to
// restore).
func (s *Store) Current() bool {
	_, err := os.Stat(s.snapshotPath())
	return err == nil
}

// PendingDrift reports whether the project's pubspec.yaml has changed since the
// last apply, without restoring anything. Callers ask before calling Undo.
func (s *Store) PendingDrift() (bool, error) {
	snap, err := s.load()
	if err != nil {
		return false, err
	}
	return s.drifted(snap)
}

// Snapshot is the recorded before-state plus metadata for undo.
type Snapshot struct {
	CreatedAt  time.Time        `json:"created_at"`
	ProjectDir string           `json:"project_dir"`
	Changes    []project.Change `json:"changes"`
	Files      SnapshotFiles    `json:"files"`
}

// SnapshotFiles carries the exact before/after contents of each touched file.
type SnapshotFiles struct {
	// Before byte-for-byte contents of the real files we might revert.
	PubspecYAML []byte `json:"pubspec_yaml"`
	PubspecLock []byte `json:"pubspec_lock"`
	// After is the pubspec.yaml text the apply wrote, for drift detection.
	PubspecAfter string `json:"pubspec_after"`
}

// ApplyOptions for a single apply.
type ApplyOptions struct {
	Project   *project.Info
	Changes   []project.Change
	Runner    execx.Runner
	PubBinary string
	Timeout   time.Duration
}

// ApplyResult reports the outcome: exactly one of Applied or RolledBack. There
// is no "half applied" state.
type ApplyResult struct {
	Applied    bool
	RolledBack bool
	Changes    []project.Change
	// Before/After show what the pubspec looked like before and after editing.
	Before string `json:"before"`
	After  string `json:"after"`
	// Output is the real resolver's output from the verification run.
	Output string `json:"output"`
}

// Apply runs the full apply flow: preflight -> snapshot -> atomic edit ->
// real-resolver verification -> keep or automatic rollback.
func (s *Store) Apply(ctx context.Context, opts ApplyOptions) (*ApplyResult, error) {
	if err := s.AcquireLock(); err != nil {
		return nil, err
	}
	defer func() { _ = s.ReleaseLock() }()

	content, err := os.ReadFile(opts.Project.PubspecPath)
	if err != nil {
		return nil, thawerrors.WrapHint(thawerrors.ClassApply,
			"cannot read pubspec.yaml",
			"check the file exists and is readable", err)
	}

	// Preflight: verify we could write before snapshotting anything.
	if err := probeWritable(opts.Project.PubspecPath); err != nil {
		return nil, err
	}

	after, err := project.EditPubspec(content, opts.Changes)
	if err != nil {
		return nil, err
	}
	if string(after) == string(content) {
		return nil, thawerrors.WrapHint(thawerrors.ClassApply,
			"the proposed changes did not modify pubspec.yaml",
			"the requested versions may already be in place", err)
	}

	res := &ApplyResult{Changes: opts.Changes, Before: string(content), After: string(after)}

	// Snapshot the untouched files BEFORE applying anything.
	files, err := s.readProjectFiles()
	if err != nil {
		return nil, err
	}
	snap := &Snapshot{
		CreatedAt:  time.Now(),
		ProjectDir: s.projectDir,
		Changes:    opts.Changes,
		Files: SnapshotFiles{
			PubspecYAML:  files["pubspec.yaml"],
			PubspecLock:  files["pubspec.lock"],
			PubspecAfter: string(after),
		},
	}
	if err := s.saveSnapshotFiles(snap); err != nil {
		return nil, err
	}

	// Atomic edit of the real pubspec.
	if err := atomicWrite(opts.Project.PubspecPath, after, 0o644); err != nil {
		return nil, err
	}

	// Run the real resolver against the real project; if it resolves, this
	// also rewrites pubspec.lock.
	ctx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()
	out, err := opts.Runner.Run(ctx, s.projectDir, opts.PubBinary, "pub", "get")
	res.Output = out
	if err != nil {
		// Automatic rollback — always, no exceptions.
		if rerr := s.restore(snap); rerr != nil {
			return nil, fmt.Errorf("apply failed (%v) and additionally failed to restore snapshot: %v", err, rerr)
		}
		if stderr := thawerrors.StderrOf(err); stderr != "" {
			res.Output = trimStderr(stderr)
		}
		res.RolledBack = true
		_ = s.Clear()
		return res, nil
	}

	// Keep the changes; record the kept snapshot so undo can restore it.
	if err := s.saveSnapshotMeta(snap); err != nil {
		return nil, err
	}
	res.Applied = true
	return res, nil
}

func trimStderr(s string) string {
	const max = 8000
	if len(s) > max {
		return s[:max] + "\n... (truncated)"
	}
	return s
}

// UndoResult reports the outcome of an undo.
type UndoResult struct {
	Restored   bool
	Drifted    bool
	ProjectDir string
	Changes    []project.Change
}

// Undo restores the single most recent snapshot after a drift check.
func (s *Store) Undo() (*UndoResult, error) {
	if err := s.AcquireLock(); err != nil {
		return nil, err
	}
	defer func() { _ = s.ReleaseLock() }()

	snap, err := s.load()
	if err != nil {
		return nil, err
	}
	drifted, err := s.drifted(snap)
	if err != nil {
		return nil, err
	}
	if err := s.restore(snap); err != nil {
		return nil, err
	}
	_ = s.Clear()
	return &UndoResult{Restored: true, Drifted: drifted, ProjectDir: snap.ProjectDir, Changes: snap.Changes}, nil
}

// drifted reports whether pubspec.yaml no longer matches what the last apply
// produced (i.e. the user edited it since, and undo would discard that work).
func (s *Store) drifted(snap *Snapshot) (bool, error) {
	cur, err := os.ReadFile(filepath.Join(s.projectDir, "pubspec.yaml"))
	if err != nil && !os.IsNotExist(err) {
		return false, thawerrors.Wrap(thawerrors.ClassProject, "reading pubspec.yaml for drift check", err)
	}
	if snap.Files.PubspecAfter != "" && string(cur) != snap.Files.PubspecAfter {
		return true, nil
	}
	return false, nil
}

// restore writes the snapshot's before contents back over the real files.
// A file that did not exist before the apply (nil snapshot data) is removed,
// so a failed apply on a lockless project does not leave a generated
// pubspec.lock behind.
func (s *Store) restore(snap *Snapshot) error {
	rel := []struct {
		name string
		data []byte
	}{
		{"pubspec.yaml", snap.Files.PubspecYAML},
		{"pubspec.lock", snap.Files.PubspecLock},
	}
	for _, f := range rel {
		target := filepath.Join(s.projectDir, f.name)
		if f.data == nil {
			if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("removing %s created during apply: %w", f.name, err)
			}
			continue
		}
		if err := atomicWrite(target, f.data, 0o644); err != nil {
			return fmt.Errorf("restoring %s: %w", f.name, err)
		}
	}
	return nil
}

// Clear removes the snapshot after a completed apply/undo.
func (s *Store) Clear() error {
	_ = os.Remove(s.snapshotPath())
	_ = os.Remove(filepath.Join(s.snapDir, "pubspec.yaml"))
	_ = os.Remove(filepath.Join(s.snapDir, "pubspec.lock"))
	return nil
}

// readProjectFiles returns the current contents of the files Thaw may touch.
func (s *Store) readProjectFiles() (map[string][]byte, error) {
	files := map[string][]byte{}
	for _, rel := range []string{"pubspec.yaml", "pubspec.lock"} {
		data, err := os.ReadFile(filepath.Join(s.projectDir, rel))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, thawerrors.Wrap(thawerrors.ClassProject, "reading "+rel, err)
		}
		files[rel] = data
	}
	return files, nil
}

func (s *Store) saveSnapshotFiles(snap *Snapshot) error {
	// The lock content is a secondary backup; the JSON meta is the source.
	if err := atomicWrite(filepath.Join(s.snapDir, "pubspec.yaml"), snap.Files.PubspecYAML, 0o644); err != nil {
		return err
	}
	if snap.Files.PubspecLock != nil {
		if err := atomicWrite(filepath.Join(s.snapDir, "pubspec.lock"), snap.Files.PubspecLock, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) saveSnapshotMeta(snap *Snapshot) error {
	data, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return thawerrors.Wrap(thawerrors.ClassProject, "encoding snapshot", err)
	}
	return atomicWrite(s.snapshotPath(), data, 0o644)
}

func (s *Store) load() (*Snapshot, error) {
	data, err := os.ReadFile(s.snapshotPath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, thawerrors.WrapHint(thawerrors.ClassProject,
				"Nothing to undo — no previous Thaw changes found.",
				"run `thaw <package>@<version>` first to apply a change", err)
		}
		return nil, thawerrors.Wrap(thawerrors.ClassProject, "reading snapshot", err)
	}
	var snap Snapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return nil, thawerrors.Wrap(thawerrors.ClassProject, "decoding snapshot", err)
	}
	return &snap, nil
}

// probeWritable verifies the file's directory accepts a new temp file, so we
// fail before creating any snapshot state if we cannot write.
func probeWritable(path string) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "thaw-writecheck-*.tmp")
	if err != nil {
		return thawerrors.WrapHint(thawerrors.ClassApply,
			fmt.Sprintf("cannot write to %s: %v", path, err),
			"check file/folder permissions and retry", err)
	}
	name := tmp.Name()
	_ = tmp.Close()
	_ = os.Remove(name)
	return nil
}

// atomicWrite writes to a temp file in the same directory then renames over
// the target, so a killed process can never leave a partially written file.
func atomicWrite(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "thaw-*.tmp")
	if err != nil {
		return thawerrors.Wrap(thawerrors.ClassApply, "creating temp file", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return thawerrors.Wrap(thawerrors.ClassApply, "writing file", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return thawerrors.Wrap(thawerrors.ClassApply, "closing file", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return thawerrors.Wrap(thawerrors.ClassApply, "finalizing file", err)
	}
	return nil
}
