package verifier

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	thawerrors "github.com/darkmintis/Thaw/internal/errors"
)

// recordingRunner records invocations and returns scripted results.
type recordingRunner struct {
	calls   [][]string
	dirs    []string
	scratch []string
	ok      bool
	stderr  string
	err     error
}

func (r *recordingRunner) Run(ctx context.Context, dir, name string, args ...string) (string, error) {
	r.calls = append(r.calls, append([]string{name}, args...))
	r.dirs = append(r.dirs, dir)
	if data, err := os.ReadFile(filepath.Join(dir, "pubspec.yaml")); err == nil {
		r.scratch = append(r.scratch, string(data))
	} else {
		r.scratch = append(r.scratch, "")
	}
	if r.err != nil {
		return "", r.err
	}
	if !r.ok {
		return "", thawerrors.WrapStderr(thawerrors.ClassExec, "pub get failed", r.stderr, &errExit{})
	}
	return "Resolving dependencies... Got dependencies!", nil
}

type errExit struct{}

func (*errExit) Error() string { return "exit status 1" }

func TestVerifySuccessWritesScratchPubspec(t *testing.T) {
	rr := &recordingRunner{ok: true}
	v := &Verifier{Runner: rr, Mode: ModeOnline, Timeout: 30 * time.Second}
	res, err := v.Verify(context.Background(), "dart", []byte("name: x\n"))
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if !res.OK {
		t.Fatal("expected success")
	}
	if len(rr.calls) != 1 {
		t.Fatalf("calls = %v", rr.calls)
	}
	got := rr.calls[0]
	want := []string{"dart", "pub", "get"}
	if !slices.Equal(got, want) {
		t.Errorf("call = %v, want %v", got, want)
	}
	// Scratch pubspec must exist and be cleaned up.
	if len(rr.scratch) != 1 || rr.scratch[0] != "name: x\n" {
		t.Fatalf("scratch pubspec = %q", rr.scratch)
	}
	if _, err := os.Stat(rr.dirs[0]); !os.IsNotExist(err) {
		t.Errorf("scratch dir should be cleaned up")
	}
}

func TestVerifyOfflineMode(t *testing.T) {
	rr := &recordingRunner{ok: true}
	v := &Verifier{Runner: rr, Mode: ModeOffline}
	if _, err := v.Verify(context.Background(), "flutter", []byte("name: x\n")); err != nil {
		t.Fatalf("Verify: %v", err)
	}
	got := rr.calls[0]
	want := []string{"flutter", "pub", "get", "--offline"}
	if !slices.Equal(got, want) {
		t.Errorf("call = %v, want %v", got, want)
	}
}

func TestVerifyFailure(t *testing.T) {
	rr := &recordingRunner{stderr: "Because example depends on foo ^1.0.0, version solving failed."}
	v := &Verifier{Runner: rr, Mode: ModeOnline}
	res, err := v.Verify(context.Background(), "dart", []byte("name: x\n"))
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if res.OK {
		t.Fatal("expected failure")
	}
	if !strings.Contains(res.FailureOutput(), "version solving failed") {
		t.Errorf("failure output missing solver text: %q", res.FailureOutput())
	}
}

func TestVerifyRunnerErrorPropagates(t *testing.T) {
	rr := &recordingRunner{err: context.DeadlineExceeded}
	v := &Verifier{Runner: rr, Timeout: time.Second}
	_, err := v.Verify(context.Background(), "dart", []byte("name: x\n"))
	if err == nil {
		t.Fatal("expected runner error to propagate")
	}
}
