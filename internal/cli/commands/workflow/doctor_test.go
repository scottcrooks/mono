package workflow

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/scottcrooks/mono/internal/cli/core"
	"github.com/scottcrooks/mono/internal/cli/output"
)

func TestValidateManifestForDoctorSuccess(t *testing.T) {
	repo := t.TempDir()
	mustMkdirAll(t, filepath.Join(repo, "apps", "svc"))
	mustWrite(t, filepath.Join(repo, "apps", "svc", "go.mod"), "module svc\n")
	manifestPath := filepath.Join(repo, "services.yaml")
	mustWrite(t, manifestPath, `services:
  - name: svc
    path: apps/svc
    kind: service
    archetype: go
    owner: team
    deploy:
      containerPort: 8080
      probes:
        readiness: {path: /ready, port: 8080}
        liveness: {path: /health, port: 8080}
      resources:
        requests: {cpu: 100m}
        limits: {cpu: 200m}
`)

	var out bytes.Buffer
	if err := validateManifestForDoctor(manifestPath, &out); err != nil {
		t.Fatalf("validateManifestForDoctor returned error: %v", err)
	}
	if !strings.Contains(out.String(), "Summary: 0 error(s), 0 warning(s)") {
		t.Fatalf("expected summary output, got %q", out.String())
	}
}

func TestValidateManifestForDoctorServiceWithoutDeploy(t *testing.T) {
	repo := t.TempDir()
	mustMkdirAll(t, filepath.Join(repo, "apps", "svc"))
	mustWrite(t, filepath.Join(repo, "apps", "svc", "go.mod"), "module svc\n")
	manifestPath := filepath.Join(repo, "services.yaml")
	mustWrite(t, manifestPath, `services:
  - name: svc
    path: apps/svc
    kind: service
    archetype: go
    owner: team
`)

	var out bytes.Buffer
	if err := validateManifestForDoctor(manifestPath, &out); err != nil {
		t.Fatalf("validateManifestForDoctor returned error: %v", err)
	}
	output := out.String()
	if !strings.Contains(output, "Summary: 0 error(s), 0 warning(s)") {
		t.Fatalf("expected clean summary, got %q", output)
	}
	if strings.Contains(output, "deploy.required") || strings.Contains(output, "deploy contract") {
		t.Fatalf("did not expect missing-deploy diagnostic, got %q", output)
	}
}

func TestValidateManifestForDoctorValidationFailure(t *testing.T) {
	repo := t.TempDir()
	manifestPath := filepath.Join(repo, "services.yaml")
	mustWrite(t, manifestPath, `services:
  - name: svc
    path: apps/missing
    kind: service
    archetype: go
`)

	var out bytes.Buffer
	err := validateManifestForDoctor(manifestPath, &out)
	if err == nil {
		t.Fatalf("expected validation error")
	}
	codeErr, ok := core.AsExitCodeError(err)
	if !ok {
		t.Fatalf("expected exit code error, got %T", err)
	}
	if codeErr.ExitCode() != core.ExitCodeValidation {
		t.Fatalf("unexpected exit code: %d", codeErr.ExitCode())
	}
	output := out.String()
	if !strings.Contains(output, "Summary: ") {
		t.Fatalf("expected summary output, got %q", output)
	}
	if !strings.Contains(output, "[ERROR]") {
		t.Fatalf("expected severity output, got %q", output)
	}
	if !strings.Contains(output, "service: svc (apps/missing)") {
		t.Fatalf("expected service context in output, got %q", output)
	}
}

func TestValidateManifestForDoctorWarningOnly(t *testing.T) {
	repo := t.TempDir()
	mustMkdirAll(t, filepath.Join(repo, "apps", "pkg"))
	manifestPath := filepath.Join(repo, "services.yaml")
	mustWrite(t, manifestPath, `services:
  - name: pkg
    path: apps/pkg
    kind: package
    archetype: go
    owner: team
`)

	var out bytes.Buffer
	if err := validateManifestForDoctor(manifestPath, &out); err != nil {
		t.Fatalf("expected warning-only validation to pass, got %v", err)
	}
	output := out.String()
	if !strings.Contains(output, "Summary: 0 error(s), 1 warning(s)") {
		t.Fatalf("expected warning summary, got %q", output)
	}
	if !strings.Contains(output, "[WARNING]") {
		t.Fatalf("expected warning detail output, got %q", output)
	}
	if !strings.Contains(output, "Warnings:") {
		t.Fatalf("expected warning section heading, got %q", output)
	}
}

func TestEnsureReactServiceDefaultsAddsMissingScripts(t *testing.T) {
	repo := t.TempDir()
	svcPath := filepath.Join(repo, "apps", "web")
	mustMkdirAll(t, svcPath)
	mustWrite(t, filepath.Join(svcPath, "package.json"), `{
  "name": "web",
  "private": true,
  "scripts": {
    "build": "tsc -b && vite build"
  }
}
`)

	prev, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	t.Cleanup(func() {
		if chdirErr := os.Chdir(prev); chdirErr != nil {
			t.Fatalf("restore working dir: %v", chdirErr)
		}
	})
	if err := os.Chdir(repo); err != nil {
		t.Fatalf("chdir repo: %v", err)
	}

	changed, err := ensureReactServiceDefaults(core.Service{
		Name:      "web",
		Path:      "apps/web",
		Archetype: "react",
	})
	if err != nil {
		t.Fatalf("ensureReactServiceDefaults returned error: %v", err)
	}
	if !changed {
		t.Fatal("expected package.json to be updated")
	}

	pkg := readPackageJSON(t, filepath.Join(svcPath, "package.json"))
	scripts := pkg["scripts"].(map[string]any)
	assertScript(t, scripts, "build", "tsc -b && vite build")
	assertScript(t, scripts, "format", "prettier --write .")
	assertScript(t, scripts, "lint", "eslint .")
	assertScript(t, scripts, "typecheck", "tsc -b")
	assertScript(t, scripts, "test", "vitest run --passWithNoTests")
	assertScript(t, scripts, "audit", "pnpm audit --prod")
	assertScript(t, pkg["devDependencies"].(map[string]any), "eslint", "^9.18.0")
	assertScript(t, pkg["devDependencies"].(map[string]any), "prettier", "^3.6.0")
	assertScript(t, pkg["devDependencies"].(map[string]any), "vitest", "^3.0.0")
	assertFileContains(t, filepath.Join(svcPath, "vitest.config.ts"), `passWithNoTests: true`)
	if _, statErr := os.Stat(filepath.Join(svcPath, "eslint.config.js")); !os.IsNotExist(statErr) {
		t.Fatalf("expected eslint.config.js to be untouched by doctor, got err=%v", statErr)
	}
}

func TestEnsureReactServiceDefaultsPreservesExistingScripts(t *testing.T) {
	repo := t.TempDir()
	svcPath := filepath.Join(repo, "apps", "web")
	mustMkdirAll(t, svcPath)
	mustWrite(t, filepath.Join(svcPath, "package.json"), `{
  "name": "web",
  "private": true,
  "scripts": {
    "lint": "biome check .",
    "test": "custom-test"
  }
}
`)

	prev, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	t.Cleanup(func() {
		if chdirErr := os.Chdir(prev); chdirErr != nil {
			t.Fatalf("restore working dir: %v", chdirErr)
		}
	})
	if err := os.Chdir(repo); err != nil {
		t.Fatalf("chdir repo: %v", err)
	}

	changed, err := ensureReactServiceDefaults(core.Service{
		Name:      "web",
		Path:      "apps/web",
		Archetype: "react",
	})
	if err != nil {
		t.Fatalf("ensureReactServiceDefaults returned error: %v", err)
	}
	if !changed {
		t.Fatal("expected package.json to be updated")
	}

	pkg := readPackageJSON(t, filepath.Join(svcPath, "package.json"))
	scripts := pkg["scripts"].(map[string]any)
	assertScript(t, scripts, "format", "prettier --write .")
	assertScript(t, scripts, "lint", "biome check .")
	assertScript(t, scripts, "test", "custom-test")
	assertScript(t, scripts, "typecheck", "tsc -b")
}

func TestEnsureReactServiceDefaultsNoopWhenAlreadyConfigured(t *testing.T) {
	repo := t.TempDir()
	svcPath := filepath.Join(repo, "apps", "web")
	mustMkdirAll(t, svcPath)
	original := `{
  "name": "web",
  "private": true,
  "scripts": {
    "format": "prettier --write .",
    "lint": "eslint .",
    "typecheck": "tsc -b",
    "test": "vitest run --passWithNoTests",
    "audit": "pnpm audit --prod"
  },
  "devDependencies": {
    "@eslint/js": "^9.18.0",
    "eslint": "^9.18.0",
    "eslint-plugin-react-hooks": "^5.1.0",
    "eslint-plugin-react-refresh": "^0.4.18",
    "globals": "^15.14.0",
    "jsdom": "^25.0.0",
    "prettier": "^3.6.0",
    "typescript-eslint": "^8.20.0",
    "vitest": "^3.0.0"
  }
}
`
	pkgPath := filepath.Join(svcPath, "package.json")
	mustWrite(t, pkgPath, original)
	mustWrite(t, filepath.Join(svcPath, "vitest.config.ts"), reactVitestConfigTemplate)

	prev, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	t.Cleanup(func() {
		if chdirErr := os.Chdir(prev); chdirErr != nil {
			t.Fatalf("restore working dir: %v", chdirErr)
		}
	})
	if err := os.Chdir(repo); err != nil {
		t.Fatalf("chdir repo: %v", err)
	}

	changed, err := ensureReactServiceDefaults(core.Service{
		Name:      "web",
		Path:      "apps/web",
		Archetype: "react",
	})
	if err != nil {
		t.Fatalf("ensureReactServiceDefaults returned error: %v", err)
	}
	if changed {
		t.Fatal("expected package.json to remain unchanged")
	}
	got, err := os.ReadFile(pkgPath)
	if err != nil {
		t.Fatalf("read package.json: %v", err)
	}
	if string(got) != original {
		t.Fatalf("package.json changed unexpectedly: %q", string(got))
	}
}

func TestEnsureTypeScriptFormatDefaultsAddsMissingFormatForTSNodeAndTSLib(t *testing.T) {
	tests := []struct {
		name      string
		svc       core.Service
		pkgDir    string
		pkgJSON   string
		configRel string
	}{
		{
			name:   "ts-node",
			svc:    core.Service{Name: "daemon", Path: "apps/daemon", Archetype: "ts-node"},
			pkgDir: filepath.Join("apps", "daemon"),
			pkgJSON: `{
  "name": "daemon",
  "private": true,
  "scripts": {
    "test": "vitest run"
  }
}
`,
			configRel: filepath.Join("apps", "daemon", "vitest.config.ts"),
		},
		{
			name:   "ts-lib",
			svc:    core.Service{Name: "core", Path: "packages/core", Archetype: "ts-lib", Kind: "package"},
			pkgDir: filepath.Join("packages", "core"),
			pkgJSON: `{
  "name": "core",
  "private": true
}
`,
			configRel: filepath.Join("packages", "core", "vitest.config.ts"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := t.TempDir()
			svcPath := filepath.Join(repo, tt.pkgDir)
			mustMkdirAll(t, svcPath)
			mustWrite(t, filepath.Join(svcPath, "package.json"), tt.pkgJSON)

			prev, err := os.Getwd()
			if err != nil {
				t.Fatalf("getwd: %v", err)
			}
			t.Cleanup(func() {
				if chdirErr := os.Chdir(prev); chdirErr != nil {
					t.Fatalf("restore working dir: %v", chdirErr)
				}
			})
			if err := os.Chdir(repo); err != nil {
				t.Fatalf("chdir repo: %v", err)
			}

			changed, err := ensureTypeScriptFormatDefaults(tt.svc)
			if err != nil {
				t.Fatalf("ensureTypeScriptFormatDefaults returned error: %v", err)
			}
			if !changed {
				t.Fatal("expected package.json to be updated")
			}

			pkg := readPackageJSON(t, filepath.Join(svcPath, "package.json"))
			assertScript(t, pkg["scripts"].(map[string]any), "format", "prettier --write .")
			assertScript(t, pkg["devDependencies"].(map[string]any), "prettier", "^3.6.0")
			if _, statErr := os.Stat(filepath.Join(repo, tt.configRel)); !os.IsNotExist(statErr) {
				t.Fatalf("expected no config files to be created, got err=%v", statErr)
			}
		})
	}
}

func TestInstallServiceDependenciesInstallsSupportedArchetypeDependencies(t *testing.T) {
	repo := t.TempDir()
	mustMkdirAll(t, filepath.Join(repo, "apps", "web"))
	mustWrite(t, filepath.Join(repo, "apps", "web", "package.json"), `{"name":"web"}`)
	mustMkdirAll(t, filepath.Join(repo, "apps", "daemon"))
	mustWrite(t, filepath.Join(repo, "apps", "daemon", "package.json"), `{"name":"daemon"}`)
	mustMkdirAll(t, filepath.Join(repo, "apps", "api"))
	mustWrite(t, filepath.Join(repo, "apps", "api", "go.mod"), "module api\n")

	prev, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	t.Cleanup(func() {
		if chdirErr := os.Chdir(prev); chdirErr != nil {
			t.Fatalf("restore working dir: %v", chdirErr)
		}
	})
	if err := os.Chdir(repo); err != nil {
		t.Fatalf("chdir repo: %v", err)
	}

	calls := make([]string, 0)
	orig := runServicePNPMInstall
	runServicePNPMInstall = func(dir string, frozen bool) error {
		calls = append(calls, dir)
		if frozen {
			t.Fatal("expected non-frozen install for service dependencies")
		}
		return nil
	}
	t.Cleanup(func() {
		runServicePNPMInstall = orig
	})

	installed, err := installServiceDependencies(&core.Config{
		Services: []core.Service{
			{Name: "web", Path: "apps/web", Archetype: "react"},
			{Name: "daemon", Path: "apps/daemon", Archetype: "ts-node"},
			{Name: "api", Path: "apps/api", Archetype: "go"},
			{Name: "missing", Path: "apps/missing", Archetype: "react"},
		},
	})
	if err != nil {
		t.Fatalf("installServiceDependencies returned error: %v", err)
	}
	if !reflect.DeepEqual(installed, []string{"api", "daemon", "web"}) {
		t.Fatalf("unexpected installed services: %v", installed)
	}
	if !reflect.DeepEqual(calls, []string{"apps/daemon", "apps/web"}) {
		t.Fatalf("unexpected pnpm install calls: %v", calls)
	}
}

func TestInstallPNPMDependenciesDefaultsCIAndPreservesExplicitValue(t *testing.T) {
	for _, tc := range []struct{ name, ci, want string }{{"default", "__unset__", "true"}, {"empty", "", ""}, {"false", "false", "false"}} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			capture := filepath.Join(t.TempDir(), "env")
			mustWrite(t, filepath.Join(bin, "pnpm"), "#!/bin/sh\nprintf '%s|%s' \"${CI-unset}\" \"$MARKER\" > \"$CAPTURE\"\n")
			if err := os.Chmod(filepath.Join(bin, "pnpm"), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("MARKER", "preserved")
			t.Setenv("CAPTURE", capture)
			if tc.ci == "__unset__" {
				prior, present := os.LookupEnv("CI")
				_ = os.Unsetenv("CI")
				t.Cleanup(func() {
					if present {
						_ = os.Setenv("CI", prior)
					} else {
						_ = os.Unsetenv("CI")
					}
				})
			} else {
				t.Setenv("CI", tc.ci)
			}
			parent, present := os.LookupEnv("CI")
			if err := installPNPMDependencies(bin, false); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(capture)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want+"|preserved" {
				t.Fatalf("child env = %q", got)
			}
			after, afterPresent := os.LookupEnv("CI")
			if parent != after || present != afterPresent {
				t.Fatal("parent CI changed")
			}
		})
	}
}

func TestInstallGitHooksConfiguresHooksPathAndCommitTemplateWhenPresent(t *testing.T) {
	repo := initGitRepo(t)
	mustWrite(t, filepath.Join(repo, ".gitmessage"), "subject\n\nbody\n")

	prev, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	t.Cleanup(func() {
		if chdirErr := os.Chdir(prev); chdirErr != nil {
			t.Fatalf("restore working dir: %v", chdirErr)
		}
	})
	if err := os.Chdir(repo); err != nil {
		t.Fatalf("chdir repo: %v", err)
	}

	if err := installGitHooks(); err != nil {
		t.Fatalf("installGitHooks returned error: %v", err)
	}

	if got := gitLocalConfig(t, repo, "core.hooksPath"); got != ".githooks" {
		t.Fatalf("core.hooksPath = %q, want %q", got, ".githooks")
	}
	if got := gitLocalConfig(t, repo, "commit.template"); got != ".gitmessage" {
		t.Fatalf("commit.template = %q, want %q", got, ".gitmessage")
	}
	if _, err := os.Stat(filepath.Join(repo, ".githooks")); err != nil {
		t.Fatalf("expected .githooks directory to exist: %v", err)
	}
}

func TestInstallGitHooksConfiguresCommitTemplateFromGitHubDir(t *testing.T) {
	repo := initGitRepo(t)
	mustMkdirAll(t, filepath.Join(repo, ".github"))
	mustWrite(t, filepath.Join(repo, ".github", ".gitmessage"), "subject\n\nbody\n")

	prev, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	t.Cleanup(func() {
		if chdirErr := os.Chdir(prev); chdirErr != nil {
			t.Fatalf("restore working dir: %v", chdirErr)
		}
	})
	if err := os.Chdir(repo); err != nil {
		t.Fatalf("chdir repo: %v", err)
	}

	if err := installGitHooks(); err != nil {
		t.Fatalf("installGitHooks returned error: %v", err)
	}

	if got := gitLocalConfig(t, repo, "commit.template"); got != ".github/.gitmessage" {
		t.Fatalf("commit.template = %q, want %q", got, ".github/.gitmessage")
	}
}

func TestInstallGitHooksSkipsCommitTemplateWhenMissing(t *testing.T) {
	repo := initGitRepo(t)

	prev, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	t.Cleanup(func() {
		if chdirErr := os.Chdir(prev); chdirErr != nil {
			t.Fatalf("restore working dir: %v", chdirErr)
		}
	})
	if err := os.Chdir(repo); err != nil {
		t.Fatalf("chdir repo: %v", err)
	}

	if err := installGitHooks(); err != nil {
		t.Fatalf("installGitHooks returned error: %v", err)
	}

	if got := gitLocalConfig(t, repo, "core.hooksPath"); got != ".githooks" {
		t.Fatalf("core.hooksPath = %q, want %q", got, ".githooks")
	}
	if got := gitLocalConfig(t, repo, "commit.template"); got != "" {
		t.Fatalf("commit.template = %q, want empty", got)
	}
}

func readPackageJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var pkg map[string]any
	if err := json.Unmarshal(data, &pkg); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return pkg
}

func assertScript(t *testing.T, scripts map[string]any, name, want string) {
	t.Helper()
	got, ok := scripts[name].(string)
	if !ok {
		t.Fatalf("script %q missing or not a string", name)
	}
	if got != want {
		t.Fatalf("script %q = %q, want %q", name, got, want)
	}
}

func assertFileContains(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if !strings.Contains(string(data), want) {
		t.Fatalf("expected %s to contain %q, got %q", path, want, string(data))
	}
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func mustMkdirAll(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
}

func initGitRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	cmd := exec.Command("git", "init")
	cmd.Dir = repo
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v (%s)", err, strings.TrimSpace(string(output)))
	}
	return repo
}

func gitLocalConfig(t *testing.T, repo, key string) string {
	t.Helper()
	cmd := exec.Command("git", "config", "--local", "--get", key)
	cmd.Dir = repo
	output, err := cmd.CombinedOutput()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(output))
}

func TestDoctorPythonReadinessRunsOneSetupAndFourProbesPerMember(t *testing.T) {
	repo := t.TempDir()
	bin := filepath.Join(t.TempDir(), "bin")
	log := filepath.Join(t.TempDir(), "uv.log")
	mustMkdirAll(t, bin)
	mustWrite(t, filepath.Join(repo, "pyproject.toml"), "[tool.uv.workspace]\nmembers=['apps/*', 'packages/*']\n")
	mustWrite(t, filepath.Join(repo, "uv.lock"), "version=1\n")
	mustMkdirAll(t, filepath.Join(repo, "apps", "api"))
	mustWrite(t, filepath.Join(repo, "apps", "api", "pyproject.toml"), "[project]\nname='acme-api'\n")
	mustMkdirAll(t, filepath.Join(repo, "packages", "shared"))
	mustWrite(t, filepath.Join(repo, "packages", "shared", "pyproject.toml"), "[project]\nname='acme-shared'\n")
	mustWrite(t, filepath.Join(bin, "uv"), `#!/bin/sh
printf '%s|%s\n' "$PWD" "$*" >> "$UV_LOG"
if [ "$1" = "--version" ]; then echo 'uv 0.14.0'; exit 0; fi
if [ "$1" = "sync" ]; then mkdir -p .venv/bin; exit 0; fi
case "$*" in
  *'python -c'*) printf '{"python_version":"3.9.6","implementation":"cpython","cache_tag":"cpython-39","executable":"%s/.venv/bin/python","platform":"Darwin","machine":"arm64"}\n' "$PWD" ;;
  *) exit 0 ;;
esac
`)
	if err := os.Chmod(filepath.Join(bin, "uv"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("UV_LOG", log)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	withDoctorWorkingDir(t, repo)

	var rendered bytes.Buffer
	lockBefore, err := os.ReadFile(filepath.Join(repo, "uv.lock"))
	if err != nil {
		t.Fatal(err)
	}
	failures := checkDoctorPythonReadiness(output.NewPrinter(&rendered, &rendered), &core.Config{Services: []core.Service{{Name: "api", Path: "apps/api", Kind: "service", Archetype: "python"}, {Name: "shared", Path: "packages/shared", Kind: "package", Archetype: "python"}}}, "uv 0.14.0", nil)
	if len(failures) != 0 {
		t.Fatalf("unexpected Doctor Python failures: %+v; output=%s", failures, rendered.String())
	}
	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(calls)), "\n")
	if len(lines) != 10 {
		t.Fatalf("uv calls=%q, expected one sync, one runtime and four probes per member", lines)
	}
	if !strings.Contains(lines[0], "sync --project . --locked --all-packages") {
		t.Fatalf("missing locked all-packages sync: %q", lines[0])
	}
	for member, memberDir := range map[string]string{"acme-api": filepath.Join(repo, "apps", "api"), "acme-shared": filepath.Join(repo, "packages", "shared")} {
		for _, tool := range []string{"python --version", "python -m ruff --version", "python -m ty --version", "python -m pytest --version"} {
			found := false
			for _, line := range lines[2:] {
				if strings.Contains(line, "--package "+member+" "+tool) {
					found = true
					if !strings.Contains(line, memberDir) {
						t.Fatalf("probe %q ran outside member cwd: %q", tool, line)
					}
				}
			}
			if !found {
				t.Errorf("missing %q probe for %s in %q", tool, member, lines)
			}
		}
	}
	lockAfter, err := os.ReadFile(filepath.Join(repo, "uv.lock"))
	if err != nil || !bytes.Equal(lockBefore, lockAfter) {
		t.Fatalf("Doctor changed lock: err=%v before=%q after=%q", err, lockBefore, lockAfter)
	}
}

func TestDoctorPythonReadinessContinuesAfterProbeFailure(t *testing.T) {
	repo := t.TempDir()
	bin := filepath.Join(t.TempDir(), "bin")
	log := filepath.Join(t.TempDir(), "uv.log")
	mustMkdirAll(t, bin)
	mustWrite(t, filepath.Join(repo, "pyproject.toml"), "[tool.uv.workspace]\nmembers=['apps/*', 'packages/*']\n")
	mustWrite(t, filepath.Join(repo, "uv.lock"), "version=1\n")
	mustMkdirAll(t, filepath.Join(repo, "apps", "api"))
	mustWrite(t, filepath.Join(repo, "apps", "api", "pyproject.toml"), "[project]\nname='api'\n")
	mustMkdirAll(t, filepath.Join(repo, "packages", "shared"))
	mustWrite(t, filepath.Join(repo, "packages", "shared", "pyproject.toml"), "[project]\nname='shared'\n")
	mustWrite(t, filepath.Join(bin, "uv"), `#!/bin/sh
printf '%s\n' "$*" >> "$UV_LOG"
if [ "$1" = "--version" ]; then echo 'uv 0.14.0'; exit 0; fi
if [ "$1" = "sync" ]; then mkdir -p .venv/bin; exit 0; fi
case "$*" in *'python -c'*) printf '{"python_version":"3.9.6","implementation":"cpython","cache_tag":"cpython-39","executable":"%s/.venv/bin/python","platform":"Darwin","machine":"arm64"}\n' "$PWD" ;; *'--package api'*'-m ty'*) echo 'ty missing' >&2; exit 1 ;; esac
`)
	if err := os.Chmod(filepath.Join(bin, "uv"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("UV_LOG", log)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	withDoctorWorkingDir(t, repo)
	failures := checkDoctorPythonReadiness(output.DefaultPrinter(), &core.Config{Services: []core.Service{{Name: "api", Path: "apps/api", Kind: "service", Archetype: "python"}, {Name: "shared", Path: "packages/shared", Kind: "package", Archetype: "python"}}}, "uv 0.14.0", nil)
	if len(failures) != 1 || !strings.Contains(failures[0].message, "ty missing") {
		t.Fatalf("unexpected failures: %+v", failures)
	}
	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	for member, want := range map[string]int{"api": 4, "shared": 4} {
		if got := strings.Count(string(calls), "--package "+member+" "); got != want {
			t.Errorf("expected all four probes for %s, got %d calls: %s", member, got, calls)
		}
	}
}

func TestDoctorPythonReadinessRequiresWorkspaceForConfiguredMembers(t *testing.T) {
	repo := t.TempDir()
	withDoctorWorkingDir(t, repo)
	failures := checkDoctorPythonReadiness(output.DefaultPrinter(), &core.Config{Services: []core.Service{{Name: "api", Path: "apps/api", Kind: "service", Archetype: "python"}}}, "uv 0.14.0", nil)
	if len(failures) != 1 || !strings.Contains(failures[0].message, "repository-root uv workspace") {
		t.Fatalf("unexpected workspace diagnostic: %+v", failures)
	}
}

func withDoctorWorkingDir(t *testing.T, dir string) {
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
		t.Fatalf("change cwd: %v", err)
	}
}

func TestDoctorRunWithoutServicesManifestSkipsLanguageSetup(t *testing.T) {
	repo := t.TempDir()
	bin := filepath.Join(t.TempDir(), "bin")
	mustMkdirAll(t, bin)
	log := filepath.Join(t.TempDir(), "commands.log")
	for name, body := range map[string]string{
		"go":      "#!/bin/sh\nprintf 'go %s\\n' \"$*\" >> \"$DOCTOR_LOG\"\nexit 0\n",
		"node":    "#!/bin/sh\nprintf 'node %s\\n' \"$*\" >> \"$DOCTOR_LOG\"\nexit 0\n",
		"pnpm":    "#!/bin/sh\nprintf 'pnpm %s\\n' \"$*\" >> \"$DOCTOR_LOG\"\nexit 0\n",
		"npm":     "#!/bin/sh\nprintf 'npm %s\\n' \"$*\" >> \"$DOCTOR_LOG\"\nexit 0\n",
		"kubectl": "#!/bin/sh\nprintf 'kubectl %s\\n' \"$*\" >> \"$DOCTOR_LOG\"\nexit 0\n",
		"git":     "#!/bin/sh\nprintf 'git %s\\n' \"$*\" >> \"$DOCTOR_LOG\"\nexit 1\n",
		"uv":      "#!/bin/sh\nprintf 'uv %s\\n' \"$*\" >> \"$DOCTOR_LOG\"\nexit 0\n",
	} {
		path := filepath.Join(bin, name)
		mustWrite(t, path, body)
		if err := os.Chmod(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("DOCTOR_LOG", log)
	t.Setenv("PATH", bin)
	withDoctorWorkingDir(t, repo)
	mustWrite(t, filepath.Join(repo, "go.mod"), "module unused\n")
	mustWrite(t, filepath.Join(repo, "package.json"), "{}\n")
	mustWrite(t, filepath.Join(repo, "pnpm-workspace.yaml"), "packages: []\n")
	mustWrite(t, filepath.Join(repo, "pyproject.toml"), "invalid python metadata\n")
	mustWrite(t, filepath.Join(repo, "uv.lock"), "bad lock\n")
	if err := (&doctorCommand{}).Run([]string{"mono", "doctor"}); err != nil {
		t.Fatalf("Doctor without services manifest failed: %v", err)
	}
	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"go ", "node ", "pnpm ", "npm ", "uv "} {
		if strings.Contains(string(calls), forbidden) {
			t.Errorf("unexpected language setup %q in %s", forbidden, calls)
		}
	}
	for _, required := range []string{"kubectl version --client", "git rev-parse --is-inside-work-tree"} {
		if !strings.Contains(string(calls), required) {
			t.Errorf("missing independent command %q in %s", required, calls)
		}
	}
}

func TestDeclaredDoctorFamilies(t *testing.T) {
	cases := []struct {
		archetype                    string
		wantGo, wantNode, wantPython bool
	}{
		{"go", true, false, false}, {"go-tui", true, false, false},
		{"react", false, true, false}, {"ts-node", false, true, false},
		{"ts-lib", false, true, false}, {"ts-ink", false, true, false},
		{"python", false, false, true}, {"unknown", false, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.archetype, func(t *testing.T) {
			gotGo, gotNode, gotPython := declaredDoctorFamilies(&core.Config{Services: []core.Service{{Kind: "package", Archetype: tc.archetype}}})
			if gotGo != tc.wantGo || gotNode != tc.wantNode || gotPython != tc.wantPython {
				t.Fatalf("declaredDoctorFamilies(%q) = (%t,%t,%t), want (%t,%t,%t)", tc.archetype, gotGo, gotNode, gotPython, tc.wantGo, tc.wantNode, tc.wantPython)
			}
		})
	}
	if goRequired, nodeRequired, pythonRequired := declaredDoctorFamilies(&core.Config{}); goRequired || nodeRequired || pythonRequired {
		t.Fatalf("empty service list selected families: %t %t %t", goRequired, nodeRequired, pythonRequired)
	}
}

func TestLoadDoctorConfigDistinguishesAbsentEmptyAndInvalid(t *testing.T) {
	repo := t.TempDir()
	withDoctorWorkingDir(t, repo)
	if cfg, present, err := loadDoctorConfig("services.yaml"); err != nil || present || cfg != nil {
		t.Fatalf("absent manifest = (%v,%t,%v), want (nil,false,nil)", cfg, present, err)
	}
	mustWrite(t, filepath.Join(repo, "services.yaml"), "services: []\n")
	cfg, present, err := loadDoctorConfig("services.yaml")
	if err != nil || !present || cfg == nil || len(cfg.Services) != 0 {
		t.Fatalf("empty manifest = (%v,%t,%v), want loaded empty config", cfg, present, err)
	}
	mustWrite(t, filepath.Join(repo, "services.yaml"), "services: [\n")
	if cfg, present, err := loadDoctorConfig("services.yaml"); err == nil || !present || cfg != nil {
		t.Fatalf("invalid manifest = (%v,%t,%v), want present parse error", cfg, present, err)
	}
	if err := os.Remove(filepath.Join(repo, "services.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(repo, "services.yaml"), 0o755); err != nil {
		t.Fatal(err)
	}
	if cfg, present, err := loadDoctorConfig("services.yaml"); err == nil || !present || cfg != nil {
		t.Fatalf("directory manifest = (%v,%t,%v), want present read error", cfg, present, err)
	}
}
