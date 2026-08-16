package main

import (
	"io"
	"os"
)

// isTerminal reports whether r is an interactive terminal (as opposed to a
// piped/redirected stream). Pipes and files are never interactive, which keeps
// prompts from blocking automation.
func isTerminal(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}
