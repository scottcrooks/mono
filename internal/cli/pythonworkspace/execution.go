package pythonworkspace

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/scottcrooks/mono/internal/cli/core"
)

var controlledUVEnvironmentKeys = []string{
	"UV_PROJECT", "UV_WORKING_DIR", "UV_PROJECT_ENVIRONMENT", "VIRTUAL_ENV", "CONDA_PREFIX",
	"UV_FROZEN", "UV_LOCKED", "UV_NO_SYNC", "UV_NO_PROJECT", "UV_ISOLATED", "UV_CONFIG_FILE",
	"UV_NO_CONFIG", "UV_ENV_FILE", "UV_NO_ENV_FILE", "UV_NO_DEFAULT_GROUPS", "UV_NO_DEV", "UV_DEV",
	"UV_GROUP", "UV_NO_GROUP", "UV_EXTRA", "UV_ALL_EXTRAS", "UV_NO_EDITABLE", "UV_NO_INSTALL_PROJECT",
	"UV_NO_INSTALL_WORKSPACE", "UV_NO_INSTALL_LOCAL", "UV_OVERRIDE", "UV_CONSTRAINT", "UV_BUILD_CONSTRAINT",
	"UV_RESOLUTION", "UV_FORK_STRATEGY", "UV_PRERELEASE", "UV_EXCLUDE_NEWER",
	"UV_NO_SOURCES", "UV_NO_SOURCES_PACKAGE", "UV_NO_BINARY", "UV_NO_BINARY_PACKAGE", "UV_NO_BUILD",
	"UV_NO_BUILD_ISOLATION", "UV_NO_BUILD_PACKAGE",
}

type Runtime struct {
	UVVersion      string `json:"uv_version"`
	PythonVersion  string `json:"python_version"`
	Implementation string `json:"implementation"`
	CacheTag       string `json:"cache_tag"`
	Executable     string `json:"executable"`
	Platform       string `json:"platform"`
	Machine        string `json:"machine"`
}

type Prepared struct {
	Workspace *Workspace
	Runtime   Runtime
}

// ChildEnvironment builds a controlled uv child environment without changing
// the parent process environment or dropping unrelated UV_* settings.
func ChildEnvironment(base []string, root string) []string {
	blocked := make(map[string]bool, len(controlledUVEnvironmentKeys))
	for _, key := range controlledUVEnvironmentKeys {
		blocked[key] = true
	}
	values := make(map[string]string, len(base)+1)
	order := make([]string, 0, len(base)+1)
	for _, item := range core.WithDefaultCI(base) {
		key, value, ok := strings.Cut(item, "=")
		if !ok || blocked[key] {
			continue
		}
		if _, exists := values[key]; !exists {
			order = append(order, key)
		}
		values[key] = value
	}
	values["UV_PROJECT_ENVIRONMENT"] = filepath.Join(root, ".venv")
	order = append(order, "UV_PROJECT_ENVIRONMENT")
	out := make([]string, 0, len(order))
	for _, key := range order {
		out = append(out, key+"="+values[key])
	}
	return out
}

func UVCommand(ctx context.Context, args []string) *exec.Cmd {
	return exec.CommandContext(ctx, "uv", args...) //nolint:gosec -- fixed executable, argument vector only
}

func Prepare(ctx context.Context, ws *Workspace) (*Prepared, error) {
	if ws == nil {
		return nil, fmt.Errorf("Python workspace is nil")
	}
	if info, err := os.Stat(ws.LockFile); err != nil || !info.Mode().IsRegular() {
		if err == nil {
			err = fmt.Errorf("not a regular file")
		}
		return nil, fmt.Errorf("Python workspace lockfile %s is required; run `uv lock` at the workspace root and commit the updated lockfile: %w", ws.LockFile, err)
	}
	uvVersion, err := runOutput(ctx, ws.RootDir, ChildEnvironment(os.Environ(), ws.RootDir), []string{"--version"})
	if err != nil {
		return nil, fmt.Errorf("check uv at workspace root %s: %w", ws.RootDir, err)
	}
	return PrepareWithUVVersion(ctx, ws, uvVersion)
}

// PrepareWithUVVersion performs locked setup after the caller has already
// checked uv, allowing Doctor to reuse the version from its required-family probe.
func PrepareWithUVVersion(ctx context.Context, ws *Workspace, uvVersion string) (*Prepared, error) {
	if ws == nil {
		return nil, fmt.Errorf("Python workspace is nil")
	}
	if info, err := os.Stat(ws.LockFile); err != nil || !info.Mode().IsRegular() {
		if err == nil {
			err = fmt.Errorf("not a regular file")
		}
		return nil, fmt.Errorf("Python workspace lockfile %s is required; run `uv lock` at the workspace root and commit the updated lockfile: %w", ws.LockFile, err)
	}
	cmd := UVCommand(ctx, []string{"sync", "--project", ".", "--locked", "--all-packages"})
	var syncStderr bytes.Buffer
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = ws.RootDir, ChildEnvironment(os.Environ(), ws.RootDir), os.Stdout, io.MultiWriter(os.Stderr, &syncStderr)
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("uv locked sync (`uv sync --project . --locked --all-packages`) failed in %s: %w: %s; run `uv lock` at the workspace root and commit the updated lockfile", ws.RootDir, err, strings.TrimSpace(syncStderr.String()))
	}
	return probeWithUVVersion(ctx, ws, uvVersion)
}

// Probe validates an already prepared workspace without synchronizing it.
func Probe(ctx context.Context, ws *Workspace) (*Prepared, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ws == nil {
		return nil, fmt.Errorf("Python workspace is nil")
	}
	if info, err := os.Stat(ws.EnvironmentDir); err != nil || !info.IsDir() {
		if err == nil {
			err = fmt.Errorf("not a directory")
		}
		return nil, fmt.Errorf("shared Python environment %s is not prepared; run `mono check` or `mono doctor`: %w", ws.EnvironmentDir, err)
	}
	uvVersion, err := runOutput(ctx, ws.RootDir, ChildEnvironment(os.Environ(), ws.RootDir), []string{"--version"})
	if err != nil {
		return nil, fmt.Errorf("check uv at workspace root %s: %w", ws.RootDir, err)
	}
	return probeWithUVVersion(ctx, ws, uvVersion)
}

func probeWithUVVersion(ctx context.Context, ws *Workspace, uvVersion string) (*Prepared, error) {
	probe := `import json, platform, sys; print(json.dumps({"python_version":sys.version,"implementation":sys.implementation.name,"cache_tag":sys.implementation.cache_tag,"executable":sys.executable,"platform":platform.system(),"machine":platform.machine()}))`
	output, err := runOutput(ctx, ws.RootDir, ChildEnvironment(os.Environ(), ws.RootDir), []string{"run", "--project", ".", "--no-sync", "python", "-c", probe})
	if err != nil {
		return nil, fmt.Errorf("probe Python runtime in workspace %s: %w", ws.RootDir, err)
	}
	var runtimeInfo Runtime
	if err := json.Unmarshal([]byte(output), &runtimeInfo); err != nil {
		return nil, fmt.Errorf("decode Python runtime probe at %s: %w", ws.RootDir, err)
	}
	if runtimeInfo.Executable == "" || runtimeInfo.Implementation == "" || runtimeInfo.CacheTag == "" || runtimeInfo.Platform == "" || runtimeInfo.Machine == "" {
		return nil, fmt.Errorf("Python runtime probe at %s returned incomplete identity", ws.RootDir)
	}
	envPath, err := filepath.Abs(ws.EnvironmentDir)
	if err != nil {
		return nil, err
	}
	execPath, err := filepath.Abs(runtimeInfo.Executable)
	if err != nil {
		return nil, fmt.Errorf("resolve Python runtime executable %q: %w", runtimeInfo.Executable, err)
	}
	rel, err := filepath.Rel(envPath, execPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("Python runtime executable %s is outside shared environment %s", execPath, envPath)
	}
	return &Prepared{Workspace: ws, Runtime: Runtime{UVVersion: strings.TrimSpace(uvVersion), PythonVersion: runtimeInfo.PythonVersion, Implementation: runtimeInfo.Implementation, CacheTag: runtimeInfo.CacheTag, Executable: execPath, Platform: runtimeInfo.Platform, Machine: runtimeInfo.Machine}}, nil
}

func runOutput(ctx context.Context, dir string, env []string, args []string) (string, error) {
	cmd := UVCommand(ctx, args)
	cmd.Dir, cmd.Env = dir, env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("uv %s in %s: %w: %s", strings.Join(args, " "), dir, err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}
