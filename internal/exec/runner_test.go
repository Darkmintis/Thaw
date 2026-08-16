package execx

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	thawerrors "github.com/darkmintis/Thaw/internal/errors"
)

// helperEnv re-executes the test binary as a child process with a known
// script, mimicking an external toolchain command. This is the standard Go
// pattern for exercising os/exec without mocking away the boundary.
const helperEnv = "THAW_EXEC_HELPER"

func helperMain() {
	if os.Getenv(helperEnv) == "" {
		return
	}
	type args struct {
		Script string `json:"script"`
	}
	var a args
	if err := json.Unmarshal([]byte(os.Getenv("THAW_EXEC_HELPER_ARGS")), &a); err != nil {
		os.Exit(9)
	}
	switch a.Script {
	case "stdout_stderr":
		_, _ = os.Stdout.WriteString("SUCCESS\n")
		_, _ = os.Stderr.WriteString("WARNING: something\n")
		os.Exit(0)
	case "fail_stderr":
		_, _ = os.Stderr.WriteString("version solving failed.\nBecause x depends on y, version solving failed.\n")
		os.Exit(1)
	case "idle":
		select {} // wait for context cancellation
	}
	os.Exit(0)
}

func helperCommand(t *testing.T, script string) (name string, args []string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(struct{ Script string }{script})
	t.Setenv(helperEnv, "1")
	t.Setenv("THAW_EXEC_HELPER_ARGS", string(payload))
	t.Setenv("THAW_VERBOSE", "0")
	return exe, []string{"-test.run", "TestHelperProcess"}
}

func TestHelperProcess(t *testing.T) {
	helperMain()
}

func TestRunCapturesStdout(t *testing.T) {
	name, args := helperCommand(t, "stdout_stderr")
	r := &RealRunner{}
	stdout, err := r.Run(context.Background(), ".", name, args...)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(stdout, "SUCCESS") {
		t.Errorf("stdout = %q", stdout)
	}
}

func TestRunFailureReturnsClassExecWithStderr(t *testing.T) {
	name, args := helperCommand(t, "fail_stderr")
	r := &RealRunner{}
	_, err := r.Run(context.Background(), ".", name, args...)
	if err == nil {
		t.Fatal("expected error for failing command")
	}
	class, ok := thawerrors.AsClass(err)
	if !ok || class != thawerrors.ClassExec {
		t.Errorf("class = %v, %v; want ClassExec", class, ok)
	}
	if thawerrors.MessageOf(err) == "" {
		t.Error("expected a wrapped message")
	}
	if !strings.Contains(thawerrors.StderrOf(err), "version solving failed") {
		t.Errorf("stderr not preserved: %q", thawerrors.StderrOf(err))
	}
}

func TestRunContextCancellation(t *testing.T) {
	name, args := helperCommand(t, "idle")
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel before launch
	r := &RealRunner{}
	done := make(chan struct{})
	go func() {
		_, _ = r.Run(ctx, ".", name, args...)
		close(done)
	}()
	<-done // must return promptly after cancel
}

func TestVerboseStreamsStderrLive(t *testing.T) {
	if Verbose() {
		t.Skip("THAW_VERBOSE is set in the environment; cannot run this test")
	}
	SetVerbose(true)
	defer SetVerbose(false)
	var errBuf bytes.Buffer
	name, args := helperCommand(t, "fail_stderr")
	r := &RealRunner{Stderr: &errBuf}
	_, _ = r.Run(context.Background(), ".", name, args...)
	if errBuf.Len() == 0 {
		t.Error("expected stderr to be streamed live in verbose mode")
	}
}

func TestLookPathFindsGo(t *testing.T) {
	path, err := LookPath("go")
	if err != nil {
		t.Fatalf("LookPath(go): %v", err)
	}
	if path == "" {
		t.Error("LookPath returned empty path")
	}
}

func TestLookPathMissing(t *testing.T) {
	if _, err := LookPath("definitely-not-a-real-binary-thaw-test"); err == nil {
		t.Error("expected an error for a missing binary")
	}
}
