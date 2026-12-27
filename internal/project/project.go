// Package project reads and understands a Flutter or Dart project's manifest:
// pubspec.yaml, pubspec.lock, Flutter-vs-Dart detection, and workspace
// detection. It also provides the Node-based editor used by the apply step to
// modify dependency constraints without disturbing the rest of the file.
package project

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"

	thawerrors "github.com/darkmintis/thaw/internal/errors"
	execx "github.com/darkmintis/thaw/internal/exec"
	"gopkg.in/yaml.v3"
)

// ChangeTarget identifies which section of pubspec.yaml a change touches.
const (
	TargetSDK          = "sdk"
	TargetDependencies = "dependencies"
	TargetDevDeps      = "dev_dependencies"
	TargetOverrides    = "dependency_overrides"
)

// Change is a single constraint edit to pubspec.yaml.
type Change struct {
	Target  string
	Package string
	From    string
	To      string
}

// Info describes a parsed Flutter/Dart project.
type Info struct {
	Dir             string
	PubspecPath     string
	LockPath        string
	Name            string
	SDKConstraint   string
	IsFlutter       bool
	IsWorkspace     bool
	Workspace       []string
	Dependencies    map[string]string
	DevDependencies map[string]string
	Overrides       map[string]string
	// Others lists direct dependencies declared in non-versioned form
	// (path/git/sdk sources). Name -> source kind, for display only; Thaw
	// cannot propose constraint edits for these in v1.
	Others map[string]string
	Lock   *Lockfile
}

// LockPackage is a single resolved package in pubspec.lock.
type LockPackage struct {
	Name    string
	Version string
}

// Lockfile holds the resolved versions from pubspec.lock.
type Lockfile struct {
	Path     string
	Packages map[string]LockPackage
}

// pubspecYAML mirrors the fields of pubspec.yaml we care about.
type pubspecYAML struct {
	Name        string `yaml:"name"`
	Environment struct {
		SDK string `yaml:"sdk"`
	} `yaml:"environment"`
	Dependencies        map[string]any `yaml:"dependencies"`
	DevDependencies     map[string]any `yaml:"dev_dependencies"`
	DependencyOverrides map[string]any `yaml:"dependency_overrides"`
	Flutter             any            `yaml:"flutter"`
	Workspace           []string       `yaml:"workspace"`
}

// Load reads and parses the project rooted at dir.
func Load(ctx context.Context, runner execx.Runner, dir string) (*Info, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, thawerrors.Wrap(thawerrors.ClassProject, "resolving project directory", err)
	}
	pubspecPath := filepath.Join(abs, "pubspec.yaml")
	data, err := os.ReadFile(pubspecPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, thawerrors.NewHint(thawerrors.ClassProject,
				fmt.Sprintf("no pubspec.yaml found in %s", abs),
				"run thaw from a Flutter or Dart project root")
		}
		return nil, thawerrors.Wrap(thawerrors.ClassProject, "reading pubspec.yaml", err)
	}
	info, err := parse(data, abs)
	if err != nil {
		return nil, err
	}
	info.PubspecPath = pubspecPath
	info.LockPath = filepath.Join(abs, "pubspec.lock")
	if lock, lerr := loadLock(info.LockPath); lerr != nil {
		if !os.IsNotExist(lerr) {
			return nil, thawerrors.Wrap(thawerrors.ClassProject, "parsing pubspec.lock", lerr)
		}
		// Missing lock is not an error: callers establish a baseline first.
	} else {
		info.Lock = lock
	}
	info.IsWorkspace = detectWorkspace(info, abs)
	return info, nil
}

func parse(data []byte, dir string) (*Info, error) {
	var raw pubspecYAML
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, thawerrors.New(thawerrors.ClassProject,
			fmt.Sprintf("malformed pubspec.yaml: %v", err))
	}
	info := &Info{
		Dir:             dir,
		Name:            raw.Name,
		SDKConstraint:   raw.Environment.SDK,
		Dependencies:    map[string]string{},
		DevDependencies: map[string]string{},
		Overrides:       map[string]string{},
		Others:          map[string]string{},
		Workspace:       raw.Workspace,
	}
	for name, v := range raw.Dependencies {
		if c, ok := depConstraint(v); ok {
			info.Dependencies[name] = c
		} else if kind, ok := depSource(v); ok {
			info.Others[name] = kind
		}
	}
	for name, v := range raw.DevDependencies {
		if c, ok := depConstraint(v); ok {
			info.DevDependencies[name] = c
		} else if kind, ok := depSource(v); ok {
			info.Others[name] = kind
		}
	}
	for name, v := range raw.DependencyOverrides {
		if c, ok := depConstraint(v); ok {
			info.Overrides[name] = c
		}
	}
	// A Flutter project has a `flutter:` key in pubspec.yaml.
	if raw.Flutter != nil {
		info.IsFlutter = true
	}
	return info, nil
}

// plainConstraint extracts a version constraint when the dependency is a plain
// string (hosted package).
func plainConstraint(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}

// depConstraint extracts an editable constraint from a dependency declaration:
// either a plain string or a mapping that carries a `version:` (long-form
// hosted). Returns false when the dependency cannot be versioned by Thaw.
func depConstraint(v any) (string, bool) {
	if con, ok := plainConstraint(v); ok {
		return con, true
	}
	m, ok := v.(map[string]any)
	if !ok {
		return "", false
	}
	if ver, ok := m["version"].(string); ok && ver != "" {
		return ver, true
	}
	return "", false
}

// depSource reports the source kind (path/git/sdk) of a non-versioned
// dependency declaration, for informational display.
func depSource(v any) (string, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return "", false
	}
	for _, k := range []string{"path", "git", "sdk", "hosted"} {
		if _, ok := m[k]; ok {
			return k, true
		}
	}
	return "", false
}

func detectWorkspace(info *Info, dir string) bool {
	if len(info.Workspace) > 0 {
		return true
	}
	if _, err := os.Stat(filepath.Join(dir, "melos.yaml")); err == nil {
		return true
	}
	if _, ok := info.DevDependencies["melos"]; ok {
		return true
	}
	return false
}

// PubBinary returns the toolchain command that drives pub for this project.
func (i *Info) PubBinary() string {
	if i.IsFlutter {
		return "flutter"
	}
	return "dart"
}

// IsDartProject reports whether this is a pure Dart project (not Flutter).
func (i *Info) IsDartProject() bool { return !i.IsFlutter }

// CurrentVersion returns the resolved version of name from the lockfile.
func (i *Info) CurrentVersion(name string) (string, bool) {
	if i.Lock == nil {
		return "", false
	}
	p, ok := i.Lock.Packages[name]
	return p.Version, ok
}

// Constraint returns the declared constraint and section for a direct
// dependency. It reports false when the package is not a plain direct dep.
func (i *Info) Constraint(name string) (constraint, section string, ok bool) {
	if c, found := i.Dependencies[name]; found {
		return c, TargetDependencies, true
	}
	if c, found := i.DevDependencies[name]; found {
		return c, TargetDevDeps, true
	}
	return "", "", false
}

// HasDirectDependency reports whether name is a plain direct dependency.
func (i *Info) HasDirectDependency(name string) bool {
	_, _, ok := i.Constraint(name)
	return ok
}

func loadLock(path string) (*Lockfile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var raw struct {
		Packages map[string]struct {
			Version string `yaml:"version"`
		} `yaml:"packages"`
	}
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	lock := &Lockfile{Path: path, Packages: map[string]LockPackage{}}
	for name, p := range raw.Packages {
		lock.Packages[name] = LockPackage{Name: name, Version: p.Version}
	}
	return lock, nil
}

// EditPubspec applies changes to pubspec content and returns the updated YAML.
// Editing is done on the yaml.Node tree so comments, ordering, and unrelated
// sections are preserved.
func EditPubspec(content []byte, changes []Change) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(content, &doc); err != nil {
		return nil, thawerrors.Wrap(thawerrors.ClassProject, "malformed pubspec.yaml", err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return nil, thawerrors.New(thawerrors.ClassProject, "malformed pubspec.yaml: expected a YAML document")
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, thawerrors.New(thawerrors.ClassProject, "malformed pubspec.yaml: expected a top-level mapping")
	}
	for _, ch := range changes {
		if err := applyChange(root, ch); err != nil {
			return nil, err
		}
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, thawerrors.Wrap(thawerrors.ClassProject, "rendering pubspec.yaml", err)
	}
	if err := enc.Close(); err != nil {
		return nil, thawerrors.Wrap(thawerrors.ClassProject, "rendering pubspec.yaml", err)
	}
	return buf.Bytes(), nil
}

// AbsolutizePaths rewrites relative `path:` dependency entries in a pubspec
// document (or pubspec_overrides.yaml) to absolute paths rooted at baseDir.
// Scratch verification copies live outside the project and would otherwise
// resolve relative path dependencies against the wrong directory. The original
// content is returned unchanged when nothing needs rewriting.
func AbsolutizePaths(content []byte, baseDir string) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(content, &doc); err != nil {
		return nil, thawerrors.Wrap(thawerrors.ClassProject, "malformed pubspec.yaml", err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return content, nil
	}
	root := doc.Content[0]
	changed := false
	for _, section := range []string{"dependencies", "dev_dependencies", "dependency_overrides"} {
		sec := findValue(root, section)
		if sec == nil || sec.Kind != yaml.MappingNode {
			continue
		}
		for i := 0; i+1 < len(sec.Content); i += 2 {
			dep := sec.Content[i+1]
			if dep.Kind != yaml.MappingNode {
				continue
			}
			p := findValue(dep, "path")
			if p == nil || p.Kind != yaml.ScalarNode || p.Value == "" || filepath.IsAbs(p.Value) {
				continue
			}
			p.Value = filepath.Join(baseDir, p.Value)
			changed = true
		}
	}
	if !changed {
		return content, nil
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, thawerrors.Wrap(thawerrors.ClassProject, "rendering pubspec.yaml", err)
	}
	if err := enc.Close(); err != nil {
		return nil, thawerrors.Wrap(thawerrors.ClassProject, "rendering pubspec.yaml", err)
	}
	return buf.Bytes(), nil
}

func applyChange(root *yaml.Node, ch Change) error {
	switch ch.Target {
	case TargetSDK:
		env := findValue(root, "environment")
		if env == nil {
			env = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			appendKV(root, "environment", env)
		}
		if env.Kind != yaml.MappingNode {
			return thawerrors.New(thawerrors.ClassProject, "pubspec.yaml 'environment' must be a mapping")
		}
		setStringValue(env, "sdk", ch.To)
	case TargetDependencies, TargetDevDeps, TargetOverrides:
		section := findValue(root, ch.Target)
		if section == nil {
			section = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			appendKV(root, ch.Target, section)
		}
		if section.Kind != yaml.MappingNode {
			return thawerrors.New(thawerrors.ClassProject, fmt.Sprintf("pubspec.yaml '%s' must be a mapping", ch.Target))
		}
		setStringValue(section, ch.Package, ch.To)
	default:
		return fmt.Errorf("unknown change target %q", ch.Target)
	}
	return nil
}

// findValue returns the value node for key in a mapping node, or nil.
func findValue(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// setStringValue sets key to a plain string scalar, replacing map-valued
// entries (git/path/sdk refs) where needed.
func setStringValue(m *yaml.Node, key, value string) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			v := m.Content[i+1]
			if v.Kind == yaml.ScalarNode && v.Tag == "!!str" {
				v.Value = value
				return
			}
			m.Content[i+1] = scalarNode(value)
			return
		}
	}
	appendKV(m, key, scalarNode(value))
}

func appendKV(m *yaml.Node, key string, value *yaml.Node) {
	m.Content = append(m.Content, scalarNode(key), value)
}

func scalarNode(v string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v}
}
