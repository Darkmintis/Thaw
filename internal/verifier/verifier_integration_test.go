//go:build integration

package verifier

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	execx "github.com/darkmintis/thaw/internal/exec"
	"github.com/darkmintis/thaw/internal/project"
)

// realDart locates a dart binary or skips the test.
func realDart(t *testing.T) string {
	t.Helper()
	_, err := execx.LookPath("dart")
	if err != nil {
		t.Skip("dart not on PATH; skipping real-toolchain integration test")
	}
	return "dart"
}

func TestRealDartGetResolvesOfflineProject(t *testing.T) {
	root := t.TempDir()
	// Two local packages, wired together by absolute path so the scratch-dir
	// resolution finds them regardless of where pub get runs.
	writeLocalDep(t, root, localDep{dir: "pkgs/b", name: "b", version: "1.4.0"})
	writeLocalDep(t, root, localDep{dir: "pkgs/a", name: "a", version: "1.0.0",
		pathDeps: map[string]string{"b": filepath.Join(root, "pkgs", "b")}})
	app := "name: app\nenvironment:\n  sdk: \">=3.4.0 <4.0.0\"\ndependencies:\n  a:\n    path: " +
		filepath.Join(root, "pkgs", "a") + "\n"

	ctx := context.Background()
	v := &Verifier{Runner: &execx.RealRunner{}, Timeout: 3 * time.Minute}

	res, err := v.Verify(ctx, realDart(t), []byte(app))
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if !res.OK {
		t.Fatalf("expected resolution to succeed with local path deps, got:\n%s", res.FailureOutput())
	}
}

// TestRealDartGetResolvesRelativePathDepWithProjectDir covers real projects
// that reference local packages by relative path. The scratch copy must
// rewrite those paths against ProjectDir, otherwise the real resolver fails
// even though the candidate is valid for the actual project.
func TestRealDartGetResolvesRelativePathDepWithProjectDir(t *testing.T) {
	root := t.TempDir()
	writeLocalDep(t, root, localDep{dir: "pkgs/b", name: "b", version: "1.4.0"})
	writeLocalDep(t, root, localDep{
		dir: "pkgs/a", name: "a", version: "1.0.0",
		pathDeps: map[string]string{"b": "../b"},
	})
	app := "name: app\nenvironment:\n  sdk: \">=3.4.0 <4.0.0\"\ndependencies:\n  a:\n    path: pkgs/a\n"

	ctx := context.Background()
	v := &Verifier{Runner: &execx.RealRunner{}, Timeout: 3 * time.Minute, ProjectDir: root}

	res, err := v.Verify(ctx, realDart(t), []byte(app))
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if !res.OK {
		t.Fatalf("expected relative path dependency to resolve from scratch dir, got:\n%s", res.FailureOutput())
	}
}

func TestRealDartGetReportsSDKConflict(t *testing.T) {
	root := t.TempDir()
	writeLocalDep(t, root, localDep{dir: "pkgs/b", name: "b",
		env: ">=3.4.0 <4.0.0", version: "1.4.0"})

	// A project that demands an SDK version way beyond anything installed
	// never resolves; the real solver must say so.
	tooNew := "name: app\nenvironment:\n  sdk: \">=99.0.0 <100.0.0\"\ndependencies:\n  b:\n    path: " +
		filepath.Join(root, "pkgs", "b") + "\n"

	ctx := context.Background()
	v := &Verifier{Runner: &execx.RealRunner{}, Timeout: 3 * time.Minute}
	res, err := v.Verify(ctx, realDart(t), []byte(tooNew))
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if res.OK {
		t.Fatal("expected an SDK conflict to be rejected")
	}
	out := res.FailureOutput()
	if !strings.Contains(out, "SDK") && !strings.Contains(out, "sdk") {
		t.Errorf("expected SDK-related failure text, got:\n%s", out)
	}
}

func TestRealProjectLoad(t *testing.T) {
	realDart(t)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "pubspec.yaml"),
		[]byte("name: loadme\nenvironment:\n  sdk: \">=3.4.0 <4.0.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := project.Load(context.Background(), &execx.RealRunner{}, root)
	if err != nil {
		t.Fatalf("project.Load: %v", err)
	}
	if info.Name != "loadme" {
		t.Errorf("name = %s", info.Name)
	}
}

// localDep contains a local path package definition.
type localDep struct {
	dir      string
	name     string
	version  string
	env      string
	deps     map[string]string
	pathDeps map[string]string
}

// writeLocalDep writes a pubspec for a local package.
func writeLocalDep(t *testing.T, root string, d localDep) {
	t.Helper()
	dir := filepath.Join(root, d.dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	env := d.env
	if env == "" {
		env = ">=3.0.0 <4.0.0"
	}
	var b []byte
	b = append(b, []byte("name: "+d.name+"\nversion: "+d.version+"\n")...)
	b = append(b, []byte("environment:\n  sdk: "+quote(env)+"\n")...)
	if len(d.deps) > 0 {
		b = append(b, []byte("dependencies:\n")...)
		for name, con := range d.deps {
			b = append(b, []byte("  "+name+": "+quote(con)+"\n")...)
		}
	}
	if len(d.pathDeps) > 0 {
		b = append(b, []byte("dependencies:\n")...)
		for name, path := range d.pathDeps {
			b = append(b, []byte("  "+name+":\n    path: "+path+"\n")...)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "pubspec.yaml"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func quote(s string) string {
	return `"` + s + `"`
}
