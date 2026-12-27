// Package planner runs the bounded fix search: it proposes candidate
// constraint changes, verifies each with the real resolver (offline first,
// online fallback), and returns a small verified fix. It is an honest
// heuristic search — it finds "a small verified fix", never claims a provably
// minimal one. Every fix returned has been resolved for real by the toolchain.
package planner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/darkmintis/thaw/internal/explainer"
	"github.com/darkmintis/thaw/internal/project"
	"github.com/darkmintis/thaw/internal/pubapi"
	"github.com/darkmintis/thaw/internal/pubconstraint"
	"github.com/darkmintis/thaw/internal/semver"
	"github.com/darkmintis/thaw/internal/verifier"
)

// Defaults for the search budget (deep search overrides these).
const (
	DefaultMaxDepth    = 2
	DefaultMaxAttempts = 30
	DefaultTimeout     = 30 * time.Second

	DeepMaxDepth    = 3
	DeepMaxAttempts = 60
	DeepTimeout     = 90 * time.Second

	maxVersionsPerPackage = 4
	maxDepth2Pairs        = 12
	maxDepth3Triples      = 6
)

// Options configures a search.
type Options struct {
	// Package is the package the user wants to upgrade.
	Package string
	// Version is the exact target version the user requested.
	Version string
	// Project is the parsed project (current constraints + lockfile).
	Project *project.Info
	// PubBinary is the toolchain command ("dart" or "flutter").
	PubBinary string
	// Verifier is the oracle used for trial resolutions.
	Verifier *verifier.Verifier
	// API discovers real available versions on pub.dev.
	API *pubapi.Client
	// Conflict is the parsed solver failure for the requested upgrade.
	Conflict *explainer.Conflict
	// DeepSearch spends a larger budget.
	DeepSearch bool
	// Logger, when set, receives progress events.
	Logger *slog.Logger
}

// Fix is a small, verified set of constraint changes.
type Fix struct {
	// Changes includes the requested upgrade itself plus supporting changes.
	Changes []project.Change
	Depth   int
	// Breaking counts major-version bumps among the supporting changes.
	Breaking int
}

// Attempt records one failed candidate for the honest no-fix report.
type Attempt struct {
	Desc   string
	Failed string
}

// Result is the outcome of a search.
type Result struct {
	DirectOK bool
	Fix      *Fix
	Tried    []Attempt
	Closest  string
	NoFix    bool
	// Conflict is the parsed solver failure for the requested upgrade,
	// available whenever the upgrade did not resolve directly. Callers use it
	// to render the BLOCKERS section.
	Conflict *explainer.Conflict
}

type candidate struct {
	changes  []project.Change
	depth    int
	breaking int
	order    int
}

// Plan searches for a small verified fix for upgrading opts.Package to
// opts.Version. The returned fix has been resolved by the real toolchain.
func Plan(ctx context.Context, opts Options) (*Result, error) {
	maxDepth := DefaultMaxDepth
	maxAttempts := DefaultMaxAttempts
	timeout := DefaultTimeout
	if opts.DeepSearch {
		maxDepth, maxAttempts, timeout = DeepMaxDepth, DeepMaxAttempts, DeepTimeout
	}

	if opts.Logger != nil {
		opts.Logger.Info("search start",
			"package", opts.Package, "target", opts.Version, "max_depth", maxDepth, "max_attempts", maxAttempts)
		start := time.Now()
		defer func() {
			opts.Logger.Info("search done", "package", opts.Package, "duration_ms", time.Since(start).Milliseconds())
		}()
	}
	content, err := os.ReadFile(opts.Project.PubspecPath)
	if err != nil {
		return nil, fmt.Errorf("reading pubspec.yaml: %w", err)
	}

	targetChange := project.Change{
		Target:  targetSection(opts.Project, opts.Package),
		Package: opts.Package,
		From:    currentConstraint(opts.Project, opts.Package),
		To:      opts.Version,
	}

	// Direct check: does the requested upgrade resolve by itself?
	directSpec := []project.Change{targetChange}
	directPubspec, err := project.EditPubspec(content, directSpec)
	if err != nil {
		return nil, err
	}
	direct, err := opts.online().Verify(ctx, opts.PubBinary, directPubspec)
	if err != nil {
		return nil, err
	}
	if direct.OK {
		return &Result{DirectOK: true, Fix: &Fix{Changes: directSpec, Depth: 0, Breaking: 0}}, nil
	}

	if opts.Conflict == nil {
		opts.Conflict = explainer.Explain(direct.FailureOutput())
	}

	// Build candidate single changes (narrow first, then widen).
	singles, err := opts.singleChanges(ctx)
	if err != nil {
		return nil, err
	}

	// The search budget starts counting trial resolutions, not the fixed
	// overhead (direct check, pub.dev discovery) above.
	b := &budget{max: maxAttempts, deadline: time.Now().Add(timeout)}

	var verified []candidate
	var tried []Attempt

	for depth := 1; depth <= maxDepth && len(verified) == 0; depth++ {
		combos := combinations(singles, depth, maxDepth2Pairs, maxDepth3Triples)
		if len(combos) == 0 {
			break
		}
		pass1, pending := verifyPass(ctx, opts, content, directSpec, combos, b, false, &tried)
		verified = append(verified, pass1...)
		if len(verified) == 0 && len(pending) > 0 {
			pass2, _ := verifyPass(ctx, opts, content, directSpec, pending, b, true, &tried)
			verified = append(verified, pass2...)
		}
	}

	if len(verified) == 0 {
		return &Result{
			NoFix:    true,
			Tried:    tried,
			Closest:  closest(tried),
			Conflict: opts.Conflict,
		}, nil
	}

	// Prefer lower depth, then fewer breaking bumps, then discovery order.
	sort.SliceStable(verified, func(i, j int) bool {
		if verified[i].depth != verified[j].depth {
			return verified[i].depth < verified[j].depth
		}
		return verified[i].breaking < verified[j].breaking
	})

	// Final online re-verification of the winner: the zero-false-verified
	// guarantee. Online resolution is the ultimate oracle.
	for _, cand := range verified {
		spec := append(slices.Clone(directSpec), cand.changes...)
		pubspec, err := project.EditPubspec(content, spec)
		if err != nil {
			return nil, err
		}
		res, err := opts.online().Verify(ctx, opts.PubBinary, pubspec)
		if err != nil {
			return nil, err
		}
		if res.OK {
			return &Result{
				DirectOK: false,
				Fix:      &Fix{Changes: spec, Depth: cand.depth, Breaking: cand.breaking},
				Tried:    tried,
				Conflict: opts.Conflict,
			}, nil
		}
	}
	return &Result{NoFix: true, Tried: tried, Closest: closest(tried), Conflict: opts.Conflict}, nil
}

// verifyPass verifies a batch of candidates; when offline is true it verifies
// offline (fast, cache-only); when false it verifies online. Verified winners
// and pending (offline-failed, to be retried online) candidates are returned.
func verifyPass(ctx context.Context, opts Options, content []byte, direct []project.Change, cands []candidate, b *budget, online bool, tried *[]Attempt) (verified, pending []candidate) {
	v := opts.online()
	if !online {
		v = opts.offline()
	}
	for _, c := range cands {
		if !b.spend() {
			break
		}
		spec := append(slices.Clone(direct), c.changes...)
		pubspec, err := project.EditPubspec(content, spec)
		if err != nil {
			continue
		}
		res, err := v.Verify(ctx, opts.PubBinary, pubspec)
		if err != nil {
			// Infrastructure error (timeout etc.); stop burning the budget.
			break
		}
		if res.OK {
			verified = append(verified, c)
		} else {
			if !online {
				pending = append(pending, c)
			}
			*tried = append(*tried, Attempt{Desc: describeChanges(c.changes), Failed: shortReason(res.FailureOutput())})
		}
	}
	return verified, pending
}

func (o Options) offline() *verifier.Verifier {
	return &verifier.Verifier{
		Runner:     o.Verifier.Runner,
		Mode:       verifier.ModeOffline,
		Timeout:    o.Verifier.Timeout,
		ProjectDir: o.Project.Dir,
	}
}

func (o Options) online() *verifier.Verifier {
	return &verifier.Verifier{
		Runner:     o.Verifier.Runner,
		Mode:       verifier.ModeOnline,
		Timeout:    o.Verifier.Timeout,
		ProjectDir: o.Project.Dir,
	}
}

// singleChanges enumerates candidate single-package changes: SDK constraint
// bumps plus version bumps for implicated packages that are direct deps.
func (o Options) singleChanges(ctx context.Context) ([]candidate, error) {
	var out []candidate
	if o.Conflict.HasSDKIssue() {
		req := requiredSDK(o.Conflict.SDK)
		if req != "" {
			out = append(out, candidate{
				changes: []project.Change{{
					Target:  project.TargetSDK,
					Package: "",
					From:    o.Project.SDKConstraint,
					To:      req,
				}},
				depth: 1,
			})
		}
	}
	level1, level2 := o.packageLevels()
	for _, pkg := range level1 {
		changes, err := o.versionChanges(ctx, pkg, maxVersionsPerPackage)
		if err != nil {
			return nil, err
		}
		out = append(out, changes...)
	}
	for _, pkg := range level2 {
		changes, err := o.versionChanges(ctx, pkg, 2)
		if err != nil {
			return nil, err
		}
		out = append(out, changes...)
	}
	return out, nil
}

// packageLevels splits implicated packages into the direct conflict (level 1)
// and the next link in the chain (level 2).
func (o Options) packageLevels() (level1, level2 []string) {
	root := o.Project.Name
	l1 := map[string]bool{}
	l2 := map[string]bool{}

	for _, b := range o.Conflict.Blockers {
		if b.Package != "" && b.Package != root && b.Package != o.Package {
			l1[b.Package] = true
		}
	}
	for _, l := range o.Conflict.Chain {
		// Packages that directly constrain the target are the narrowest fix.
		if l.To == o.Package && l.From != root && l.From != o.Package {
			l1[l.From] = true
		}
	}
	for _, name := range o.Conflict.Implicated() {
		if name == root || name == o.Package {
			continue
		}
		if !l1[name] {
			l2[name] = true
		}
	}
	level1 = keys(l1)
	level2 = keys(l2)
	sort.Strings(level1)
	sort.Strings(level2)
	return level1, level2
}

// versionChanges returns candidate version bumps for pkg (only when it is a
// plain direct dependency whose constraints we can edit).
func (o Options) versionChanges(ctx context.Context, pkg string, limit int) ([]candidate, error) {
	if !o.Project.HasDirectDependency(pkg) {
		return nil, nil
	}
	con, section, _ := o.Project.Constraint(pkg)
	target, err := semver.Parse(o.Version)
	if err != nil {
		return nil, fmt.Errorf("invalid target version %q: %w", o.Version, err)
	}
	curVersion, hasCur := o.Project.CurrentVersion(pkg)

	data, err := o.API.Get(ctx, pkg)
	if err != nil {
		// A package that simply isn't on pub.dev (e.g. a private hosted
		// dependency) has no browsable candidates; skip it. Network problems
		// must not silently empty the search, so they still propagate.
		var notFound *pubapi.NotFoundError
		if errors.As(err, &notFound) {
			return nil, nil
		}
		return nil, err
	}
	var out []candidate
	for _, entry := range data.Versions {
		v, err := semver.Parse(entry.Version)
		if err != nil || v.IsPreRelease() {
			continue
		}
		// Skip versions that still block the requested target.
		if con, ok := entry.ConstraintOn(o.Package); ok {
			depCon, err := pubconstraint.Parse(con)
			if err != nil {
				continue
			}
			if !depCon.Allows(target) {
				continue
			}
		}
		// Skip downgrades unless the current version is unknown.
		if hasCur {
			cur, err := semver.Parse(curVersion)
			if err == nil && v.Less(cur) {
				continue
			}
		}
		// Prefer candidates inside the currently-declared constraint range.
		breaking := 0
		if hasCur {
			cur, err := semver.Parse(curVersion)
			if err == nil && v.Major != cur.Major {
				breaking = 1
			}
		}
		out = append(out, candidate{
			changes: []project.Change{{
				Target:  section,
				Package: pkg,
				From:    con,
				To:      entry.Version,
			}},
			depth:    1,
			breaking: breaking,
			order:    len(out),
		})
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// combinations builds depth-sized change sets from the single candidates,
// excluding redundant pairs (two versions of the same package).
func combinations(singles []candidate, depth, maxPairs, maxTriples int) []candidate {
	if depth <= 1 {
		out := make([]candidate, 0, len(singles))
		for i, c := range singles {
			cc := c
			cc.depth = 1
			cc.order = i
			out = append(out, cc)
		}
		return out
	}
	// Deduplicate candidates that target the same package.
	uniq := make([]candidate, 0, len(singles))
	seen := map[string]bool{}
	for _, c := range singles {
		key := pkgKey(c.changes)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		uniq = append(uniq, c)
	}
	var out []candidate
	if depth == 2 {
		for i := 0; i < len(uniq) && len(out) < maxPairs; i++ {
			for j := i + 1; j < len(uniq) && len(out) < maxPairs; j++ {
				out = append(out, candidate{
					changes:  append(slices.Clone(uniq[i].changes), uniq[j].changes...),
					depth:    2,
					breaking: uniq[i].breaking + uniq[j].breaking,
					order:    len(out),
				})
			}
		}
		return out
	}
	if depth == 3 {
		for i := 0; i < len(uniq) && len(out) < maxTriples; i++ {
			for j := i + 1; j < len(uniq) && len(out) < maxTriples; j++ {
				for k := j + 1; k < len(uniq) && len(out) < maxTriples; k++ {
					out = append(out, candidate{
						changes:  append(append(slices.Clone(uniq[i].changes), uniq[j].changes...), uniq[k].changes...),
						depth:    3,
						breaking: uniq[i].breaking + uniq[j].breaking + uniq[k].breaking,
						order:    len(out),
					})
				}
			}
		}
		return out
	}
	return nil
}

func pkgKey(changes []project.Change) string {
	var names []string
	for _, c := range changes {
		if c.Target == project.TargetSDK {
			names = append(names, "sdk")
		} else {
			names = append(names, c.Package)
		}
	}
	sort.Strings(names)
	return strings.Join(names, "+")
}

func requiredSDK(issues []explainer.SDKIssue) string {
	best := ""
	bestLo, ok := semver.MustParse("0.0.0"), false
	for _, s := range issues {
		if s.Required == "" {
			continue
		}
		parsed, err := pubconstraint.Parse(s.Required)
		if err != nil {
			if best == "" {
				best = s.Required
			}
			continue
		}
		lo, lok := parsed.LowerBound()
		if !lok {
			if best == "" {
				best = s.Required
			}
			continue
		}
		if !ok || lo.GreaterThan(bestLo) {
			bestLo, best, ok = lo, s.Required, true
		}
	}
	return best
}

func describeChanges(changes []project.Change) string {
	parts := make([]string, 0, len(changes))
	for _, c := range changes {
		if c.Target == project.TargetSDK {
			parts = append(parts, "Dart SDK "+c.From+" -> "+c.To)
		} else {
			parts = append(parts, c.Package+" "+c.From+" -> "+c.To)
		}
	}
	return strings.Join(parts, ", ")
}

func shortReason(output string) string {
	for _, line := range strings.Split(output, "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "Resolving dependencies") {
			continue
		}
		if len(t) > 200 {
			return t[:200] + "..."
		}
		return t
	}
	if len(output) > 200 {
		return output[:200] + "..."
	}
	return strings.TrimSpace(output)
}

func closest(tried []Attempt) string {
	if len(tried) == 0 {
		return ""
	}
	return tried[len(tried)-1].Failed
}

func targetSection(p *project.Info, pkg string) string {
	if _, _, ok := p.Constraint(pkg); ok {
		_, section, _ := p.Constraint(pkg)
		return section
	}
	return project.TargetDependencies
}

func currentConstraint(p *project.Info, pkg string) string {
	con, _, ok := p.Constraint(pkg)
	if !ok {
		return ""
	}
	return con
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

type budget struct {
	attempts int
	max      int
	deadline time.Time
}

func (b *budget) spend() bool {
	if b.exhausted() {
		return false
	}
	b.attempts++
	return true
}

func (b *budget) exhausted() bool {
	if b.attempts >= b.max {
		return true
	}
	if !b.deadline.IsZero() && time.Now().After(b.deadline) {
		return true
	}
	return false
}
