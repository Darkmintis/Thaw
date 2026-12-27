package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	thawerrors "github.com/darkmintis/thaw/internal/errors"
	"github.com/darkmintis/thaw/internal/project"
	"github.com/darkmintis/thaw/internal/pubapi"
	"github.com/darkmintis/thaw/internal/report"
	"github.com/darkmintis/thaw/internal/semver"
	"github.com/spf13/cobra"
)

// discardLogger returns a logger that writes nowhere (test apps).
func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// stubPubServer serves a minimal pub.dev package document for `pkg`.
func stubPubServer(t *testing.T, versions []string, latest string) *pubapi.Client {
	t.Helper()
	entries := make([]map[string]any, 0, len(versions))
	for _, v := range versions {
		entries = append(entries, map[string]any{"version": v, "pubspec": map[string]any{"name": "pkg", "environment": map[string]any{"sdk": ">=3.4.0 <4.0.0"}}})
	}
	doc := map[string]any{
		"name":     "pkg",
		"latest":   map[string]any{"version": latest, "pubspec": map[string]any{"name": "pkg"}},
		"versions": entries,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(doc)
	}))
	t.Cleanup(srv.Close)
	return &pubapi.Client{BaseURL: srv.URL, HTTP: srv.Client(), UserAgent: "thaw/test", Retries: 1}
}

func TestCheckTargetVersionFound(t *testing.T) {
	a := &app{apiClient: stubPubServer(t, []string{"5.9.2", "5.10.0"}, "5.11.0")}
	if err := a.checkTargetVersion(context.Background(), "dio", "5.10.0"); err != nil {
		t.Fatalf("expected existing version to pass, got %v", err)
	}
}

func TestCheckTargetVersionMissing(t *testing.T) {
	a := &app{apiClient: stubPubServer(t, []string{"5.9.2", "5.10.0"}, "5.11.0")}
	err := a.checkTargetVersion(context.Background(), "dio", "6.0.0")
	if err == nil {
		t.Fatal("expected error for nonexistent version")
	}
	class, _ := thawerrors.AsClass(err)
	if class != thawerrors.ClassProject {
		t.Errorf("class = %s, want project", class)
	}
	if !strings.Contains(thawerrors.MessageOf(err), "dio v6.0.0 does not exist") {
		t.Errorf("message = %q", thawerrors.MessageOf(err))
	}
	if !strings.Contains(thawerrors.HintOf(err), "5.11.0") || !strings.Contains(thawerrors.HintOf(err), "latest available version") {
		t.Errorf("hint should mention latest version, got %q", thawerrors.HintOf(err))
	}
}

func TestCheckTargetVersionWithBuildMeta(t *testing.T) {
	a := &app{apiClient: stubPubServer(t, []string{"4.1.0+1", "4.0.0"}, "4.1.0+1")}
	if err := a.checkTargetVersion(context.Background(), "pkg", "4.1.0"); err != nil {
		t.Errorf("build-metadata differences should be ignored, got %v", err)
	}
}

func TestCheckTargetVersionInvalidVersion(t *testing.T) {
	a := &app{apiClient: stubPubServer(t, []string{"1.0.0"}, "1.0.0")}
	err := a.checkTargetVersion(context.Background(), "pkg", "abc")
	if err == nil {
		t.Fatal("expected error for invalid version")
	}
	if !strings.Contains(thawerrors.MessageOf(err), "not a valid version") {
		t.Errorf("message = %q", thawerrors.MessageOf(err))
	}
}

func TestCheckTargetVersionAPIErrorPropagates(t *testing.T) {
	a := &app{apiClient: &pubapi.Client{BaseURL: "http://127.0.0.1:1", HTTP: &http.Client{}, UserAgent: "thaw/test", Retries: 0}}
	err := a.checkTargetVersion(context.Background(), "pkg", "1.0.0")
	if err == nil {
		t.Fatal("expected network error to propagate")
	}
	class, _ := thawerrors.AsClass(err)
	if class != thawerrors.ClassNetwork {
		t.Errorf("class = %s, want network", class)
	}
}

func TestParseDartSDK(t *testing.T) {
	cases := []struct {
		in     string
		want   string
		wantOK bool
	}{
		{"Dart SDK version: 3.12.2 (stable) (Tue Jun 9 ...)", "3.12.2", true},
		{"Dart SDK version: 3.4.0 (stable) ...", "3.4.0", true},
		{`Flutter 3.24.0 • channel stable • engine ...
Tools • Dart 3.5.0 • DevTools 2.34.3`, "3.5.0", true},
		{"some unrelated text", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		got, ok := parseDartSDK(c.in)
		if ok != c.wantOK {
			t.Errorf("%q: ok=%v, want %v", c.in, ok, c.wantOK)
			continue
		}
		if ok && got.String() != c.want {
			t.Errorf("%q: version=%q, want %q", c.in, got.String(), c.want)
		}
	}
}

func TestMinimumDartSDK(t *testing.T) {
	if got := minimumDartSDK.String(); got != "3.0.0" {
		t.Errorf("minimumDartSDK = %q, want 3.0.0", got)
	}
	if semver.MustParse("3.0.0").Less(minimumDartSDK) {
		t.Error("3.0.0 should not be below the minimum")
	}
	if !semver.MustParse("2.19.0").Less(minimumDartSDK) {
		t.Error("2.19.0 should be below the minimum")
	}
}

// versionRunner is a runner stub for preflight tests.
type versionRunner struct{ versionOut string }

func (v *versionRunner) Run(_ context.Context, dir, name string, args ...string) (string, error) {
	for _, a := range args {
		if a == "--version" {
			return v.versionOut, nil
		}
	}
	return "", nil
}

// foundLookPath stubs binary discovery so tests never depend on a real
// Dart/Flutter SDK being installed on the machine running them.
func foundLookPath(string) (string, error) { return "/usr/bin/dart", nil }

// missingLookPath simulates a toolchain that is not on PATH.
func missingLookPath(string) (string, error) { return "", errors.New("not found") }

func TestPreflightToolchainRejectsOldDart(t *testing.T) {
	a := &app{
		runner:   &versionRunner{versionOut: "Dart SDK version: 2.19.0 (stable)"},
		lookPath: foundLookPath,
	}
	info := &project.Info{PubspecPath: "pubspec.yaml"} // IsDartProject -> "dart"
	err := a.preflightToolchain(context.Background(), info)
	if err == nil {
		t.Fatal("expected an error for an old Dart SDK")
	}
	class, _ := thawerrors.AsClass(err)
	if class != thawerrors.ClassEnv {
		t.Fatalf("class = %s, want env", class)
	}
	if !strings.Contains(thawerrors.HintOf(err), "upgrade") {
		t.Errorf("expected an 'upgrade' hint, got %v", thawerrors.HintOf(err))
	}
}

func TestPreflightToolchainAcceptsModernDart(t *testing.T) {
	a := &app{
		runner:   &versionRunner{versionOut: "Dart SDK version: 3.12.2 (stable)"},
		lookPath: foundLookPath,
	}
	info := &project.Info{PubspecPath: "pubspec.yaml"}
	if err := a.preflightToolchain(context.Background(), info); err != nil {
		t.Fatalf("expected no error for a modern Dart SDK, got %v", err)
	}
}

func TestPreflightToolchainUnparseableProceeds(t *testing.T) {
	// If the version can't be parsed, don't hard-fail - resolution still runs.
	a := &app{
		runner:   &versionRunner{versionOut: "weird output"},
		lookPath: foundLookPath,
	}
	info := &project.Info{PubspecPath: "pubspec.yaml"}
	if err := a.preflightToolchain(context.Background(), info); err != nil {
		t.Fatalf("expected to proceed on unparseable version, got %v", err)
	}
}

func TestPreflightToolchainMissingBinary(t *testing.T) {
	a := &app{runner: &versionRunner{}, lookPath: missingLookPath}
	info := &project.Info{PubspecPath: "pubspec.yaml"}
	err := a.preflightToolchain(context.Background(), info)
	if err == nil {
		t.Fatal("expected an error when dart is not on PATH")
	}
	class, _ := thawerrors.AsClass(err)
	if class != thawerrors.ClassEnv {
		t.Errorf("class = %s, want env", class)
	}
	if !strings.Contains(thawerrors.HintOf(err), "install") {
		t.Errorf("expected an install hint, got %q", thawerrors.HintOf(err))
	}
}

// gitRunner returns git porcelain output for the status command.
type gitRunner struct{ porcelain string }

func (g *gitRunner) Run(_ context.Context, dir, name string, args ...string) (string, error) {
	if name == "git" && len(args) >= 1 && args[0] == "status" {
		return g.porcelain, nil
	}
	return "", nil
}

func TestUncommittedChangesParsesPorcelain(t *testing.T) {
	a := &app{runner: &gitRunner{porcelain: " M pubspec.yaml\n?? new_file.dart\n"}}
	files, err := a.uncommittedChanges(context.Background(), ".")
	if err != nil {
		t.Fatalf("uncommittedChanges: %v", err)
	}
	if len(files) != 2 {
		t.Fatalf("files = %v, want 2", files)
	}
	if strings.Contains(files[1], "new_file") != true {
		t.Errorf("unexpected second entry: %q", files[1])
	}
}

func TestUncommittedChangesNotARepo(t *testing.T) {
	// git missing / not a repo => runner returns an error => nil, not an error.
	a := &app{runner: &errRunner{}}
	files, err := a.uncommittedChanges(context.Background(), ".")
	if err != nil {
		t.Fatalf("expected no error when git is unavailable, got %v", err)
	}
	if len(files) != 0 {
		t.Fatalf("files = %v, want 0", files)
	}
}

type errRunner struct{}

func (e *errRunner) Run(context.Context, string, string, ...string) (string, error) {
	return "", errors.New("git: not a repository")
}

func TestRenderHumanErrorShowsHintAndVerboseToggle(t *testing.T) {
	err := thawerrors.NewHint(thawerrors.ClassEnv, "dart not found", "install the SDK")
	var buf bytes.Buffer
	renderHumanError(&buf, err, false)
	s := buf.String()
	if !strings.Contains(s, "dart not found") || !strings.Contains(s, "install the SDK") {
		t.Errorf("human error output = %q", s)
	}
	if strings.Contains(s, "toolchain output") {
		t.Error("verbose=false must not show the toolchain output section")
	}
}

func TestRenderHumanErrorVerboseShowsToolchainOutput(t *testing.T) {
	err := thawerrors.WrapStderr(thawerrors.ClassExec, "running dart", "boom\nstack trace", errors.New("exit 1"))
	var buf bytes.Buffer
	renderHumanError(&buf, err, true)
	if !strings.Contains(buf.String(), "boom") {
		t.Errorf("expected toolchain output in verbose render, got %q", buf.String())
	}
}

func TestRenderJSONError(t *testing.T) {
	var buf bytes.Buffer
	renderJSONError(&buf, thawerrors.NewHint(thawerrors.ClassNetwork, "pub.dev unreachable", "check internet"))
	got := buf.String()
	if !strings.Contains(got, `"class":"NetworkError"`) {
		t.Errorf("json error lacks class: %s", got)
	}
	if !strings.Contains(got, `"hint":"check internet"`) {
		t.Errorf("json error lacks hint: %s", got)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(got), &parsed); err != nil {
		t.Fatalf("json error is not valid JSON: %v\n%s", err, got)
	}
}

func TestRenderJSONErrorUnclassified(t *testing.T) {
	var buf bytes.Buffer
	renderJSONError(&buf, errors.New("plain failure"))
	got := buf.String()
	if !strings.Contains(got, `"class":"Error"`) {
		t.Errorf("unclassified error class = %s", got)
	}
}

func TestParseUpgradeArg(t *testing.T) {
	cases := []struct {
		in, pkg, ver string
		wantErr      bool
	}{
		{"firebase_core@4.1.0", "firebase_core", "4.1.0", false},
		{"foo_bar@1.2.3", "foo_bar", "1.2.3", false},
		{"nover", "", "", true},
		{"@1.0.0", "", "", true},
		{"foo@", "", "", true},
	}
	for _, c := range cases {
		pkg, ver, err := parseUpgradeArg(c.in)
		if c.wantErr && err == nil {
			t.Errorf("%q: expected error", c.in)
		}
		if !c.wantErr && (err != nil || pkg != c.pkg || ver != c.ver) {
			t.Errorf("%q: got (%q,%q,%v), want (%q,%q)", c.in, pkg, ver, err, c.pkg, c.ver)
		}
	}
}

func TestRunVersionHuman(t *testing.T) {
	var out, err bytes.Buffer
	code := run([]string{"version"}, strings.NewReader(""), &out, &err)
	if code != 0 {
		t.Fatalf("exit=%d stderr=%s", code, err.String())
	}
	if !strings.Contains(out.String(), "thaw") {
		t.Errorf("output = %q", out.String())
	}
}

func TestRunVersionJSON(t *testing.T) {
	var out, err bytes.Buffer
	code := run([]string{"--json", "version"}, strings.NewReader(""), &out, &err)
	if code != 0 {
		t.Fatalf("exit=%d", code)
	}
	s := out.String()
	if !strings.Contains(s, `"version"`) {
		t.Errorf("output = %q", s)
	}
}

func TestRunWithoutProjectFails(t *testing.T) {
	dir := t.TempDir() // empty dir, no pubspec.yaml
	var out, err bytes.Buffer
	code := run([]string{"--dir", dir}, strings.NewReader(""), &out, &err)
	if code != thawerrors.ExitCode(thawerrors.New(thawerrors.ClassProject, "")) {
		t.Fatalf("exit=%d want project exit code, stderr=%s", code, err.String())
	}
	if !strings.Contains(err.String(), "no pubspec.yaml") {
		t.Errorf("stderr = %q", err.String())
	}
}

func TestRunBadArgFails(t *testing.T) {
	var out, err bytes.Buffer
	code := run([]string{"--dir", t.TempDir(), "notapackage"}, strings.NewReader(""), &out, &err)
	if code != thawerrors.ExitCode(thawerrors.New(thawerrors.ClassProject, "")) {
		t.Fatalf("exit=%d want project exit code, stderr=%s", code, err.String())
	}
}

// applyRunner is a runner stub for the DirectOK apply flow: a real, present
// dart binary (for preflight), a successful `pub get` (verification + apply),
// and a clean git working tree. Recorded = name+args of every invocation.
type applyRunner struct {
	recorded []string
}

func (r *applyRunner) Run(_ context.Context, dir, name string, args ...string) (string, error) {
	r.recorded = append(r.recorded, name+" "+strings.Join(args, " "))
	switch {
	case name == "dart" && len(args) == 1 && args[0] == "--version":
		return "Dart SDK version: 3.12.2 (stable)", nil
	case name == "dart" && len(args) >= 1 && args[0] == "pub":
		// The stub Pretends the real resolver succeeded: DirectOK, apply.
		return "Resolving dependencies...\nGot dependencies.\n", nil
	case name == "git":
		return "", nil // clean tree, no uncommitted-changes warning
	}
	return "", errors.New("unexpected command: " + name + " " + strings.Join(args, " "))
}

// writeAppProject writes a minimal Dart project with a published-dio lockfile.
func writeAppProject(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatalf("writing %s: %v", name, err)
		}
	}
	return dir
}

func TestUpgradeDirectOKAppliesWithYes(t *testing.T) {
	dir := writeAppProject(t, map[string]string{
		"pubspec.yaml": "name: sample_app\nenvironment:\n  sdk: \">=3.4.0 <4.0.0\"\ndependencies:\n  dio: ^5.7.0\n",
		"pubspec.lock": "packages:\n  dio:\n    dependency: \"direct main\"\n    description:\n      name: dio\n      url: \"https://pub.dev\"\n    source: hosted\n    version: \"5.9.2\"\nsdks:\n  dart: \">=3.4.0 <4.0.0\"\n",
	})
	// Isolate Thaw's snapshot state from the real user home.
	t.Setenv("THAW_STATE_DIR", writeAppProject(t, nil))

	var out bytes.Buffer
	runner := &applyRunner{}
	a := &app{
		runner:    runner,
		lookPath:  foundLookPath,
		apiClient: stubPubServer(t, []string{"5.9.2", "5.10.0"}, "5.11.0"),
		out:       &out,
		stderr:    &bytes.Buffer{},
		dir:       dir,
		autoYes:   true,
		mode:      report.ModeHuman,
		log:       discardLogger(),
	}
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	if err := a.upgrade(cmd, "dio", "5.10.0"); err != nil {
		t.Fatalf("upgrade: %v", err)
	}

	got := out.String()
	if !strings.Contains(got, "No conflicts — the upgrade resolves directly") {
		t.Errorf("expected direct-ok message:\n%s", got)
	}
	if !strings.Contains(got, "CHANGES") || !strings.Contains(got, "dio") {
		t.Errorf("expected pending CHANGES in report:\n%s", got)
	}
	if !strings.Contains(got, "Changes applied") {
		t.Errorf("expected apply report, got:\n%s", got)
	}

	// The real pubspec.yaml must now carry the edit.
	data, err := os.ReadFile(filepath.Join(dir, "pubspec.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "dio: 5.10.0") {
		t.Errorf("pubspec not edited:\n%s", data)
	}
}

func TestUpgradeDirectOKRevertsOnFailedVerify(t *testing.T) {
	dir := writeAppProject(t, map[string]string{
		"pubspec.yaml": "name: sample_app\nenvironment:\n  sdk: \">=3.4.0 <4.0.0\"\ndependencies:\n  dio: ^5.7.0\n",
	})
	t.Setenv("THAW_STATE_DIR", writeAppProject(t, nil))

	var out bytes.Buffer
	fail := &failPubRunner{}
	a := &app{
		runner:    fail,
		lookPath:  foundLookPath,
		apiClient: stubPubServer(t, []string{"5.10.0"}, "5.11.0"),
		out:       &out,
		stderr:    &bytes.Buffer{},
		dir:       dir,
		autoYes:   true,
		mode:      report.ModeHuman,
		log:       discardLogger(),
	}
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	if err := a.upgrade(cmd, "dio", "5.10.0"); err == nil {
		t.Fatal("expected failure because verification failed")
	}
	data, err := os.ReadFile(filepath.Join(dir, "pubspec.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "dio: ^5.7.0") {
		t.Errorf("pubspec should be rolled back, got:\n%s", data)
	}
}

// failPubRunner makes trial verification (scratch dirs, so DirectOK finds the
// change) succeed but the real apply's `pub get` (project dir) fail, forcing
// the snapshot layer to roll back.
type failPubRunner struct{}

func (f *failPubRunner) Run(_ context.Context, dir, name string, args ...string) (string, error) {
	switch {
	case name == "dart" && len(args) == 1 && args[0] == "--version":
		return "Dart SDK version: 3.12.2 (stable)", nil
	case name == "dart" && len(args) >= 1 && args[0] == "pub":
		if strings.Contains(dir, "thaw-verify") {
			return "Resolving dependencies...\nGot dependencies.\n", nil
		}
		return "Because sample_app depends on dio: Some versions are incompatible.\n", errors.New("resolution failed")
	case name == "git":
		return "", nil
	}
	return "", errors.New("unexpected command: " + name + " " + strings.Join(args, " "))
}
