package main

import "github.com/darkmintis/Thaw/internal/version"

// versionString returns the build version, overridable at link time via
// -X github.com/darkmintis/Thaw/internal/version.Version=<v>. It falls back to
// a dev marker when empty (e.g. `go run`).
func versionString() string {
	v := version.Version
	if v == "" || v == "0.0.0" {
		return "0.1.0-dev"
	}
	return v
}
