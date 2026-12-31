package tasks

import (
	"path/filepath"
	"testing"
)

func TestTaskTemplatesServiceVsPackage(t *testing.T) {
	t.Parallel()

	for _, archetype := range []string{"go", "go-tui"} {
		t.Run(archetype, func(t *testing.T) {
			t.Parallel()
			service := Service{Name: "api", Kind: "service", Archetype: archetype}
			pkg := Service{Name: "lib", Kind: "package", Archetype: archetype}

			if _, ok, _ := TaskCommandForService(service, TaskTypecheck); !ok {
				t.Fatalf("expected %s service to support typecheck", archetype)
			}
			if _, ok, _ := TaskCommandForService(pkg, TaskTypecheck); ok {
				t.Fatalf("expected %s package to skip typecheck", archetype)
			}
			if _, ok, _ := TaskCommandForService(service, TaskPackage); !ok {
				t.Fatalf("expected %s service to support package", archetype)
			}
			if _, ok, _ := TaskCommandForService(pkg, TaskPackage); ok {
				t.Fatalf("expected %s package to skip package", archetype)
			}
			for _, task := range []TaskName{TaskAudit, TaskFormat} {
				if _, ok, _ := TaskCommandForService(service, task); !ok {
					t.Fatalf("expected %s service to support %s", archetype, task)
				}
				if _, ok, _ := TaskCommandForService(pkg, task); !ok {
					t.Fatalf("expected %s package to support %s", archetype, task)
				}
			}
			if command, ok, _ := TaskCommandForService(service, TaskFix); !ok || command != "go fix ./..." {
				t.Fatalf("expected %s service to support internal fix, got %q supported=%v", archetype, command, ok)
			}
			if command, ok, _ := TaskCommandForService(pkg, TaskFix); !ok || command != "go fix ./..." {
				t.Fatalf("expected %s package to support internal fix, got %q supported=%v", archetype, command, ok)
			}
			if _, ok, _ := TaskCommandForService(service, TaskDeploy); ok {
				t.Fatalf("expected %s service to skip deploy until deploy template exists", archetype)
			}
		})
	}
}

func TestGoTUIIntegrationTestMatchesGo(t *testing.T) {
	t.Parallel()

	for _, archetype := range []string{"go", "go-tui"} {
		got, ok, reason := TaskCommandForServiceWithOptions(Service{Archetype: archetype}, TaskTest, true)
		if !ok || got != "go test -v ./..." {
			t.Fatalf("unexpected %s integration command: got %q supported=%v reason=%q", archetype, got, ok, reason)
		}
	}
}

func TestGoTUITaskCommandsMatchGo(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{"service", "package"} {
		for _, task := range []TaskName{TaskBuild, TaskFix, TaskFormat, TaskLint, TaskTypecheck, TaskTest, TaskAudit, TaskPackage} {
			goCommand, goOK, goReason := TaskCommandForService(Service{Kind: kind, Archetype: "go"}, task)
			tuiCommand, tuiOK, tuiReason := TaskCommandForService(Service{Kind: kind, Archetype: "go-tui"}, task)
			if goOK != tuiOK || goCommand != tuiCommand {
				t.Fatalf("%s %s differs: go=(%q, %v, %q) go-tui=(%q, %v, %q)", kind, task, goCommand, goOK, goReason, tuiCommand, tuiOK, tuiReason)
			}
		}
	}
}

func TestFixTemplateIsGoOnlyAndNotAdvertised(t *testing.T) {
	t.Parallel()

	goService := Service{Name: "api", Kind: "service", Archetype: "go"}
	for _, archetype := range []string{"react", "ts-ink", "ts-node", "ts-lib"} {
		svc := Service{Name: archetype, Kind: "service", Archetype: archetype}
		if _, supported, _ := TaskCommandForService(svc, TaskFix); supported {
			t.Fatalf("expected %s service not to support fix", archetype)
		}
	}

	for _, task := range AvailableTasksForService(goService) {
		if task == string(TaskFix) {
			t.Fatalf("internal fix task must not be advertised: %v", AvailableTasksForService(goService))
		}
	}
}

func TestAvailableTasksForUnknownArchetype(t *testing.T) {
	t.Parallel()

	tasks := AvailableTasksForService(Service{Name: "x", Kind: "service", Archetype: "unknown"})
	if len(tasks) != 0 {
		t.Fatalf("expected no tasks for unknown archetype, got %v", tasks)
	}
}

func TestTaskTemplateCommandsAreIntentional(t *testing.T) {
	repo := t.TempDir()
	withWorkingDir(t, repo)
	writeFile(t, repo, filepath.Join("apps", "web", "package.json"), `{
  "scripts": {
    "format": "prettier --write .",
    "typecheck": "tsc --noEmit",
    "audit": "pnpm audit"
  }
}
`)
	writeFile(t, repo, filepath.Join("apps", "sonata", "package.json"), `{
  "scripts": {
    "build": "tsc -b",
    "lint": "eslint .",
    "typecheck": "tsc -b",
    "test": "vitest run --passWithNoTests",
    "audit": "pnpm audit --prod"
  }
}
`)

	goService := Service{Name: "api", Kind: "service", Archetype: "go"}
	goPkg := Service{Name: "lib", Kind: "package", Archetype: "go"}
	reactService := Service{Name: "web", Kind: "service", Archetype: "react", Path: "apps/web"}
	tsNodeService := Service{Name: "sonata", Kind: "service", Archetype: "ts-node", Path: "apps/sonata"}
	tsLibPackage := Service{Name: "core", Kind: "package", Archetype: "ts-lib", Path: "packages/core"}

	cases := []struct {
		svc  Service
		task TaskName
		want string
	}{
		{svc: goService, task: TaskFix, want: "go fix ./..."},
		{svc: goService, task: TaskLint, want: "go tool golangci-lint run --allow-parallel-runners ./..."},
		{svc: goService, task: TaskFormat, want: "go fmt ./..."},
		{svc: goService, task: TaskTypecheck, want: "go test -run=^$ ./..."},
		{svc: goPkg, task: TaskLint, want: "go tool golangci-lint run --allow-parallel-runners ./..."},
		{svc: goPkg, task: TaskFix, want: "go fix ./..."},
		{svc: goPkg, task: TaskFormat, want: "go fmt ./..."},
		{svc: goService, task: TaskAudit, want: "go tool govulncheck ./..."},
		{svc: reactService, task: TaskFormat, want: "pnpm format"},
		{svc: reactService, task: TaskTypecheck, want: "pnpm typecheck"},
		{svc: reactService, task: TaskAudit, want: "pnpm audit"},
		{svc: tsNodeService, task: TaskFormat, want: "pnpm format"},
		{svc: tsNodeService, task: TaskTypecheck, want: "pnpm typecheck"},
		{svc: tsLibPackage, task: TaskBuild, want: "pnpm build"},
		{svc: tsLibPackage, task: TaskFormat, want: "pnpm format"},
	}

	for _, tc := range cases {
		got, ok, reason := TaskCommandForService(tc.svc, tc.task)
		if !ok {
			t.Fatalf("expected task support for %s %s, got skip reason %q", tc.svc.Name, tc.task, reason)
		}
		if got != tc.want {
			t.Fatalf("unexpected command for %s %s: got %q want %q", tc.svc.Name, tc.task, got, tc.want)
		}
	}
}

func TestReactTaskSupportRequiresScript(t *testing.T) {
	repo := t.TempDir()
	withWorkingDir(t, repo)

	writeFile(t, repo, filepath.Join("apps", "web", "package.json"), `{
  "scripts": {
    "format": "prettier --write .",
    "lint": "eslint ."
  }
}
`)

	reactService := Service{Name: "web", Kind: "service", Archetype: "react", Path: "apps/web"}

	if _, ok, _ := TaskCommandForService(reactService, TaskLint); !ok {
		t.Fatalf("expected lint to be supported when script exists")
	}
	if _, ok, _ := TaskCommandForService(reactService, TaskFormat); !ok {
		t.Fatalf("expected format to be supported when script exists")
	}
	if _, ok, reason := TaskCommandForService(reactService, TaskTypecheck); ok {
		t.Fatalf("expected typecheck to be skipped when script is missing")
	} else if reason == "" {
		t.Fatalf("expected skip reason when typecheck script is missing")
	}
}

func TestReactIntegrationCommandIsNonInteractive(t *testing.T) {
	repo := t.TempDir()
	withWorkingDir(t, repo)

	writeFile(t, repo, filepath.Join("apps", "web", "package.json"), `{
  "scripts": {
    "test:integration": "playwright test"
  }
}
`)

	reactService := Service{Name: "web", Kind: "service", Archetype: "react", Path: "apps/web"}
	got, ok, reason := TaskCommandForServiceWithOptions(reactService, TaskTest, true)
	if !ok {
		t.Fatalf("expected integration test task support, got reason: %q", reason)
	}
	want := "pnpm test:integration -- --reporter=line"
	if got != want {
		t.Fatalf("unexpected integration command: got %q want %q", got, want)
	}
}

func TestPythonSupportsOnlyFiveMemberCheckTasks(t *testing.T) {
	t.Parallel()
	allowed := map[TaskName]bool{TaskFix: true, TaskFormat: true, TaskLint: true, TaskTypecheck: true, TaskTest: true}
	for _, kind := range []string{"service", "package"} {
		for _, task := range []TaskName{TaskBuild, TaskFix, TaskFormat, TaskLint, TaskTypecheck, TaskTest, TaskAudit, TaskPackage, TaskDeploy} {
			_, supported, _ := TaskCommandForService(Service{Kind: kind, Archetype: "python"}, task)
			if supported != allowed[task] {
				t.Fatalf("Python %s/%s support = %v, want %v", kind, task, supported, allowed[task])
			}
		}
	}
}
