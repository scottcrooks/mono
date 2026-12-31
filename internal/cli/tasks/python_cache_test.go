package tasks

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scottcrooks/mono/internal/cli/pythonworkspace"
)

func TestPythonCacheWorkspaceSources(t *testing.T) {
	root := t.TempDir()
	write := func(name, contents string) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("pyproject.toml", "[tool.uv.workspace]\nmembers=['apps/*']\n")
	write("uv.lock", "lock-a")
	write("apps/agent/pyproject.toml", "[project]\nname='Acme Agent'\n")
	write("apps/agent/main.py", "VALUE = 1\n")
	write("libs/unconfigured/pyproject.toml", "[project]\nname='unused'\n")
	write("libs/unconfigured/main.py", "VALUE = 2\n")
	write("apps/agent/.venv/bin/generated.py", "generated")
	ws := &pythonworkspace.Workspace{RootDir: root, RootManifest: filepath.Join(root, "pyproject.toml"), LockFile: filepath.Join(root, "uv.lock"), Members: []pythonworkspace.Member{
		{Dir: filepath.Join(root, "apps/agent"), RelPath: "apps/agent", Manifest: filepath.Join(root, "apps/agent/pyproject.toml"), Project: pythonworkspace.Project{Name: "Acme Agent", NormalizedName: "acme-agent"}},
		{Dir: filepath.Join(root, "libs/unconfigured"), RelPath: "libs/unconfigured", Manifest: filepath.Join(root, "libs/unconfigured/pyproject.toml"), Project: pythonworkspace.Project{Name: "unused", NormalizedName: "unused"}},
	}}
	svc := Service{Name: "agent", Path: "apps/agent", Archetype: "python", Kind: "service"}
	runtime := pythonworkspace.Runtime{UVVersion: "0.14.0", PythonVersion: "3.12", Implementation: "cpython", CacheTag: "cpython-312", Executable: filepath.Join(root, ".venv/bin/python"), Platform: "Darwin", Machine: "arm64"}
	key, source, err := buildPythonTaskCacheKey(svc, TaskLint, []string{"uv", "run", "--package", "Acme Agent", "python", "-m", "ruff", "check", "."}, []string{"PYTHONPATH="}, ws, runtime)
	if err != nil {
		t.Fatal(err)
	}
	key2, source2, err := buildPythonTaskCacheKey(svc, TaskLint, []string{"uv", "run", "--package", "Acme Agent", "python", "-m", "ruff", "check", "."}, []string{"PYTHONPATH="}, ws, runtime)
	if err != nil {
		t.Fatal(err)
	}
	if key != key2 || source != source2 {
		t.Fatal("stable Python input did not produce stable identity")
	}
	write("apps/agent/.venv/bin/generated.py", "different generated content")
	keyExcluded, _, err := buildPythonTaskCacheKey(svc, TaskLint, []string{"uv", "run", "--package", "Acme Agent", "python", "-m", "ruff", "check", "."}, []string{"PYTHONPATH="}, ws, runtime)
	if err != nil {
		t.Fatal(err)
	}
	if keyExcluded != key {
		t.Fatal(".venv artifact changed Python identity")
	}
	write("libs/unconfigured/main.py", "VALUE = 3\n")
	key3, source3, err := buildPythonTaskCacheKey(svc, TaskLint, []string{"uv", "run", "--package", "Acme Agent", "python", "-m", "ruff", "check", "."}, []string{"PYTHONPATH="}, ws, runtime)
	if err != nil {
		t.Fatal(err)
	}
	if key3 == key || source3 == source {
		t.Fatalf("unconfigured member source edit did not invalidate Python identity: key %s -> %s, source %s -> %s", key, key3, source, source3)
	}
}

func TestPythonExecutorRunsAndCachesFivePhases(t *testing.T) {
	root := t.TempDir()
	log := filepath.Join(t.TempDir(), "uv.log")
	fakeBin := t.TempDir()
	fakeUV := filepath.Join(fakeBin, "uv")
	script := "#!/bin/sh\nprintf 'cwd=%s\\n' \"$PWD\" >> \"$PY_UV_LOG\"\nfor arg in \"$@\"; do printf 'arg=%s\\n' \"$arg\" >> \"$PY_UV_LOG\"; done\ncase \" $* \" in *' --fix '*) printf 'fixed\\n' > main.py ;; *' ruff format '*) printf 'formatted\\n' > main.py ;; esac\nprintf -- '---\\n' >> \"$PY_UV_LOG\"\n"
	if err := os.WriteFile(fakeUV, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("PY_UV_LOG", log)
	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWD) })
	for name, contents := range map[string]string{"pyproject.toml": "[tool.uv.workspace]\nmembers=['apps/*']\n", "uv.lock": "lock", "apps/agent/pyproject.toml": "[project]\nname='actual-project'\n", "apps/agent/main.py": "pass\n"} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	svc := Service{Name: "agent-api", Kind: "service", Archetype: "python", Path: "apps/agent"}
	cfg := &Config{Services: []Service{svc}}
	ws := &pythonworkspace.Workspace{RootDir: root, RootManifest: filepath.Join(root, "pyproject.toml"), LockFile: filepath.Join(root, "uv.lock"), Members: []pythonworkspace.Member{{ServiceName: svc.Name, Kind: svc.Kind, Configured: true, Dir: filepath.Join(root, "apps/agent"), RelPath: "apps/agent", Manifest: filepath.Join(root, "apps/agent/pyproject.toml"), Project: pythonworkspace.Project{Name: "actual-project", NormalizedName: "actual-project"}}}, Configured: []pythonworkspace.Member{{ServiceName: svc.Name, Kind: svc.Kind, Configured: true, Dir: filepath.Join(root, "apps/agent"), RelPath: "apps/agent", Manifest: filepath.Join(root, "apps/agent/pyproject.toml"), Project: pythonworkspace.Project{Name: "actual-project", NormalizedName: "actual-project"}}}}
	preparedPython := &pythonworkspace.Prepared{Workspace: ws, Runtime: pythonworkspace.Runtime{UVVersion: "uv-test", PythonVersion: "py-test", Implementation: "cpython", CacheTag: "cache", Executable: filepath.Join(root, ".venv/bin/python"), Platform: "Darwin", Machine: "arm64"}}
	for _, task := range []TaskName{TaskFix, TaskFormat, TaskLint, TaskTypecheck, TaskTest} {
		run, err := PrepareTaskRun(cfg, TaskRequest{Task: task, Services: []string{svc.Name}, ExactServices: true})
		if err != nil {
			t.Fatal(err)
		}
		first, err := RunPreparedTaskRun(run, TaskRunOptions{PythonPrepared: preparedPython, NoCache: true})
		if err != nil || len(first) != 1 || first[0].Status != TaskStatusSucceeded {
			t.Fatalf("%s first run: %#v, %v", task, first, err)
		}
	}
	content, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	canonicalMember, _ := filepath.EvalSymlinks(filepath.Join(root, "apps/agent"))
	for _, required := range []string{"cwd=" + canonicalMember, "arg=--package", "arg=actual-project", "arg=ruff", "arg=ty", "arg=pytest", "arg=--no-sync"} {
		if !strings.Contains(string(content), required) {
			t.Fatalf("fake uv log lacks %q: %s", required, content)
		}
	}
	// A successful stable lint is cached; --no-cache always launches.
	run, _ := PrepareTaskRun(cfg, TaskRequest{Task: TaskLint, Services: []string{svc.Name}, ExactServices: true})
	if _, err := RunPreparedTaskRun(run, TaskRunOptions{PythonPrepared: preparedPython}); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(log)
	results, err := RunPreparedTaskRun(run, TaskRunOptions{PythonPrepared: preparedPython})
	if err != nil || len(results) != 1 || !results[0].Cached {
		t.Fatalf("warm lint: %#v, %v", results, err)
	}
	after, _ := os.ReadFile(log)
	if string(before) != string(after) {
		t.Fatal("warm Python phase launched uv")
	}
	if _, err := RunPreparedTaskRun(run, TaskRunOptions{PythonPrepared: preparedPython, NoCache: true}); err != nil {
		t.Fatal(err)
	}
	final, _ := os.ReadFile(log)
	if len(final) <= len(after) {
		t.Fatal("--no-cache did not launch Python phase")
	}
	fixRun, _ := PrepareTaskRun(cfg, TaskRequest{Task: TaskFix, Services: []string{svc.Name}, ExactServices: true})
	if err := os.WriteFile(filepath.Join(root, "apps/agent/main.py"), []byte("preimage\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fixBefore, _ := os.ReadFile(log)
	if _, err := RunPreparedTaskRun(fixRun, TaskRunOptions{PythonPrepared: preparedPython}); err != nil {
		t.Fatal(err)
	}
	fixAfter, _ := os.ReadFile(log)
	if len(fixAfter) <= len(fixBefore) {
		t.Fatal("fix mutation was incorrectly cached against its preimage")
	}
	if err := os.WriteFile(filepath.Join(root, "apps/agent/main.py"), []byte("preimage\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := RunPreparedTaskRun(fixRun, TaskRunOptions{PythonPrepared: preparedPython}); err != nil {
		t.Fatal(err)
	}
	replayed, _ := os.ReadFile(log)
	if len(replayed) <= len(fixAfter) {
		t.Fatal("restored fix preimage did not execute again")
	}
	if _, err := RunPreparedTaskRun(fixRun, TaskRunOptions{PythonPrepared: preparedPython}); err != nil {
		t.Fatal(err)
	}
	stable, _ := os.ReadFile(log)
	if len(stable) <= len(replayed) {
		t.Fatal("stable no-op fix did not execute to establish cache")
	}
	results, err = RunPreparedTaskRun(fixRun, TaskRunOptions{PythonPrepared: preparedPython})
	if err != nil || len(results) != 1 || !results[0].Cached {
		t.Fatalf("stable fix warm hit: %#v, %v", results, err)
	}
	finalFix, _ := os.ReadFile(log)
	if string(finalFix) != string(stable) {
		t.Fatal("stable fix warm hit launched uv")
	}
	formatRun, _ := PrepareTaskRun(cfg, TaskRequest{Task: TaskFormat, Services: []string{svc.Name}, ExactServices: true})
	if err := os.WriteFile(filepath.Join(root, "apps/agent/main.py"), []byte("format preimage\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	formatBefore, _ := os.ReadFile(log)
	if _, err := RunPreparedTaskRun(formatRun, TaskRunOptions{PythonPrepared: preparedPython}); err != nil {
		t.Fatal(err)
	}
	formatAfter, _ := os.ReadFile(log)
	if len(formatAfter) <= len(formatBefore) {
		t.Fatal("format mutation was incorrectly cached against its preimage")
	}
	if err := os.WriteFile(filepath.Join(root, "apps/agent/main.py"), []byte("format preimage\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := RunPreparedTaskRun(formatRun, TaskRunOptions{PythonPrepared: preparedPython}); err != nil {
		t.Fatal(err)
	}
	formatReplay, _ := os.ReadFile(log)
	if len(formatReplay) <= len(formatAfter) {
		t.Fatal("restored format preimage did not execute again")
	}
	if _, err := RunPreparedTaskRun(formatRun, TaskRunOptions{PythonPrepared: preparedPython}); err != nil {
		t.Fatal(err)
	}
	formatStable, _ := os.ReadFile(log)
	if len(formatStable) <= len(formatReplay) {
		t.Fatal("stable no-op format did not execute to establish cache")
	}
	formatResults, err := RunPreparedTaskRun(formatRun, TaskRunOptions{PythonPrepared: preparedPython})
	if err != nil || len(formatResults) != 1 || !formatResults[0].Cached {
		t.Fatalf("stable format warm hit: %#v, %v", formatResults, err)
	}
	finalFormat, _ := os.ReadFile(log)
	if string(finalFormat) != string(formatStable) {
		t.Fatal("stable format warm hit launched uv")
	}
}

func TestPythonCacheStructuredArgumentsAndRuntime(t *testing.T) {
	root := t.TempDir()
	for name, contents := range map[string]string{"pyproject.toml": "[tool.uv.workspace]\nmembers=['member']\n", "uv.lock": "lock", "member/pyproject.toml": "[project]\nname='pkg'\n", "member/main.py": "pass\n"} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ws := &pythonworkspace.Workspace{RootDir: root, RootManifest: filepath.Join(root, "pyproject.toml"), LockFile: filepath.Join(root, "uv.lock"), Members: []pythonworkspace.Member{{Dir: filepath.Join(root, "member"), RelPath: "member", Manifest: filepath.Join(root, "member/pyproject.toml"), Project: pythonworkspace.Project{Name: "pkg", NormalizedName: "pkg"}}}}
	svc := Service{Name: "svc", Path: "member", Archetype: "python"}
	runtime := pythonworkspace.Runtime{UVVersion: "uv1", PythonVersion: "py1", Implementation: "cpy", CacheTag: "tag", Executable: "/venv/bin/python", Platform: "os", Machine: "arch"}
	a := []string{"uv", "run", "--package", "pkg", "python", "-m", "ruff", "format", "--", "a b.py", "-leading.py"}
	base, _, err := buildPythonTaskCacheKey(svc, TaskFormat, a, []string{"PYTEST_ADDOPTS="}, ws, runtime)
	if err != nil {
		t.Fatal(err)
	}
	reordered := append([]string(nil), a...)
	reordered[len(reordered)-1], reordered[len(reordered)-2] = reordered[len(reordered)-2], reordered[len(reordered)-1]
	other, _, err := buildPythonTaskCacheKey(svc, TaskFormat, reordered, []string{"PYTEST_ADDOPTS="}, ws, runtime)
	if err != nil {
		t.Fatal(err)
	}
	if base == other {
		t.Fatal("ordered argv did not affect cache key")
	}
	runtime.UVVersion = "uv2"
	other, _, err = buildPythonTaskCacheKey(svc, TaskFormat, a, []string{"PYTEST_ADDOPTS="}, ws, runtime)
	if err != nil {
		t.Fatal(err)
	}
	if base == other {
		t.Fatal("runtime identity did not affect cache key")
	}
}

func TestPythonCacheOptionalEnvironmentAndInputErrors(t *testing.T) {
	root := t.TempDir()
	for name, contents := range map[string]string{"pyproject.toml": "[tool.uv.workspace]\nmembers=['member']\n", "uv.lock": "lock", "member/pyproject.toml": "[project]\nname='pkg'\n", "member/main.py": "pass\n"} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ws := &pythonworkspace.Workspace{RootDir: root, RootManifest: filepath.Join(root, "pyproject.toml"), LockFile: filepath.Join(root, "uv.lock"), Members: []pythonworkspace.Member{{Dir: filepath.Join(root, "member"), RelPath: "member", Manifest: filepath.Join(root, "member/pyproject.toml"), Project: pythonworkspace.Project{Name: "pkg", NormalizedName: "pkg"}}}}
	svc := Service{Name: "svc", Path: "member", Archetype: "python"}
	runtime := pythonworkspace.Runtime{UVVersion: "uv", PythonVersion: "py", Implementation: "cpy", CacheTag: "tag", Executable: "/venv/python", Platform: "os", Machine: "arch"}
	argv := []string{"uv", "run", "--package", "pkg", "python", "-m", "pytest", "."}
	key := func(env []string) string {
		t.Helper()
		got, _, err := buildPythonTaskCacheKey(svc, TaskTest, argv, env, ws, runtime)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	unset := key(nil)
	empty := key([]string{"PYTEST_ADDOPTS="})
	value := key([]string{"PYTEST_ADDOPTS=-q"})
	if unset == empty || empty == value || unset == value {
		t.Fatal("unset, empty, and valued Python environment states must differ")
	}
	optionalAbsent := key(nil)
	if err := os.WriteFile(filepath.Join(root, "ruff.toml"), []byte("line-length=99\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	optionalPresent := key(nil)
	if optionalAbsent == optionalPresent {
		t.Fatal("optional config presence/content did not invalidate key")
	}

	priorOpen := openPythonCacheInput
	openPythonCacheInput = func(string) (*os.File, error) { return nil, os.ErrPermission }
	defer func() { openPythonCacheInput = priorOpen }()
	if _, _, err := buildPythonTaskCacheKey(svc, TaskTest, argv, nil, ws, runtime); err == nil {
		t.Fatal("unreadable required inputs produced a usable key")
	}
}

func TestPythonCacheContainedLinksAndCycles(t *testing.T) {
	root := t.TempDir()
	for name, contents := range map[string]string{"pyproject.toml": "[tool.uv.workspace]\nmembers=['member']\n", "uv.lock": "lock", "member/pyproject.toml": "[project]\nname='pkg'\n", "member/main.py": "pass\n", "member/shared.py": "one\n"} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("shared.py", filepath.Join(root, "member", "alias.py")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink("cycle", filepath.Join(root, "member", "cycle")); err != nil {
		t.Fatal(err)
	}
	ws := &pythonworkspace.Workspace{RootDir: root, RootManifest: filepath.Join(root, "pyproject.toml"), LockFile: filepath.Join(root, "uv.lock"), Members: []pythonworkspace.Member{{Dir: filepath.Join(root, "member"), RelPath: "member", Manifest: filepath.Join(root, "member/pyproject.toml"), Project: pythonworkspace.Project{Name: "pkg", NormalizedName: "pkg"}}}}
	before, err := pythonWorkspaceSourceDigest(ws)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "member", "shared.py"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	after, err := pythonWorkspaceSourceDigest(ws)
	if err != nil {
		t.Fatal(err)
	}
	if before == after {
		t.Fatal("contained link target edit did not change input fingerprint")
	}
}

func TestPythonCacheHashesFilenamesContainingSymlinkMarkerText(t *testing.T) {
	root := t.TempDir()
	for name, contents := range map[string]string{"pyproject.toml": "[tool.uv.workspace]\nmembers=['member']\n", "uv.lock": "lock", "member/pyproject.toml": "[project]\nname='pkg'\n", "member/main -> target.py": "first\n"} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ws := &pythonworkspace.Workspace{RootDir: root, RootManifest: filepath.Join(root, "pyproject.toml"), LockFile: filepath.Join(root, "uv.lock"), Members: []pythonworkspace.Member{{Dir: filepath.Join(root, "member"), RelPath: "member", Manifest: filepath.Join(root, "member/pyproject.toml"), Project: pythonworkspace.Project{Name: "pkg", NormalizedName: "pkg"}}}}
	before, err := pythonWorkspaceSourceDigest(ws)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "member", "main -> target.py"), []byte("second\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	after, err := pythonWorkspaceSourceDigest(ws)
	if err != nil {
		t.Fatal(err)
	}
	if before == after {
		t.Fatal("editing a regular source whose name contains ' -> ' did not change the fingerprint")
	}
}

func TestPythonPhaseArgs(t *testing.T) {
	got := pythonPhaseArgs(TaskFormat, "project", []string{"-leading.py", "space name.py"})
	want := []string{"run", "--project", ".", "--no-sync", "--package", "project", "python", "-m", "ruff", "format", "--", "-leading.py", "space name.py"}
	if len(got) != len(want) {
		t.Fatalf("args = %#v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("args = %#v, want %#v", got, want)
		}
	}
}

func TestPythonFormatTargetsPreserveNamesAndFilterUnsafeFiles(t *testing.T) {
	root := t.TempDir()
	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWD) })
	serviceRoot := filepath.Join(root, "apps", "agent")
	for _, rel := range []string{"space name.py", "-leading.py", "sibling.py", "apps/agent/foo.py"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(serviceRoot, rel)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(serviceRoot, rel), []byte("pass\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(root, "apps", "agent-next"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "apps", "agent-next", "other.py"), []byte("pass\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	svc := Service{Name: "agent", Path: filepath.Join("apps", "agent"), Archetype: "python"}
	got := formatTargetsForService(svc, []string{"space name.py", "-leading.py", "deleted.py", "readme.md", "../agent-next/other.py", "apps/agent/foo.py"})
	if strings.Join(got, "|") != "-leading.py|apps/agent/foo.py|space name.py" {
		t.Fatalf("format targets = %#v", got)
	}
	// A deleted member-relative path that starts with the service path must not
	// be reinterpreted as repository-relative and redirected to an existing root
	// file with the stripped name.
	if err := os.Remove(filepath.Join(serviceRoot, "apps", "agent", "foo.py")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(serviceRoot, "foo.py"), []byte("pass\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := formatTargetsForService(svc, []string{"apps/agent/foo.py"}); len(got) != 0 {
		t.Fatalf("deleted nested member-relative path selected a different existing file: %#v", got)
	}
}
