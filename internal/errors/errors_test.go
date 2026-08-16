package thawerrors

import (
	"errors"
	"strings"
	"testing"
)

func TestExitCodesMatchPlanClasses(t *testing.T) {
	// Plan §7: env -> 2, project -> 3, network -> 4, resolution -> 5,
	// apply -> 6, exec -> 7. Stable exit codes are part of the CLI contract.
	cases := []struct {
		class Class
		want  int
	}{
		{ClassEnv, 2},
		{ClassProject, 3},
		{ClassNetwork, 4},
		{ClassResolution, 5},
		{ClassApply, 6},
		{ClassExec, 7},
	}
	for _, c := range cases {
		if got := ExitCode(New(c.class, "msg")); got != c.want {
			t.Errorf("%s exit = %d, want %d", c.class, got, c.want)
		}
	}
	if got := ExitCode(errors.New("unclassified")); got != 1 {
		t.Errorf("unclassified exit = %d, want 1", got)
	}
	if got := ExitCode(nil); got != 0 {
		t.Errorf("nil exit = %d, want 0", got)
	}
}

func TestWrapPreservesStderr(t *testing.T) {
	inner := WrapStderr(ClassExec, "running dart", "boom\nfull output", errors.New("exit 1"))
	wrapped := Wrap(ClassNetwork, "could not reach pub.dev", inner)
	// Stderr must survive nested wrapping.
	if got := StderrOf(wrapped); !strings.Contains(got, "boom") {
		t.Errorf("StderrOf = %q, want preserved stderr", got)
	}
	class, ok := AsClass(wrapped)
	if !ok || class != ClassNetwork {
		t.Errorf("AsClass = %v, %v; want ClassNetwork", class, ok)
	}
	if MessageOf(wrapped) != "could not reach pub.dev" {
		t.Errorf("MessageOf = %q", MessageOf(wrapped))
	}
	if HintOf(wrapped) != "" {
		t.Errorf("HintOf should be empty, got %q", HintOf(wrapped))
	}
}

func TestWrapHintAndNewHint(t *testing.T) {
	err := WrapHint(ClassApply, "cannot write", "check permissions", errors.New("eacces"))
	if HintOf(err) != "check permissions" {
		t.Errorf("WrapHint HintOf = %q", HintOf(err))
	}
	nh := NewHint(ClassProject, "nope", "run from project root")
	if HintOf(nh) != "run from project root" || MessageOf(nh) != "nope" {
		t.Errorf("NewHint => %q / %q", MessageOf(nh), HintOf(nh))
	}
}

func TestAsClassThroughWrapping(t *testing.T) {
	base := New(ClassResolution, "base")
	wrapped := Wrap(ClassApply, "outer", Wrap(ClassNetwork, "middle", base))
	class, ok := AsClass(wrapped)
	if !ok || class != ClassApply {
		t.Errorf("outer class = %v, %v", class, ok)
	}
	// But the wrapped cause chain still classifies independently.
	if class, _ := AsClass(base); class != ClassResolution {
		t.Errorf("base class = %v", class)
	}
}

func TestMessageOfUnclassified(t *testing.T) {
	if got := MessageOf(errors.New("plain")); got != "plain" {
		t.Errorf("MessageOf plain = %q", got)
	}
	if got := MessageOf(nil); got != "" {
		t.Errorf("MessageOf nil = %q", got)
	}
}

func TestTruncateStderrKeepsTail(t *testing.T) {
	long := strings.Repeat("x", 20*1024)
	got := TruncateStderr(long)
	if len(got) > maxStderr {
		t.Fatalf("TruncateStderr length = %d, want <= %d", len(got), maxStderr)
	}
	if !strings.HasSuffix(got, strings.Repeat("x", 100)) {
		t.Error("TruncateStderr did not keep the tail")
	}
	short := "short"
	if got := TruncateStderr(short); got != short {
		t.Errorf("TruncateStderr short = %q", got)
	}
}

func TestErrorString(t *testing.T) {
	e := &Error{Class: ClassEnv, Message: "toolchain missing", Err: errors.New("no such file")}
	s := e.Error()
	if !strings.Contains(s, "EnvironmentError") || !strings.Contains(s, "no such file") {
		t.Errorf("Error() = %q", s)
	}
	plain := &Error{Class: ClassProject, Message: "no pubspec"}
	if !strings.Contains(plain.Error(), "no pubspec") {
		t.Errorf("Error() = %q", plain.Error())
	}
}

func TestUnwrapChain(t *testing.T) {
	inner := errors.New("inner")
	e := &Error{Class: ClassExec, Message: "wrap", Err: inner}
	if !errors.Is(e, inner) {
		t.Error("expected errors.Is to reach the wrapped cause")
	}
	var ne *Error
	if !errors.As(e, &ne) {
		t.Error("expected errors.As to find the classified error")
	}
}
