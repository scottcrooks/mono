package tasks

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/scottcrooks/mono/internal/cli/core"
	"github.com/scottcrooks/mono/internal/cli/pythonworkspace"
)

var pythonCacheEnv = []string{"PYTHONPATH", "PYTHONHOME", "PYTHONOPTIMIZE", "PYTHONHASHSEED", "PYTHONWARNINGS", "PYTHONNOUSERSITE", "PYTEST_ADDOPTS", "PYTEST_PLUGINS", "PYTEST_DISABLE_PLUGIN_AUTOLOAD"}
var openPythonCacheInput = os.Open

// buildPythonTaskCacheKey fingerprints the complete workspace source union at
// execution time. The digest is returned separately so the executor can compare
// it after a mutating phase before publishing a cache entry.
func buildPythonTaskCacheKey(svc Service, task TaskName, argv []string, env []string, ws *pythonworkspace.Workspace, runtimeInfo pythonworkspace.Runtime) (key, sourceDigest string, err error) {
	if ws == nil {
		return "", "", fmt.Errorf("Python workspace context is required for cache identity")
	}
	sources, err := pythonWorkspaceSourceDigest(ws)
	if err != nil {
		return "", "", err
	}
	h := sha256.New()
	writePythonField(h, "python-workspace-cache-v1")
	writePythonField(h, string(task))
	writePythonField(h, svc.Name)
	writePythonField(h, normalizeServicePath(svc.Path))
	for _, arg := range argv {
		writePythonField(h, "argv")
		writePythonField(h, arg)
	}
	writePythonField(h, "runtime")
	for _, value := range []string{runtimeInfo.UVVersion, runtimeInfo.PythonVersion, runtimeInfo.Implementation, runtimeInfo.CacheTag, runtimeInfo.Executable, runtimeInfo.Platform, runtimeInfo.Machine} {
		writePythonField(h, value)
	}
	envValues := make(map[string]string)
	for _, entry := range env {
		k, v, ok := strings.Cut(entry, "=")
		if ok {
			envValues[k] = v
		}
	}
	for _, name := range append(append([]string(nil), cacheEnvWhitelist...), pythonCacheEnv...) {
		value, present := envValues[name]
		writePythonField(h, name)
		if present {
			writePythonField(h, "present")
			writePythonField(h, value)
		} else {
			writePythonField(h, "absent")
		}
	}
	writePythonField(h, "sources")
	writePythonField(h, sources)
	return hex.EncodeToString(h.Sum(nil)), sources, nil
}

func writePythonField(w io.Writer, value string) {
	var size [8]byte
	binary.BigEndian.PutUint64(size[:], uint64(len(value)))
	_, _ = w.Write(size[:])
	_, _ = io.WriteString(w, value)
}

func pythonWorkspaceSourceDigest(ws *pythonworkspace.Workspace) (string, error) {
	h := sha256.New()
	root, err := filepath.Abs(ws.RootDir)
	if err != nil {
		return "", err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("resolve Python cache root %s: %w", root, err)
	}
	for _, required := range []string{ws.LockFile, ws.RootManifest} {
		if err := hashPythonRequiredFile(h, root, required); err != nil {
			return "", err
		}
	}
	optional := []string{"uv.toml", ".python-version", "ruff.toml", ".ruff.toml", "ty.toml", "pytest.ini", ".pytest.ini", "tox.ini", "setup.cfg"}
	for _, name := range optional {
		path := filepath.Join(root, name)
		info, statErr := os.Lstat(path)
		writePythonField(h, "optional")
		writePythonField(h, name)
		if os.IsNotExist(statErr) {
			writePythonField(h, "absent")
			continue
		}
		if statErr != nil {
			return "", fmt.Errorf("stat Python optional input %s: %w", path, statErr)
		}
		writePythonField(h, "present")
		if info.Mode()&os.ModeSymlink != 0 {
			resolved, resolveErr := os.Stat(path)
			if resolveErr != nil {
				return "", fmt.Errorf("read Python optional input %s: %w", path, resolveErr)
			}
			if !resolved.Mode().IsRegular() {
				return "", fmt.Errorf("Python optional input %s is not a regular file", path)
			}
		}
		if info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			if err := hashPythonFile(h, path); err != nil {
				return "", err
			}
		}
	}
	for _, member := range ws.Members {
		writePythonField(h, "member")
		writePythonField(h, member.RelPath)
		writePythonField(h, member.Project.Name)
		writePythonField(h, member.Project.NormalizedName)
		if err := hashPythonRequiredFile(h, root, member.Manifest); err != nil {
			return "", err
		}
	}
	if ws.RootProject != nil {
		writePythonField(h, "root-project")
		writePythonField(h, ws.RootProject.Name)
		writePythonField(h, ws.RootProject.NormalizedName)
	}
	trees := make([]string, 0, len(ws.Members)+1)
	if ws.RootProject != nil {
		trees = append(trees, root)
	}
	for _, member := range ws.Members {
		trees = append(trees, member.Dir)
	}
	sort.Strings(trees)
	visitedPhysical := map[string]bool{}
	logical := map[string]pythonSourceInput{}
	for _, tree := range trees {
		tree, err = filepath.EvalSymlinks(tree)
		if err != nil {
			return "", fmt.Errorf("resolve Python source tree %s: %w", tree, err)
		}
		if err := collectPythonTree(root, tree, visitedPhysical, logical); err != nil {
			return "", err
		}
	}
	paths := make([]string, 0, len(logical))
	for p := range logical {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, rel := range paths {
		writePythonField(h, rel)
		input := logical[rel]
		if input.isSymlink {
			writePythonField(h, "symlink")
			writePythonField(h, input.symlinkTarget)
		}
		if input.hasSource {
			writePythonField(h, "source")
			path := filepath.Join(root, filepath.FromSlash(rel))
			if err := hashPythonFile(h, path); err != nil {
				return "", err
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func hashPythonRequiredFile(h io.Writer, root, path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("required Python cache input %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("required Python cache input %s is not a regular file", path)
	}
	writePythonField(h, filepath.ToSlash(strings.TrimPrefix(path, root+string(filepath.Separator))))
	return hashPythonFile(h, path)
}

func hashPythonFile(h io.Writer, path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat Python cache input %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("Python cache input %s is not a regular file", path)
	}
	writePythonField(h, fmt.Sprintf("size:%d", info.Size()))
	f, err := openPythonCacheInput(path)
	if err != nil {
		return fmt.Errorf("read Python cache input %s: %w", path, err)
	}
	defer f.Close()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("hash Python cache input %s: %w", path, err)
	}
	return nil
}

type pythonSourceInput struct {
	isSymlink     bool
	symlinkTarget string
	hasSource     bool
}

func collectPythonTree(root, path string, visited map[string]bool, files map[string]pythonSourceInput) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("read Python source tree %s: %w", path, err)
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return err
	}
	if excludedPythonPath(rel) || core.IsMonoTimingArtifact(filepath.ToSlash(rel)) {
		return nil
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(path)
		if err != nil {
			return err
		}
		input := files[filepath.ToSlash(rel)]
		input.isSymlink = true
		input.symlinkTarget = target
		files[filepath.ToSlash(rel)] = input
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) || strings.Contains(strings.ToLower(err.Error()), "too many links") {
			return nil
		}
		return fmt.Errorf("resolve Python source link %s: %w", path, err)
	}
	relCanonical, err := filepath.Rel(root, canonical)
	if err != nil || relCanonical == ".." || strings.HasPrefix(relCanonical, ".."+string(filepath.Separator)) {
		return nil // External mutable links are intentionally outside this fingerprint.
	}
	if info.IsDir() {
		if visited[canonical] {
			return nil
		}
		visited[canonical] = true
		entries, err := os.ReadDir(path)
		if err != nil {
			return fmt.Errorf("read Python source directory %s: %w", path, err)
		}
		for _, entry := range entries {
			if err := collectPythonTree(root, filepath.Join(path, entry.Name()), visited, files); err != nil {
				return err
			}
		}
		return nil
	}
	if info.Mode()&os.ModeSymlink != 0 {
		resolvedInfo, err := os.Stat(path)
		if err != nil {
			return fmt.Errorf("stat Python source link %s: %w", path, err)
		}
		if resolvedInfo.IsDir() {
			if visited[canonical] {
				return nil
			}
			visited[canonical] = true
			entries, err := os.ReadDir(path)
			if err != nil {
				return err
			}
			for _, entry := range entries {
				if err := collectPythonTree(root, filepath.Join(path, entry.Name()), visited, files); err != nil {
					return err
				}
			}
			return nil
		}
		if resolvedInfo.Mode().IsRegular() {
			input := files[filepath.ToSlash(rel)]
			input.hasSource = true
			files[filepath.ToSlash(rel)] = input
		}
		return nil
	}
	if info.Mode().IsRegular() {
		if strings.HasSuffix(rel, ".pyc") || strings.HasSuffix(rel, ".pyo") {
			return nil
		}
		input := files[filepath.ToSlash(rel)]
		input.hasSource = true
		files[filepath.ToSlash(rel)] = input
	}
	return nil
}

func excludedPythonPath(rel string) bool {
	for _, component := range strings.Split(filepath.ToSlash(rel), "/") {
		switch component {
		case ".git", "node_modules", ".cache", ".venv", "__pycache__", ".pytest_cache", ".ruff_cache", ".ty_cache":
			return true
		}
	}
	return false
}
