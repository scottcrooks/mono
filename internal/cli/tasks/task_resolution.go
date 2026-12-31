package tasks

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/scottcrooks/mono/internal/cli/pythonworkspace"
)

type TaskRequest struct {
	Task          TaskName
	Services      []string
	ExactServices bool
	Integration   bool
	// Production FileTargets are member-relative, matching
	// BuildChangedFilesByService. Non-Python resolution also preserves legacy
	// repository-relative callers.
	FileTargets map[string][]string
}

type ResolvedTaskNode struct {
	Node            TaskNode
	Service         Service
	Command         string
	CommandArgs     []string
	Environment     []string
	AffectedFiles   []string
	SkipReason      string
	Override        bool
	InvocationError string
}

type TaskResolution struct {
	Task  TaskName
	Nodes []ResolvedTaskNode
}

type TaskInvocation struct {
	Task       TaskName
	Argv       []string
	Cwd        string
	Source     string
	Override   bool
	Supported  bool
	Error      string
	SkipReason string
}

// ResolveTaskInvocation previews one task command without preparing runtimes or executing tools.
func ResolveTaskInvocation(svc Service, task TaskName, integration bool) TaskInvocation {
	return ResolveTaskInvocationWithFileTargets(svc, task, integration, nil, false)
}

// ResolveTaskInvocationWithFileTargets mirrors the executor's format-file and
// no-files decisions without preparing a runtime or launching a command.
func ResolveTaskInvocationWithFileTargets(svc Service, task TaskName, integration bool, files []string, useTargets bool) TaskInvocation {
	req := TaskRequest{Task: task, Services: []string{svc.Name}, ExactServices: true, Integration: integration}
	if useTargets {
		req.FileTargets = map[string][]string{svc.Name: files}
	}
	resolution, err := resolveTaskRequest(&Config{Services: []Service{svc}}, req)
	result := TaskInvocation{Task: task, Cwd: svc.Path, Source: "archetype default"}
	if err != nil {
		result.Error = err.Error()
		return result
	}
	if len(resolution.Nodes) != 1 {
		result.Error = "task invocation could not be resolved"
		return result
	}
	node := resolution.Nodes[0]
	result.Override = node.Override
	if node.Override {
		result.Source = "override"
	}
	if node.SkipReason != "" && node.InvocationError != "" {
		result.Supported = true
		result.SkipReason = node.SkipReason
		return result
	}
	if node.InvocationError != "" {
		result.Supported = true
		result.Error = node.InvocationError
		return result
	}
	if node.Command == "" {
		result.Error = node.SkipReason
		return result
	}
	result.Supported = true
	result.SkipReason = node.SkipReason
	if node.Override {
		result.Argv = append([]string{node.Command}, node.CommandArgs...)
		return result
	}
	if svc.Archetype == "python" {
		name, readErr := pythonworkspace.ReadProjectName(svc.Path)
		if readErr != nil {
			result.Error = fmt.Sprintf("cannot preview Python task: %v", readErr)
			return result
		}
		result.Argv = append([]string{"uv"}, pythonPhaseArgs(task, name, node.AffectedFiles)...)
		return result
	}
	command := commandForExecution(svc, node.Node, node.Command, node.AffectedFiles, TaskRunOptions{})
	result.Argv = strings.Fields(command)
	return result
}

func resolveTaskRequest(cfg *Config, req TaskRequest) (*TaskResolution, error) {
	if !isResolvableTask(req.Task) {
		return nil, fmt.Errorf("unsupported task %q", req.Task)
	}

	selected, err := selectServicesForRequest(cfg, req.Services, req.ExactServices)
	if err != nil {
		return nil, err
	}

	nodes := make([]ResolvedTaskNode, 0, len(selected))
	for _, svc := range selected {
		node := ResolvedTaskNode{
			Node:    TaskNode{Service: svc.Name, Task: req.Task},
			Service: svc,
		}
		if override, exists := svc.Overrides[string(req.Task)]; exists && !req.Integration {
			node.Override = true
			argv := append([]string(nil), override.Command...)
			resolved, resolveErr := resolveTaskOverride(svc.Path, argv)
			if resolveErr != nil {
				node.InvocationError = resolveErr.Error()
			} else {
				node.Command = resolved[0]
				node.CommandArgs = resolved[1:]
			}
			if req.Task == TaskFormat && req.FileTargets != nil && len(formatTargetsForService(svc, req.FileTargets[svc.Name])) == 0 {
				node.SkipReason = "no changed files"
			}
		} else if cmd, ok, reason := TaskCommandForServiceWithOptions(svc, req.Task, req.Integration); ok {
			node.Command = cmd
			if req.Task == TaskFormat && req.FileTargets != nil {
				files := formatTargetsForService(svc, req.FileTargets[svc.Name])
				if len(files) == 0 {
					node.SkipReason = "no changed files"
				} else {
					node.AffectedFiles = files
				}
			}
		} else {
			node.SkipReason = reason
		}
		nodes = append(nodes, node)
	}

	sort.Slice(nodes, func(i, j int) bool {
		return nodes[i].Node.Service < nodes[j].Node.Service
	})

	return &TaskResolution{Task: req.Task, Nodes: nodes}, nil
}

func formatTargetsForService(svc Service, files []string) []string {
	if len(files) == 0 {
		return nil
	}

	prefix := normalizeTaskServicePath(svc.Path)
	targets := make([]string, 0, len(files))
	for _, file := range files {
		normalized := filepath.ToSlash(file)
		if normalized == "" {
			continue
		}
		if prefix != "" && svc.Archetype != "python" {
			if normalized == prefix {
				continue
			}
			if strings.HasPrefix(normalized, prefix+"/") {
				normalized = strings.TrimPrefix(normalized, prefix+"/")
			}
		}
		if normalized != "" {
			if svc.Archetype != "python" {
				targets = append(targets, normalized)
				continue
			}
			// Python FileTargets follow mapChangedFilesByService's contract and are
			// always relative to the member. Do not infer provenance from the
			// filesystem: a member-relative path can itself begin with the member
			// directory name, and a deleted repository-relative path is ambiguous.
			serviceRoot, err := filepath.Abs(svc.Path)
			if err != nil {
				continue
			}
			if !strings.HasSuffix(normalized, ".py") && !strings.HasSuffix(normalized, ".pyi") {
				continue
			}
			clean := filepath.Clean(filepath.FromSlash(normalized))
			if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
				continue
			}
			targetPath := filepath.Join(serviceRoot, clean)
			info, err := os.Stat(targetPath)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			resolvedRoot, err := filepath.EvalSymlinks(serviceRoot)
			if err != nil {
				continue
			}
			resolvedTarget, err := filepath.EvalSymlinks(targetPath)
			if err != nil {
				continue
			}
			rel, err := filepath.Rel(resolvedRoot, resolvedTarget)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				continue
			}
			targets = append(targets, filepath.ToSlash(clean))
		}
	}
	sort.Strings(targets)
	return targets
}

func normalizeTaskServicePath(path string) string {
	path = filepath.ToSlash(path)
	path = strings.TrimSpace(path)
	path = strings.TrimPrefix(path, "./")
	path = strings.Trim(path, "/")
	return path
}

func selectServicesForRequest(cfg *Config, requested []string, exact bool) ([]Service, error) {
	if exact {
		return selectServicesExact(cfg, requested)
	}
	return selectServicesWithDependencyClosure(cfg, requested)
}

func selectServicesWithDependencyClosure(cfg *Config, requested []string) ([]Service, error) {
	if len(requested) == 0 {
		all := append([]Service(nil), cfg.Services...)
		sort.Slice(all, func(i, j int) bool { return all[i].Name < all[j].Name })
		return all, nil
	}

	index := make(map[string]Service, len(cfg.Services))
	for _, svc := range cfg.Services {
		index[svc.Name] = svc
	}

	selected := make(map[string]Service)
	queue := append([]string(nil), requested...)
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		if _, ok := selected[name]; ok {
			continue
		}
		svc, ok := index[name]
		if !ok {
			return nil, fmt.Errorf("unknown service %q", name)
		}
		selected[name] = svc
		for _, dep := range svc.Depends {
			if _, exists := index[dep]; exists {
				queue = append(queue, dep)
			}
		}
	}

	out := make([]Service, 0, len(selected))
	for _, svc := range selected {
		out = append(out, svc)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func selectServicesExact(cfg *Config, requested []string) ([]Service, error) {
	if len(requested) == 0 {
		return []Service{}, nil
	}

	index := make(map[string]Service, len(cfg.Services))
	for _, svc := range cfg.Services {
		index[svc.Name] = svc
	}

	selected := make([]Service, 0, len(requested))
	seen := make(map[string]struct{}, len(requested))
	for _, name := range requested {
		if _, dup := seen[name]; dup {
			continue
		}
		svc, ok := index[name]
		if !ok {
			return nil, fmt.Errorf("unknown service %q", name)
		}
		selected = append(selected, svc)
		seen[name] = struct{}{}
	}

	sort.Slice(selected, func(i, j int) bool { return selected[i].Name < selected[j].Name })
	return selected, nil
}
