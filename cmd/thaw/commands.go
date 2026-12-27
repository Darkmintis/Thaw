package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	thawerrors "github.com/darkmintis/thaw/internal/errors"
	"github.com/darkmintis/thaw/internal/explainer"
	"github.com/darkmintis/thaw/internal/planner"
	"github.com/darkmintis/thaw/internal/project"
	"github.com/darkmintis/thaw/internal/report"
	"github.com/darkmintis/thaw/internal/semver"
	"github.com/darkmintis/thaw/internal/snapshot"
	"github.com/spf13/cobra"
)

// analyze reports the project's dependency health (`thaw` with no args).
func (a *app) analyze(cmd *cobra.Command) error {
	done := a.logOp("analyze")
	defer done()
	ctx := cmd.Context()
	info, err := a.projectInfo(ctx)
	if err != nil {
		return err
	}
	if err := a.preflightToolchain(ctx, info); err != nil {
		return err
	}
	if err := a.ensureLocked(ctx, info); err != nil {
		return err
	}

	if a.mode == report.ModeJSON {
		return a.renderAnalyzeJSON(info)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Project: %s (%s)\n", info.Name, flutterDart(info))
	fmt.Fprintf(&b, "SDK constraint: %s\n", info.SDKConstraint)
	if info.Lock != nil {
		fmt.Fprintf(&b, "Resolved packages: %d\n", len(info.Lock.Packages))
	}
	b.WriteString("\nDependencies:\n")
	for name, con := range info.Dependencies {
		var body string
		if cur, ok := info.CurrentVersion(name); ok {
			body = fmt.Sprintf("resolved %-10s constraint %s", cur, con)
		} else {
			body = fmt.Sprintf("constraint %-14s (not resolved)", con)
		}
		fmt.Fprintf(&b, "  %-26s %s\n", name, body)
	}
	for name, con := range info.DevDependencies {
		fmt.Fprintf(&b, "  %-26s constraint %s (dev)\n", name, con)
	}
	for name, kind := range info.Others {
		fmt.Fprintf(&b, "  %-26s (%s source; versioned edits not supported in v1)\n", name, kind)
	}
	_, err = io.WriteString(a.out, b.String())
	return err
}

func (a *app) renderAnalyzeJSON(info *project.Info) error {
	out := struct {
		Project      string `json:"project"`
		Type         string `json:"type"`
		SDK          string `json:"sdk_constraint"`
		ResolvedPkgs int    `json:"resolved_packages"`
		Dependencies []struct {
			Name       string `json:"name"`
			Constraint string `json:"constraint"`
			Resolved   string `json:"resolved,omitempty"`
			Dev        bool   `json:"dev,omitempty"`
		} `json:"dependencies"`
		Others []struct {
			Name string `json:"name"`
			Kind string `json:"kind"`
		} `json:"non_versioned_dependencies,omitempty"`
	}{
		Project:      info.Name,
		Type:         flutterDart(info),
		SDK:          info.SDKConstraint,
		ResolvedPkgs: 0,
		Dependencies: []struct {
			Name       string `json:"name"`
			Constraint string `json:"constraint"`
			Resolved   string `json:"resolved,omitempty"`
			Dev        bool   `json:"dev,omitempty"`
		}{},
		Others: []struct {
			Name string `json:"name"`
			Kind string `json:"kind"`
		}{},
	}
	if info.Lock != nil {
		out.ResolvedPkgs = len(info.Lock.Packages)
	}
	add := func(name, con string, dev bool) {
		v := struct {
			Name       string `json:"name"`
			Constraint string `json:"constraint"`
			Resolved   string `json:"resolved,omitempty"`
			Dev        bool   `json:"dev,omitempty"`
		}{Name: name, Constraint: con, Dev: dev}
		if cur, ok := info.CurrentVersion(name); ok {
			v.Resolved = cur
		}
		out.Dependencies = append(out.Dependencies, v)
	}
	for name, con := range info.Dependencies {
		add(name, con, false)
	}
	for name, con := range info.DevDependencies {
		add(name, con, true)
	}
	for name, kind := range info.Others {
		v := struct {
			Name string `json:"name"`
			Kind string `json:"kind"`
		}{Name: name, Kind: kind}
		out.Others = append(out.Others, v)
	}
	payload, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	_, err = io.WriteString(a.out, string(payload)+"\n")
	return err
}

func flutterDart(info *project.Info) string {
	if info.IsFlutter {
		return "Flutter"
	}
	return "Dart"
}

// upgrade implements `thaw <package>@<version>`.
func (a *app) upgrade(cmd *cobra.Command, pkg, ver string) error {
	done := a.logOp("upgrade")
	defer done()
	ctx := cmd.Context()
	info, err := a.projectInfo(ctx)
	if err != nil {
		return err
	}
	if err := a.preflightToolchain(ctx, info); err != nil {
		return err
	}
	if err := a.ensureLocked(ctx, info); err != nil {
		return err
	}
	if !info.HasDirectDependency(pkg) {
		hint := "list direct dependencies with `thaw`"
		if _, ok := info.Overrides[pkg]; ok {
			hint = "this package only appears as dependency_overrides; Thaw v1 upgrades direct dependencies"
		}
		return thawerrors.NewHint(thawerrors.ClassProject,
			fmt.Sprintf("%q is not a direct dependency of this project", pkg), hint)
	}

	// Fail fast when the requested version was never published, instead of
	// burning a full search that can only report "no fix found".
	if err := a.checkTargetVersion(ctx, pkg, ver); err != nil {
		return err
	}

	res, err := planner.Plan(ctx, planner.Options{
		Package:    pkg,
		Version:    ver,
		Project:    info,
		PubBinary:  info.PubBinary(),
		Verifier:   a.verifier(),
		API:        a.api(),
		DeepSearch: a.deepSearch,
		Logger:     a.log,
	})
	if err != nil {
		return err
	}

	if res.DirectOK {
		// The constraint change alone resolves; res.Fix carries that single
		// directSpec so the apply flow below works identically.
		r := &report.UpgradeReport{
			Mode: a.mode, Package: pkg, From: fromVersion(info, pkg), To: ver, DirectOK: true,
			Fix: &report.FixBlock{
				Changes:  changesToFixes(res.Fix.Changes),
				Verified: true,
				Depth:    res.Fix.Depth,
			},
		}
		if err := r.Render(a.out); err != nil {
			return err
		}
	} else {
		rep := &report.UpgradeReport{
			Mode: a.mode, Package: pkg, From: fromVersion(info, pkg), To: ver,
			Blockers: conflictBlocks(res.Conflict),
			Searched: true,
			Tried:    attemptsToTried(res.Tried),
			NoFix:    noFixReport(res, a.deepSearch),
		}
		if res.Fix != nil {
			rep.Fix = &report.FixBlock{
				Changes:  changesToFixes(res.Fix.Changes),
				Verified: true,
				Depth:    res.Fix.Depth,
			}
		}
		if err := rep.Render(a.out); err != nil {
			return err
		}

		// No verified fix found: nothing to apply. A classified resolution
		// error makes the CLI exit non-zero (5) so scripts can tell "no fix"
		// apart from a successful upgrade.
		if res.NoFix || res.Fix == nil {
			return thawerrors.New(thawerrors.ClassResolution, "no small verified fix found automatically")
		}
	}

	// Plan §6: warn clearly about unrelated uncommitted work before touching
	// the project. Thaw never refuses to run — undo is single-level and only
	// restores pubspec.yaml/pubspec.lock.
	if files, _ := a.uncommittedChanges(ctx, info.Dir); len(files) > 0 {
		names := strings.Join(files, ", ")
		if len(names) > 400 {
			names = names[:400] + "..."
		}
		warn := fmt.Sprintf(
			"warning: this repository has uncommitted changes (%s). "+
				"Thaw's undo is single-level and restores only pubspec.yaml and "+
				"pubspec.lock — it will not recover this unrelated work.",
			names)
		if a.mode == report.ModeHuman {
			_, _ = fmt.Fprintln(a.out, warn)
		} else {
			_, _ = fmt.Fprintln(a.stderr, warn)
		}
	}

	// Verified fix found: offer to apply. In JSON mode we never prompt; a
	// caller can re-run with --yes to apply.
	apply := a.autoYes
	if a.mode == report.ModeHuman && !a.autoYes {
		apply = a.prompt("\nApply these changes?")
		if !apply {
			_, _ = fmt.Fprintln(a.out, "Not applied. Your project is unchanged.")
			return nil
		}
	}
	if !apply {
		return nil
	}

	return a.applyVerified(ctx, info, res.Fix.Changes)
}

// applyVerified applies a verified fix to the real project via the snapshot
// safety layer.
func (a *app) applyVerified(ctx context.Context, info *project.Info, changes []project.Change) error {
	st, err := snapshot.Open(info.Dir)
	if err != nil {
		return err
	}
	ar, err := st.Apply(ctx, snapshot.ApplyOptions{
		Project:   info,
		Changes:   changes,
		Runner:    a.runner,
		PubBinary: info.PubBinary(),
		Timeout:   verifierTimeout,
	})
	if err != nil {
		return err
	}
	if ar.RolledBack {
		// The snapshot layer already reverted everything; surface a classified
		// resolution failure so the exit code says "resolution".
		_ = (&report.ApplyReport{
			Mode: a.mode, Applied: false, RolledBack: true,
			Changes: changesToFixes(ar.Changes), Output: ar.Output,
		}).Render(a.out)
		return thawerrors.New(thawerrors.ClassResolution,
			"changes were attempted, failed verification, and were fully reverted")
	}
	return (&report.ApplyReport{
		Mode: a.mode, Applied: true, RolledBack: false,
		Changes: changesToFixes(ar.Changes), Output: ar.Output,
	}).Render(a.out)
}

// newUndoCmd builds `thaw undo`.
func newUndoCmd(a *app) *cobra.Command {
	return &cobra.Command{
		Use:   "undo",
		Short: "Restore the last Thaw change",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.undo(cmd)
		},
	}
}

func (a *app) undo(cmd *cobra.Command) error {
	done := a.logOp("undo")
	defer done()
	ctx := cmd.Context()
	info, err := a.projectInfo(ctx)
	if err != nil {
		return err
	}
	st, err := snapshot.Open(info.Dir)
	if err != nil {
		return err
	}
	if !st.Current() {
		return thawerrors.NewHint(thawerrors.ClassProject,
			"Nothing to undo \u2014 no previous Thaw changes found.",
			"run `thaw <package>@<version>` first to apply a change")
	}
	// Ask about drift BEFORE restoring.
	drifted, perr := st.PendingDrift()
	if perr != nil {
		return perr
	}
	if drifted && !a.autoYes {
		if a.mode == report.ModeHuman {
			if !a.prompt("Your pubspec.yaml has changed since Thaw's last change \u2014 undoing will discard those edits. Continue?") {
				_, _ = fmt.Fprintln(a.out, "Undo canceled. Your project is unchanged.")
				return nil
			}
		} else {
			// Non-interactive (JSON) callers never get to answer a prompt, so
			// refuse loudly instead of silently discarding manual edits. They
			// can opt in with --yes.
			return thawerrors.NewHint(thawerrors.ClassApply,
				"pubspec.yaml has been edited since Thaw's last apply; undoing would discard those edits",
				"re-run with --yes to discard them, or revert your edits first")
		}
	}
	undid, err := st.Undo()
	if err != nil {
		return err
	}
	return (&report.UndoReport{
		Mode: a.mode, Restored: true, Drifted: undid.Drifted, Changes: changesToFixes(undid.Changes),
	}).Render(a.out)
}

// newVersionCmd builds `thaw version`.
func newVersionCmd(a *app) *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the version",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if a.mode == report.ModeJSON {
				payload, _ := json.Marshal(map[string]string{"version": versionString()})
				_, err := fmt.Fprintln(a.out, string(payload))
				return err
			}
			_, err := fmt.Fprintf(a.out, "thaw %s\n", versionString())
			return err
		},
	}
}

// conflictBlocks converts a parsed conflict into report.Block entries.
func conflictBlocks(c *explainer.Conflict) []report.Block {
	if c == nil {
		return nil
	}
	out := []report.Block{}
	for _, b := range c.Blockers {
		out = append(out, report.Block{Package: b.Package, Version: b.Version, Reason: b.Reason})
	}
	for _, s := range c.SDK {
		reason := fmt.Sprintf("requires %s", s.Required)
		if s.Current != "" {
			reason += " (current: " + s.Current + ")"
		}
		out = append(out, report.Block{Package: s.Package, Version: "", Reason: reason})
	}
	return out
}

// noFixReport builds the no-fix block (nil when a fix was found).
func noFixReport(res *planner.Result, deep bool) *report.NoFixBlock {
	if !res.NoFix || res.Fix != nil {
		return nil
	}
	depth := planner.DefaultMaxDepth
	if deep {
		depth = planner.DeepMaxDepth
	}
	return &report.NoFixBlock{
		TriedCount:   len(res.Tried),
		Depth:        depth,
		Closest:      res.Closest,
		DeepPossible: !deep,
	}
}

// attemptsToTried flattens planner attempt descriptions.
func attemptsToTried(tried []planner.Attempt) []string {
	out := make([]string, 0, len(tried))
	for _, a := range tried {
		out = append(out, a.Desc)
	}
	return out
}

// checkTargetVersion fails fast when the requested version was never
// published on pub.dev, instead of letting a full search end in a confusing
// "no fix found". Network/API errors still propagate with their classified
// cause; only a definitively-absent version is a hard failure.
func (a *app) checkTargetVersion(ctx context.Context, pkg, ver string) error {
	want, err := semver.Parse(ver)
	if err != nil {
		return thawerrors.NewHint(thawerrors.ClassProject,
			fmt.Sprintf("%q is not a valid version", ver),
			"example: thaw firebase_core@4.1.0")
	}
	data, err := a.api().Get(ctx, pkg)
	if err != nil {
		// NotFound (package doesn't exist), rate limits, timeouts, etc. keep
		// their classified cause and hint; don't paper over them here.
		return err
	}
	for _, entry := range data.Versions {
		pv, err := semver.Parse(entry.Version)
		if err == nil && pv.Equal(want) {
			return nil
		}
	}
	latest := "an earlier release"
	if data.Latest.Version != "" {
		latest = data.Latest.Version
	}
	return thawerrors.NewHint(thawerrors.ClassProject,
		fmt.Sprintf("%s v%s does not exist on pub.dev", pkg, ver),
		fmt.Sprintf("the latest available version is %s; try `thaw %s@%s`", latest, pkg, latest))
}

// uncommittedChanges returns the non-empty `git status --porcelain` lines for
// dir, or nil when git is unavailable or the directory is not a repository.
func (a *app) uncommittedChanges(ctx context.Context, dir string) ([]string, error) {
	stdout, err := a.runner.Run(ctx, dir, "git", "status", "--porcelain")
	if err != nil {
		// Not a git repo or git missing: never block; treat as no git context.
		return nil, nil
	}
	var out []string
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			out = append(out, line)
		}
	}
	return out, nil
}

// changesToFixes maps project.Change -> report.Fix.
func changesToFixes(changes []project.Change) []report.Fix {
	out := make([]report.Fix, 0, len(changes))
	for _, c := range changes {
		target := map[string]string{
			project.TargetSDK:          "environment.sdk",
			project.TargetDependencies: "dependencies",
			project.TargetDevDeps:      "dev_dependencies",
			project.TargetOverrides:    "dependency_overrides",
		}
		out = append(out, report.Fix{Target: target[c.Target], Package: c.Package, From: c.From, To: c.To})
	}
	return out
}

// fromVersion returns the last known resolved version of pkg for display.
func fromVersion(info *project.Info, pkg string) string {
	if v, ok := info.CurrentVersion(pkg); ok {
		return v
	}
	con, _, _ := info.Constraint(pkg)
	return con
}
