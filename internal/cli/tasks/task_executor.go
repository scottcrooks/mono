package tasks

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/scottcrooks/mono/internal/cli/core"
	"github.com/scottcrooks/mono/internal/cli/output"
	"github.com/scottcrooks/mono/internal/cli/pythonworkspace"
)

var runTaskRequestWithConfig = RunOrchestratedTaskRequestWithConfig

type taskExecutor struct {
	cache   taskCache
	printer output.Printer
	stdout  io.Writer
	stderr  io.Writer
}

type readyTask struct {
	resolved           ResolvedTaskNode
	cacheKey           string
	env                []string
	args               []string
	pythonSourceDigest string
}

func newTaskExecutor() taskExecutor {
	return taskExecutor{
		cache:   newTaskCache(),
		printer: output.DefaultPrinter(),
	}
}

func DefaultTaskConcurrency() int {
	n := runtime.NumCPU()
	if n < 1 {
		return 1
	}
	if n > 8 {
		return 8
	}
	return n
}

func RunOrchestratedTask(command string, args []string) error {
	task, ok := ParseTaskName(command)
	if !ok {
		return fmt.Errorf("unsupported task %q", command)
	}

	serviceArgs, opts, err := parseTaskInvocationArgs(args[2:], DefaultTaskConcurrency())
	if err != nil {
		return err
	}
	if opts.Integration && task != TaskTest {
		return fmt.Errorf("--integration is only supported with %q", TaskTest)
	}

	cfg, err := loadConfig()
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	if err := validateIntegrationFocusPolicy(cfg, opts); err != nil {
		return err
	}
	if opts.Integration && opts.Context == nil {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		opts.Context = ctx
	}

	targetServices, exactServices, err := resolveTaskTargetServices(cfg, task, serviceArgs, opts)
	if err != nil {
		return err
	}
	if len(targetServices) == 0 {
		if opts.Integration && (len(opts.Packages) > 0 || opts.Run != "" || opts.List) {
			return fmt.Errorf("focused integration selection has no runnable Go services")
		}
		printNoTaskTargets(task, opts.All)
		return nil
	}

	results, err := runTaskRequestWithConfig(cfg, TaskRequest{
		Task:          task,
		Services:      targetServices,
		ExactServices: exactServices,
		Integration:   opts.Integration,
	}, opts)
	if opts.List {
		return err
	}
	PrintTaskSummary(results)
	if err != nil {
		return err
	}
	return nil
}

func RunOrchestratedTaskRequestWithConfig(cfg *Config, req TaskRequest, opts TaskRunOptions) ([]TaskRunResult, error) {
	if req.Integration {
		opts.Integration = true
	}
	if err := validateIntegrationFocusPolicy(cfg, opts); err != nil {
		return nil, err
	}
	if opts.PreparedRun != nil {
		if opts.PythonPrepared == nil {
			preparedPython, err := probePreparedPythonForRun(cfg, opts.PreparedRun)
			if err != nil {
				return nil, err
			}
			opts.PythonPrepared = preparedPython
		}
		return RunPreparedTaskRun(opts.PreparedRun, opts)
	}
	prepared, err := PrepareTaskRun(cfg, req)
	if err != nil {
		return nil, err
	}
	if err := configureGoConcurrency(prepared.graph, opts); err != nil {
		return nil, err
	}
	if opts.Integration && (len(opts.Packages) > 0 || opts.Run != "" || opts.List) {
		if err := resolveFocusedGoSelection(prepared.graph, opts); err != nil {
			return nil, err
		}
		if opts.List {
			for node, resolved := range prepared.graph.nodes {
				if resolved.SkipReason != "" {
					fmt.Printf("[%s] skipped: %s\n", node, resolved.SkipReason)
				}
			}
			return nil, nil
		}
	}
	if opts.PythonPrepared == nil {
		preparedPython, err := probePreparedPythonForRun(cfg, prepared)
		if err != nil {
			return nil, err
		}
		opts.PythonPrepared = preparedPython
	}
	return RunPreparedTaskRun(prepared, opts)
}

func probePreparedPythonForRun(cfg *Config, run *PreparedTaskRun) (*pythonworkspace.Prepared, error) {
	selected := false
	for _, node := range run.graph.nodes {
		selected = selected || node.Service.Archetype == "python"
	}
	if !selected {
		return nil, nil
	}
	ws, err := pythonworkspace.Discover(".", cfg.Services)
	if err != nil {
		return nil, fmt.Errorf("discover Python workspace for direct task: %w", err)
	}
	prepared, err := pythonworkspace.Probe(context.Background(), ws)
	if err != nil {
		return nil, fmt.Errorf("Python task requires a prepared shared environment; run `mono check` or `mono doctor`: %w", err)
	}
	return prepared, nil
}

func validateIntegrationFocusPolicy(cfg *Config, opts TaskRunOptions) error {
	if opts.Integration && cfg != nil && cfg.Integration != nil && cfg.Integration.RequireFocus && len(opts.Packages) == 0 && opts.Run == "" && !opts.FullSuite {
		return fmt.Errorf("integration policy requires --package, --run, or explicit --full-suite")
	}
	return nil
}

func (e taskExecutor) execute(ctx context.Context, graph *taskGraph, opts TaskRunOptions) ([]TaskRunResult, error) {
	results := make([]TaskRunResult, 0, len(graph.nodes))
	resultByNode := make(map[TaskNode]TaskRunResult, len(graph.nodes))
	effectiveCacheKeys := make(map[TaskNode]string, len(graph.nodes))

	remaining := make(map[TaskNode]ResolvedTaskNode, len(graph.nodes))
	inDegree := make(map[TaskNode]int, len(graph.inDegree))
	for node, resolved := range graph.nodes {
		inDegree[node] = graph.inDegree[node]
		if resolved.SkipReason != "" {
			opts.Progress.Print(func() { e.printer.StepWarn(node.String(), "skipped: "+resolved.SkipReason) })
			result := TaskRunResult{Node: node, Status: TaskStatusSkipped, SkipReason: resolved.SkipReason}
			opts.Progress.settle(opts.progressIDs[node])
			results = append(results, result)
			resultByNode[node] = result
			continue
		}
		remaining[node] = resolved
	}

	for node := range resultByNode {
		for _, next := range graph.edges[node] {
			inDegree[next]--
		}
	}

	for len(remaining) > 0 {
		ready := make([]ResolvedTaskNode, 0)
		for node, resolved := range remaining {
			if inDegree[node] == 0 {
				ready = append(ready, resolved)
			}
		}
		if len(ready) == 0 {
			return results, fmt.Errorf("executor deadlock: no ready nodes")
		}
		sort.Slice(ready, func(i, j int) bool {
			return ready[i].Node.Service < ready[j].Node.Service
		})

		readyTasks := make([]readyTask, 0, len(ready))
		preBatch := make([]TaskRunResult, 0)
		preFailed := false
		for _, resolved := range ready {
			node := resolved.Node
			if resolved.InvocationError != "" {
				preBatch = append(preBatch, TaskRunResult{Node: node, Status: TaskStatusFailed, Err: fmt.Errorf("[%s] %s", node, resolved.InvocationError)})
				preFailed = true
				delete(remaining, node)
				continue
			}
			cmdString := commandForExecution(resolved.Service, node, resolved.Command, resolved.AffectedFiles, opts)
			commandArgs := append([]string(nil), resolved.CommandArgs...)
			var childEnv []string
			pythonSourceDigest := ""
			if resolved.Service.Archetype == "python" {
				if opts.PythonPrepared == nil || opts.PythonPrepared.Workspace == nil {
					preBatch = append(preBatch, TaskRunResult{Node: node, Status: TaskStatusFailed, Err: fmt.Errorf("[%s] Python workspace must be prepared before task execution", node)})
					preFailed = true
					delete(remaining, node)
					continue
				}
				member, ok := pythonMemberForService(opts.PythonPrepared.Workspace, resolved.Service.Name)
				if !ok {
					preBatch = append(preBatch, TaskRunResult{Node: node, Status: TaskStatusFailed, Err: fmt.Errorf("[%s] Python service has no discovered workspace member", node)})
					preFailed = true
					delete(remaining, node)
					continue
				}
				if !resolved.Override {
					commandArgs = pythonPhaseArgs(node.Task, member.Project.Name, resolved.AffectedFiles)
				}
				childEnv = pythonworkspace.ChildEnvironment(os.Environ(), opts.PythonPrepared.Workspace.RootDir)
			}
			if resolved.Override && filepath.Base(resolved.Command) == "make" {
				childEnv = withoutMakeEnvironment(childEnv)
			}
			if opts.Integration && node.Task == TaskTest {
				if len(resolved.Environment) > 0 {
					childEnv = append([]string(nil), resolved.Environment...)
				} else {
					root, err := os.Getwd()
					if err == nil {
						var serviceDir string
						serviceDir, err = filepath.Abs(resolved.Service.Path)
						if err == nil {
							childEnv, err = core.BuildEnvironment(root, serviceDir, "test.env", os.Environ())
							if err == nil {
								childEnv = core.WithDefaultCI(childEnv)
							}
						}
					}
					if err != nil {
						preBatch = append(preBatch, TaskRunResult{Node: node, Status: TaskStatusFailed, Err: fmt.Errorf("[%s] integration environment: %w", node, err)})
						preFailed = true
						delete(remaining, node)
						continue
					}
				}
			}
			baseKey := ""
			if taskUsesCache(node.Task) && !resolved.Override {
				var err error
				if resolved.Service.Archetype == "python" {
					baseKey, pythonSourceDigest, err = buildPythonTaskCacheKey(resolved.Service, node.Task, append([]string{"uv"}, commandArgs...), childEnv, opts.PythonPrepared.Workspace, opts.PythonPrepared.Runtime)
				} else if opts.Integration && node.Task == TaskTest {
					cacheCommand := cmdString + "\nintegration-preflight=" + resolved.Service.IntegrationPreflight
					baseKey, err = buildIntegrationTaskCacheKey(resolved.Service, node.Task, cacheCommand, childEnv)
				} else {
					baseKey, err = buildTaskCacheKey(resolved.Service, node.Task, cmdString)
				}
				if err != nil {
					preBatch = append(preBatch, TaskRunResult{Node: node, Status: TaskStatusFailed, Err: err})
					preFailed = true
					delete(remaining, node)
					continue
				}
			}
			depKeys := make([]string, 0, len(graph.reverse[node]))
			for _, dep := range graph.reverse[node] {
				key := effectiveCacheKeys[dep]
				if key == "" {
					continue
				}
				depKeys = append(depKeys, key)
			}
			readyTasks = append(readyTasks, readyTask{
				resolved:           resolved,
				cacheKey:           composeExecutionCacheKey(baseKey, depKeys),
				env:                childEnv,
				args:               commandArgs,
				pythonSourceDigest: pythonSourceDigest,
			})
		}

		batch := e.runReadyBatch(ctx, readyTasks, opts)
		failed := preFailed
		for _, result := range preBatch {
			results = append(results, result)
			resultByNode[result.Node] = result
			opts.Progress.settle(opts.progressIDs[result.Node])
		}
		for _, result := range batch {
			results = append(results, result)
			resultByNode[result.Node] = result
			delete(remaining, result.Node)
			for _, task := range readyTasks {
				if task.resolved.Node == result.Node {
					effectiveCacheKeys[result.Node] = task.cacheKey
					break
				}
			}
			if result.Status == TaskStatusFailed {
				failed = true
				if !opts.ContinueOnFailure && !continueOnFailure(result.Node.Task) {
					continue
				}
			}
			for _, next := range graph.edges[result.Node] {
				inDegree[next]--
			}
		}
		if failed && !opts.ContinueOnFailure && !continueOnFailure(ready[0].Node.Task) {
			for node := range remaining {
				opts.Progress.Print(func() { e.printer.StepWarn(node.String(), "skipped: blocked by earlier task failure") })
				result := TaskRunResult{Node: node, Status: TaskStatusSkipped, SkipReason: "blocked by earlier task failure"}
				opts.Progress.settle(opts.progressIDs[node])
				results = append(results, result)
				delete(remaining, node)
			}
			break
		}
	}

	sort.Slice(results, func(i, j int) bool {
		return results[i].Node.String() < results[j].Node.String()
	})

	summary := summarizeTaskResults(results)
	if summary.Failed > 0 {
		failures := make([]error, 0, summary.Failed)
		for _, result := range results {
			if result.Status != TaskStatusFailed || result.Err == nil {
				continue
			}
			failures = append(failures, fmt.Errorf("[%s] %w", result.Node, result.Err))
		}
		if len(failures) > 0 {
			return results, fmt.Errorf("%d task(s) failed: %w", summary.Failed, errors.Join(failures...))
		}
		return results, fmt.Errorf("%d task(s) failed", summary.Failed)
	}
	return results, nil
}

func (e taskExecutor) runReadyBatch(ctx context.Context, ready []readyTask, opts TaskRunOptions) []TaskRunResult {
	if len(ready) == 0 {
		return nil
	}

	if opts.Concurrency < 1 {
		opts.Concurrency = 1
	}

	sem := make(chan struct{}, opts.Concurrency)
	results := make([]TaskRunResult, len(ready))
	var wg sync.WaitGroup

	for i := range ready {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[idx] = e.runNode(ctx, ready[idx], opts)
		}(i)
	}

	wg.Wait()
	return results
}

func (e taskExecutor) runNode(ctx context.Context, task readyTask, opts TaskRunOptions) TaskRunResult {
	node := task.resolved.Node
	progressID := opts.progressIDs[node]
	defer opts.Progress.settle(progressID)
	printer := e.printer
	var stdoutCapture *bytes.Buffer
	var stderrCapture *bytes.Buffer
	var stdoutWriter io.Writer
	var stderrWriter io.Writer
	if opts.BufferOutput {
		stdoutCapture = &bytes.Buffer{}
		stderrCapture = &bytes.Buffer{}
		printer = output.NewPrinterWithMode(stdoutCapture, stderrCapture, e.printer.Mode())
		stdoutWriter = stdoutCapture
		stderrWriter = stderrCapture
	}
	cmdString := commandForExecution(task.resolved.Service, node, task.resolved.Command, task.resolved.AffectedFiles, opts)
	if opts.Integration && node.Task == TaskTest && strings.TrimSpace(task.resolved.Service.IntegrationPreflight) != "" {
		if err := runIntegrationPreflight(ctx, task.resolved.Service, node, task.resolved.Service.IntegrationPreflight, task.env, printer); err != nil {
			return TaskRunResult{Node: node, Status: TaskStatusFailed, Err: err}
		}
	}
	focused := opts.Integration && (len(opts.Packages) > 0 || opts.Run != "")
	usesCache := taskUsesCache(node.Task) && !focused && !task.resolved.Override
	cacheKey := task.cacheKey
	if usesCache {
		entry, hit, err := e.cache.load(cacheKey)
		if err != nil {
			return TaskRunResult{Node: node, Status: TaskStatusFailed, Err: err}
		}
		if !opts.NoCache && hit && entry.Key != "" {
			opts.Progress.Print(func() { printer.Summary(fmt.Sprintf("[cached] [%s] skipped", node.String())) })
			return TaskRunResult{Node: node, Status: TaskStatusSkipped, SkipReason: "cached", Cached: true}
		}
		if reason := cacheMissReason(opts.NoCache, hit); reason != "" {
			printer.StepWarn(node.String(), "cache miss: "+reason)
		}
	}

	argv := executionArgv(task.resolved.Service, node, cmdString, task.args, opts)
	printer.StepStart(node.String(), fmt.Sprintf("command %s cwd %s", displayArgv(argv), task.resolved.Service.Path))
	if err := runTaskCommandWithArgs(ctx, printer, task.resolved.Service, node, cmdString, task.args, stdoutWriter, stderrWriter, opts, task.env); err != nil {
		e.replayTaskTranscript(stdoutCapture, stderrCapture, opts.Progress)
		return TaskRunResult{Node: node, Status: TaskStatusFailed, Err: err}
	}

	if usesCache {
		if task.resolved.Service.Archetype == "python" {
			post, err := pythonWorkspaceSourceDigest(opts.PythonPrepared.Workspace)
			if err != nil {
				return TaskRunResult{Node: node, Status: TaskStatusFailed, Err: fmt.Errorf("could not verify Python inputs after phase: %w", err)}
			}
			if post != task.pythonSourceDigest {
				return TaskRunResult{Node: node, Status: TaskStatusSucceeded}
			}
		}
		storeErr := e.cache.store(taskCacheEntry{
			Key:       cacheKey,
			Service:   node.Service,
			Task:      node.Task,
			CreatedAt: time.Now().UTC(),
		})
		if storeErr != nil {
			opts.Progress.Print(func() {
				fmt.Fprintf(e.stderrWriter(), "[%s] warning: failed to write cache entry: %v\n", node, storeErr)
			})
		}
	}

	return TaskRunResult{Node: node, Status: TaskStatusSucceeded}
}

func displayArgv(argv []string) string {
	quoted := make([]string, len(argv))
	for i, arg := range argv {
		quoted[i] = fmt.Sprintf("%q", arg)
	}
	return strings.Join(quoted, " ")
}

func pythonMemberForService(ws *pythonworkspace.Workspace, name string) (pythonworkspace.Member, bool) {
	for _, member := range ws.Configured {
		if member.ServiceName == name {
			return member, true
		}
	}
	return pythonworkspace.Member{}, false
}

func pythonPhaseArgs(task TaskName, packageName string, files []string) []string {
	args := []string{"run", "--project", ".", "--no-sync", "--package", packageName, "python", "-m"}
	switch task {
	case TaskFix:
		return append(args, "ruff", "check", "--fix", "--no-unsafe-fixes", ".")
	case TaskFormat:
		args = append(args, "ruff", "format", "--")
		if len(files) == 0 {
			return append(args, ".")
		}
		return append(args, files...)
	case TaskLint:
		return append(args, "ruff", "check", ".")
	case TaskTypecheck:
		return append(args, "ty", "check", ".")
	case TaskTest:
		return append(args, "pytest", ".")
	default:
		return args
	}
}

func runIntegrationPreflight(ctx context.Context, svc Service, node TaskNode, command string, env []string, printer output.Printer) error {
	parts := strings.Fields(command)
	cmd, err := commandFromParts(ctx, parts)
	if err != nil {
		return fmt.Errorf("[%s] integration preflight: %w", node, err)
	}
	dir, err := filepath.Abs(svc.Path)
	if err != nil {
		return err
	}
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout = output.NewPrefixWriter(fmt.Sprintf("[%s preflight]", node), os.Stdout)
	cmd.Stderr = output.NewPrefixWriter(fmt.Sprintf("[%s preflight]", node), os.Stderr)
	printer.StepStart(node.String(), "integration preflight")
	if err := cmd.Run(); err != nil {
		printer.StepErr(node.String(), "integration preflight failed")
		return fmt.Errorf("[%s] integration preflight failed: %w", node, err)
	}
	printer.StepOK(node.String(), "integration preflight passed")
	return nil
}

func (e taskExecutor) replayTaskTranscript(stdoutCapture, stderrCapture *bytes.Buffer, progress *TaskProgressSession) {
	print := func() {
		stdout := e.stdoutWriter()
		stderr := e.stderrWriter()
		if stdoutCapture != nil && stdoutCapture.Len() > 0 {
			_, _ = io.Copy(stdout, stdoutCapture)
		}
		if stderrCapture != nil && stderrCapture.Len() > 0 {
			_, _ = io.Copy(stderr, stderrCapture)
		}
	}
	progress.Print(print)
}

func (e taskExecutor) stdoutWriter() io.Writer {
	if e.stdout != nil {
		return e.stdout
	}
	return os.Stdout
}

func (e taskExecutor) stderrWriter() io.Writer {
	if e.stderr != nil {
		return e.stderr
	}
	return os.Stderr
}

func taskUsesCache(task TaskName) bool {
	return task != TaskAudit
}

func withoutMakeEnvironment(env []string) []string {
	if env == nil {
		env = core.WithDefaultCI(os.Environ())
	}
	out := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if key == "MAKEFILES" || key == "MAKEFLAGS" || key == "MFLAGS" {
			continue
		}
		out = append(out, entry)
	}
	return out
}

func executionArgv(svc Service, node TaskNode, cmdString string, extraArgs []string, opts TaskRunOptions) []string {
	if override, ok := svc.Overrides[string(node.Task)]; ok && len(override.Command) > 0 && !opts.Integration {
		// Command and args already contain the bound argv from the prepared node.
		// Never re-resolve a managed runner here: a disappearing recipe must not
		// fall back to the runner's ancestor search.
		return append([]string{cmdString}, extraArgs...)
	}
	return append(strings.Fields(cmdString), extraArgs...)
}

func continueOnFailure(task TaskName) bool {
	return task == TaskAudit
}

func commandForExecution(svc Service, node TaskNode, command string, affectedFiles []string, opts TaskRunOptions) string {
	trimmed := strings.TrimSpace(command)
	trimmed = appendFormatFilesToCommand(svc, node, trimmed, affectedFiles)
	if node.Task != TaskTest || (svc.Archetype != "go" && svc.Archetype != "go-tui") {
		return trimmed
	}
	if opts.JUnitDir != "" {
		trimmed = strings.Replace(trimmed, "go test", "go test -json", 1)
	}
	focused := opts.Integration && (len(opts.Packages) > 0 || opts.Run != "")
	if !opts.NoCache && !focused && opts.JUnitDir == "" {
		return trimmed
	}
	if !strings.HasPrefix(trimmed, "go test") || strings.Contains(trimmed, "-count=") {
		return trimmed
	}
	return trimmed + " -count=1"
}

func appendFormatFilesToCommand(svc Service, node TaskNode, command string, affectedFiles []string) string {
	if node.Task != TaskFormat || len(affectedFiles) == 0 || svc.Archetype == "go" || svc.Archetype == "go-tui" {
		return command
	}

	files := append([]string(nil), affectedFiles...)
	sort.Strings(files)
	switch svc.Archetype {
	case "react", "ts-ink", "ts-node", "ts-lib":
		return command + " -- " + strings.Join(files, " ")
	default:
		return command
	}
}

func composeExecutionCacheKey(baseKey string, dependencyKeys []string) string {
	if len(dependencyKeys) == 0 {
		return baseKey
	}
	keys := append([]string(nil), dependencyKeys...)
	sort.Strings(keys)
	h := sha256.New()
	_, _ = h.Write([]byte(baseKey))
	_, _ = h.Write([]byte{'\n'})
	for _, key := range keys {
		_, _ = h.Write([]byte(key))
		_, _ = h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func runTaskCommand(ctx context.Context, printer output.Printer, svc Service, node TaskNode, cmdString string, stdoutWriter, stderrWriter io.Writer, opts TaskRunOptions, childEnv []string) error {
	return runTaskCommandWithArgs(ctx, printer, svc, node, cmdString, nil, stdoutWriter, stderrWriter, opts, childEnv)
}

func runTaskCommandWithArgs(ctx context.Context, printer output.Printer, svc Service, node TaskNode, cmdString string, extraArgs []string, stdoutWriter, stderrWriter io.Writer, opts TaskRunOptions, childEnv []string) error {
	printer.StepStart(node.String(), "start")
	absPath, err := filepath.Abs(svc.Path)
	if err != nil {
		return err
	}

	parts := executionArgv(svc, node, cmdString, extraArgs, opts)
	var cmd *exec.Cmd
	if override, ok := svc.Overrides[string(node.Task)]; ok && len(override.Command) > 0 && !opts.Integration {
		if len(parts) == 0 {
			return fmt.Errorf("[%s] empty override command", node)
		}
		cmd = exec.CommandContext(ctx, parts[0], parts[1:]...)
	} else {
		cmd, err = commandFromParts(ctx, parts)
	}
	if err != nil {
		return fmt.Errorf("[%s] %w", node, err)
	}
	cmd.Dir = absPath
	if childEnv != nil {
		cmd.Env = childEnv
	} else {
		cmd.Env = core.WithDefaultCI(cmd.Environ())
	}
	if stdoutWriter == nil {
		stdoutWriter = os.Stdout
	}
	if stderrWriter == nil {
		stderrWriter = os.Stderr
	}
	stdoutPrefix := output.NewPrefixWriter(fmt.Sprintf("[%s]", node), stdoutWriter)
	var junitEvents bytes.Buffer
	reportJUnit := opts.JUnitDir != "" && node.Task == TaskTest && (svc.Archetype == "go" || svc.Archetype == "go-tui")
	if reportJUnit {
		cmd.Stdout = io.MultiWriter(stdoutPrefix, &junitEvents)
	} else {
		cmd.Stdout = stdoutPrefix
	}
	cmd.Stderr = output.NewPrefixWriter(fmt.Sprintf("[%s]", node), stderrWriter)
	cmd.Stdin = os.Stdin

	commandStartedAt := time.Now()
	if err := cmd.Start(); err != nil {
		printer.StepErr(node.String(), "failed")
		return err
	}
	progressID := opts.progressIDs[node]
	opts.Progress.start(progressID)
	waitErr := cmd.Wait()
	duration := time.Since(commandStartedAt)
	opts.Progress.settle(progressID)
	opts.Progress.executed(taskTimingKey{Service: node.Service, Task: string(node.Task), Integration: opts.Integration}, duration)
	var reportErr error
	if reportJUnit {
		reportErr = writeGoTestJUnit(opts.JUnitDir, svc, junitEvents.Bytes())
	}
	if waitErr != nil || reportErr != nil {
		printer.StepErr(node.String(), "failed")
		return errors.Join(waitErr, reportErr)
	}
	printer.StepOK(node.String(), "completed")
	return nil
}
