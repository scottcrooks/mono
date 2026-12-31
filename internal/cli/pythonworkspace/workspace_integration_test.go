package pythonworkspace

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/scottcrooks/mono/internal/cli/core"
)

func TestPythonWorkspaceRealUV(t *testing.T) {
	if os.Getenv("MONO_PYTHON_UV_E2E") != "1" {
		t.Skip("set MONO_PYTHON_UV_E2E=1 to run real uv workspace validation")
	}
	uv := os.Getenv("MONO_PYTHON_UV_BINARY")
	if uv == "" {
		var err error
		uv, err = exec.LookPath("uv")
		if err != nil {
			t.Fatal("real uv validation requested but uv is not on PATH")
		}
	}
	t.Setenv("PATH", filepath.Dir(uv)+string(os.PathListSeparator)+os.Getenv("PATH"))
	if !filepath.IsAbs(uv) {
		t.Fatalf("MONO_PYTHON_UV_BINARY must be absolute, got %q", uv)
	}
	version, err := exec.Command(uv, "--version").CombinedOutput()
	if err != nil {
		t.Fatalf("uv --version: %v: %s", err, version)
	}
	if !strings.Contains(string(version), "uv 0.14.0") {
		t.Fatalf("R1 expects the design-tested uv 0.14.0, got %q", strings.TrimSpace(string(version)))
	}

	// Compare every supported matcher feature to uv's own workspace member inventory.
	patterns := []string{"packages/alpha", "packages/*", "packages/**", "packages/?lpha", "packages/[ab]*", "packages/[!g]*", "./packages/*", "packages/{literal}", "packages/back\\slash", "packages/caret^dir", "packages/**/alpha", "packages/member "}
	for i, pattern := range patterns {
		t.Run("glob_"+strings.ReplaceAll(strings.ReplaceAll(pattern, "/", "_"), "*", "star"), func(t *testing.T) {
			root := t.TempDir()
			writeFixture(t, root, "pyproject.toml", "[tool.uv.workspace]\nmembers = ["+strconvQuote(pattern)+"]\n")
			for _, rel := range []string{"packages/alpha", "packages/beta", "packages/gamma", "packages/.hidden", "packages/{literal}", "packages/back\\slash", "packages/caret^dir", "packages/nested", "packages/nested/alpha", "packages/member "} {
				projectName := "r1-" + string(rune('a'+i)) + "-" + strings.Trim(strings.NewReplacer("/", "-", "{", "", "}", "", "\\", "-", "^", "-").Replace(rel), " -")
				writeProject(t, root, rel, projectName)
			}
			output, err := runUVBinary(t, uv, root, "workspace", "list", "--paths", "--project", root)
			if err != nil {
				t.Fatalf("uv workspace list for %q: %v: %s", pattern, err, output)
			}
			want := make([]string, 0)
			for _, line := range strings.Split(strings.TrimSuffix(string(output), "\n"), "\n") {
				if line != "" {
					rel, e := filepath.Rel(root, line)
					if e != nil {
						t.Fatal(e)
					}
					want = append(want, filepath.ToSlash(rel))
				}
			}
			ws, err := Discover(root, nil)
			if err != nil {
				t.Fatalf("Mono discovery for %q: %v", pattern, err)
			}
			got := make([]string, 0, len(ws.Members))
			for _, m := range ws.Members {
				got = append(got, m.RelPath)
			}
			sort.Strings(want)
			sort.Strings(got)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("uv and Mono members differ for %q: uv=%v mono=%v", pattern, want, got)
			}
		})
	}

	t.Run("exclude", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "pyproject.toml", "[tool.uv.workspace]\nmembers=[\"packages/*\"]\nexclude=[\"packages/beta\"]\n")
		writeProject(t, root, "packages/alpha", "alpha")
		writeProject(t, root, "packages/beta", "beta")
		expected, err := runUVBinary(t, uv, root, "workspace", "list", "--paths", "--project", root)
		if err != nil {
			t.Fatal(err)
		}
		ws, err := Discover(root, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(ws.Members) != 1 || !strings.Contains(expected, "packages/alpha") || strings.Contains(expected, "packages/beta") {
			t.Fatalf("exclude mismatch: uv=%q mono=%#v", expected, ws.Members)
		}
	})
	t.Run("malformed_glob", func(t *testing.T) {
		root := t.TempDir()
		writeFixture(t, root, "pyproject.toml", "[tool.uv.workspace]\nmembers=[\"packages/**alpha\"]\n")
		if _, err := Discover(root, nil); err == nil {
			t.Fatal("Mono accepted malformed ** pattern")
		}
		if _, err := runUVBinary(t, uv, root, "workspace", "list", "--project", root); err == nil {
			t.Fatal("uv accepted malformed ** pattern")
		}
	})

	for _, rootProject := range []bool{false, true} {
		name := "virtual_root"
		if rootProject {
			name = "root_project"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			rootTOML := "[tool.uv.workspace]\nmembers=[\"apps/*\", \"libs/*\"]\n"
			if rootProject {
				rootTOML = "[project]\nname='mono-root'\nversion='0.1.0'\n\n" + rootTOML
			}
			rootTOML += "\n[dependency-groups]\ndev=['ruff']\n"
			writeFixture(t, root, "pyproject.toml", rootTOML)
			writeFixture(t, root, "apps/agent/pyproject.toml", "[project]\nname='acme-agent'\nversion='0.1.0'\n\n[dependency-groups]\ndev=['ty', 'pytest']\n")
			writeProject(t, root, "libs/common", "acme-common")
			writeProject(t, root, "libs/extra", "unused-extra")
			services := []core.Service{{Name: "agent-api", Kind: "service", Archetype: "python", Path: "apps/agent"}, {Name: "shared-core", Kind: "package", Archetype: "python", Path: "libs/common"}}
			ws, err := Discover(root, services)
			if err != nil {
				t.Fatal(err)
			}
			if len(ws.Members) != 3 || len(ws.Configured) != 2 {
				t.Fatalf("unexpected discovered members: %#v", ws)
			}
			// Use uv's resolver to create the committed fixture lock once; product setup
			// below must leave its bytes untouched.
			if _, err := runUVBinary(t, uv, root, "lock", "--project", root); err != nil {
				t.Fatal(err)
			}
			lockBefore, err := os.ReadFile(ws.LockFile)
			if err != nil {
				t.Fatal(err)
			}
			cache := filepath.Join(t.TempDir(), "uv-cache")
			t.Setenv("UV_CACHE_DIR", cache)
			t.Setenv("UV_PYTHON_DOWNLOADS", "never")
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
			defer cancel()
			prepared, err := Prepare(ctx, ws)
			if err != nil {
				t.Fatal(err)
			}
			if prepared.Runtime.UVVersion == "" || prepared.Runtime.PythonVersion == "" || prepared.Runtime.Executable == "" {
				t.Fatalf("runtime incomplete: %#v", prepared.Runtime)
			}
			memberOutput, err := runUVBinary(t, uv, root, "run", "--project", root, "--no-sync", "--package", "acme-agent", "python", "-c", "import pytest, ty, ruff")
			if err != nil {
				t.Fatalf("root/member default-group tools were not installed: %v: %s", err, memberOutput)
			}
			lockAfter, err := os.ReadFile(ws.LockFile)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(lockBefore, lockAfter) {
				t.Fatal("locked setup modified uv.lock")
			}
			// A changed project requirement must make locked setup fail without changing
			// the lock, and a missing lock must fail without creating one.
			writeFixture(t, root, "apps/agent/pyproject.toml", "[project]\nname='acme-agent'\nversion='0.1.0'\ndependencies=['definitely-not-a-real-package==9999']\n")
			if _, err := Prepare(ctx, ws); err == nil {
				t.Fatal("stale lock unexpectedly passed locked setup")
			}
			unchanged, readErr := os.ReadFile(ws.LockFile)
			if readErr != nil || !reflect.DeepEqual(lockBefore, unchanged) {
				t.Fatal("stale setup changed lock")
			}
			if err := os.Remove(ws.LockFile); err != nil {
				t.Fatal(err)
			}
			if _, err := Prepare(ctx, ws); err == nil {
				t.Fatal("missing lock unexpectedly passed")
			}
			if _, err := os.Stat(ws.LockFile); !os.IsNotExist(err) {
				t.Fatal("missing-lock setup created a lock")
			}
		})
	}
}

func runUVBinary(t *testing.T, uv, dir string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(uv, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "UV_CACHE_DIR="+filepath.Join(t.TempDir(), "uv-cache"), "UV_PYTHON_DOWNLOADS=never")
	out, err := cmd.CombinedOutput()
	return string(out), err
}
func writeProject(t *testing.T, root, rel, name string) {
	t.Helper()
	writeFixture(t, root, filepath.ToSlash(filepath.Join(rel, "pyproject.toml")), "[project]\nname="+strconvQuote(name)+"\nversion='0.1.0'\n")
}
func strconvQuote(value string) string {
	return "\"" + strings.ReplaceAll(strings.ReplaceAll(value, "\\", "\\\\"), "\"", "\\\"") + "\""
}
