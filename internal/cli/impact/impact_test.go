package impact

import (
	"os"
	"path/filepath"

	"github.com/scottcrooks/mono/internal/cli/pythonworkspace"
	"reflect"
	"strings"
	"testing"

	"github.com/scottcrooks/mono/internal/cli/core"
	"github.com/scottcrooks/mono/internal/cli/selection"
	"github.com/scottcrooks/mono/internal/cli/tasks"
)

func TestMapFilesToChangedServices(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		Services: []Service{
			{Name: "app-a", Path: "apps/a"},
			{Name: "app-ab", Path: "apps/ab"},
			{Name: "shared", Path: "libs/shared"},
		},
	}
	files := []string{
		"README.md",
		"apps/a/main.go",
		"apps/ab/main.go",
		"libs/shared/util.go",
	}

	got := mapFilesToChangedServices(cfg, files)
	want := []string{"app-a", "app-ab", "shared"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("mapFilesToChangedServices mismatch: got %v, want %v", got, want)
	}
}

func TestComputeImpactedClosure(t *testing.T) {
	t.Parallel()

	reverse := map[string][]string{
		"lib": []string{"api"},
		"api": []string{"web"},
		"web": nil,
	}

	got := computeImpactedClosure([]string{"lib"}, reverse)
	want := []string{"api", "lib", "web"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("computeImpactedClosure mismatch: got %v, want %v", got, want)
	}
}

func TestComputeExplainChains(t *testing.T) {
	t.Parallel()

	reverse := map[string][]string{
		"lib":  []string{"api"},
		"util": []string{"api"},
		"api":  []string{"web"},
		"web":  nil,
	}

	got := computeExplainChains([]string{"lib", "util"}, reverse)
	if !reflect.DeepEqual(got["api"], []string{"lib -> api", "util -> api"}) {
		t.Fatalf("unexpected api chains: %v", got["api"])
	}
	if !reflect.DeepEqual(got["web"], []string{"lib -> api -> web", "util -> api -> web"}) {
		t.Fatalf("unexpected web chains: %v", got["web"])
	}
}

func TestChangedFilesUsesMergeBaseDiff(t *testing.T) {
	repo := initImpactRepoWithFeatureChange(t)
	withWorkingDir(t, repo)

	got, err := changedFiles("main")
	if err != nil {
		t.Fatalf("changedFiles returned error: %v", err)
	}
	if len(got) != 1 || got[0] != "libs/lib/lib.go" {
		t.Fatalf("unexpected changed files: %v", got)
	}
}

func TestChangedFilesIncludesWorkingTreeTrackedDiffs(t *testing.T) {
	repo := initImpactRepoWithFeatureChange(t)
	withWorkingDir(t, repo)

	writeFile(t, repo, filepath.Join("apps", "api", "api.go"), "package api\n\n// local change\n")

	got, err := changedFiles("main")
	if err != nil {
		t.Fatalf("changedFiles returned error: %v", err)
	}
	want := []string{"apps/api/api.go", "libs/lib/lib.go"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected changed files: got %v, want %v", got, want)
	}
}

func TestChangedFilesIncludesUntrackedFiles(t *testing.T) {
	repo := initImpactRepoWithFeatureChange(t)
	withWorkingDir(t, repo)

	writeFile(t, repo, filepath.Join("apps", "web", "new_local_file.txt"), "new file\n")

	got, err := changedFiles("main")
	if err != nil {
		t.Fatalf("changedFiles returned error: %v", err)
	}
	want := []string{"apps/web/new_local_file.txt", "libs/lib/lib.go"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected changed files: got %v, want %v", got, want)
	}
}

func TestChangedFilesPreservesGitPathBytes(t *testing.T) {
	repo := initImpactRepoWithFeatureChange(t)
	withWorkingDir(t, repo)
	wantPaths := []string{"apps/api/ends with space .py", "apps/api/line\nbreak.py", "apps/api/name -> target.py"}
	for _, name := range wantPaths {
		writeFile(t, repo, name, "pass\n")
	}
	got, err := changedFiles("local")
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

func TestChangedFilesExcludesRootTimingArtifacts(t *testing.T) {
	repo := initImpactRepoWithFeatureChange(t)
	withWorkingDir(t, repo)
	// The fixture's feature commit is the only pre-existing change. Generated
	// timing state must not add an impacted service or format target.
	for _, name := range []string{".mono", ".mono.lock", ".mono.tmp-test"} {
		writeFile(t, repo, name, "generated\n")
	}
	got, err := changedFiles("main")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"libs/lib/lib.go"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("timing artifacts leaked into changed files: got %v want %v", got, want)
	}
}

func TestChangedFilesFallsBackToLocalTrackedAndUntrackedDiffs(t *testing.T) {
	repo := initImpactRepoWithFeatureChange(t)
	detachHeadWithoutBaseRefs(t, repo)
	withWorkingDir(t, repo)

	writeFile(t, repo, filepath.Join("apps", "api", "api.go"), "package api\n\n// unstaged local change\n")
	writeFile(t, repo, filepath.Join("apps", "web", "web.go"), "package web\n\n// staged local change\n")
	gitRun(t, repo, "add", "apps/web/web.go")
	writeFile(t, repo, filepath.Join("apps", "web", "new_local_file.txt"), "new file\n")

	got, err := changedFiles(localDiffBaseRef)
	if err != nil {
		t.Fatalf("changedFiles returned error: %v", err)
	}
	want := []string{"apps/api/api.go", "apps/web/new_local_file.txt", "apps/web/web.go"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected changed files: got %v, want %v", got, want)
	}
}

func TestBuildImpactReport(t *testing.T) {
	repo := initImpactRepoWithFeatureChange(t)
	withWorkingDir(t, repo)

	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("loadConfig returned error: %v", err)
	}

	report, err := BuildImpactReport(cfg, "main", true)
	if err != nil {
		t.Fatalf("buildImpactReport returned error: %v", err)
	}

	if !reflect.DeepEqual(report.Changed, []string{"lib"}) {
		t.Fatalf("unexpected changed services: %v", report.Changed)
	}
	if !reflect.DeepEqual(report.Impacted, []string{"api", "lib", "web"}) {
		t.Fatalf("unexpected impacted services: %v", report.Impacted)
	}
	if chains := report.Explain["web"]; !reflect.DeepEqual(chains, []string{"lib -> api -> web"}) {
		t.Fatalf("unexpected explain chains for web: %v", chains)
	}
}

func TestBuildImpactReportFallsBackToLocalDiffWhenBaseBranchMissing(t *testing.T) {
	repo := initImpactRepoWithFeatureChange(t)
	detachHeadWithoutBaseRefs(t, repo)
	withWorkingDir(t, repo)

	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("loadConfig returned error: %v", err)
	}

	writeFile(t, repo, filepath.Join("apps", "api", "api.go"), "package api\n\n// staged local change\n")
	gitRun(t, repo, "add", "apps/api/api.go")
	writeFile(t, repo, filepath.Join("apps", "web", "web.go"), "package web\n\n// unstaged local change\n")
	writeFile(t, repo, filepath.Join("libs", "lib", "new_local_file.txt"), "new file\n")

	report, err := BuildImpactReport(cfg, "", true)
	if err != nil {
		t.Fatalf("buildImpactReport returned error: %v", err)
	}

	if report.BaseRef != localDiffBaseRef {
		t.Fatalf("expected fallback base ref %q, got %q", localDiffBaseRef, report.BaseRef)
	}
	if !reflect.DeepEqual(report.Changed, []string{"api", "lib", "web"}) {
		t.Fatalf("unexpected changed services: %v", report.Changed)
	}
	if !reflect.DeepEqual(report.Impacted, []string{"api", "lib", "web"}) {
		t.Fatalf("unexpected impacted services: %v", report.Impacted)
	}
	if chains := report.Explain["api"]; !reflect.DeepEqual(chains, []string{"api", "lib -> api"}) {
		t.Fatalf("unexpected explain chains for api: %v", chains)
	}
}

func TestBuildCheckTaskPreview(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		Services: []Service{
			{Name: "lib", Kind: "package", Archetype: "go"},
			{Name: "api", Kind: "service", Archetype: "go"},
		},
	}

	rows := BuildCheckTaskPreview(cfg, []string{"lib", "api"})
	if len(rows) != 2 {
		t.Fatalf("expected 2 rows, got %d", len(rows))
	}

	if rows[0].Service != "api" || strings.Join(rows[0].Present, ",") != "fix,format,lint,typecheck,test" {
		t.Fatalf("unexpected first row: %+v", rows[0])
	}
	if len(rows[0].Missing) != 0 {
		t.Fatalf("expected no missing tasks for api: %+v", rows[0])
	}
	if rows[1].Service != "lib" || strings.Join(rows[1].Missing, ",") != "typecheck" {
		t.Fatalf("unexpected second row: %+v", rows[1])
	}
	if len(rows[0].Invocations) == 0 || rows[0].Invocations[0].Source != "archetype default" || !reflect.DeepEqual(rows[0].Invocations[0].Argv, []string{"go", "fix", "./..."}) || rows[0].Invocations[0].Cwd != "" {
		t.Fatalf("effective default invocation missing from preview: %+v", rows[0].Invocations)
	}
}

func TestBuildCheckTaskPreviewUsesFileTargetsForPythonFormat(t *testing.T) {
	repo := t.TempDir()
	withWorkingDir(t, repo)
	writeFile(t, repo, "apps/default/pyproject.toml", "[project]\nname='default-app'\n")
	writeFile(t, repo, "apps/default/main.py", "pass\n")
	writeFile(t, repo, "apps/override/pyproject.toml", "[project]\nname='override-app'\n")
	cfg := &Config{Services: []Service{
		{Name: "default", Path: "apps/default", Kind: "service", Archetype: "python"},
		{Name: "override", Path: "apps/override", Kind: "service", Archetype: "python", Overrides: core.TaskOverrides{"format": {Command: []string{"sh", "./format.sh"}}}},
	}}
	rows := BuildCheckTaskPreviewWithFileTargets(cfg, []string{"default", "override"}, map[string][]string{"default": {"main.py"}}, true)
	if len(rows) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
	if !reflect.DeepEqual(rows[0].Invocations[1].Argv, []string{"uv", "run", "--project", ".", "--no-sync", "--package", "default-app", "python", "-m", "ruff", "format", "--", "main.py"}) {
		t.Fatalf("default format argv = %+v", rows[0].Invocations[1])
	}
	if !reflect.DeepEqual(rows[1].Skipped, []string{"format"}) {
		t.Fatalf("override app without changed files not skipped: %+v", rows[1])
	}
	var overrideFormat *tasks.TaskInvocation
	for i := range rows[1].Invocations {
		if rows[1].Invocations[i].Task == tasks.TaskFormat {
			overrideFormat = &rows[1].Invocations[i]
		}
	}
	if overrideFormat == nil || overrideFormat.SkipReason != "no changed files" || !reflect.DeepEqual(overrideFormat.Argv, []string{"sh", "./format.sh"}) {
		t.Fatalf("override format preview = %+v", overrideFormat)
	}
}

func TestBuildPendingCheckPlan(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		Services: []Service{
			{Name: "lib", Kind: "package", Archetype: "go"},
			{Name: "api", Kind: "service", Archetype: "go"},
		},
	}

	plan := BuildPendingCheckPlan(cfg, []string{"lib", "api"})
	if !reflect.DeepEqual(plan.ImpactedServices, []string{"lib", "api"}) {
		t.Fatalf("unexpected impacted services: %v", plan.ImpactedServices)
	}

	if len(plan.Phases) != 5 {
		t.Fatalf("expected 5 phases, got %d", len(plan.Phases))
	}
	if plan.Phases[0].Task != TaskFix || !reflect.DeepEqual(plan.Phases[0].Services, []string{"api", "lib"}) {
		t.Fatalf("unexpected fix phase: %+v", plan.Phases[0])
	}
	if plan.Phases[1].Task != TaskFormat || !reflect.DeepEqual(plan.Phases[1].Services, []string{"api", "lib"}) {
		t.Fatalf("unexpected format phase: %+v", plan.Phases[1])
	}
	if plan.Phases[2].Task != TaskLint || !reflect.DeepEqual(plan.Phases[2].Services, []string{"api", "lib"}) {
		t.Fatalf("unexpected lint phase: %+v", plan.Phases[2])
	}
	if plan.Phases[3].Task != TaskTypecheck || !reflect.DeepEqual(plan.Phases[3].Services, []string{"api"}) {
		t.Fatalf("unexpected typecheck phase: %+v", plan.Phases[3])
	}
	if plan.Phases[4].Task != TaskTest || !reflect.DeepEqual(plan.Phases[4].Services, []string{"api", "lib"}) {
		t.Fatalf("unexpected test phase: %+v", plan.Phases[4])
	}
}

func TestBuildPendingCheckPlanSelectsOnlyGoTargetsForFix(t *testing.T) {
	t.Parallel()

	cfg := &Config{Services: []Service{
		{Name: "api", Kind: "service", Archetype: "go"},
		{Name: "web", Kind: "service", Archetype: "react"},
	}}

	plan := BuildPendingCheckPlan(cfg, []string{"web", "api"})
	if !reflect.DeepEqual(plan.Phases[0], CheckTaskPhase{Task: TaskFix, Services: []string{"api"}}) {
		t.Fatalf("unexpected mixed-archetype fix phase: %+v", plan.Phases[0])
	}
	if !reflect.DeepEqual(plan.Phases[1].Services, []string{"api", "web"}) {
		t.Fatalf("unexpected mixed-archetype format phase: %+v", plan.Phases[1])
	}

	rows := BuildCheckTaskPreview(cfg, []string{"web"})
	if len(rows) != 1 || strings.Join(rows[0].Missing, ",") != "fix" {
		t.Fatalf("expected web preview to skip only fix, got %+v", rows)
	}
}

func TestBuildChangedFilesByService(t *testing.T) {
	repo := initImpactRepoWithFeatureChange(t)
	withWorkingDir(t, repo)

	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("loadConfig returned error: %v", err)
	}

	filesByService, err := BuildChangedFilesByService(cfg, "main")
	if err != nil {
		t.Fatalf("BuildChangedFilesByService returned error: %v", err)
	}

	if !reflect.DeepEqual(filesByService, map[string][]string{
		"lib": []string{"lib.go"},
	}) {
		t.Fatalf("unexpected changed files by service: %+v", filesByService)
	}
}

func TestOverrideInputRenameSelectionParity(t *testing.T) {
	repo := initTestGitRepo(t)
	writeFile(t, repo, "services.yaml", `services:
  - name: worker
    path: apps/team/worker
    kind: service
    archetype: unknown
    depends: []
    overrides:
      lint:
        command: [sh, ./lint.sh]
        inputs: [../../../shared/policy.toml]
  - name: client
    path: apps/client
    kind: service
    archetype: unknown
    depends: [worker]
`)
	writeFile(t, repo, "apps/team/worker/lint.sh", "exit 0\n")
	writeFile(t, repo, "apps/client/client.txt", "client\n")
	writeFile(t, repo, "shared/policy.toml", "policy\n")
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "commit", "-m", "initial")
	gitRun(t, repo, "branch", "-M", "main")
	gitRun(t, repo, "checkout", "-b", "feature/override-rename")
	if err := os.Rename(filepath.Join(repo, "shared/policy.toml"), filepath.Join(repo, "shared/renamed-policy.toml")); err != nil {
		t.Fatal(err)
	}
	withWorkingDir(t, repo)
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"client", "worker"}
	got, err := selection.ResolveTargetServices(cfg, nil, "main", false)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("selection targets = %v, want %v", got, want)
	}
	report, err := BuildImpactReport(cfg, "main", true)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(report.Impacted, want) {
		t.Fatalf("impact targets = %v, want %v", report.Impacted, want)
	}
	byService, err := BuildChangedFilesByService(cfg, "main")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := byService["worker"]; !ok {
		t.Fatalf("declared input owner missing from check map: %v", byService)
	}
}

func TestOverrideInputRenameParityAcrossCommittedStagedAndWorkingChanges(t *testing.T) {
	repo := initTestGitRepo(t)
	writeFile(t, repo, "services.yaml", `services:
  - name: committed-owner
    path: apps/committed
    kind: service
    archetype: unknown
    overrides:
      lint:
        command: [echo, lint]
        inputs: [../../shared/committed-old.toml]
  - name: staged-owner
    path: apps/staged
    kind: service
    archetype: unknown
    overrides:
      lint:
        command: [echo, lint]
        inputs: [../../shared/staged-old.toml]
  - name: working-owner
    path: apps/working
    kind: service
    archetype: unknown
    overrides:
      lint:
        command: [echo, lint]
        inputs: [../../shared/working-old.toml]
`)
	for _, name := range []string{"committed", "staged", "working"} {
		writeFile(t, repo, "shared/"+name+"-old.toml", "input\n")
	}
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "commit", "-m", "initial")
	gitRun(t, repo, "branch", "-M", "main")
	gitRun(t, repo, "checkout", "-b", "feature/rename-states")
	if err := os.Rename(filepath.Join(repo, "shared/committed-old.toml"), filepath.Join(repo, "shared/committed-new.toml")); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "add", "-A")
	gitRun(t, repo, "commit", "-m", "committed rename")
	if err := os.Rename(filepath.Join(repo, "shared/staged-old.toml"), filepath.Join(repo, "shared/staged-new.toml")); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "add", "-A")
	if err := os.Rename(filepath.Join(repo, "shared/working-old.toml"), filepath.Join(repo, "shared/working-new.toml")); err != nil {
		t.Fatal(err)
	}
	withWorkingDir(t, repo)
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"committed-owner", "staged-owner", "working-owner"}
	selected, err := selection.ResolveTargetServices(cfg, nil, "main", false)
	if err != nil {
		t.Fatal(err)
	}
	report, err := BuildImpactReport(cfg, "main", false)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(selected, want) || !reflect.DeepEqual(report.Impacted, want) {
		t.Fatalf("rename parity selected=%v impact=%v want=%v", selected, report.Impacted, want)
	}
}

func TestPythonImpactSharedInputsSeedConfiguredMembersWithoutChangingOwnership(t *testing.T) {
	repo := initTestGitRepo(t)
	writeFile(t, repo, "services.yaml", `services:
  - name: py-lib
    path: libs/common
    kind: package
    archetype: python
  - name: py-api
    path: apps/api
    kind: service
    archetype: python
    depends: [py-lib]
  - name: go-tool
    path: tools/go
    kind: service
    archetype: go
`)
	writeFile(t, repo, "pyproject.toml", "[tool.uv.workspace]\nmembers = ['apps/*', 'libs/*']\n")
	writeFile(t, repo, "uv.lock", "version = 1\n")
	writeFile(t, repo, "apps/api/pyproject.toml", "[project]\nname='api'\n")
	writeFile(t, repo, "libs/common/pyproject.toml", "[project]\nname='common'\n")
	writeFile(t, repo, "unconfigured/pyproject.toml", "[project]\nname='extra'\n")
	writeFile(t, repo, "tools/go/main.go", "package main\n")
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "commit", "-m", "initial")
	gitRun(t, repo, "checkout", "-b", "feature/python-impact")
	writeFile(t, repo, "uv.lock", "version = 1\n# changed\n")
	gitRun(t, repo, "add", "uv.lock")
	gitRun(t, repo, "commit", "-m", "change shared lock")
	withWorkingDir(t, repo)

	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	report, err := BuildImpactReport(cfg, "main", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Changed) != 0 {
		t.Fatalf("shared root input changed ownership report: %v", report.Changed)
	}
	if !reflect.DeepEqual(report.Impacted, []string{"py-api", "py-lib"}) {
		t.Fatalf("shared root input impacted=%v", report.Impacted)
	}
	if targets, err := BuildChangedFilesByService(cfg, "main"); err != nil || len(targets) != 0 {
		t.Fatalf("shared root input populated format targets: %v, %v", targets, err)
	}
}

func TestPythonImpactManifestGlobAndMalformedRootFallback(t *testing.T) {
	cfg := &Config{Services: []Service{
		{Name: "configured", Path: "apps/configured", Archetype: "python"},
		{Name: "other", Path: "libs/other", Archetype: "python"},
		{Name: "excluded", Path: "excluded/py", Archetype: "python"},
	}}
	root := t.TempDir()
	writeFile(t, root, "pyproject.toml", "[tool.uv.workspace]\nmembers=['apps/*', 'libs/**']\nexclude=['excluded/**']\n")
	for _, tc := range []struct {
		file string
		want []string
	}{
		{"uv.lock", []string{"configured", "excluded", "other"}},
		{"pyproject.toml", []string{"configured", "excluded", "other"}},
		{"uv.toml", []string{"configured", "excluded", "other"}},
		{".python-version", []string{"configured", "excluded", "other"}},
		{"ruff.toml", []string{"configured", "excluded", "other"}},
		{".ruff.toml", []string{"configured", "excluded", "other"}},
		{"ty.toml", []string{"configured", "excluded", "other"}},
		{"pytest.ini", []string{"configured", "excluded", "other"}},
		{".pytest.ini", []string{"configured", "excluded", "other"}},
		{"tox.ini", []string{"configured", "excluded", "other"}},
		{"setup.cfg", []string{"configured", "excluded", "other"}},
		{"apps/deleted/pyproject.toml", []string{"configured", "excluded", "other"}},
		{"libs/nested/other/pyproject.toml", []string{"configured", "excluded", "other"}},
		{"excluded/py/pyproject.toml", []string{"configured", "excluded", "other"}},
		{"excluded/unconfigured/pyproject.toml", []string{}},
		{"apps/configured/pyproject.toml", []string{"configured", "excluded", "other"}},
	} {
		got := pythonworkspace.SharedInputSeeds(root, cfg.Services, []string{tc.file})
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("SharedInputSeeds(%q)=%v want %v", tc.file, got, tc.want)
		}
	}
	for _, manifest := range []string{"missing", "not valid [toml"} {
		if manifest != "missing" {
			writeFile(t, root, "pyproject.toml", manifest)
		} else if err := os.Remove(filepath.Join(root, "pyproject.toml")); err != nil {
			t.Fatal(err)
		}
		got := pythonworkspace.SharedInputSeeds(root, cfg.Services, []string{"uv.lock", "apps/configured/pyproject.toml", "libs/unknown/pyproject.toml"})
		if !reflect.DeepEqual(got, []string{"configured", "excluded", "other"}) {
			t.Errorf("malformed/missing root fallback=%v", got)
		}
		got = pythonworkspace.SharedInputSeeds(root, cfg.Services, []string{"libs/unknown/pyproject.toml"})
		if !reflect.DeepEqual(got, []string{"configured", "excluded", "other"}) {
			t.Errorf("malformed/missing root did not seed all configured members for unrecognized manifest: %v", got)
		}
	}
}
