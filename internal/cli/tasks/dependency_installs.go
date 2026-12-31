package tasks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/scottcrooks/mono/internal/cli/core"
	"github.com/scottcrooks/mono/internal/cli/output"
	"github.com/scottcrooks/mono/internal/cli/pythonworkspace"
	"gopkg.in/yaml.v3"
)

type DependencyInstallTarget struct {
	Archetype   string
	Dir         string
	Command     string
	CommandArgs []string
	Environment []string
	Services    []string
}

type DependencyInstallResult struct {
	Target DependencyInstallTarget
	Status TaskRunStatus
	Err    error
}

var runDependencyInstallCommand = executeDependencyInstallCommand

func DependencyInstallTargetsForServices(cfg *Config, services []string) ([]DependencyInstallTarget, error) {
	selected, err := selectServicesExact(cfg, services)
	if err != nil {
		return nil, err
	}

	targetsByKey := make(map[string]*DependencyInstallTarget)
	selectedPython := false
	for _, svc := range selected {
		selectedPython = selectedPython || svc.Archetype == "python"
	}
	if selectedPython {
		ws, err := pythonworkspace.Discover(".", cfg.Services)
		if err != nil {
			return nil, err
		}
		selectedNames := make(map[string]bool)
		for _, svc := range selected {
			if svc.Archetype == "python" {
				selectedNames[svc.Name] = true
			}
		}
		services := make([]string, 0, len(selectedNames))
		for _, member := range ws.Configured {
			if selectedNames[member.ServiceName] {
				services = append(services, member.ServiceName)
			}
		}
		sort.Strings(services)
		target := DependencyInstallTarget{Archetype: "python", Dir: ws.RootDir, Command: "uv sync --project . --locked --all-packages", CommandArgs: []string{"sync", "--project", ".", "--locked", "--all-packages"}, Environment: pythonworkspace.ChildEnvironment(os.Environ(), ws.RootDir), Services: services}
		key := filepath.Clean(target.Dir) + "\x00" + target.Command
		targetsByKey[key] = &target
	}
	for _, svc := range selected {
		target, ok, err := dependencyInstallTargetForService(svc)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}

		key := filepath.Clean(target.Dir) + "\x00" + target.Command
		existing, found := targetsByKey[key]
		if !found {
			copyTarget := target
			targetsByKey[key] = &copyTarget
			existing = &copyTarget
		}
		existing.Services = append(existing.Services, svc.Name)
	}

	targets := make([]DependencyInstallTarget, 0, len(targetsByKey))
	for _, target := range targetsByKey {
		sort.Strings(target.Services)
		targets = append(targets, *target)
	}
	sort.Slice(targets, func(i, j int) bool {
		if targets[i].Dir != targets[j].Dir {
			return targets[i].Dir < targets[j].Dir
		}
		if targets[i].Archetype != targets[j].Archetype {
			return targets[i].Archetype < targets[j].Archetype
		}
		return targets[i].Command < targets[j].Command
	})

	return targets, nil
}

func RunDependencyInstallsWithConfig(cfg *Config, services []string) ([]DependencyInstallResult, error) {
	return runDependencyInstallsWithConfigAndProgress(cfg, services, false, nil)
}

func RunDependencyInstallsWithConfigBuffered(cfg *Config, services []string) ([]DependencyInstallResult, error) {
	return runDependencyInstallsWithConfigAndProgress(cfg, services, true, nil)
}

// RunDependencyInstallsWithConfigBufferedProgress preserves buffered install
// behavior while suspending the supplied progress line around transcript replay.
func RunDependencyInstallsWithConfigBufferedProgress(cfg *Config, services []string, progress *output.ProgressLine) ([]DependencyInstallResult, error) {
	return runDependencyInstallsWithConfigAndProgress(cfg, services, true, progress)
}

func runDependencyInstallsWithConfigAndProgress(cfg *Config, services []string, bufferOutput bool, progress *output.ProgressLine) ([]DependencyInstallResult, error) {
	targets, err := DependencyInstallTargetsForServices(cfg, services)
	if err != nil {
		return nil, err
	}
	if progress != nil && len(targets) > 0 {
		progress.Update(output.ProgressView{Kind: output.ProgressInstall})
	}

	results := make([]DependencyInstallResult, 0, len(targets))
	failures := 0
	var failureErrors []error
	printer := output.DefaultPrinter()
	var stdoutCapture *bytes.Buffer
	var stderrCapture *bytes.Buffer
	var stdoutWriter io.Writer
	var stderrWriter io.Writer
	if bufferOutput {
		stdoutCapture = &bytes.Buffer{}
		stderrCapture = &bytes.Buffer{}
		printer = output.NewPrinterWithMode(stdoutCapture, stderrCapture, printer.Mode())
		stdoutWriter = stdoutCapture
		stderrWriter = stderrCapture
	}

	for _, target := range targets {
		label := fmt.Sprintf("deps:%s", target.Archetype)
		details := fmt.Sprintf("%s (%s)", target.Dir, strings.Join(target.Services, ", "))
		printer.StepStart(label, details)

		if err := runDependencyInstallCommand(context.Background(), target, stdoutWriter, stderrWriter); err != nil {
			printer.StepErr(label, "failed")
			replayDependencyInstallTranscript(stdoutCapture, stderrCapture, progress)
			results = append(results, DependencyInstallResult{
				Target: target,
				Status: TaskStatusFailed,
				Err:    err,
			})
			failureErrors = append(failureErrors, fmt.Errorf("dependency install for %s target in %s (%s): %w", target.Archetype, target.Dir, target.Command, err))
			failures++
			continue
		}

		printer.StepOK(label, "completed")
		results = append(results, DependencyInstallResult{
			Target: target,
			Status: TaskStatusSucceeded,
		})
	}

	if failures > 0 {
		return results, fmt.Errorf("%d dependency install target(s) failed: %w", failures, errors.Join(failureErrors...))
	}
	return results, nil
}

func replayDependencyInstallTranscript(stdoutCapture, stderrCapture *bytes.Buffer, progress *output.ProgressLine) {
	replay := func() {
		if stdoutCapture != nil && stdoutCapture.Len() > 0 {
			_, _ = io.Copy(os.Stdout, stdoutCapture)
		}
		if stderrCapture != nil && stderrCapture.Len() > 0 {
			_, _ = io.Copy(os.Stderr, stderrCapture)
		}
	}
	if progress != nil {
		progress.Print(replay)
	} else {
		replay()
	}
}

func PrintDependencyInstallSummary(results []DependencyInstallResult) {
	summary := TaskRunSummary{}
	for _, result := range results {
		switch result.Status {
		case TaskStatusSucceeded:
			summary.Succeeded++
		case TaskStatusFailed:
			summary.Failed++
		case TaskStatusSkipped:
			summary.Skipped++
		}
	}

	printer := output.DefaultPrinter()
	printer.Blank()
	printer.Summary(fmt.Sprintf("Dependency install summary: succeeded=%d failed=%d skipped=%d", summary.Succeeded, summary.Failed, summary.Skipped))
}

func dependencyInstallTargetForService(svc Service) (DependencyInstallTarget, bool, error) {
	switch svc.Archetype {
	case "go", "go-tui":
		dir, ok, err := findNearestRepoFileDir(svc.Path, "go.mod")
		if err != nil || !ok {
			return DependencyInstallTarget{}, ok, err
		}
		return DependencyInstallTarget{
			Archetype: svc.Archetype,
			Dir:       dir,
			Command:   "go mod download",
		}, true, nil
	case "react", "ts-ink", "ts-node", "ts-lib":
		dir, ok, err := reactWorkspaceInstallDir(svc.Path)
		if err != nil {
			return DependencyInstallTarget{}, false, err
		}
		if ok {
			return DependencyInstallTarget{
				Archetype: svc.Archetype,
				Dir:       dir,
				Command:   "pnpm install",
			}, true, nil
		}

		dir, ok, err = findNearestRepoFileDir(svc.Path, "package.json")
		if err != nil || !ok {
			return DependencyInstallTarget{}, ok, err
		}
		return DependencyInstallTarget{
			Archetype: svc.Archetype,
			Dir:       dir,
			Command:   "pnpm install",
		}, true, nil
	default:
		return DependencyInstallTarget{}, false, nil
	}
}

type pnpmWorkspace struct {
	Packages []string `yaml:"packages"`
}

func reactWorkspaceInstallDir(servicePath string) (string, bool, error) {
	dir, ok, err := findNearestRepoFileDir(servicePath, "pnpm-workspace.yaml")
	if err != nil || !ok {
		return dir, ok, err
	}

	included, err := pnpmWorkspaceIncludesService(dir, servicePath)
	if err != nil {
		return "", false, err
	}
	if !included {
		return "", false, nil
	}
	return dir, true, nil
}

func pnpmWorkspaceIncludesService(workspaceDir, servicePath string) (bool, error) {
	workspaceFile := filepath.Join(workspaceDir, "pnpm-workspace.yaml")
	data, err := os.ReadFile(workspaceFile)
	if err != nil {
		return false, err
	}

	var cfg pnpmWorkspace
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return false, fmt.Errorf("parse %s: %w", workspaceFile, err)
	}

	relativePath := normalizeServicePath(servicePath)
	if workspaceDir != "." {
		relativePath, err = filepath.Rel(workspaceDir, servicePath)
		if err != nil {
			return false, fmt.Errorf("resolve %s relative to %s: %w", servicePath, workspaceDir, err)
		}
		relativePath = normalizeServicePath(relativePath)
	}

	included := false
	for _, pattern := range cfg.Packages {
		pattern = strings.TrimSpace(pattern)
		if pattern == "" {
			continue
		}

		exclude := strings.HasPrefix(pattern, "!")
		if exclude {
			pattern = strings.TrimSpace(strings.TrimPrefix(pattern, "!"))
		}
		if pattern == "" {
			continue
		}

		if !matchPathPattern(normalizeServicePath(pattern), relativePath) {
			continue
		}
		if exclude {
			included = false
			continue
		}
		included = true
	}

	return included, nil
}

func matchPathPattern(pattern, path string) bool {
	patternParts := splitPathParts(pattern)
	pathParts := splitPathParts(path)
	return matchPathPatternParts(patternParts, pathParts)
}

func splitPathParts(path string) []string {
	normalized := normalizeServicePath(path)
	if normalized == "" || normalized == "." {
		return nil
	}
	return strings.Split(normalized, "/")
}

func matchPathPatternParts(patternParts, pathParts []string) bool {
	if len(patternParts) == 0 {
		return len(pathParts) == 0
	}

	if patternParts[0] == "**" {
		if matchPathPatternParts(patternParts[1:], pathParts) {
			return true
		}
		if len(pathParts) == 0 {
			return false
		}
		return matchPathPatternParts(patternParts, pathParts[1:])
	}

	if len(pathParts) == 0 {
		return false
	}

	matched, err := filepath.Match(patternParts[0], pathParts[0])
	if err != nil || !matched {
		return false
	}
	return matchPathPatternParts(patternParts[1:], pathParts[1:])
}

func findNearestRepoFileDir(startPath, filename string) (string, bool, error) {
	curr := filepath.Clean(strings.TrimSpace(startPath))
	if curr == "" {
		curr = "."
	}

	for {
		candidate := filepath.Join(curr, filename)
		info, err := os.Stat(candidate)
		if err == nil {
			if !info.IsDir() {
				return curr, true, nil
			}
			return "", false, fmt.Errorf("%s exists but is not a file", candidate)
		}
		if err != nil && !os.IsNotExist(err) {
			return "", false, err
		}

		if curr == "." {
			return "", false, nil
		}

		next := filepath.Dir(curr)
		if next == curr {
			return "", false, nil
		}
		curr = next
	}
}

func executeDependencyInstallCommand(ctx context.Context, target DependencyInstallTarget, stdoutWriter, stderrWriter io.Writer) error {
	parts := strings.Fields(target.Command)
	var cmd *exec.Cmd
	var err error
	if target.CommandArgs != nil {
		cmd, err = commandFromParts(ctx, append([]string{"uv"}, target.CommandArgs...))
	} else {
		cmd, err = commandFromParts(ctx, parts)
	}
	if err != nil {
		return err
	}

	absPath, err := filepath.Abs(target.Dir)
	if err != nil {
		return err
	}
	cmd.Dir = absPath
	if target.Environment != nil {
		cmd.Env = target.Environment
	} else {
		cmd.Env = core.WithDefaultCI(cmd.Environ())
	}
	if stdoutWriter == nil {
		stdoutWriter = os.Stdout
	}
	if stderrWriter == nil {
		stderrWriter = os.Stderr
	}
	cmd.Stdout = output.NewPrefixWriter(fmt.Sprintf("[deps:%s]", target.Archetype), stdoutWriter)
	cmd.Stderr = output.NewPrefixWriter(fmt.Sprintf("[deps:%s]", target.Archetype), stderrWriter)
	cmd.Stdin = os.Stdin

	if err := cmd.Run(); err != nil {
		if target.Archetype == "python" {
			return fmt.Errorf("Python workspace locked sync `%s` failed in %s for %s: %w; run `uv lock` at the workspace root and commit the updated lockfile", target.Command, target.Dir, strings.Join(target.Services, ", "), err)
		}
		return fmt.Errorf("%s in %s: %w", target.Command, target.Dir, err)
	}
	return nil
}
