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

	thawerrors "github.com/darkmintis/Thaw/internal/errors"
	execx "github.com/darkmintis/Thaw/internal/exec"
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
	defer os.RemoveAll(dir)

	if err := os.WriteFile(filepath.Join(dir, "pubspec.yaml"), pubspec, 0o644); err != nil {
		return nil, thawerrors.Wrap(thawerrors.ClassApply, "writing scratch pubspec.yaml", err)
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
