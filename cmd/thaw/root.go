package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	thawerrors "github.com/darkmintis/thaw/internal/errors"
	execx "github.com/darkmintis/thaw/internal/exec"
	"github.com/darkmintis/thaw/internal/project"
	"github.com/darkmintis/thaw/internal/pubapi"
	"github.com/darkmintis/thaw/internal/report"
	"github.com/darkmintis/thaw/internal/semver"
	"github.com/darkmintis/thaw/internal/verifier"
	"github.com/spf13/cobra"
)

// verifierTimeout bounds a single real resolution attempt; the planner's own
// budget governs the total search time.
const verifierTimeout = 2 * time.Minute

// app carries shared wiring between commands.
type app struct {
	mode       report.Mode
	jsonMode   bool
	verbose    bool
	autoYes    bool
	deepSearch bool
	dir        string

	runner   execx.Runner
	lookPath func(string) (string, error)
	out      io.Writer
	stdin    io.Reader
	stderr   io.Writer
	log      *slog.Logger

	// apiClient overrides the pub.dev client (tests and CI inject a stub).
	apiClient *pubapi.Client
}

func newApp() *app {
	return &app{
		mode:     report.ModeHuman,
		runner:   &execx.RealRunner{},
		lookPath: execx.LookPath,
		out:      os.Stdout,
		stdin:    os.Stdin,
		stderr:   os.Stderr,
		log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

// logOp logs a structured start/finish pair with elapsed duration, giving a
// consistent start/end/duration trace per high-level operation (plan §9).
func (a *app) logOp(op string) func() {
	start := time.Now()
	a.log.Info("operation start", "op", op)
	return func() {
		a.log.Info("operation done", "op", op, "duration_ms", time.Since(start).Milliseconds())
	}
}

func (a *app) projectInfo(ctx context.Context) (*project.Info, error) {
	abs, err := filepath.Abs(a.dir)
	if err != nil {
		return nil, thawerrors.Wrap(thawerrors.ClassProject, "resolving project directory", err)
	}
	info, err := project.Load(ctx, a.runner, abs)
	if err != nil {
		return nil, err
	}
	if info.IsWorkspace {
		return nil, thawerrors.NewHint(thawerrors.ClassProject,
			"multi-package workspace (Melos, pub workspace) detected; v1 supports single-package projects",
			"run thaw from the root application or package directory")
	}
	return info, nil
}

// preflightToolchain verifies the toolchain the project needs is on PATH and,
// once for the run, that its version satisfies Thaw's minimum. Version checks
// happen up front so a user never fails confusingly deep into execution.
func (a *app) preflightToolchain(ctx context.Context, info *project.Info) error {
	bin := info.PubBinary()
	lookPath := a.lookPath
	if lookPath == nil {
		lookPath = execx.LookPath
	}
	if _, err := lookPath(bin); err != nil {
		return thawerrors.NewHint(thawerrors.ClassEnv,
			fmt.Sprintf("%q not found on PATH (required by this project)", bin),
			"install the Flutter/Dart SDK and ensure it is on your PATH: https://docs.flutter.dev/get-started/install")
	}
	// `dart --version` / `flutter --version` print the Dart SDK version.
	stdout, err := a.runner.Run(ctx, info.Dir, bin, "--version")
	if err != nil {
		// Some toolchains need --version routed to stderr or a tty; do not
		// hard-fail on the probe itself, the toolchain is present.
		return nil
	}
	dv, ok := parseDartSDK(stdout)
	if !ok || dv.IsPreRelease() {
		// Could not read a stable version; proceed — later resolution still
		// verifies, and pre-release SDK builds shouldn't be blocked.
		return nil
	}
	if dv.Less(minimumDartSDK) {
		return thawerrors.NewHint(thawerrors.ClassEnv,
			fmt.Sprintf("the installed Dart SDK is too old (%s) for the features Thaw needs", dv.String()),
			fmt.Sprintf("please upgrade to Dart %s or newer: https://docs.flutter.dev/get-started/install", minimumDartSDK.String()))
	}
	return nil
}

// minimumDartSDK is the oldest Dart SDK Thaw's operations (modern `pub`, the
// v2 pub.dev API) are known to work with.
var minimumDartSDK = semver.MustParse("3.0.0")

// parseDartSDK extracts the Dart SDK version from the output of
// `dart --version` or `flutter --version`. ok is false if no version was found.
func parseDartSDK(output string) (semver.Version, bool) {
	// `dart --version`:    "Dart SDK version: 3.4.0 (stable) ..."
	// `flutter --version`: "... Dart version 3.4.0 • ..."
	tri := regexp.MustCompile(`(?i)dart(?: sdk)?(?: version)?\D+([0-9]+\.[0-9]+\.[0-9]+)`)
	m := tri.FindStringSubmatch(output)
	if m == nil {
		return semver.Version{}, false
	}
	v, err := semver.Parse(m[1])
	if err != nil {
		return semver.Version{}, false
	}
	return v, true
}

func (a *app) verifier() *verifier.Verifier {
	return &verifier.Verifier{Runner: a.runner, Timeout: verifierTimeout}
}

func (a *app) api() *pubapi.Client {
	if a.apiClient != nil {
		return a.apiClient
	}
	c := pubapi.New()
	c.HTTP = &http.Client{Timeout: 20 * time.Second}
	return c
}

// ensureLocked establishes a baseline pubspec.lock when the project was never
// resolved. Plan §7: this is not a hard error, but the user is told it is
// happening (on stderr in JSON mode so stdout stays a single JSON document).
func (a *app) ensureLocked(ctx context.Context, info *project.Info) error {
	if info.Lock != nil {
		return nil
	}
	msg := fmt.Sprintf("pubspec.lock is missing; running `%s pub get` to establish a baseline...", info.PubBinary())
	if a.mode == report.ModeJSON {
		_, _ = fmt.Fprintln(a.stderr, msg)
	} else {
		_, _ = fmt.Fprintln(a.out, msg)
	}
	_, err := a.runner.Run(ctx, info.Dir, info.PubBinary(), "pub", "get")
	if err != nil {
		return thawerrors.WrapHint(thawerrors.ClassResolution,
			"pubspec.lock is missing and the baseline `pub get` failed",
			"fix the existing dependency state before asking Thaw to change it", err)
	}
	reloaded, err := project.Load(ctx, a.runner, info.Dir)
	if err != nil {
		return err
	}
	info.Lock = reloaded.Lock
	return nil
}

// prompt asks a yes/no question on the terminal. Non-interactive stdin returns
// the default (no).
func (a *app) prompt(question string) bool {
	if !isTerminal(a.stdin) {
		return false
	}
	_, _ = fmt.Fprintf(a.out, "%s [y/N] ", question)
	var answer string
	_, err := fmt.Fscanln(a.stdin, &answer)
	if err != nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		return true
	}
	return false
}

// newRoot builds the command tree.
func newRoot(app *app) *cobra.Command {
	root := &cobra.Command{
		Use:           "thaw",
		Short:         "Explain and fix Flutter/Dart dependency upgrade conflicts",
		Long:          "Thaw explains why a dependency upgrade is blocked, finds a small fix verified by the real Dart resolver, and applies it safely with undo support.",
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.ArbitraryArgs,
		PersistentPreRun: func(cmd *cobra.Command, args []string) {
			if app.jsonMode {
				app.mode = report.ModeJSON
			}
			if app.verbose {
				execx.SetVerbose(true)
				// Structured operation logs go to stderr, keeping stdout (and
				// JSON output) clean.
				app.log = slog.New(slog.NewTextHandler(app.stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
			}
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			switch len(args) {
			case 0:
				return app.analyze(cmd)
			case 1:
				pkg, ver, err := parseUpgradeArg(args[0])
				if err != nil {
					return err
				}
				return app.upgrade(cmd, pkg, ver)
			default:
				return thawerrors.NewHint(thawerrors.ClassProject,
					fmt.Sprintf("expected zero or one argument, got %d", len(args)),
					"usage: thaw [package@version] | thaw undo | thaw version")
			}
		},
	}
	root.PersistentFlags().BoolVar(&app.verbose, "verbose", false, "stream toolchain output and show full logs on failure")
	root.PersistentFlags().BoolVar(&app.autoYes, "yes", false, "apply the verified fix without prompting")
	root.PersistentFlags().BoolVar(&app.deepSearch, "deep-search", false, "spend a larger search budget (slower)")
	root.PersistentFlags().BoolVar(&app.jsonMode, "json", false, "machine-readable JSON output")
	root.PersistentFlags().StringVar(&app.dir, "dir", ".", "project root directory (default: current directory)")
	root.AddCommand(newUndoCmd(app))
	root.AddCommand(newVersionCmd(app))
	return root
}

// parseUpgradeArg splits "package@version".
func parseUpgradeArg(arg string) (pkg, ver string, err error) {
	i := strings.LastIndex(arg, "@")
	if i <= 0 || i == len(arg)-1 {
		return "", "", thawerrors.NewHint(thawerrors.ClassProject,
			fmt.Sprintf("argument must be package@version, got %q", arg),
			"example: thaw firebase_core@4.1.0")
	}
	return arg[:i], arg[i+1:], nil
}

// run constructs the app and executes cobra, returning a process exit code.
func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	app := newApp()
	app.out = stdout
	app.stdin = stdin
	app.stderr = stderr
	root := newRoot(app)
	root.SetArgs(args)
	if err := root.ExecuteContext(context.Background()); err != nil {
		if app.mode == report.ModeJSON {
			renderJSONError(stderr, err)
		} else {
			renderHumanError(stderr, err, app.verbose)
		}
		return thawerrors.ExitCode(err)
	}
	return 0
}

func renderHumanError(w io.Writer, err error, verbose bool) {
	_, _ = fmt.Fprintf(w, "error: %s\n", thawerrors.MessageOf(err))
	if hint := thawerrors.HintOf(err); hint != "" {
		_, _ = fmt.Fprintf(w, "hint: %s\n", hint)
	}
	if stderr := thawerrors.StderrOf(err); stderr != "" {
		if verbose {
			_, _ = fmt.Fprintf(w, "\n--- toolchain output ---\n%s\n", strings.TrimRight(stderr, "\n"))
		} else {
			_, _ = fmt.Fprintln(w, "log: re-run with --verbose to see the full toolchain output")
		}
	}
}

func renderJSONError(w io.Writer, err error) {
	out := struct {
		Error struct {
			Class   string `json:"class"`
			Message string `json:"message"`
			Hint    string `json:"hint,omitempty"`
		} `json:"error"`
	}{}
	class, _ := thawerrors.AsClass(err)
	if class == "" || class == "UnknownError" {
		class = "Error"
	}
	out.Error.Class = string(class)
	out.Error.Message = thawerrors.MessageOf(err)
	out.Error.Hint = thawerrors.HintOf(err)
	payload, _ := json.Marshal(out)
	_, _ = fmt.Fprintln(w, string(payload))
}
