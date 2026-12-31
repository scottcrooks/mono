package impact

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/scottcrooks/mono/internal/cli/core"
	"github.com/scottcrooks/mono/internal/cli/pythonworkspace"
	"github.com/scottcrooks/mono/internal/cli/tasks"
)

type ImpactReport struct {
	BaseRef  string
	Changed  []string
	Impacted []string
	Explain  map[string][]string
}

type CheckTaskPreview struct {
	Service     string
	Present     []string
	Missing     []string
	Skipped     []string
	Invocations []tasks.TaskInvocation
}

type CheckTaskPhase struct {
	Task     TaskName
	Services []string
}

type PendingCheckPlan struct {
	ImpactedServices []string
	Phases           []CheckTaskPhase
}

func BuildImpactReport(cfg *Config, baseFlag string, includeExplain bool) (*ImpactReport, error) {
	baseRef, err := resolveBaseRef(baseFlag)
	if err != nil {
		return nil, err
	}

	files, err := changedFiles(baseRef)
	if err != nil {
		return nil, err
	}

	changed := mapFilesToChangedServices(cfg, files)
	seeds := append([]string(nil), changed...)
	seeds = append(seeds, pythonworkspace.SharedInputSeeds(".", cfg.Services, files)...)
	overrideSeeds, err := core.OverrideInputSeeds(".", cfg, files)
	if err != nil {
		return nil, err
	}
	seeds = append(seeds, overrideSeeds...)
	reverse := buildReverseDeps(cfg)
	impacted := computeImpactedClosure(seeds, reverse)

	report := &ImpactReport{
		BaseRef:  baseRef,
		Changed:  changed,
		Impacted: impacted,
	}
	if includeExplain {
		report.Explain = computeExplainChains(changed, reverse)
	}

	return report, nil
}

func resolveBaseRef(baseFlag string) (string, error) {
	if baseFlag != "" {
		if _, err := gitOutput("rev-parse", "--verify", "--quiet", baseFlag+"^{commit}"); err != nil {
			return "", fmt.Errorf("invalid --base %q: %w", baseFlag, err)
		}
		return baseFlag, nil
	}
	baseRef, err := defaultMergeBaseBranch()
	if err != nil {
		return localDiffBaseRef, nil
	}
	return baseRef, nil
}

func changedFiles(baseRef string) ([]string, error) {
	committed := []string(nil)
	if baseRef != localDiffBaseRef {
		var err error
		committed, err = gitNameOnlyDiff(baseRef + "...HEAD")
		if err != nil {
			return nil, err
		}
	}
	staged, err := gitStagedFiles()
	if err != nil {
		return nil, err
	}
	unstaged, err := gitUnstagedFiles()
	if err != nil {
		return nil, err
	}
	untracked, err := gitUntrackedFiles()
	if err != nil {
		return nil, err
	}

	set := make(map[string]struct{}, len(committed)+len(staged)+len(unstaged)+len(untracked))
	for _, file := range committed {
		set[file] = struct{}{}
	}
	for _, file := range staged {
		set[file] = struct{}{}
	}
	for _, file := range unstaged {
		set[file] = struct{}{}
	}
	for _, file := range untracked {
		set[file] = struct{}{}
	}
	for file := range set {
		if core.IsMonoTimingArtifact(file) {
			delete(set, file)
		}
	}

	files := sortedKeys(set)
	sort.Strings(files)
	return files, nil
}

func BuildChangedFilesByService(cfg *Config, baseFlag string) (map[string][]string, error) {
	baseRef, err := resolveBaseRef(baseFlag)
	if err != nil {
		return nil, err
	}

	files, err := changedFiles(baseRef)
	if err != nil {
		return nil, err
	}

	byService := mapChangedFilesByService(cfg, files)
	seeds, err := core.OverrideInputSeeds(".", cfg, files)
	if err != nil {
		return nil, err
	}
	for _, name := range seeds {
		if _, exists := byService[name]; !exists {
			byService[name] = []string{}
		}
	}
	return byService, nil
}

func gitNameOnlyDiff(refRange string) ([]string, error) {
	out, err := gitOutput("diff", "--name-only", "--no-renames", "-z", refRange)
	if err != nil {
		return nil, err
	}
	return core.ParseGitPaths(out), nil
}

func gitStagedFiles() ([]string, error) {
	out, err := gitOutput("diff", "--name-only", "--no-renames", "-z", "--cached")
	if err != nil {
		return nil, err
	}
	return core.ParseGitPaths(out), nil
}

func gitUnstagedFiles() ([]string, error) {
	out, err := gitOutput("diff", "--name-only", "--no-renames", "-z")
	if err != nil {
		return nil, err
	}
	return core.ParseGitPaths(out), nil
}

func gitUntrackedFiles() ([]string, error) {
	out, err := gitOutput("ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	return core.ParseGitPaths(out), nil
}

func mapFilesToChangedServices(cfg *Config, files []string) []string {
	changed := make(map[string]struct{})
	for _, file := range files {
		if service := owningService(cfg, file); service != "" {
			changed[service] = struct{}{}
		}
	}
	return sortedKeys(changed)
}

func mapChangedFilesByService(cfg *Config, files []string) map[string][]string {
	out := make(map[string][]string)
	for _, file := range files {
		service := owningService(cfg, file)
		if service == "" {
			continue
		}
		svc := findService(cfg, service)
		if svc == nil {
			continue
		}
		rel := relativeServiceFile(svc.Path, file)
		if rel == "" {
			continue
		}
		out[service] = append(out[service], rel)
	}
	for service := range out {
		sort.Strings(out[service])
	}
	return out
}

func owningService(cfg *Config, file string) string {
	file = filepath.ToSlash(file)

	bestName := ""
	bestLen := -1
	for _, svc := range cfg.Services {
		prefix := normalizeServicePath(svc.Path)
		if prefix == "" {
			continue
		}
		if file == prefix || strings.HasPrefix(file, prefix+"/") {
			if len(prefix) > bestLen {
				bestName = svc.Name
				bestLen = len(prefix)
			}
		}
	}
	return bestName
}

func normalizeServicePath(path string) string {
	path = filepath.ToSlash(path)
	path = strings.TrimSpace(path)
	path = strings.TrimPrefix(path, "./")
	path = strings.Trim(path, "/")
	return path
}

func relativeServiceFile(servicePath, file string) string {
	prefix := normalizeServicePath(servicePath)
	normalized := filepath.ToSlash(file)
	if prefix == "" {
		return normalized
	}
	if normalized == prefix {
		return ""
	}
	if strings.HasPrefix(normalized, prefix+"/") {
		return strings.TrimPrefix(normalized, prefix+"/")
	}
	return normalized
}

func buildReverseDeps(cfg *Config) map[string][]string {
	reverse := make(map[string][]string, len(cfg.Services))
	for _, svc := range cfg.Services {
		if _, ok := reverse[svc.Name]; !ok {
			reverse[svc.Name] = nil
		}
		for _, dep := range svc.Depends {
			reverse[dep] = append(reverse[dep], svc.Name)
		}
	}
	for key := range reverse {
		sort.Strings(reverse[key])
	}
	return reverse
}

func computeImpactedClosure(changed []string, reverse map[string][]string) []string {
	visited := make(map[string]struct{}, len(changed))
	queue := append([]string(nil), changed...)
	for len(queue) > 0 {
		curr := queue[0]
		queue = queue[1:]

		if _, ok := visited[curr]; ok {
			continue
		}
		visited[curr] = struct{}{}

		for _, dep := range reverse[curr] {
			if _, ok := visited[dep]; !ok {
				queue = append(queue, dep)
			}
		}
	}
	return sortedKeys(visited)
}

func computeExplainChains(changed []string, reverse map[string][]string) map[string][]string {
	result := make(map[string]map[string]struct{})
	for _, root := range changed {
		chains := map[string]string{
			root: root,
		}
		queue := []string{root}

		for len(queue) > 0 {
			curr := queue[0]
			queue = queue[1:]

			path := chains[curr]
			if _, ok := result[curr]; !ok {
				result[curr] = make(map[string]struct{})
			}
			result[curr][path] = struct{}{}

			for _, next := range reverse[curr] {
				nextChain := path + " -> " + next
				if _, seen := chains[next]; seen {
					continue
				}
				chains[next] = nextChain
				queue = append(queue, next)
			}
		}
	}

	out := make(map[string][]string, len(result))
	for svc, set := range result {
		chains := sortedKeys(set)
		out[svc] = chains
	}
	return out
}

func BuildCheckTaskPreview(cfg *Config, impacted []string) []CheckTaskPreview {
	return BuildCheckTaskPreviewWithFileTargets(cfg, impacted, nil, false)
}

func BuildCheckTaskPreviewWithFileTargets(cfg *Config, impacted []string, filesByService map[string][]string, useFileTargets bool) []CheckTaskPreview {
	required := []string{"fix", "format", "lint", "typecheck", "test"}
	rows := make([]CheckTaskPreview, 0, len(impacted))
	for _, name := range impacted {
		svc := findService(cfg, name)
		if svc == nil {
			continue
		}
		row := CheckTaskPreview{
			Service: name,
		}
		for _, cmd := range required {
			task := TaskName(cmd)
			invocation := tasks.ResolveTaskInvocationWithFileTargets(*svc, task, false, filesByService[name], useFileTargets)
			supported := invocation.Supported
			if supported {
				row.Present = append(row.Present, cmd)
				if invocation.SkipReason != "" {
					row.Skipped = append(row.Skipped, cmd)
				}
				row.Invocations = append(row.Invocations, invocation)
			} else {
				row.Missing = append(row.Missing, cmd)
			}
		}
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool {
		return rows[i].Service < rows[j].Service
	})
	return rows
}

func BuildPendingCheckPlan(cfg *Config, impacted []string) PendingCheckPlan {
	preview := BuildCheckTaskPreview(cfg, impacted)

	phaseTasks := []TaskName{TaskFix, TaskFormat, TaskLint, TaskTypecheck, TaskTest}
	phaseServices := map[TaskName][]string{
		TaskFix:       {},
		TaskFormat:    {},
		TaskLint:      {},
		TaskTypecheck: {},
		TaskTest:      {},
	}

	for _, row := range preview {
		for _, taskName := range row.Present {
			task := TaskName(taskName)
			if _, ok := phaseServices[task]; !ok {
				continue
			}
			phaseServices[task] = append(phaseServices[task], row.Service)
		}
	}

	phases := make([]CheckTaskPhase, 0, len(phaseTasks))
	for _, task := range phaseTasks {
		services := append([]string(nil), phaseServices[task]...)
		sort.Strings(services)
		phases = append(phases, CheckTaskPhase{
			Task:     task,
			Services: services,
		})
	}

	return PendingCheckPlan{
		ImpactedServices: append([]string(nil), impacted...),
		Phases:           phases,
	}
}

func sortedKeys[T any](set map[string]T) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
