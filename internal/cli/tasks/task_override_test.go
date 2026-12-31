package tasks

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/scottcrooks/mono/internal/cli/core"
	"github.com/scottcrooks/mono/internal/cli/pythonworkspace"
)

func TestManagedTaskRunnerResolution(t *testing.T) {
	app := t.TempDir()
	if err := os.WriteFile(filepath.Join(app, "Makefile"), []byte("all:\n\t@true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := resolveTaskOverride(app, []string{"make", "lint"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 || got[1] != "--file" || got[3] != "lint" {
		t.Fatalf("resolved argv = %#v", got)
	}
	got, err = resolveTaskOverride(app, []string{"make", "-f", "Makefile", "lint"})
	if err != nil || !reflect.DeepEqual(got[1:2], []string{"--file"}) {
		t.Fatalf("explicit argv = %#v, err %v", got, err)
	}
	if _, err := resolveTaskOverride(app, []string{"make", "-C", "..", "lint"}); err == nil {
		t.Fatal("accepted directory-changing option")
	}
	if _, err := resolveTaskOverride(app, []string{"make", "lint"}); err != nil {
		t.Fatal(err)
	}
}

func TestManagedTaskRunnerRejectsParentRecipe(t *testing.T) {
	parent := t.TempDir()
	app := filepath.Join(parent, "app")
	if err := os.Mkdir(app, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parent, "Justfile"), []byte("lint:"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveTaskOverride(app, []string{"just", "lint"}); err == nil {
		t.Fatal("resolved parent recipe")
	}
}

func TestManagedTaskRunnerRejectsSymlinkEscape(t *testing.T) {
	parent := t.TempDir()
	app := filepath.Join(parent, "app")
	if err := os.Mkdir(app, 0700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(parent, "outside")
	if err := os.WriteFile(outside, []byte("lint:"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(app, "Justfile")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := resolveTaskOverride(app, []string{"just", "lint"}); err == nil {
		t.Fatal("accepted recipe symlink escape")
	}
}

func TestManagedTaskRunnerRejectsAbsoluteSelector(t *testing.T) {
	app := t.TempDir()
	if _, err := resolveTaskOverride(app, []string{"just", "--justfile", filepath.Join(app, "Justfile"), "lint"}); err == nil {
		t.Fatal("accepted absolute selector")
	}
}

func TestManagedTaskRunnerDeletionAfterPrepareNeverFallsBack(t *testing.T) {
	repo := t.TempDir()
	withWorkingDir(t, repo)
	app := filepath.Join(repo, "apps", "worker")
	mustWrite(t, filepath.Join(repo, "Justfile"), "lint:\n\t@echo ancestor\n")
	mustWrite(t, filepath.Join(app, "Justfile"), "lint:\n\t@echo app\n")
	bin := filepath.Join(repo, "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(repo, "runner.log")
	fallbackPath := filepath.Join(repo, "ancestor-fallback")
	justBin := filepath.Join(bin, "just")
	mustWrite(t, justBin, "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$RUNNER_LOG\"\nif [ \"$1\" = \"--justfile\" ]; then exit 2; fi\necho fallback > \"$FALLBACK_LOG\"\nexit 0\n")
	if err := os.Chmod(justBin, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("RUNNER_LOG", logPath)
	t.Setenv("FALLBACK_LOG", fallbackPath)
	cfg := &Config{Services: []Service{{Name: "worker", Path: "apps/worker", Archetype: "unknown", Overrides: core.TaskOverrides{"lint": {Command: []string{"just", "lint"}}}}}}
	prepared, err := PrepareTaskRun(cfg, TaskRequest{Task: TaskLint, Services: []string{"worker"}, ExactServices: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(app, "Justfile")); err != nil {
		t.Fatal(err)
	}
	results, runErr := RunPreparedTaskRun(prepared, TaskRunOptions{Concurrency: 1})
	if runErr == nil || len(results) != 1 || results[0].Status != TaskStatusFailed {
		t.Fatalf("deleted bound recipe result=%+v err=%v", results, runErr)
	}
	argv, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	canonicalApp, err := filepath.EvalSymlinks(app)
	if err != nil {
		t.Fatal(err)
	}
	want := "--justfile\n" + filepath.Join(canonicalApp, "Justfile") + "\n--working-directory\n" + canonicalApp + "\nlint\n"
	if string(argv) != want {
		t.Fatalf("runner argv after recipe deletion = %q, want %q", argv, want)
	}
	if _, err := os.Stat(fallbackPath); !os.IsNotExist(err) {
		t.Fatalf("ancestor fallback ran: %v", err)
	}
}

func TestResolveTaskRequestOverrideSupportsUnsupportedArchetype(t *testing.T) {
	app := t.TempDir()
	if err := os.WriteFile(filepath.Join(app, "lint.sh"), []byte("exit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := &Config{Services: []Service{{Name: "app", Path: app, Archetype: "mystery", Overrides: core.TaskOverrides{"lint": {Command: []string{"./lint.sh", "two words"}}}}}}
	got, err := resolveTaskRequest(cfg, TaskRequest{Task: TaskLint, Services: []string{"app"}, ExactServices: true})
	if err != nil {
		t.Fatal(err)
	}
	node := got.Nodes[0]
	if !node.Override || node.InvocationError != "" || node.Command != "./lint.sh" || !reflect.DeepEqual(node.CommandArgs, []string{"two words"}) {
		t.Fatalf("resolved node = %#v", node)
	}
}

func TestTaskOverrideSupportsDeployResolvableTask(t *testing.T) {
	cfg := &Config{Services: []Service{{Name: "app", Path: t.TempDir(), Archetype: "unknown", Overrides: core.TaskOverrides{"deploy": {Command: []string{"./deploy.sh"}}}}}}
	resolved, err := resolveTaskRequest(cfg, TaskRequest{Task: TaskDeploy, Services: []string{"app"}, ExactServices: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(resolved.Nodes) != 1 || !resolved.Nodes[0].Override {
		t.Fatalf("deploy override resolution = %+v", resolved)
	}
}

func TestTaskOverrideExecutesEachTimeWithoutCache(t *testing.T) {
	repo := t.TempDir()
	withWorkingDir(t, repo)
	if err := os.MkdirAll(filepath.Join(repo, ".cache", "mono"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".cache", "mono", "tasks"), []byte("deliberate cache I/O trap"), 0600); err != nil {
		t.Fatal(err)
	}
	app := filepath.Join(repo, "app")
	mustWrite(t, filepath.Join(app, "run.sh"), "echo run >> count.txt\nprintf '%s' \"$1\" > arg.txt\necho '# self changed' >> \"$0\"\n")
	cfg := &Config{Services: []Service{{Name: "app", Path: "app", Archetype: "unknown", Overrides: core.TaskOverrides{"lint": {Command: []string{"sh", "./run.sh", "two words"}}}}}}
	for i := 0; i < 2; i++ {
		prepared, err := PrepareTaskRun(cfg, TaskRequest{Task: TaskLint, Services: []string{"app"}, ExactServices: true})
		if err != nil {
			t.Fatal(err)
		}
		results, err := RunPreparedTaskRun(prepared, TaskRunOptions{Concurrency: 1})
		if err != nil {
			t.Fatalf("run %d: %v %#v", i, err, results)
		}
	}
	count, err := os.ReadFile(filepath.Join(app, "count.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(count), "run") != 2 {
		t.Fatalf("count = %q", count)
	}
	arg, err := os.ReadFile(filepath.Join(app, "arg.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(arg) != "two words" {
		t.Fatalf("arg = %q", arg)
	}
}

func TestManagedTaskRunnerExecutionArgvCwdAndEnvironment(t *testing.T) {
	repo := t.TempDir()
	withWorkingDir(t, repo)
	app := filepath.Join(repo, "apps", "worker")
	if err := os.MkdirAll(app, 0700); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(app, "Makefile"), "lint:\n\t@true\n")
	bin := filepath.Join(repo, "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	makeBin := filepath.Join(bin, "make")
	report := filepath.Join(repo, "runner.log")
	mustWrite(t, makeBin, "#!/bin/sh\nprintf '%s\\n' \"$PWD\" \"$@\" \"MAKEFILES=${MAKEFILES-unset}\" \"MAKEFLAGS=${MAKEFLAGS-unset}\" \"MFLAGS=${MFLAGS-unset}\" \"CI=${CI-unset}\" > \"$REPORT\"\n")
	if err := os.Chmod(makeBin, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REPORT", report)
	t.Setenv("CI", "explicit-ci")
	t.Setenv("MAKEFILES", "ambient.mk")
	t.Setenv("MAKEFLAGS", "-C /tmp")
	t.Setenv("MFLAGS", "-j9")
	cfg := &Config{Services: []Service{{Name: "worker", Path: "apps/worker", Archetype: "unknown", Overrides: core.TaskOverrides{"lint": {Command: []string{makeBin, "-f", "Makefile", "lint"}}}}}}
	prepared, err := PrepareTaskRun(cfg, TaskRequest{Task: TaskLint, Services: []string{"worker"}, ExactServices: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RunPreparedTaskRun(prepared, TaskRunOptions{Concurrency: 1}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(report)
	if err != nil {
		t.Fatal(err)
	}
	canonicalApp, err := filepath.EvalSymlinks(app)
	if err != nil {
		t.Fatal(err)
	}
	want := canonicalApp + "\n--file\n" + filepath.Join(canonicalApp, "Makefile") + "\nlint\nMAKEFILES=unset\nMAKEFLAGS=unset\nMFLAGS=unset\nCI=explicit-ci\n"
	if string(got) != want {
		t.Fatalf("runner transcript = %q, want %q", got, want)
	}
}

func TestPythonOverrideKeepsPreparedEnvironmentAndExactArgv(t *testing.T) {
	repo := t.TempDir()
	withWorkingDir(t, repo)
	app := filepath.Join(repo, "apps", "py")
	mustWrite(t, filepath.Join(app, "override.sh"), "printf '%s\\n' \"$UV_PROJECT_ENVIRONMENT\" \"$1\" > report.txt\n")
	svc := Service{Name: "py", Path: "apps/py", Kind: "service", Archetype: "python", Overrides: core.TaskOverrides{"lint": {Command: []string{"sh", "./override.sh", "space kept"}}}}
	cfg := &Config{Services: []Service{svc}}
	prepared, err := PrepareTaskRun(cfg, TaskRequest{Task: TaskLint, Services: []string{"py"}, ExactServices: true})
	if err != nil {
		t.Fatal(err)
	}
	ws := &pythonworkspace.Workspace{RootDir: repo, Configured: []pythonworkspace.Member{{ServiceName: "py", Dir: app, Project: pythonworkspace.Project{Name: "actual-package"}}}}
	results, err := RunPreparedTaskRun(prepared, TaskRunOptions{Concurrency: 1, PythonPrepared: &pythonworkspace.Prepared{Workspace: ws}})
	if err != nil {
		t.Fatalf("Python override failed: %v %#v", err, results)
	}
	report, err := os.ReadFile(filepath.Join(app, "report.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(report) != filepath.Join(repo, ".venv")+"\nspace kept\n" {
		t.Fatalf("prepared environment/argv transcript = %q", report)
	}
}

func TestDefaultCommandLogShowsSplitEffectiveArgv(t *testing.T) {
	repo := t.TempDir()
	withWorkingDir(t, repo)
	mustWrite(t, filepath.Join(repo, "app", "go.mod"), "module example.test/app\n\ngo 1.24\n")
	mustWrite(t, filepath.Join(repo, "app", "app.go"), "package app\n")
	cfg := &Config{Services: []Service{{Name: "app", Path: "app", Kind: "service", Archetype: "go"}}}
	prepared, err := PrepareTaskRun(cfg, TaskRequest{Task: TaskBuild, Services: []string{"app"}, ExactServices: true})
	if err != nil {
		t.Fatal(err)
	}
	stdout, _ := captureStreams(t, func() {
		if _, err := RunPreparedTaskRun(prepared, TaskRunOptions{Concurrency: 1}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(stdout, `command "go" "build" "./..." cwd app`) {
		t.Fatalf("default argv display = %q", stdout)
	}
}

func TestFormatNoFilesSkipPrecedesMissingManagedRecipe(t *testing.T) {
	svc := Service{Name: "app", Path: t.TempDir(), Archetype: "unknown", Overrides: core.TaskOverrides{"format": {Command: []string{"just", "format"}}}}
	invocation := ResolveTaskInvocationWithFileTargets(svc, TaskFormat, false, nil, true)
	if !invocation.Supported || invocation.Error != "" || invocation.SkipReason != "no changed files" {
		t.Fatalf("format preview = %+v", invocation)
	}
}
