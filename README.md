# Thaw

**Explain and fix Flutter/Dart dependency conflicts — verified by the real Dart resolver, applied safely, undone in one command.**

[![CI](https://github.com/Darkmintis/Thaw/actions/workflows/ci.yml/badge.svg)](https://github.com/Darkmintis/Thaw/actions/workflows/ci.yml)
[![Go](https://img.shields.io/github/go-mod/go-version/Darkmintis/Thaw)](go.mod)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
[![PRs welcome](https://img.shields.io/badge/PRs-welcome-brightgreen.svg)](https://github.com/Darkmintis/Thaw/issues)

```
$ thaw firebase_core@4.1.0
firebase_core  3.15.2 → 4.1.0

✗ Cannot upgrade directly

BLOCKERS
  • firebase_core >=4.0.0 <4.1.1 is incompatible with firebase_auth ^5.3.0

Searching for a verified fix...

SMALL VERIFIED FIX
  1. firebase_core     ^3.8.1 → 4.1.0
  2. firebase_auth     ^5.3.0 → 6.0.0

✓ Verified: this combination resolves with the real Dart resolver (depth 1)
```

Thaw turns a cryptic PubGrub "version solving failed" wall of text into a clear explanation, searches for a small dependency change that actually resolves, proves it with your installed Dart/Flutter toolchain, and applies it with a snapshot you can undo.

---

## Why Thaw?

Upgrading one package in a Flutter or Dart app can fail because of a chain of constraints several packages deep. The solver's error is hard to read, and manually guessing constraint changes is slow and risky.

Thaw is built around one rule: **nothing is ever shown as a fix unless the real Dart resolver has resolved it.**

- **Explains the conflict** — names the packages and constraints that block the upgrade.
- **Searches for a small fix** — proposes the fewest dependency changes it can find, not an unbounded rewrite.
- **Verifies with the real toolchain** — every candidate runs through `dart pub get` / `flutter pub get` in an isolated scratch directory.
- **Applies safely** — snapshots `pubspec.yaml` and `pubspec.lock` outside your project, writes atomically, and re-verifies on the real project with automatic rollback if anything fails.
- **Undoes cleanly** — `thaw undo` restores the last change and detects if you edited the pubspec since.
- **Fits scripts and CI** — stable exit codes and one JSON document with `--json`.
- **Preserves your pubspec** — edits YAML nodes directly so comments and unrelated sections stay intact.

## Installation

### Install script (Linux, macOS, Windows via Git Bash/WSL)

```sh
curl -sSL https://raw.githubusercontent.com/darkmintis/thaw/main/install/install.sh | sh
```

Installs to `~/.local/bin/thaw` by default. Override with `THAW_INSTALL_DIR` or `THAW_VERSION`.

### Go install

Requires Go 1.25+:

```sh
go install github.com/darkmintis/thaw/cmd/thaw@latest
```

### Prebuilt binaries

Download `thaw-<os>-<arch>` (and its `.sha256`) from [GitHub Releases](https://github.com/Darkmintis/Thaw/releases):
Linux/macOS/Windows, amd64 and arm64 where available.

### Build from source

```sh
git clone https://github.com/Darkmintis/Thaw.git
cd Thaw
go build -o bin/thaw ./cmd/thaw
```

Thaw needs `dart` (pure Dart projects) or `flutter` (Flutter projects) on your `PATH`, with Dart SDK 3.0 or newer.

## Usage

Run Thaw from your project root, or point it at a project with `--dir`:

```sh
thaw                         # inspect the project's dependencies
thaw firebase_core@4.1.0     # explain and fix an upgrade to a specific version
thaw firebase_core@4.1.0 --yes   # apply the verified fix without prompting
thaw undo                    # revert the last Thaw change
thaw version                 # print the version
```

### Examples

**Check an upgrade (read-only unless you confirm):**

```sh
thaw dio@5.10.0
```

If the upgrade resolves as-is, Thaw shows the direct change and asks before touching anything.

**Apply automatically in a script or CI:**

```sh
thaw dio@5.10.0 --yes
```

**Machine-readable output:**

```sh
thaw --json firebase_core@4.1.0
```

**Search harder when the default budget finds nothing:**

```sh
thaw --deep-search some_package@2.0.0
```

### Flags

| Flag | Description |
| --- | --- |
| `--dir <path>` | Project root directory (default: current directory). |
| `--json` | Emit machine-readable JSON on stdout. Errors are JSON on stderr. |
| `--yes` | Apply a verified fix without prompting. Also required for `undo --json` when the pubspec has drifted. |
| `--deep-search` | Spend a larger search budget (slower; still bounded and still verified). |
| `--verbose` | Stream structured logs to stderr and show full toolchain output on failure. |

## How it works

```
pubspec.yaml
    │
    ▼
project     Parse pubspec + lockfile, preserve YAML nodes
    │
    ▼
explainer   Turn pub's resolver output into blockers and links
    │
    ▼
planner     Propose bounded candidate constraint changes
    │
    ▼
verifier    Run the REAL dart/flutter resolver in a scratch dir
    │
    ▼
snapshot    Write atomically, re-verify, roll back on failure
    │
    ▼
report      Human-readable output or JSON
```

1. **Project inspection** — detects Flutter vs Dart, validates the pubspec, and uses `pubspec.lock` to know what is currently resolved. If the lockfile is missing, Thaw runs a baseline `pub get` and tells you.
2. **Conflict explanation** — parses solver output into the blocking packages and dependency links.
3. **Bounded search** — tries direct constraint changes that plausibly resolve the blocker, offline first to keep it fast, then online if needed. Search depth and attempt count are capped; every accepted candidate is re-verified online.
4. **Verification** — copies the candidate pubspec (plus `pubspec_overrides.yaml` when present) to a scratch directory, rewrites relative `path:` dependencies to point at your real local packages, and runs the real resolver.
5. **Safe apply** — snapshots both files under Thaw's state directory (`~/.thaw`, overridable with `THAW_STATE_DIR`), writes via temp file + rename, runs a final `pub get`, and rolls back automatically if that fails.

## Safety and guarantees

- **Verified means verified.** A fix is only labeled verified after a real resolver run succeeds. Thaw says **"SMALL VERIFIED FIX"**, never "minimal" — the search is bounded, not a proof of global minimality.
- **Nothing is applied without confirmation** in human mode, unless you pass `--yes`. In `--json` mode Thaw never prompts; pass `--yes` to apply.
- **One-level undo.** Thaw remembers the most recent apply per project. If you edited `pubspec.yaml` afterwards, `undo` asks first in human mode and refuses in `--json` mode unless `--yes` is given.
- **Uncommitted work warning.** If the project is a git repository with uncommitted changes, Thaw warns before applying because undo restores only `pubspec.yaml` and `pubspec.lock`.
- **No telemetry.** Thaw talks to your installed toolchain and the public pub.dev API; it does not phone home.

## JSON output and exit codes

With `--json`, successful runs print one JSON object on stdout and errors print `{"error":{"class":"...","message":"...","hint":"..."}}` on stderr.

| Exit code | Class | Meaning |
| --- | --- | --- |
| `0` | — | Success (including when you decline to apply a proposed fix). |
| `1` | — | Unexpected error. |
| `2` | `EnvironmentError` | `dart`/`flutter` missing or Dart SDK too old. |
| `3` | `ProjectError` | Missing/malformed pubspec, unsupported workspace, package not a direct dependency, unknown version. |
| `4` | `NetworkError` | pub.dev unreachable, timed out, or rate-limited. |
| `5` | `ResolutionError` | No verified fix found, or apply failed verification and was rolled back. |
| `6` | `ApplyError` | Snapshot/apply/undo safety failure (lock, permissions, drift refusal). |
| `7` | `ExecError` | A toolchain command failed unexpectedly. |

## Current scope (v1)

Thaw is intentionally narrow:

- Single-package Dart or Flutter projects (no Melos/pub workspaces).
- Upgrades a **direct dependency** to a specific version (`package@version`).
- Edits versioned dependencies and `environment.sdk`; Git/path/SDK-source dependencies are listed but not edited.
- Undo is single-level per project.
- Fix search is bounded and heuristic; if it cannot find a small verified fix it says so and exits `5`.

## Development

```sh
make test      # unit tests
make lint      # golangci-lint
make ci        # fmt check + lint + tests
go test -tags=integration ./...   # real-resolver integration tests (needs Dart/Flutter)
```

The repository layout mirrors the pipeline above: `cmd/thaw` (CLI) and `internal/{project,explainer,planner,verifier,snapshot,report,pubapi,pubconstraint,semver,errors,exec,version}`.

Contributions, issue reports, and real-world failing `pubspec.yaml` examples are welcome — they directly improve the explainer and planner. Open an issue at [github.com/Darkmintis/Thaw/issues](https://github.com/Darkmintis/Thaw/issues).

## License

[MIT](LICENSE) © Darkmintis
