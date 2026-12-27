package project

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeProject(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

type mockRunner struct{}

func (mockRunner) Run(ctx context.Context, dir, name string, args ...string) (string, error) {
	return "", nil
}

func loadFixture(t *testing.T, name string) *Info {
	t.Helper()
	dir := filepath.Join("testdata", name)
	info, err := Load(context.Background(), mockRunner{}, dir)
	if err != nil {
		t.Fatalf("Load(%s): %v", name, err)
	}
	return info
}

func TestLoadDartProject(t *testing.T) {
	info := loadFixture(t, "dart_project")
	if info.Name != "example_dart" {
		t.Errorf("Name = %q, want example_dart", info.Name)
	}
	if info.IsFlutter {
		t.Errorf("expected pure Dart project")
	}
	if info.SDKConstraint != ">=3.4.0 <4.0.0" {
		t.Errorf("SDKConstraint = %q", info.SDKConstraint)
	}
	if info.PubBinary() != "dart" {
		t.Errorf("PubBinary = %q, want dart", info.PubBinary())
	}
	if got := info.Dependencies["http"]; got != "^1.2.0" {
		t.Errorf("http constraint = %q", got)
	}
	if got := info.DevDependencies["lints"]; got != "^3.0.0" {
		t.Errorf("lints constraint = %q", got)
	}
	if cur, ok := info.CurrentVersion("http"); !ok || cur != "1.2.2" {
		t.Errorf("CurrentVersion(http) = %q, %v", cur, ok)
	}
	con, section, ok := info.Constraint("http")
	if !ok || con != "^1.2.0" || section != TargetDependencies {
		t.Errorf("Constraint(http) = %q, %q, %v", con, section, ok)
	}
}

func TestLoadFlutterProject(t *testing.T) {
	info := loadFixture(t, "flutter_project")
	if !info.IsFlutter {
		t.Errorf("expected Flutter project")
	}
	if info.PubBinary() != "flutter" {
		t.Errorf("PubBinary = %q, want flutter", info.PubBinary())
	}
	if info.IsWorkspace {
		t.Errorf("expected non-workspace")
	}
	// Map-valued (sdk) deps are skipped, string deps are kept.
	if _, ok := info.Dependencies["flutter"]; ok {
		t.Errorf("flutter sdk dep should not be a plain constraint")
	}
	if got := info.Dependencies["firebase_core"]; got != "^3.8.1" {
		t.Errorf("firebase_core constraint = %q", got)
	}
}

func TestLoadWorkspace(t *testing.T) {
	info := loadFixture(t, "workspace")
	if !info.IsWorkspace {
		t.Errorf("expected workspace detection")
	}
	if len(info.Workspace) != 2 {
		t.Errorf("Workspace = %v", info.Workspace)
	}
}

func TestLoadMissingProject(t *testing.T) {
	_, err := Load(context.Background(), mockRunner{}, filepath.Join("testdata", "nope"))
	if err == nil {
		t.Fatal("expected error for missing project")
	}
	if !strings.Contains(err.Error(), "no pubspec.yaml") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestLoadMalformedPubspecReportsLineInfo(t *testing.T) {
	dir := writeProject(t, map[string]string{
		"pubspec.yaml": "name: example\ndependencies:\n  http: [1.2.0\n",
	})
	_, err := Load(context.Background(), mockRunner{}, dir)
	if err == nil {
		t.Fatal("expected error for malformed pubspec.yaml")
	}
	if !strings.Contains(err.Error(), "malformed pubspec.yaml") {
		t.Errorf("unexpected error: %v", err)
	}
	if !strings.Contains(err.Error(), "yaml: line ") {
		t.Errorf("expected yaml line info in error, got: %v", err)
	}
}

func TestLoadMissingLockIsNotAnError(t *testing.T) {
	dir := writeProject(t, map[string]string{
		"pubspec.yaml": "name: example\nenvironment:\n  sdk: \">=3.4.0 <4.0.0\"\n",
	})
	info, err := Load(context.Background(), mockRunner{}, dir)
	if err != nil {
		t.Fatalf("Load with no pubspec.lock should succeed, got %v", err)
	}
	if info.Lock != nil {
		t.Errorf("expected nil Lock when pubspec.lock absent")
	}
	if _, ok := info.CurrentVersion("http"); ok {
		t.Errorf("CurrentVersion should report false with no lockfile")
	}
}

func TestLoadMalformedLockReportsError(t *testing.T) {
	dir := writeProject(t, map[string]string{
		"pubspec.yaml": "name: example\nenvironment:\n  sdk: \">=3.4.0 <4.0.0\"\n",
		"pubspec.lock": "packages:\n  http:\n    version: {oops\n",
	})
	_, err := Load(context.Background(), mockRunner{}, dir)
	if err == nil {
		t.Fatal("expected error for malformed pubspec.lock")
	}
	if !strings.Contains(err.Error(), "parsing pubspec.lock") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestLoadNonHostedDepsClassifiedInOthers(t *testing.T) {
	dir := writeProject(t, map[string]string{
		"pubspec.yaml": "name: example\ndependencies:\n" +
			"  mypath:\n    path: ../mypath\n" +
			"  mygit:\n    git: https://github.com/me/gitpkg.git\n" +
			"  hosted:\n    hosted:\n      name: hosted\n      url: https://pub.dev\n    version: ^1.0.0\n",
	})
	info, err := Load(context.Background(), mockRunner{}, dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := info.Others["mypath"]; got != "path" {
		t.Errorf("mypath classified as %q, want path", got)
	}
	if got := info.Others["mygit"]; got != "git" {
		t.Errorf("mygit classified as %q, want git", got)
	}
	if got := info.Dependencies["hosted"]; got != "^1.0.0" {
		t.Errorf("hosted+version should be a plain dep, got %q", got)
	}
	if _, ok := info.Dependencies["mypath"]; ok {
		t.Errorf("path dep must not be an upgradeable plain dep")
	}
}

func TestParseRejectsTopLevelNonMapping(t *testing.T) {
	_, err := parse([]byte("- a\n- b\n"), ".")
	if err == nil {
		t.Fatal("expected error for top-level sequence")
	}
	if !strings.Contains(err.Error(), "malformed pubspec.yaml") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestEditPubspec(t *testing.T) {
	content, err := os.ReadFile(filepath.Join("testdata", "dart_project", "pubspec.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	changes := []Change{
		{Target: TargetDependencies, Package: "http", From: "^1.2.0", To: "^2.0.0"},
		{Target: TargetSDK, From: ">=3.4.0 <4.0.0", To: ">=3.6.0 <4.0.0"},
		{Target: TargetDevDeps, Package: "lints", From: "^3.0.0", To: "^4.0.0"},
	}
	out, err := EditPubspec(content, changes)
	if err != nil {
		t.Fatalf("EditPubspec: %v", err)
	}
	info, err := parse(out, ".")
	if err != nil {
		t.Fatalf("re-parse edited pubspec: %v\n%s", err, out)
	}
	if got := info.Dependencies["http"]; got != "^2.0.0" {
		t.Errorf("http after edit = %q", got)
	}
	if got := info.SDKConstraint; got != ">=3.6.0 <4.0.0" {
		t.Errorf("sdk after edit = %q", got)
	}
	if got := info.DevDependencies["lints"]; got != "^4.0.0" {
		t.Errorf("lints after edit = %q", got)
	}
	// Unrelated content is preserved.
	if got := info.Dependencies["meta"]; got != "^1.9.0" {
		t.Errorf("meta should be untouched, got %q", got)
	}
	if got := info.Name; got != "example_dart" {
		t.Errorf("name should be untouched, got %q", got)
	}
}

func TestEditPubspecAddsMissingSDK(t *testing.T) {
	content := []byte("name: x\nversion: 1.0.0\ndependencies:\n  path: ^1.0.0\n")
	out, err := EditPubspec(content, []Change{{Target: TargetSDK, To: ">=3.6.0 <4.0.0"}})
	if err != nil {
		t.Fatalf("EditPubspec: %v", err)
	}
	if !strings.Contains(string(out), "sdk:") {
		t.Errorf("expected sdk section added:\n%s", out)
	}
	info, err := parse(out, ".")
	if err != nil {
		t.Fatalf("re-parse: %v", err)
	}
	if info.SDKConstraint != ">=3.6.0 <4.0.0" {
		t.Errorf("sdk = %q", info.SDKConstraint)
	}
}

func TestAbsolutizePaths(t *testing.T) {
	base := t.TempDir()
	in := []byte("name: app\ndependencies:\n  local:\n    path: pkgs/local\n  hosted: ^1.0.0\ndev_dependencies:\n  tool:\n    path: tools/tool\n")
	out, err := AbsolutizePaths(in, base)
	if err != nil {
		t.Fatalf("AbsolutizePaths: %v", err)
	}
	for _, want := range []string{filepath.Join(base, "pkgs", "local"), filepath.Join(base, "tools", "tool")} {
		if !strings.Contains(string(out), want) {
			t.Errorf("expected absolute path %q in:\n%s", want, out)
		}
	}
	if !strings.Contains(string(out), "hosted: ^1.0.0") {
		t.Errorf("versioned dependency changed:\n%s", out)
	}
}

func TestAbsolutizePathsLeavesUnchangedContentAlone(t *testing.T) {
	base := t.TempDir()
	in := []byte("name: app\ndependencies:\n  http: ^1.0.0\n")
	out, err := AbsolutizePaths(in, base)
	if err != nil {
		t.Fatalf("AbsolutizePaths: %v", err)
	}
	if string(out) != string(in) {
		t.Errorf("content without relative paths should be returned untouched:\n%s", out)
	}
	abs := []byte("name: app\ndependencies:\n  local:\n    path: " + filepath.Join(base, "pkgs", "local") + "\n")
	out, err = AbsolutizePaths(abs, base)
	if err != nil {
		t.Fatalf("AbsolutizePaths: %v", err)
	}
	if string(out) != string(abs) {
		t.Errorf("already-absolute path should be untouched:\n%s", out)
	}
}

func TestEditPubspecReplacesMapValuedDep(t *testing.T) {
	content := []byte("name: x\ndependencies:\n  flutter:\n    sdk: flutter\n  path: ^1.0.0\n")
	out, err := EditPubspec(content, []Change{{Target: TargetDependencies, Package: "flutter", To: "^4.0.0"}})
	if err != nil {
		t.Fatalf("EditPubspec: %v", err)
	}
	info, err := parse(out, ".")
	if err != nil {
		t.Fatalf("re-parse: %v", err)
	}
	if got := info.Dependencies["flutter"]; got != "^4.0.0" {
		t.Errorf("flutter after replace = %q", got)
	}
}
