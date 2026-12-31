package workflow

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scottcrooks/mono/internal/cli/core"
	"github.com/scottcrooks/mono/internal/cli/output"
)

func TestDoctorPythonRealUV(t *testing.T) {
	if os.Getenv("MONO_PYTHON_UV_E2E") != "1" {
		t.Skip("set MONO_PYTHON_UV_E2E=1 to run real uv Doctor readiness")
	}
	uv := os.Getenv("MONO_PYTHON_UV_BINARY")
	if uv == "" {
		var err error
		uv, err = exec.LookPath("uv")
		if err != nil {
			t.Fatal("real uv gate enabled but uv is not available")
		}
	}
	uv, err := filepath.Abs(uv)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(uv); err != nil {
		t.Fatalf("real uv binary %s: %v", uv, err)
	}

	repo := t.TempDir()
	mustMkdirAll(t, filepath.Join(repo, "apps", "api"))
	mustWrite(t, filepath.Join(repo, "pyproject.toml"), `[tool.uv.workspace]
members = ["apps/*"]
`)
	mustWrite(t, filepath.Join(repo, "apps", "api", "pyproject.toml"), `[project]
name = "acme-api"
version = "0.1.0"
requires-python = ">=3.9"

[dependency-groups]
dev = ["ruff==0.14.14", "ty==0.0.14", "pytest==8.4.2"]
`)
	env := os.Environ()
	uvDir := filepath.Dir(uv)
	os.Setenv("PATH", uvDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Cleanup(func() {
		_ = os.Setenv("PATH", strings.TrimPrefix(os.Getenv("PATH"), uvDir+string(os.PathListSeparator)))
	})
	lock := exec.CommandContext(context.Background(), uv, "lock")
	lock.Dir, lock.Env = repo, envWithPath(env, uvDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if out, err := lock.CombinedOutput(); err != nil {
		t.Fatalf("real uv lock: %v\n%s", err, out)
	}
	lockBefore, err := os.ReadFile(filepath.Join(repo, "uv.lock"))
	if err != nil {
		t.Fatal(err)
	}
	withDoctorWorkingDir(t, repo)

	// Without Python declarations Doctor must not inspect or prepare the workspace.
	if failures := checkDoctorPythonReadiness(output.DefaultPrinter(), &core.Config{}, versionOutput(t, uv), nil); len(failures) != 0 {
		t.Fatalf("empty-config real Doctor readiness failed: %+v", failures)
	}
	if _, err := os.Stat(filepath.Join(repo, ".venv")); !os.IsNotExist(err) {
		t.Fatalf("empty-config Doctor prepared .venv: %v", err)
	}

	var rendered bytes.Buffer
	failures := checkDoctorPythonReadiness(output.NewPrinter(&rendered, &rendered), &core.Config{Services: []core.Service{{Name: "api", Path: "apps/api", Kind: "service", Archetype: "python"}}}, versionOutput(t, uv), nil)
	if len(failures) != 0 {
		t.Fatalf("real member probes failed: %+v\n%s", failures, rendered.String())
	}
	if info, err := os.Stat(filepath.Join(repo, ".venv")); err != nil || !info.IsDir() {
		t.Fatalf("configured Doctor did not prepare .venv: %v", err)
	}
	lockAfter, err := os.ReadFile(filepath.Join(repo, "uv.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(lockBefore, lockAfter) {
		t.Fatal("Doctor changed uv.lock")
	}

	// A global executable must not satisfy a missing Python module. uv run uses
	// the member's shared interpreter and `python -m`, so this probe stays red.
	missingRepo := t.TempDir()
	mustMkdirAll(t, filepath.Join(missingRepo, "apps", "api"))
	mustWrite(t, filepath.Join(missingRepo, "pyproject.toml"), `[tool.uv.workspace]
members = ["apps/*"]
`)
	mustWrite(t, filepath.Join(missingRepo, "apps", "api", "pyproject.toml"), `[project]
name="acme-missing-ruff"
version="0.1.0"
requires-python=">=3.9"

[dependency-groups]
dev=["ty==0.0.14", "pytest==8.4.2"]
`)
	globalBin := filepath.Join(t.TempDir(), "bin")
	mustMkdirAll(t, globalBin)
	globalMarker := filepath.Join(t.TempDir(), "global-ruff-invoked")
	globalRuff := filepath.Join(globalBin, "ruff")
	mustWrite(t, globalRuff, "#!/bin/sh\ntouch \"$GLOBAL_MARKER\"\nexit 0\n")
	t.Setenv("GLOBAL_MARKER", globalMarker)
	if err := os.Chmod(globalRuff, 0o755); err != nil {
		t.Fatal(err)
	}
	globalPath := globalBin + string(os.PathListSeparator) + uvDir + string(os.PathListSeparator) + os.Getenv("PATH")
	lockMissing := exec.Command(uv, "lock")
	lockMissing.Dir, lockMissing.Env = missingRepo, envWithPath(os.Environ(), globalPath)
	if out, err := lockMissing.CombinedOutput(); err != nil {
		t.Fatalf("lock missing-tool real workspace: %v\n%s", err, out)
	}
	missingLockBefore, err := os.ReadFile(filepath.Join(missingRepo, "uv.lock"))
	if err != nil {
		t.Fatal(err)
	}
	withDoctorWorkingDir(t, missingRepo)
	missingFailures := checkDoctorPythonReadiness(output.DefaultPrinter(), &core.Config{Services: []core.Service{{Name: "api", Path: "apps/api", Kind: "service", Archetype: "python"}}}, versionOutput(t, uv), nil)
	if len(missingFailures) != 1 || !strings.Contains(missingFailures[0].message, "ruff") {
		t.Fatalf("missing module was not reported despite global executable: %+v", missingFailures)
	}
	if _, err := os.Stat(globalMarker); !os.IsNotExist(err) {
		t.Fatalf("global Ruff executable was invoked: %v", err)
	}
	missingLockAfter, err := os.ReadFile(filepath.Join(missingRepo, "uv.lock"))
	if err != nil || !bytes.Equal(missingLockBefore, missingLockAfter) {
		t.Fatalf("missing-tool Doctor changed lockfile: err=%v", err)
	}
}

func versionOutput(t *testing.T, uv string) string {
	t.Helper()
	cmd := exec.Command(uv, "--version")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("uv --version: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func envWithPath(env []string, path string) []string {
	out := make([]string, 0, len(env)+1)
	for _, item := range env {
		if strings.HasPrefix(item, "PATH=") {
			continue
		}
		out = append(out, item)
	}
	return append(out, "PATH="+path)
}
