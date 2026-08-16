// Package thawerrors provides classified errors that map to stable CLI
// exit codes and machine-readable error output.
package thawerrors

import (
	"errors"
	"fmt"
)

// Class identifies a stable error category for CLI exit codes and JSON output.
type Class string

const (
	// ClassEnv is a missing or too-old toolchain (dart/flutter).
	ClassEnv Class = "EnvironmentError"
	// ClassProject is a missing, malformed, or unsupported pubspec project.
	ClassProject Class = "ProjectError"
	// ClassNetwork is a pub.dev reachability/timeout problem.
	ClassNetwork Class = "NetworkError"
	// ClassResolution is an exhausted search or unsatisfiable dependency set.
	ClassResolution Class = "ResolutionError"
	// ClassApply is a snapshot/apply/undo safety failure.
	ClassApply Class = "ApplyError"
	// ClassExec is a failed shelled-out toolchain command.
	ClassExec Class = "ExecError"
)

// Error is a classified Thaw error with an optional user-facing hint.
type Error struct {
	Class   Class
	Message string
	Hint    string
	Err     error
	// Stderr is a truncated command stderr tail (optional).
	Stderr string
}

func (e *Error) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s: %s: %v", e.Class, e.Message, e.Err)
	}
	return fmt.Sprintf("%s: %s", e.Class, e.Message)
}

func (e *Error) Unwrap() error { return e.Err }

// Wrap annotates err with a class and message, preserving any captured stderr.
func Wrap(class Class, msg string, err error) error {
	return &Error{Class: class, Message: msg, Err: err, Stderr: StderrOf(err)}
}

// WrapHint annotates err with a class, message, and remediation hint.
func WrapHint(class Class, msg, hint string, err error) error {
	return &Error{Class: class, Message: msg, Hint: hint, Err: err, Stderr: StderrOf(err)}
}

// WrapStderr annotates err with a class, message, and raw stderr tail.
func WrapStderr(class Class, msg, stderr string, err error) error {
	return &Error{Class: class, Message: msg, Err: err, Stderr: TruncateStderr(stderr)}
}

// New creates a classified error without a wrapped cause.
func New(class Class, msg string) error {
	return &Error{Class: class, Message: msg}
}

// NewHint creates a classified error with a remediation hint.
func NewHint(class Class, msg, hint string) error {
	return &Error{Class: class, Message: msg, Hint: hint}
}

// AsClass reports the class of err if it is a classified Thaw error.
func AsClass(err error) (Class, bool) {
	var te *Error
	if errors.As(err, &te) {
		return te.Class, true
	}
	return "", false
}

// HintOf returns a remediation hint if present.
func HintOf(err error) string {
	var te *Error
	if errors.As(err, &te) {
		return te.Hint
	}
	return ""
}

// MessageOf returns the short Thaw message without the class prefix.
func MessageOf(err error) string {
	var te *Error
	if errors.As(err, &te) {
		return te.Message
	}
	if err == nil {
		return ""
	}
	return err.Error()
}

// StderrOf returns captured command stderr if present.
func StderrOf(err error) string {
	var te *Error
	if errors.As(err, &te) {
		return te.Stderr
	}
	return ""
}

const maxStderr = 16 * 1024

// TruncateStderr keeps the last maxStderr bytes for diagnosis.
func TruncateStderr(s string) string {
	if len(s) <= maxStderr {
		return s
	}
	return s[len(s)-maxStderr:]
}

// ExitCode maps error class to process exit code.
func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	class, ok := AsClass(err)
	if !ok {
		return 1
	}
	switch class {
	case ClassEnv:
		return 2
	case ClassProject:
		return 3
	case ClassNetwork:
		return 4
	case ClassResolution:
		return 5
	case ClassApply:
		return 6
	case ClassExec:
		return 7
	default:
		return 1
	}
}
