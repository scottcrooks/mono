package pythonworkspace

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/scottcrooks/mono/internal/cli/core"
)

func TestPythonWorkspaceDiscovery(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "pyproject.toml", `[tool.uv.workspace]
members = ["apps/*", "libs/**"]
exclude = ["apps/ignored"]
`)
	writeFixture(t, root, "apps/agent/pyproject.toml", `[project]
name="acme-agent"
`)
	writeFixture(t, root, "apps/ignored/pyproject.toml", `[project]
name="ignored"
`)
	writeFixture(t, root, "libs/common/pyproject.toml", `[project]
name="acme_common"
`)
	writeFixture(t, root, "libs/unused/pyproject.toml", `[project]
name="unused"
`)
	services := []core.Service{{Name: "agent-api", Kind: "service", Archetype: "python", Path: "apps/agent"}, {Name: "shared-core", Kind: "package", Archetype: "python", Path: "libs/common"}}
	ws, err := Discover(root, services)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := len(ws.Members), 3; got != want {
		t.Fatalf("members=%d, want %d: %#v", got, want, ws.Members)
	}
	if got, want := []string{ws.Configured[0].ServiceName, ws.Configured[1].ServiceName}, []string{"agent-api", "shared-core"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("configured=%v, want %v", got, want)
	}
	if ws.Configured[0].Project.Name != "acme-agent" || ws.Configured[1].Project.Name != "acme_common" {
		t.Fatalf("project names lost: %#v", ws.Configured)
	}
	if NormalizeProjectName("A_b.C--D") != "a-b-c-d" {
		t.Fatal("normalization mismatch")
	}
}

func TestPythonWorkspaceRejectsInvalidLayouts(t *testing.T) {
	tests := []struct{ name, rootToml, memberPath, memberToml string }{
		{"missing workspace", `[project]
name="root"`, "apps/a", `[project]
name="a"`},
		{"missing name", `[tool.uv.workspace]
members=["apps/*"]`, "apps/a", `[build-system]
`},
		{"duplicate normalized name", `[tool.uv.workspace]
members=["apps/*"]`, "apps/a", `[project]
name="a"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			writeFixture(t, root, "pyproject.toml", tt.rootToml)
			if tt.name == "duplicate normalized name" {
				writeFixture(t, root, "apps/a/pyproject.toml", `[project]
name="Acme_one"`)
				writeFixture(t, root, "apps/b/pyproject.toml", `[project]
name="acme-one"`)
			} else {
				writeFixture(t, root, tt.memberPath+"/pyproject.toml", tt.memberToml)
			}
			services := []core.Service{}
			if tt.name != "missing workspace" {
				services = append(services, core.Service{Name: "a", Kind: "service", Archetype: "python", Path: tt.memberPath})
			}
			if _, err := Discover(root, services); err == nil {
				t.Fatal("expected invalid workspace error")
			}
		})
	}
}

func TestPythonWorkspaceRejectsConfiguredNonMemberAndDuplicatePath(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "pyproject.toml", `[tool.uv.workspace]
members=["apps/*"]`)
	writeFixture(t, root, "apps/a/pyproject.toml", `[project]
name="a"`)
	for _, services := range [][]core.Service{
		{{Name: "source", Kind: "service", Archetype: "python", Path: "apps/a/src"}},
		{{Name: "one", Kind: "service", Archetype: "python", Path: "apps/a"}, {Name: "two", Kind: "package", Archetype: "python", Path: "apps/a"}},
	} {
		if _, err := Discover(root, services); err == nil {
			t.Fatal("expected configured layout error")
		}
	}
}

func TestPythonEnvironment(t *testing.T) {
	base := []string{"PATH=/bin", "CI=", "UV_PROJECT=elsewhere", "UV_NO_SYNC=1", "UV_PYTHON=/tmp/python", "UV_RESOLUTION=lowest", "UV_FIND_LINKS=/tmp/wheels", "UV_NO_SOURCES=1", "UV_NO_BUILD=1", "UV_INDEX_URL=https://index.invalid", "UV_CACHE_DIR=/cache", "PYTHONPATH=/modules", "VIRTUAL_ENV=/old", "CONDA_PREFIX=/conda"}
	got := ChildEnvironment(base, "/repo")
	values := map[string]string{}
	for _, item := range got {
		k, v, ok := stringsCut(item)
		if ok {
			values[k] = v
		}
	}
	if values["UV_PROJECT"] != "" || values["UV_NO_SYNC"] != "" || values["VIRTUAL_ENV"] != "" || values["CONDA_PREFIX"] != "" || values["UV_RESOLUTION"] != "" || values["UV_NO_SOURCES"] != "" || values["UV_NO_BUILD"] != "" {
		t.Fatalf("hostile selectors survived: %v", values)
	}
	if values["UV_PROJECT_ENVIRONMENT"] != "/repo/.venv" || values["CI"] != "" || values["UV_INDEX_URL"] != "https://index.invalid" || values["UV_CACHE_DIR"] != "/cache" || values["PYTHONPATH"] != "/modules" || values["UV_PYTHON"] != "/tmp/python" || values["UV_FIND_LINKS"] != "/tmp/wheels" {
		t.Fatalf("child env mismatch: %v", values)
	}
}

func TestMatchWorkspacePatternPreservesSignificantSpaces(t *testing.T) {
	for _, tc := range []struct {
		pattern, candidate string
		want               bool
	}{
		{"apps/member ", "apps/member ", true},
		{"apps/member ", "apps/member", false},
		{" ./apps/member ", "apps/member ", false},
	} {
		got, err := MatchWorkspacePattern(tc.pattern, tc.candidate)
		if err != nil || got != tc.want {
			t.Errorf("MatchWorkspacePattern(%q, %q) = %v, %v; want %v", tc.pattern, tc.candidate, got, err, tc.want)
		}
	}
}

func writeFixture(t *testing.T, root, name, contents string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0644); err != nil {
		t.Fatal(err)
	}
}

func stringsCut(s string) (string, string, bool) {
	for i := 0; i < len(s); i++ {
		if s[i] == '=' {
			return s[:i], s[i+1:], true
		}
	}
	return "", "", false
}

func TestPythonRuntimePrepareUsesLockedSyncAndSharedEnvironment(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "pyproject.toml", `[tool.uv.workspace]
members=["apps/*"]`)
	writeFixture(t, root, "uv.lock", "version = 1\n")
	writeFixture(t, root, "apps/agent/pyproject.toml", `[project]
name="acme-agent"`)
	bin := t.TempDir()
	log := filepath.Join(t.TempDir(), "calls")
	canonicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	python := filepath.Join(canonicalRoot, ".venv", "bin", "python")
	if err := os.MkdirAll(filepath.Dir(python), 0755); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, root, ".venv/bin/python", "")
	script := `#!/bin/sh
printf '%s|' "$*" >> "$UV_TEST_LOG"
if [ "$1" = "--version" ]; then echo 'uv 0.14.0'; exit 0; fi
if [ "$1" = "sync" ]; then [ "$UV_PROJECT_ENVIRONMENT" = "$UV_EXPECTED_ENV" ] || exit 8; exit 0; fi
if [ "$1" = "run" ]; then printf '{"python_version":"3.13.1","implementation":"cpython","cache_tag":"cpython-313","executable":"%s","platform":"Linux","machine":"arm64"}' "$UV_EXPECTED_PYTHON"; exit 0; fi
exit 9
`
	path := filepath.Join(bin, "uv")
	if err := os.WriteFile(path, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("UV_TEST_LOG", log)
	t.Setenv("UV_EXPECTED_ENV", filepath.Join(canonicalRoot, ".venv"))
	t.Setenv("UV_EXPECTED_PYTHON", python)
	ws, err := Discover(root, []core.Service{{Name: "agent", Kind: "service", Archetype: "python", Path: "apps/agent"}})
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := Prepare(t.Context(), ws)
	if err != nil {
		t.Fatal(err)
	}
	if prepared.Runtime.UVVersion != "uv 0.14.0" || prepared.Runtime.PythonVersion != "3.13.1" || prepared.Runtime.Implementation != "cpython" || prepared.Runtime.CacheTag != "cpython-313" || prepared.Runtime.Executable != python || prepared.Runtime.Platform != "Linux" || prepared.Runtime.Machine != "arm64" {
		t.Fatalf("incomplete runtime: %#v", prepared.Runtime)
	}
	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(calls), "--version|sync --project . --locked --all-packages|run --project . --no-sync python -c "; !strings.HasPrefix(got, want) {
		t.Fatalf("uv call order/args=%q", got)
	}
}

func TestPythonRuntimePrepareRejectsMissingLockAndFailedSync(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "pyproject.toml", `[tool.uv.workspace]
members=["apps/*"]`)
	writeFixture(t, root, "apps/a/pyproject.toml", `[project]
name="a"`)
	ws, err := Discover(root, []core.Service{{Name: "a", Kind: "service", Archetype: "python", Path: "apps/a"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Prepare(t.Context(), ws); err == nil || !strings.Contains(err.Error(), "uv.lock") {
		t.Fatalf("missing lock error=%v", err)
	}
	writeFixture(t, root, "uv.lock", "version=1")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "uv"), []byte("#!/bin/sh\nif [ \"$1\" = --version ]; then echo uv-test; exit 0; fi\necho stale-lock >&2; exit 19\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if _, err := Prepare(t.Context(), ws); err == nil || !strings.Contains(err.Error(), "locked sync") || !strings.Contains(err.Error(), "uv lock") {
		t.Fatalf("sync error=%v", err)
	}
}

func TestPythonWorkspaceAllowsEmptyRootWorkspace(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "pyproject.toml", "[tool.uv.workspace]\n")
	ws, err := Discover(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(ws.Members) != 0 || len(ws.Configured) != 0 {
		t.Fatalf("empty workspace members=%v configured=%v", ws.Members, ws.Configured)
	}
}

func TestPythonWorkspaceRejectsIncludedAndConfiguredLayoutFailures(t *testing.T) {
	tests := []struct{ name, rootTOML, memberTOML string }{
		{"included directory without manifest", "[tool.uv.workspace]\nmembers=['apps/*']\n", ""},
		{"malformed member TOML", "[tool.uv.workspace]\nmembers=['apps/*']\n", "[project\nname='a'"},
		{"member nested workspace", "[tool.uv.workspace]\nmembers=['apps/*']\n", "[project]\nname='a'\n[tool.uv.workspace]\nmembers=[]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			writeFixture(t, root, "pyproject.toml", tt.rootTOML)
			if tt.memberTOML != "" {
				writeFixture(t, root, "apps/a/pyproject.toml", tt.memberTOML)
			} else if err := os.MkdirAll(filepath.Join(root, "apps", "a"), 0755); err != nil {
				t.Fatal(err)
			}
			if _, err := Discover(root, nil); err == nil {
				t.Fatal("expected layout failure")
			}
		})
	}
}

func TestPythonWorkspaceRejectsExcludedAndEscapingConfiguredPaths(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	writeFixture(t, root, "pyproject.toml", "[tool.uv.workspace]\nmembers=['apps/*']\nexclude=['apps/ignored']\n")
	writeFixture(t, root, "apps/ignored/pyproject.toml", "[project]\nname='ignored'\n")
	writeFixture(t, outside, "pyproject.toml", "[project]\nname='outside'\n")
	link := filepath.Join(root, "apps", "escape")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	for _, svc := range []core.Service{{Name: "ignored", Kind: "service", Archetype: "python", Path: "apps/ignored"}, {Name: "escape", Kind: "service", Archetype: "python", Path: "apps/escape"}} {
		if _, err := Discover(root, []core.Service{svc}); err == nil {
			t.Fatalf("accepted invalid service %q", svc.Name)
		}
	}
}
