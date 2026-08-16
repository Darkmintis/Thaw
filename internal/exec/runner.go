// Package execx executes external toolchain commands (mockable boundary).
package execx

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync/atomic"

	thawerrors "github.com/darkmintis/Thaw/internal/errors"
)

// Runner executes external commands (mockable boundary).
type Runner interface {
	Run(ctx context.Context, dir string, name string, args ...string) (stdout string, err error)
}

var verboseFlag atomic.Bool

// SetVerbose controls whether command stderr is streamed live (and full logs on failure).
func SetVerbose(v bool) { verboseFlag.Store(v) }

// Verbose is true when --verbose was set or THAW_VERBOSE=1.
func Verbose() bool {
	if verboseFlag.Load() {
		return true
	}
	return os.Getenv("THAW_VERBOSE") == "1" || os.Getenv("THAW_VERBOSE") == "true"
}

// RealRunner shells out via os/exec with context-based cancellation.
type RealRunner struct {
	Stdout io.Writer
	Stderr io.Writer
}

// Run executes name with args in dir, capturing stdout and stderr. Every
// invocation is context-bounded so callers can enforce timeouts.
func (r *RealRunner) Run(ctx context.Context, dir string, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	if r.Stdout != nil {
		cmd.Stdout = io.MultiWriter(&outBuf, r.Stdout)
	}
	// Always capture stderr for diagnosis. Stream live only in verbose mode.
	cmd.Stderr = &errBuf
	if r.Stderr != nil && Verbose() {
		cmd.Stderr = io.MultiWriter(&errBuf, r.Stderr)
	}
	if err := cmd.Run(); err != nil {
		stderr := errBuf.String()
		return outBuf.String(), thawerrors.WrapStderr(thawerrors.ClassExec,
			fmt.Sprintf("running %s %v", name, args), stderr, err)
	}
	return outBuf.String(), nil
}

// LookPath checks if a binary exists on PATH.
func LookPath(name string) (string, error) {
	return exec.LookPath(name)
}
