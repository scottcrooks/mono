package insights

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStatusCommand(t *testing.T) {
	repo := initImpactRepoWithFeatureChange(t)
	writeFile(t, repo, "services.yaml", `services:
  - name: lib
    path: libs/lib
    kind: package
    archetype: go
  - name: api
    path: apps/api
    kind: service
    archetype: go
    depends: [lib]
    overrides:
      lint:
        command: [just, lint]
      format:
        command: [just, format]
  - name: web
    path: apps/web
    kind: service
    archetype: go
    depends: [api]
`)
	bin := t.TempDir()
	sentinel := filepath.Join(t.TempDir(), "just.log")
	writeFile(t, bin, "just", "#!/bin/sh\necho launched >> \"$JUST_LOG\"\nexit 99\n")
	if err := os.Chmod(filepath.Join(bin, "just"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("JUST_LOG", sentinel)
	withWorkingDir(t, repo)

	stdout := captureStdout(t, func() {
		if err := (&statusCommand{}).Run([]string{"mono", "status", "--base", "main"}); err != nil {
			t.Fatalf("status command returned error: %v", err)
		}
	})

	requiredSnippets := []string{
		"Changed services:",
		"  - lib",
		"Impacted services:",
		"  - api",
		"  - lib",
		"  - web",
		"Planned check tasks:",
		"  - api: run [fix, lint, typecheck, test], skip [format]",
		"fix (archetype default): \"go\" \"fix\" \"./...\" (cwd apps/api)",
		"lint (override): error: no app-local just entry point",
		"format (override):  (cwd apps/api; skipped: no changed files)",
		"  - lib: run [fix, format, lint, test], skip [typecheck]",
	}
	for _, snippet := range requiredSnippets {
		if !strings.Contains(stdout, snippet) {
			t.Fatalf("expected %q in output, got %q", snippet, stdout)
		}
	}
	if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
		t.Fatalf("status launched just: %v", err)
	}
}

func TestStatusCommandNoChanges(t *testing.T) {
	repo := initImpactRepoWithFeatureChange(t)
	withWorkingDir(t, repo)

	stdout := captureStdout(t, func() {
		if err := (&statusCommand{}).Run([]string{"mono", "status", "--base", "HEAD"}); err != nil {
			t.Fatalf("status command returned error: %v", err)
		}
	})

	if !strings.Contains(stdout, "Changed services:\n  (none)") {
		t.Fatalf("expected empty changed section, got %q", stdout)
	}
	if !strings.Contains(stdout, "Impacted services:\n  (none)") {
		t.Fatalf("expected empty impacted section, got %q", stdout)
	}
	if !strings.Contains(stdout, "Planned check tasks:\n  (none)") {
		t.Fatalf("expected empty planned tasks section, got %q", stdout)
	}
}

func TestStatusPythonSharedInputsRemainReadOnly(t *testing.T) {
	repo := initImpactRepoWithFeatureChange(t)
	writeFile(t, repo, "pyproject.toml", "[tool.uv.workspace]\nmembers=['apps/py-api', 'libs/py-common']\n")
	writeFile(t, repo, "uv.lock", "version=1\n")
	writeFile(t, repo, "apps/py-api/pyproject.toml", "[project]\nname='api'\n")
	writeFile(t, repo, "libs/py-common/pyproject.toml", "[project]\nname='common'\n")
	writeFile(t, repo, "services.yaml", `services:
  - name: lib
    path: libs/lib
    kind: package
    archetype: go
  - name: api
    path: apps/api
    kind: service
    archetype: go
    depends: [lib]
  - name: web
    path: apps/web
    kind: service
    archetype: go
    depends: [api]
  - name: py-api
    path: apps/py-api
    kind: service
    archetype: python
  - name: py-common
    path: libs/py-common
    kind: package
    archetype: python
    overrides:
      format:
        command: [sh, ./format.sh]
`)
	bin := t.TempDir()
	uvLog := filepath.Join(t.TempDir(), "uv.log")
	writeFile(t, bin, "uv", "#!/bin/sh\necho called >> \"$UV_LOG\"\nexit 1\n")
	if err := os.Chmod(filepath.Join(bin, "uv"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("UV_LOG", uvLog)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	withWorkingDir(t, repo)
	stdout := captureStdout(t, func() {
		if err := (&statusCommand{}).Run([]string{"mono", "status", "--base", "main"}); err != nil {
			t.Fatalf("status command returned error: %v", err)
		}
	})
	for _, service := range []string{"py-api", "py-common"} {
		if !strings.Contains(stdout, "  - "+service+": run [fix, lint, typecheck, test], skip [format]") {
			t.Fatalf("status did not preview %s: %s", service, stdout)
		}
	}
	if !strings.Contains(stdout, `lint (archetype default): "uv" "run" "--project" "." "--no-sync" "--package" "api" "python" "-m" "ruff" "check" "." (cwd apps/py-api)`) {
		t.Fatalf("status did not show read-only effective Python argv: %s", stdout)
	}
	if !strings.Contains(stdout, "py-common: run [fix, lint, typecheck, test], skip [format]") || !strings.Contains(stdout, `format (override): "sh" "./format.sh" (cwd libs/py-common; skipped: no changed files)`) {
		t.Fatalf("status did not mirror app-specific format target skipping: %s", stdout)
	}
	if _, err := os.Stat(uvLog); !os.IsNotExist(err) {
		t.Fatalf("status invoked uv: %v", err)
	}
}
