// Package verifier is the integrity core of Thaw: it runs a trial resolution
// against the REAL dart/flutter toolchain in a scratch directory. Nothing is
// ever shown to the user as a fix unless the real resolver has resolved it.
package verifier

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	thawerrors "github.com/darkmintis/thaw/internal/errors"
	execx "github.com/darkmintis/thaw/internal/exec"
	"github.com/darkmintis/thaw/internal/project"
)

// Mode selects online vs offline trial resolution.
type Mode string

const (
	// ModeOnline hits the network (the fully authoritative check).
	ModeOnline Mode = "online"
	// ModeOffline resolves from the pub cache only; used as a fast first pass.
	ModeOffline Mode = "offline"
)

// Verifier resolves candidate pubspecs in temporary directories.
type Verifier struct {
	Runner execx.Runner
	Mode   Mode
	// Timeout bounds a single resolution attempt (0 = no bound).
	Timeout time.Duration
	// ProjectDir is the real project the candidate is being verified for.
	// When set, relative `path:` dependencies are rewritten to absolute paths
	// in the scratch pubspec and a pubspec_overrides.yaml (if present) is
	// copied into the scratch directory, so the trial resolution sees the same
	// dependency graph the real project would.
	ProjectDir string
}

// Result is the outcome of one trial resolution.
type Result struct {
	OK     bool
	Stdout string
	Stderr string
}

// FailureOutput returns the solver's failure text regardless of stream.
func (r *Result) FailureOutput() string {
	switch {
	case r.Stderr == "":
		return r.Stdout
	case r.Stdout == "":
		return r.Stderr
	default:
		return r.Stderr + "\n" + r.Stdout
	}
}

// Verify writes pubspec to a scratch directory and runs the real resolver
// against it. It never touches the real project directory.
func (v *Verifier) Verify(ctx context.Context, pubBinary string, pubspec []byte) (*Result, error) {
	dir, err := os.MkdirTemp("", "thaw-verify-*")
	if err != nil {
		return nil, thawerrors.Wrap(thawerrors.ClassApply, "creating scratch directory", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	if err := v.writeScratchPubspec(dir, pubspec); err != nil {
		return nil, err
	}

	runCtx := ctx
	cancel := func() {}
	if v.Timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, v.Timeout)
	}
	defer cancel()

	args := []string{"pub", "get"}
	if v.Mode == ModeOffline {
		args = append(args, "--offline")
	}
	stdout, err := v.Runner.Run(runCtx, dir, pubBinary, args...)
	if err != nil {
		// Timeouts/cancellations are infrastructure problems, not "this
		// combination doesn't resolve" — propagate them distinctly.
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return nil, thawerrors.Wrap(thawerrors.ClassExec, "trial resolution timed out", err)
		}
		// The wrapped exec error carries the solver's stderr.
		return &Result{OK: false, Stdout: stdout, Stderr: thawerrors.StderrOf(err)}, nil
	}
	return &Result{OK: true, Stdout: stdout}, nil
}

// writeScratchPubspec writes the candidate pubspec (plus any
// pubspec_overrides.yaml from the real project) into the scratch directory,
// rewriting relative path dependencies so the scratch copy resolves the same
// local packages the real project would.
func (v *Verifier) writeScratchPubspec(dir string, pubspec []byte) error {
	content := pubspec
	if v.ProjectDir != "" {
		abs, err := project.AbsolutizePaths(content, v.ProjectDir)
		if err != nil {
			return thawerrors.Wrap(thawerrors.ClassProject, "preparing scratch pubspec.yaml", err)
		}
		content = abs
	}
	if err := os.WriteFile(filepath.Join(dir, "pubspec.yaml"), content, 0o644); err != nil {
		return thawerrors.Wrap(thawerrors.ClassApply, "writing scratch pubspec.yaml", err)
	}
	if v.ProjectDir == "" {
		return nil
	}
	overrides, err := os.ReadFile(filepath.Join(v.ProjectDir, "pubspec_overrides.yaml"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return thawerrors.Wrap(thawerrors.ClassProject, "reading pubspec_overrides.yaml", err)
	}
	absOverrides, err := project.AbsolutizePaths(overrides, v.ProjectDir)
	if err != nil {
		return thawerrors.Wrap(thawerrors.ClassProject, "preparing scratch pubspec_overrides.yaml", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pubspec_overrides.yaml"), absOverrides, 0o644); err != nil {
		return thawerrors.Wrap(thawerrors.ClassApply, "writing scratch pubspec_overrides.yaml", err)
	}
	return nil
}
