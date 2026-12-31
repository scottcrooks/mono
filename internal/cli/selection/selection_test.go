package selection

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/scottcrooks/mono/internal/cli/core"
)

func TestResolveTargetServicesIncludesPythonSharedInputsWithoutUV(t *testing.T) {
	repo := t.TempDir()
	gitSelection(t, repo, "init")
	gitSelection(t, repo, "config", "user.email", "test@example.com")
	gitSelection(t, repo, "config", "user.name", "Test User")
	for path, content := range map[string]string{
		"pyproject.toml":             "[tool.uv.workspace]\nmembers=['apps/*']\n",
		"uv.lock":                    "version=1\n",
		"apps/api/pyproject.toml":    "[project]\nname='api'\n",
		"libs/shared/pyproject.toml": "[project]\nname='shared'\n",
		"go/service/go.mod":          "module service\n",
	} {
		writeSelectionFile(t, repo, path, content)
	}
	gitSelection(t, repo, "add", ".")
	gitSelection(t, repo, "commit", "-m", "initial")
	gitSelection(t, repo, "branch", "-M", "main")
	gitSelection(t, repo, "checkout", "-b", "feature")
	writeSelectionFile(t, repo, "uv.lock", "version=1\n# shared change\n")
	gitSelection(t, repo, "add", "uv.lock")
	gitSelection(t, repo, "commit", "-m", "change shared lock")

	bin := t.TempDir()
	uvLog := filepath.Join(t.TempDir(), "uv.log")
	uv := filepath.Join(bin, "uv")
	if err := os.WriteFile(uv, []byte("#!/bin/sh\necho called >> \"$UV_LOG\"\nexit 99\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("UV_LOG", uvLog)
	// Preserve git and the test process's standard utilities while making the
	// deliberately failing uv executable observable if preview tries setup.
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	withSelectionDir(t, repo)
	cfg := &core.Config{Services: []core.Service{
		{Name: "api", Path: "apps/api", Kind: "service", Archetype: "python"},
		{Name: "shared", Path: "libs/shared", Kind: "package", Archetype: "python"},
		{Name: "go", Path: "go/service", Kind: "service", Archetype: "go"},
	}}
	got, err := ResolveTargetServices(cfg, nil, "main", false)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"api", "shared"}) {
		t.Fatalf("shared input targets=%v", got)
	}
	if _, err := os.Stat(uvLog); !os.IsNotExist(err) {
		t.Fatalf("preview invoked uv: %v", err)
	}
}

func TestChangedFilesPreservesGitPathBytes(t *testing.T) {
	repo := t.TempDir()
	gitSelection(t, repo, "init")
	gitSelection(t, repo, "config", "user.email", "test@example.com")
	gitSelection(t, repo, "config", "user.name", "Test User")
	writeSelectionFile(t, repo, "apps/api/pyproject.toml", "[project]\nname='api'\n")
	gitSelection(t, repo, "add", ".")
	gitSelection(t, repo, "commit", "-m", "initial")
	withSelectionDir(t, repo)
	wantPaths := []string{"apps/api/ends with space .py", "apps/api/line\nbreak.py", "apps/api/name -> target.py"}
	for _, name := range wantPaths {
		writeSelectionFile(t, repo, name, "pass\n")
	}
	got, err := changedFiles(localDiffBaseRef)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range wantPaths {
		found := false
		for _, actual := range got {
			if actual == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("changed files %q omitted exact Git path %q", got, want)
		}
	}
}

func gitSelection(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func writeSelectionFile(t *testing.T, root, rel, content string) {
	t.Helper()
	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func withSelectionDir(t *testing.T, dir string) {
	t.Helper()
	previous, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(previous); err != nil {
			t.Fatalf("restore cwd: %v", err)
		}
	})
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
}
