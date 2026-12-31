package pythonworkspace

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/scottcrooks/mono/internal/cli/core"
)

type Workspace struct {
	RootDir        string
	RootManifest   string
	LockFile       string
	EnvironmentDir string
	RootProject    *Project
	Members        []Member
	Configured     []Member
}

type Member struct {
	ServiceName string
	Kind        string
	Dir         string
	RelPath     string
	Manifest    string
	Project     Project
	Configured  bool
}

type Project struct {
	Name           string
	NormalizedName string
}

type rootDocument struct {
	Project *struct {
		Name string `toml:"name"`
	} `toml:"project"`
	Tool struct {
		UV struct {
			Workspace *struct {
				Members []string `toml:"members"`
				Exclude []string `toml:"exclude"`
			} `toml:"workspace"`
		} `toml:"uv"`
	} `toml:"tool"`
}

// ReadProjectName reads only one member manifest for command previews. It does
// not discover a workspace, probe an interpreter, or prepare dependencies.
func ReadProjectName(servicePath string) (string, error) {
	manifest := filepath.Join(servicePath, "pyproject.toml")
	data, err := os.ReadFile(manifest)
	if err != nil {
		return "", err
	}
	var doc rootDocument
	if err := toml.Unmarshal(data, &doc); err != nil {
		return "", fmt.Errorf("parse Python project manifest %s: %w", manifest, err)
	}
	if doc.Project == nil {
		return "", fmt.Errorf("Python project manifest %s has no [project].name", manifest)
	}
	project, err := parseProject(doc.Project.Name, manifest)
	if err != nil {
		return "", err
	}
	return project.Name, nil
}

var projectNameRE = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9._-]*[A-Za-z0-9])?$`)

func NormalizeProjectName(name string) string {
	name = strings.ToLower(name)
	var b strings.Builder
	separator := false
	for _, r := range name {
		if r == '-' || r == '_' || r == '.' {
			separator = true
			continue
		}
		if separator && b.Len() > 0 {
			b.WriteByte('-')
		}
		separator = false
		b.WriteRune(r)
	}
	return b.String()
}

// Discover validates the repository-root workspace and maps configured Python
// services to exact uv members. It also returns unconfigured workspace members.
func Discover(root string, services []core.Service) (*Workspace, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve Python workspace root: %w", err)
	}
	absRoot, err = filepath.EvalSymlinks(absRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve Python workspace root %s: %w", root, err)
	}
	manifest := filepath.Join(absRoot, "pyproject.toml")
	data, err := os.ReadFile(manifest)
	if err != nil {
		return nil, fmt.Errorf("read Python workspace manifest %s: %w", manifest, err)
	}
	var doc rootDocument
	if err := toml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parse Python workspace manifest %s: %w", manifest, err)
	}
	if doc.Tool.UV.Workspace == nil {
		return nil, fmt.Errorf("Python workspace manifest %s is missing [tool.uv.workspace]", manifest)
	}
	for _, pattern := range append(append([]string(nil), doc.Tool.UV.Workspace.Members...), doc.Tool.UV.Workspace.Exclude...) {
		if err := validateWorkspacePattern(pattern); err != nil {
			return nil, err
		}
	}
	ws := &Workspace{RootDir: absRoot, RootManifest: manifest, LockFile: filepath.Join(absRoot, "uv.lock"), EnvironmentDir: filepath.Join(absRoot, ".venv")}
	if doc.Project != nil {
		p, err := parseProject(doc.Project.Name, manifest)
		if err != nil {
			return nil, err
		}
		ws.RootProject = &p
	}
	included, err := discoverMemberDirs(absRoot, doc.Tool.UV.Workspace.Members, doc.Tool.UV.Workspace.Exclude)
	if err != nil {
		return nil, err
	}
	byPath := make(map[string]int)
	byName := make(map[string]string)
	if ws.RootProject != nil {
		byName[ws.RootProject.NormalizedName] = manifest
	}
	for _, rel := range included {
		dir := filepath.Join(absRoot, filepath.FromSlash(rel))
		memberManifest := filepath.Join(dir, "pyproject.toml")
		mdata, readErr := os.ReadFile(memberManifest)
		if readErr != nil {
			return nil, fmt.Errorf("read included Python workspace member manifest %s: %w", memberManifest, readErr)
		}
		var mdoc rootDocument
		if err := toml.Unmarshal(mdata, &mdoc); err != nil {
			return nil, fmt.Errorf("parse Python workspace member manifest %s: %w", memberManifest, err)
		}
		if mdoc.Tool.UV.Workspace != nil {
			return nil, fmt.Errorf("nested uv workspace %s is not supported", memberManifest)
		}
		if mdoc.Project == nil {
			return nil, fmt.Errorf("Python workspace member manifest %s is missing [project].name", memberManifest)
		}
		project, err := parseProject(mdoc.Project.Name, memberManifest)
		if err != nil {
			return nil, err
		}
		if prior, exists := byName[project.NormalizedName]; exists {
			return nil, fmt.Errorf("duplicate normalized Python project name %q in %s and %s", project.NormalizedName, prior, memberManifest)
		}
		byName[project.NormalizedName] = memberManifest
		canonical, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return nil, fmt.Errorf("resolve Python member %s: %w", dir, err)
		}
		canonicalRel, err := filepath.Rel(absRoot, canonical)
		if err != nil || canonicalRel == ".." || strings.HasPrefix(canonicalRel, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("Python workspace member %s escapes root %s", dir, absRoot)
		}
		for parent := filepath.Dir(canonical); parent != absRoot && parent != filepath.Dir(parent); parent = filepath.Dir(parent) {
			parentManifest := filepath.Join(parent, "pyproject.toml")
			parentData, readErr := os.ReadFile(parentManifest)
			if readErr != nil && !os.IsNotExist(readErr) {
				return nil, fmt.Errorf("read Python member ancestry manifest %s: %w", parentManifest, readErr)
			}
			if readErr == nil {
				var parentDoc rootDocument
				if err := toml.Unmarshal(parentData, &parentDoc); err != nil {
					return nil, fmt.Errorf("parse Python member ancestry manifest %s: %w", parentManifest, err)
				}
				if parentDoc.Tool.UV.Workspace != nil {
					return nil, fmt.Errorf("nested uv workspace %s is not supported for member %s", parentManifest, memberManifest)
				}
			}
			next := filepath.Dir(parent)
			if next == parent {
				break
			}
		}
		byPath[filepath.Clean(canonical)] = len(ws.Members)
		ws.Members = append(ws.Members, Member{Dir: canonical, RelPath: filepath.ToSlash(rel), Manifest: memberManifest, Project: project})
	}
	seenConfigured := map[string]string{}
	for _, svc := range services {
		if svc.Archetype != "python" {
			continue
		}
		if svc.Kind != "service" && svc.Kind != "package" {
			return nil, fmt.Errorf("Python service %q has unsupported kind %q", svc.Name, svc.Kind)
		}
		configuredPath := svc.Path
		if filepath.IsAbs(configuredPath) {
			return nil, fmt.Errorf("Python service %q path %q must be repository-relative", svc.Name, svc.Path)
		}
		configuredPath = filepath.Clean(filepath.Join(absRoot, configuredPath))
		canonical, err := filepath.EvalSymlinks(configuredPath)
		if err != nil {
			return nil, fmt.Errorf("Python service %q member path %s: %w", svc.Name, configuredPath, err)
		}
		rel, err := filepath.Rel(absRoot, canonical)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("Python service %q path %s must be a non-root member beneath %s", svc.Name, svc.Path, absRoot)
		}
		if prior, ok := seenConfigured[canonical]; ok {
			return nil, fmt.Errorf("Python services %q and %q configure the same workspace member %s", prior, svc.Name, canonical)
		}
		seenConfigured[canonical] = svc.Name
		idx, ok := byPath[canonical]
		if !ok {
			return nil, fmt.Errorf("Python service %q path %s is not an included exact uv workspace member", svc.Name, svc.Path)
		}
		m := ws.Members[idx]
		if m.RelPath != filepath.ToSlash(rel) {
			return nil, fmt.Errorf("Python service %q path %s is a source subdirectory, not exact member %s", svc.Name, svc.Path, m.RelPath)
		}
		m.ServiceName, m.Kind, m.Configured = svc.Name, svc.Kind, true
		ws.Members[idx] = m
		ws.Configured = append(ws.Configured, m)
	}
	sort.Slice(ws.Members, func(i, j int) bool { return ws.Members[i].RelPath < ws.Members[j].RelPath })
	sort.Slice(ws.Configured, func(i, j int) bool { return ws.Configured[i].ServiceName < ws.Configured[j].ServiceName })
	return ws, nil
}

func parseProject(name, manifest string) (Project, error) {
	if name == "" || !projectNameRE.MatchString(name) {
		return Project{}, fmt.Errorf("Python project manifest %s has invalid static [project].name %q", manifest, name)
	}
	normalized := NormalizeProjectName(name)
	if normalized == "" {
		return Project{}, fmt.Errorf("Python project manifest %s has invalid project name %q", manifest, name)
	}
	return Project{Name: name, NormalizedName: normalized}, nil
}

func discoverMemberDirs(root string, patterns, excludes []string) ([]string, error) {
	var dirs []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == root {
			return nil
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == ".venv" || d.Name() == "node_modules") {
			return filepath.SkipDir
		}
		if !d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		match := false
		for _, pattern := range patterns {
			ok, err := MatchWorkspacePattern(pattern, rel)
			if err != nil {
				return err
			}
			match = match || ok
		}
		if match {
			for _, pattern := range excludes {
				excluded, err := MatchWorkspacePattern(pattern, rel)
				if err != nil {
					return err
				}
				if excluded {
					match = false
					break
				}
			}
		}
		if match {
			dirs = append(dirs, rel)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("discover Python workspace members: %w", err)
	}
	sort.Strings(dirs)
	return dirs, nil
}

// SharedInputSeeds returns configured Python service names affected by shared
// workspace inputs. It is intentionally read-only and tolerant of a missing or
// malformed root manifest so status can still report known shared changes.
func SharedInputSeeds(root string, services []core.Service, changedFiles []string) []string {
	rootInputs := map[string]struct{}{
		"pyproject.toml": {}, "uv.lock": {}, "uv.toml": {}, ".python-version": {},
		"ruff.toml": {}, ".ruff.toml": {}, "ty.toml": {}, "pytest.ini": {},
		".pytest.ini": {}, "tox.ini": {}, "setup.cfg": {},
	}
	configured := make([]core.Service, 0)
	for _, svc := range services {
		if svc.Archetype == "python" {
			configured = append(configured, svc)
		}
	}
	if len(configured) == 0 {
		return nil
	}

	patterns := []string(nil)
	excludes := []string(nil)
	rootManifestValid := false
	data, err := os.ReadFile(filepath.Join(root, "pyproject.toml"))
	if err == nil {
		var doc rootDocument
		if toml.Unmarshal(data, &doc) == nil {
			rootManifestValid = true
			if doc.Tool.UV.Workspace != nil {
				patterns = append(patterns, doc.Tool.UV.Workspace.Members...)
				excludes = append(excludes, doc.Tool.UV.Workspace.Exclude...)
			}
		}
	}
	seeds := make(map[string]struct{})
	for _, changed := range changedFiles {
		changed = filepath.ToSlash(filepath.Clean(changed))
		if _, ok := rootInputs[changed]; ok {
			for _, svc := range configured {
				seeds[svc.Name] = struct{}{}
			}
			continue
		}
		if filepath.Base(changed) != "pyproject.toml" {
			continue
		}
		if !rootManifestValid {
			for _, svc := range configured {
				seeds[svc.Name] = struct{}{}
			}
			continue
		}
		memberDir := filepath.ToSlash(filepath.Dir(changed))
		configuredMember := false
		for _, svc := range configured {
			configuredDir := normalizeWorkspacePath(svc.Path)
			if memberDir == configuredDir {
				configuredMember = true
				break
			}
		}
		if configuredMember {
			for _, svc := range configured {
				seeds[svc.Name] = struct{}{}
			}
			continue
		}
		matchedMember := false
		for _, pattern := range patterns {
			matched, matchErr := MatchWorkspacePattern(pattern, memberDir)
			if matchErr == nil && matched {
				matchedMember = true
				break
			}
		}
		for _, pattern := range excludes {
			excluded, matchErr := MatchWorkspacePattern(pattern, memberDir)
			if matchErr == nil && excluded {
				matchedMember = false
				break
			}
		}
		if matchedMember {
			for _, svc := range configured {
				seeds[svc.Name] = struct{}{}
			}
		}
	}
	out := make([]string, 0, len(seeds))
	for name := range seeds {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func normalizeWorkspacePath(path string) string {
	path = filepath.ToSlash(filepath.Clean(path))
	return strings.Trim(strings.TrimPrefix(path, "./"), "/")
}

// RootWorkspaceDeclared reports whether the repository root declares a uv
// workspace without resolving members or requiring a lock/runtime environment.
func RootWorkspaceDeclared(root string) (bool, error) {
	manifest := filepath.Join(root, "pyproject.toml")
	data, err := os.ReadFile(manifest)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("read Python workspace manifest %s: %w", manifest, err)
	}
	var doc rootDocument
	if err := toml.Unmarshal(data, &doc); err != nil {
		return false, fmt.Errorf("parse Python workspace manifest %s: %w", manifest, err)
	}
	return doc.Tool.UV.Workspace != nil, nil
}
