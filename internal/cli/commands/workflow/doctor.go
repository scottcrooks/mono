package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/scottcrooks/mono/internal/cli/core"
	"github.com/scottcrooks/mono/internal/cli/output"
	"github.com/scottcrooks/mono/internal/cli/pythonworkspace"
	"github.com/scottcrooks/mono/internal/cli/tasks"
	"github.com/scottcrooks/mono/internal/cli/validation"
)

type doctorCommand struct{}

var runServicePNPMInstall = installPNPMDependencies

type doctorFailure struct {
	message  string
	exitCode int
}

func init() {
	registerCommand("doctor", &doctorCommand{})
}

// Run performs environment health checks and fixes
func (c *doctorCommand) Run(_ []string) error {
	p := output.DefaultPrinter()
	p.Section("Checking development environment...")
	p.Blank()

	shouldValidateManifest := fileExists("services.yaml")
	failures := make([]doctorFailure, 0)
	recordFailure := func(message string, err error) {
		exitCode := core.ExitCodeGeneric
		if codeErr, ok := core.AsExitCodeError(err); ok {
			exitCode = codeErr.ExitCode()
		}
		failures = append(failures, doctorFailure{
			message:  message,
			exitCode: exitCode,
		})
	}

	// uv is an unconditional prerequisite, including repositories without a
	// services manifest or configured Python members.
	uvVersion, uvErr := doctorUVVersion()
	p.Summary("uv:")
	if uvErr != nil {
		p.StepErr("doctor", "uv is NOT installed or usable")
		p.Summary("  Install from: https://docs.astral.sh/uv/getting-started/installation/")
		recordFailure(fmt.Sprintf("uv is not installed or usable: %v", uvErr), uvErr)
	} else {
		p.Summary(uvVersion)
		p.StepOK("doctor", "uv is installed")
	}
	p.Blank()

	var pythonConfig *core.Config

	// Check Go
	goInstalled := false
	p.Summary("Go (1.25.7+):")
	if err := checkCommand("go", "version"); err != nil {
		p.StepErr("doctor", "Go is NOT installed")
		p.Summary("  Install from: https://go.dev/dl/")
		recordFailure("Go is not installed", err)
	} else {
		goInstalled = true
		cmd := core.CommandWithDefaultCI("go", "version")
		if output, err := cmd.Output(); err == nil {
			p.Summary(strings.TrimSpace(string(output)))
			p.StepOK("doctor", "Go is installed")
		}
	}
	p.Blank()

	// Check go fix support (required by verification workflow)
	if goInstalled {
		p.Summary("go fix support:")
		if err := checkGoFixSupport(); err != nil {
			p.StepErr("doctor", "go fix is NOT available")
			p.Summary(fmt.Sprintf("  %v", err))
			printGoToolchainDiagnostics()
			p.Summary("  Reinstall/upgrade Go from: https://go.dev/dl/")
			recordFailure("go fix is not available", err)
		} else {
			p.Summary("available")
			p.StepOK("doctor", "go fix is available")
		}
		p.Blank()
	}

	// Check Node.js
	p.Summary("Node.js (22.x+):")
	if err := checkCommand("node", "--version"); err != nil {
		p.StepErr("doctor", "Node.js is NOT installed")
		p.Summary("  Install from: https://nodejs.org/ or use nvm")
		recordFailure("Node.js is not installed", err)
	} else {
		cmd := core.CommandWithDefaultCI("node", "--version")
		if output, err := cmd.Output(); err == nil {
			p.Summary(strings.TrimSpace(string(output)))
			p.StepOK("doctor", "Node.js is installed")
		}
	}
	p.Blank()

	// Check pnpm (auto-install if missing)
	pnpmInstalled := false
	p.Summary("pnpm (10.x+):")
	if err := checkCommand("pnpm", "--version"); err != nil {
		p.StepErr("doctor", "pnpm is NOT installed")
		p.StepStart("doctor", "Installing pnpm...")
		installCmd := core.CommandWithDefaultCI("npm", "install", "-g", "pnpm")
		installCmd.Env = core.WithDefaultCI(installCmd.Environ())
		installCmd.Stdout = os.Stdout
		installCmd.Stderr = os.Stderr
		if err := installCmd.Run(); err != nil {
			p.StepErr("doctor", "Failed to install pnpm")
			recordFailure("pnpm installation failed", err)
		} else {
			pnpmInstalled = true
			p.StepOK("doctor", "pnpm installed successfully")
		}
	} else {
		pnpmInstalled = true
		cmd := core.CommandWithDefaultCI("pnpm", "--version")
		if output, err := cmd.Output(); err == nil {
			p.Summary(strings.TrimSpace(string(output)))
			p.StepOK("doctor", "pnpm is installed")
		}
	}
	p.Blank()

	// Check kubectl (optional - only needed for mono infra)
	p.Summary("kubectl (optional):")
	if err := checkCommand("kubectl", "version", "--client"); err != nil {
		p.Summary("not installed")
	} else {
		cmd := core.CommandWithDefaultCI("kubectl", "version", "--client")
		if output, err := cmd.Output(); err == nil {
			// Extract just the version line
			lines := strings.Split(string(output), "\n")
			if len(lines) > 0 {
				p.Summary(strings.TrimSpace(lines[0]))
			}
		}
	}
	p.Blank()

	// Prepare and install Go tools declared in go.mod
	p.StepStart("doctor", "Checking declared Go tools from go.mod...")
	if !fileExists("go.mod") {
		p.StepWarn("doctor", "go.mod not found; skipping Go tool checks")
	} else if !goInstalled {
		p.StepWarn("doctor", "Go is unavailable; skipping Go tool checks")
	} else {
		for _, failure := range checkGoTools(p, os.Stderr).failures {
			recordFailure(failure, nil)
		}
	}
	p.Blank()

	// Install pnpm dependencies
	p.StepStart("doctor", "Installing pnpm dependencies...")
	if !fileExists("package.json") {
		p.StepWarn("doctor", "package.json not found; skipping pnpm install")
	} else if !pnpmInstalled {
		p.StepWarn("doctor", "pnpm is unavailable; skipping pnpm install")
	} else {
		pnpmCmd := core.CommandWithDefaultCI("pnpm", "install", "--frozen-lockfile")
		pnpmCmd.Env = core.WithDefaultCI(pnpmCmd.Environ())
		pnpmCmd.Stdout = os.Stdout
		pnpmCmd.Stderr = os.Stderr
		if err := pnpmCmd.Run(); err != nil {
			p.StepErr("doctor", fmt.Sprintf("Failed to install pnpm dependencies: %v", err))
			recordFailure(fmt.Sprintf("pnpm dependency installation failed: %v", err), err)
		} else {
			p.StepOK("doctor", "pnpm dependencies installed")
		}
	}
	p.Blank()

	// Verify mono tool
	p.StepStart("doctor", "Verifying mono tool...")
	if !shouldValidateManifest {
		p.StepWarn("doctor", "services.yaml not found; skipping service verification")
	} else {
		cfg, err := core.LoadConfig()
		if err != nil {
			p.StepErr("doctor", fmt.Sprintf("Failed to load services config: %v", err))
			recordFailure(fmt.Sprintf("services config load failed: %v", err), err)
		} else {
			pythonConfig = cfg
			if err := listServices(); err != nil {
				p.StepErr("doctor", fmt.Sprintf("Failed to list services: %v", err))
				recordFailure(fmt.Sprintf("service verification failed: %v", err), err)
			} else {
				p.Blank()
				p.StepStart("doctor", "Ensuring service task defaults...")
				updated, err := ensureServiceTaskDefaults(cfg)
				if err != nil {
					p.StepErr("doctor", fmt.Sprintf("Failed to ensure service task defaults: %v", err))
					recordFailure(fmt.Sprintf("service task defaults failed: %v", err), err)
				} else if len(updated) == 0 {
					p.StepOK("doctor", "Service task defaults are configured")
				} else {
					sort.Strings(updated)
					for _, svc := range updated {
						p.Summary(fmt.Sprintf("  Updated service task defaults for %s", svc))
					}
					p.StepOK("doctor", fmt.Sprintf("Configured service task defaults for %d service(s)", len(updated)))
				}
				p.Blank()
				p.StepStart("doctor", "Installing service dependencies...")
				nonPythonCfg := &core.Config{}
				for _, svc := range cfg.Services {
					if svc.Archetype != "python" {
						nonPythonCfg.Services = append(nonPythonCfg.Services, svc)
					}
				}
				installed, err := installServiceDependencies(nonPythonCfg)
				if err != nil {
					p.StepErr("doctor", fmt.Sprintf("Failed to install service dependencies: %v", err))
					recordFailure(fmt.Sprintf("service dependency installation failed: %v", err), err)
				} else if len(installed) == 0 {
					p.StepOK("doctor", "Service dependencies are installed")
				} else {
					sort.Strings(installed)
					for _, svc := range installed {
						p.Summary(fmt.Sprintf("  Installed service dependencies for %s", svc))
					}
					p.StepOK("doctor", fmt.Sprintf("Installed service dependencies for %d service(s)", len(installed)))
				}
				p.Blank()
			}
		}
	}
	p.Blank()

	failures = append(failures, checkDoctorPythonReadiness(p, pythonConfig, uvVersion, uvErr)...)
	p.Blank()

	p.StepStart("doctor", "Installing git hooks...")
	if err := installGitHooks(); err != nil {
		p.StepErr("doctor", fmt.Sprintf("Failed to install git hooks: %v", err))
		recordFailure(fmt.Sprintf("git hook setup failed: %v", err), err)
	} else {
		p.StepOK("doctor", "Git hooks configured")
	}
	p.Blank()

	if shouldValidateManifest {
		if err := validateManifestForDoctor("services.yaml", os.Stdout); err != nil {
			recordFailure(err.Error(), err)
		}
		p.Blank()
	}

	return finishDoctor(p, failures)
}

func doctorUVVersion() (string, error) {
	cmd := pythonworkspace.UVCommand(context.Background(), []string{"--version"})
	cmd.Stdout = nil
	cmd.Stderr = nil
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("uv --version: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

func checkDoctorPythonReadiness(p output.Printer, cfg *core.Config, uvVersion string, uvErr error) []doctorFailure {
	var services []core.Service
	if cfg != nil {
		services = cfg.Services
	}
	configured := false
	for _, svc := range services {
		if svc.Archetype == "python" {
			configured = true
			break
		}
	}

	p.Summary("Python uv workspace readiness:")
	declared, err := pythonworkspace.RootWorkspaceDeclared(".")
	if err != nil {
		p.StepErr("doctor", err.Error())
		return []doctorFailure{{message: err.Error(), exitCode: core.ExitCodeValidation}}
	}
	if !declared {
		if configured {
			message := "configured Python services require a repository-root uv workspace in pyproject.toml"
			p.StepErr("doctor", message)
			return []doctorFailure{{message: message, exitCode: core.ExitCodeValidation}}
		}
		p.StepWarn("doctor", "No root uv workspace or configured Python members; skipping Python setup")
		return nil
	}
	if uvErr != nil {
		message := "Python workspace setup and member probes are blocked because uv is unavailable"
		p.StepWarn("doctor", message)
		return nil
	}
	if cfg == nil {
		cfg = &core.Config{}
	}
	ws, err := pythonworkspace.Discover(".", cfg.Services)
	if err != nil {
		p.StepErr("doctor", fmt.Sprintf("Python workspace discovery failed: %v", err))
		return []doctorFailure{{message: fmt.Sprintf("Python workspace discovery failed: %v", err), exitCode: core.ExitCodeValidation}}
	}
	_, err = pythonworkspace.PrepareWithUVVersion(context.Background(), ws, uvVersion)
	if err != nil {
		message := fmt.Sprintf("Python workspace setup failed: %v", err)
		p.StepErr("doctor", message)
		p.Summary("  Python member probes are blocked until workspace setup succeeds")
		return []doctorFailure{{message: message, exitCode: core.ExitCodeValidation}}
	}

	failures := make([]doctorFailure, 0)
	probes := [][]string{
		{"python", "--version"},
		{"python", "-m", "ruff", "--version"},
		{"python", "-m", "ty", "--version"},
		{"python", "-m", "pytest", "--version"},
	}
	for _, member := range ws.Configured {
		p.Summary(fmt.Sprintf("  %s (%s):", member.ServiceName, member.Project.Name))
		for _, args := range probes {
			fullArgs := append([]string{"run", "--project", ".", "--no-sync", "--package", member.Project.Name}, args...)
			cmd := pythonworkspace.UVCommand(context.Background(), fullArgs)
			cmd.Dir = member.Dir
			cmd.Env = pythonworkspace.ChildEnvironment(os.Environ(), ws.RootDir)
			var stderr bytes.Buffer
			cmd.Stdout = io.Discard
			cmd.Stderr = &stderr
			if err := cmd.Run(); err != nil {
				message := fmt.Sprintf("Python probe failed for %s (%s), cwd %s, uv %s: %v: %s", member.ServiceName, member.Project.Name, member.Dir, strings.Join(fullArgs, " "), err, strings.TrimSpace(stderr.String()))
				if len(args) >= 3 && args[1] == "-m" {
					message += "; declare the tool in the root/member default dependency group, run `uv lock` at the workspace root and commit the updated lockfile, then rerun `mono doctor`"
				}
				p.StepErr("doctor", message)
				failures = append(failures, doctorFailure{message: message, exitCode: core.ExitCodeValidation})
			} else {
				p.StepOK("doctor", fmt.Sprintf("%s: %s", member.ServiceName, strings.Join(args, " ")))
			}
		}
	}
	return failures
}

// finishDoctor prints the failure summary, or the ready message when there are none.
func finishDoctor(p output.Printer, failures []doctorFailure) error {
	if len(failures) > 0 {
		p.StepErr("doctor", fmt.Sprintf("Completed with %d failure(s)", len(failures)))
		p.Summary("  Failures:")
		exitCode := core.ExitCodeValidation
		for _, failure := range failures {
			p.Summary("  - " + failure.message)
			if failure.exitCode == core.ExitCodeGeneric {
				exitCode = core.ExitCodeGeneric
			}
		}
		return core.NewExitCodeError(exitCode, fmt.Sprintf("doctor completed with %d failure(s)", len(failures)))
	}

	p.StepOK("doctor", "All checks passed! Environment is ready.")
	return nil
}

// checkCommand checks if a command is available and runs successfully
func checkCommand(name string, args ...string) error {
	cmd := core.CommandWithDefaultCI(name, args...)
	cmd.Stdout = nil
	cmd.Stderr = nil
	return cmd.Run()
}

// checkGoFixSupport verifies go fix can execute its underlying toolchain command.
func checkGoFixSupport() error {
	helpCmd := core.CommandWithDefaultCI("go", "fix", "-h")
	helpOutput, helpErr := helpCmd.CombinedOutput()
	if helpErr == nil {
		return nil
	}
	helpCombined := strings.TrimSpace(string(helpOutput))
	if strings.Contains(helpCombined, `unknown command "fix"`) {
		return fmt.Errorf("go fix command is unavailable (output: %s)", helpCombined)
	}

	cmd := core.CommandWithDefaultCI("go", "tool", "fix", "-h")
	output, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}

	combined := strings.TrimSpace(string(output))
	if strings.Contains(combined, `no such tool "fix"`) {
		return fmt.Errorf("Go toolchain is missing cmd/fix (output: %s)", combined)
	}

	// Non-zero from -h is acceptable as long as the tool exists.
	return nil
}

func printGoToolchainDiagnostics() {
	p := output.DefaultPrinter()

	cmd := core.CommandWithDefaultCI("go", "env", "GOROOT", "GOTOOLDIR", "GOVERSION")
	output, err := cmd.Output()
	if err != nil {
		p.Summary("  Unable to read Go toolchain diagnostics")
		return
	}

	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	if len(lines) >= 3 {
		p.Summary(fmt.Sprintf("  Go version: %s", lines[2]))
		p.Summary(fmt.Sprintf("  GOROOT: %s", lines[0]))
		p.Summary(fmt.Sprintf("  GOTOOLDIR: %s", lines[1]))
	}
}

func installGitHooks() error {
	p := output.DefaultPrinter()

	// Skip outside git worktrees.
	if err := checkCommand("git", "rev-parse", "--is-inside-work-tree"); err != nil {
		p.StepWarn("doctor", "Not in a git repository; skipping hook setup")
		return nil
	}

	hooksPath := ".githooks"
	preCommitHook := filepath.Join(hooksPath, "pre-commit")

	if err := os.MkdirAll(hooksPath, 0o755); err != nil {
		return fmt.Errorf("create hooks directory: %w", err)
	}

	// Configure repository-local hooks path.
	gitConfigCmd := core.CommandWithDefaultCI("git", "config", "core.hooksPath", hooksPath)
	gitConfigCmd.Stdout = nil
	gitConfigCmd.Stderr = os.Stderr
	if err := gitConfigCmd.Run(); err != nil {
		return fmt.Errorf("set core.hooksPath: %w", err)
	}
	p.Summary(fmt.Sprintf("  Configured git core.hooksPath=%s", hooksPath))

	if commitTemplatePath := findCommitTemplatePath(); commitTemplatePath != "" {
		gitConfigCmd = core.CommandWithDefaultCI("git", "config", "commit.template", commitTemplatePath)
		gitConfigCmd.Stdout = nil
		gitConfigCmd.Stderr = os.Stderr
		if err := gitConfigCmd.Run(); err != nil {
			return fmt.Errorf("set commit.template: %w", err)
		}
		p.Summary(fmt.Sprintf("  Configured git commit.template=%s", commitTemplatePath))
	}

	if _, err := os.Stat(preCommitHook); err == nil {
		if err := os.Chmod(preCommitHook, 0o755); err != nil {
			return fmt.Errorf("chmod pre-commit hook: %w", err)
		}
	}

	return nil
}

func findCommitTemplatePath() string {
	candidates := []string{
		".gitmessage",
		filepath.Join(".github", ".gitmessage"),
	}
	for _, path := range candidates {
		if fileExists(path) {
			return path
		}
	}
	return ""
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func ensureServiceTaskDefaults(cfg *core.Config) ([]string, error) {
	updated := make([]string, 0)
	for _, svc := range cfg.Services {
		if strings.TrimSpace(svc.Path) == "" {
			continue
		}

		changed := false
		var err error
		switch svc.Archetype {
		case "react":
			changed, err = ensureReactServiceDefaults(svc)
		case "ts-node", "ts-lib":
			changed, err = ensureTypeScriptFormatDefaults(svc)
		default:
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", svc.Name, err)
		}
		if changed {
			updated = append(updated, svc.Name)
		}
	}
	return updated, nil
}

func ensureReactServiceDefaults(svc core.Service) (bool, error) {
	pkgPath := filepath.Join(svc.Path, "package.json")
	data, err := os.ReadFile(pkgPath)
	if err != nil {
		return false, fmt.Errorf("read %s: %w", pkgPath, err)
	}

	var pkg map[string]any
	if err := json.Unmarshal(data, &pkg); err != nil {
		return false, fmt.Errorf("parse %s: %w", pkgPath, err)
	}

	scripts := jsonObjectMap(pkg["scripts"])
	if scripts == nil {
		scripts = map[string]any{}
	}
	devDependencies := jsonObjectMap(pkg["devDependencies"])
	if devDependencies == nil {
		devDependencies = map[string]any{}
	}

	changed := false
	for name, cmd := range defaultReactScripts() {
		if strings.TrimSpace(stringValue(scripts[name])) != "" {
			continue
		}
		scripts[name] = cmd
		changed = true
	}
	for name, version := range defaultReactDevDependencies() {
		if strings.TrimSpace(stringValue(devDependencies[name])) != "" {
			continue
		}
		devDependencies[name] = version
		changed = true
	}
	created, err := ensureReactConfigFiles(svc)
	if err != nil {
		return false, err
	}
	if created {
		changed = true
	}
	if !changed {
		return false, nil
	}

	pkg["scripts"] = scripts
	pkg["devDependencies"] = devDependencies
	formatted, err := json.MarshalIndent(pkg, "", "  ")
	if err != nil {
		return false, fmt.Errorf("marshal %s: %w", pkgPath, err)
	}
	formatted = append(formatted, '\n')
	if err := os.WriteFile(pkgPath, formatted, 0o644); err != nil {
		return false, fmt.Errorf("write %s: %w", pkgPath, err)
	}
	return true, nil
}

func defaultReactScripts() map[string]string {
	return map[string]string{
		"audit":     "pnpm audit --prod",
		"format":    "prettier --write .",
		"lint":      "eslint .",
		"test":      "vitest run --passWithNoTests",
		"typecheck": "tsc -b",
	}
}

func defaultReactDevDependencies() map[string]string {
	return map[string]string{
		"@eslint/js":                  "^9.18.0",
		"eslint":                      "^9.18.0",
		"eslint-plugin-react-hooks":   "^5.1.0",
		"eslint-plugin-react-refresh": "^0.4.18",
		"globals":                     "^15.14.0",
		"jsdom":                       "^25.0.0",
		"prettier":                    "^3.6.0",
		"typescript-eslint":           "^8.20.0",
		"vitest":                      "^3.0.0",
	}
}

func ensureTypeScriptFormatDefaults(svc core.Service) (bool, error) {
	pkgPath := filepath.Join(svc.Path, "package.json")
	data, err := os.ReadFile(pkgPath)
	if err != nil {
		return false, fmt.Errorf("read %s: %w", pkgPath, err)
	}

	var pkg map[string]any
	if err := json.Unmarshal(data, &pkg); err != nil {
		return false, fmt.Errorf("parse %s: %w", pkgPath, err)
	}

	scripts := jsonObjectMap(pkg["scripts"])
	if scripts == nil {
		scripts = map[string]any{}
	}
	devDependencies := jsonObjectMap(pkg["devDependencies"])
	if devDependencies == nil {
		devDependencies = map[string]any{}
	}

	changed := false
	if strings.TrimSpace(stringValue(scripts["format"])) == "" {
		scripts["format"] = "prettier --write ."
		changed = true
	}
	if strings.TrimSpace(stringValue(devDependencies["prettier"])) == "" {
		devDependencies["prettier"] = "^3.6.0"
		changed = true
	}
	if !changed {
		return false, nil
	}

	pkg["scripts"] = scripts
	pkg["devDependencies"] = devDependencies
	formatted, err := json.MarshalIndent(pkg, "", "  ")
	if err != nil {
		return false, fmt.Errorf("marshal %s: %w", pkgPath, err)
	}
	formatted = append(formatted, '\n')
	if err := os.WriteFile(pkgPath, formatted, 0o644); err != nil {
		return false, fmt.Errorf("write %s: %w", pkgPath, err)
	}
	return true, nil
}

func ensureReactConfigFiles(svc core.Service) (bool, error) {
	files := map[string]string{
		filepath.Join(svc.Path, "vitest.config.ts"): reactVitestConfigTemplate,
	}
	createdAny := false
	for path, content := range files {
		created, err := ensureFileWithContents(path, content)
		if err != nil {
			return false, err
		}
		if created {
			createdAny = true
		}
	}
	return createdAny, nil
}

func ensureFileWithContents(path, content string) (bool, error) {
	if fileExists(path) {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, fmt.Errorf("mkdir %s: %w", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return false, fmt.Errorf("write %s: %w", path, err)
	}
	return true, nil
}

func installServiceDependencies(cfg *core.Config) ([]string, error) {
	serviceNames := make([]string, 0, len(cfg.Services))
	for _, svc := range cfg.Services {
		serviceNames = append(serviceNames, svc.Name)
	}

	targets, err := tasks.DependencyInstallTargetsForServices(cfg, serviceNames)
	if err != nil {
		return nil, err
	}

	installed := make(map[string]struct{})
	for _, target := range targets {
		if usesPNPMInstallArchetype(target.Archetype) {
			if err := runServicePNPMInstall(target.Dir, false); err != nil {
				return nil, err
			}
		} else if err := runDependencyInstallTarget(target); err != nil {
			return nil, err
		}
		for _, svc := range target.Services {
			installed[svc] = struct{}{}
		}
	}

	names := make([]string, 0, len(installed))
	for name := range installed {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

func usesPNPMInstallArchetype(archetype string) bool {
	switch archetype {
	case "react", "ts-ink", "ts-node", "ts-lib":
		return true
	default:
		return false
	}
}

func installPNPMDependencies(dir string, frozen bool) error {
	args := []string{"install"}
	if frozen {
		args = append(args, "--frozen-lockfile")
	}
	cmd := core.CommandWithDefaultCI("pnpm", args...)
	cmd.Dir = dir
	cmd.Env = core.WithDefaultCI(cmd.Environ())
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("pnpm %s in %s: %w", strings.Join(args, " "), dir, err)
	}
	return nil
}

func runDependencyInstallTarget(target tasks.DependencyInstallTarget) error {
	parts := strings.Fields(target.Command)
	cmd := core.CommandWithDefaultCI(parts[0], parts[1:]...)
	cmd.Dir = target.Dir
	cmd.Env = core.WithDefaultCI(cmd.Environ())
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s in %s: %w", target.Command, target.Dir, err)
	}
	return nil
}

func jsonObjectMap(v any) map[string]any {
	if v == nil {
		return nil
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	return obj
}

func stringValue(v any) string {
	s, _ := v.(string)
	return s
}

const reactVitestConfigTemplate = `import { defineConfig } from "vitest/config";
import react from "@vitejs/plugin-react";

export default defineConfig({
  plugins: [react()],
  test: {
    environment: "jsdom",
    passWithNoTests: true,
    css: true,
    exclude: ["**/node_modules/**", "**/tests/integration/**"],
  },
});
`

func validateManifestForDoctor(path string, out io.Writer) error {
	mode := output.DetectMode(out)
	fmt.Fprintln(out, output.ApplyStyle(mode, output.StyleInfo, "🧭 Validating manifest policy..."))
	report, err := validation.ValidateServicesManifest(path)
	if err != nil {
		return err
	}

	summaryStyle := output.StyleSuccess
	if report.HasErrors() {
		summaryStyle = output.StyleError
	} else if report.WarningCount() > 0 {
		summaryStyle = output.StyleWarn
	}
	fmt.Fprintf(out, "  %s\n", output.ApplyStyle(mode, summaryStyle,
		fmt.Sprintf("Summary: %d error(s), %d warning(s)", report.ErrorCount(), report.WarningCount())))
	if len(report.Diagnostics) == 0 {
		fmt.Fprintln(out, "  ✓ Manifest policy checks passed")
		return nil
	}

	if report.HasErrors() {
		fmt.Fprintf(out, "  %s\n", output.ApplyStyle(mode, output.StyleError, "Errors:"))
	}
	if report.WarningCount() > 0 {
		fmt.Fprintf(out, "  %s\n", output.ApplyStyle(mode, output.StyleWarn, "Warnings:"))
	}

	for _, diag := range report.Diagnostics {
		level := strings.ToUpper(string(diag.Severity))
		if level == "" {
			level = "ERROR"
		}
		labelStyle := output.StyleError
		if strings.EqualFold(level, "WARNING") {
			labelStyle = output.StyleWarn
		}
		location := diag.Path
		if diag.Line > 0 {
			location = fmt.Sprintf("%s:%d:%d", diag.Path, diag.Line, diag.Column)
		}

		label := output.ApplyStyle(mode, labelStyle, "["+level+"]")
		fmt.Fprintf(out, "    - %s [%s] %s\n", label, diag.Code, location)
		fmt.Fprintf(out, "      %s\n", diag.Message)
		if strings.TrimSpace(diag.Service) != "" {
			fmt.Fprintf(out, "      service: %s\n", diag.Service)
		}
	}
	if !report.HasErrors() {
		fmt.Fprintln(out, "  ✓ Manifest policy checks passed with warnings")
		return nil
	}

	return core.NewExitCodeError(core.ExitCodeValidation, fmt.Sprintf("manifest validation failed with %d error(s)", report.ErrorCount()))
}
