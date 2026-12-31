package insights

import (
	"fmt"
	"strings"

	"github.com/scottcrooks/mono/internal/cli/impact"
	"github.com/scottcrooks/mono/internal/cli/output"
)

type statusCommand struct{}

func init() {
	registerCommand("status", &statusCommand{})
}

func (c *statusCommand) Run(args []string) error {
	printer := output.DefaultPrinter()

	baseRef, err := parseStatusArgs(args[2:])
	if err != nil {
		return err
	}

	cfg, err := loadConfig()
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}

	report, err := buildImpactReport(cfg, baseRef, false)
	if err != nil {
		return err
	}
	fileTargets, err := impact.BuildChangedFilesByService(cfg, baseRef)
	if err != nil {
		return fmt.Errorf("building changed file targets: %w", err)
	}
	rows := buildCheckTaskPreviewWithFileTargets(cfg, report.Impacted, fileTargets)

	printStatusSection(printer, "Changed services", report.Changed)
	printer.Blank()
	printStatusSection(printer, "Impacted services", report.Impacted)
	printer.Blank()
	printCheckTaskSection(printer, rows)
	return nil
}

func parseStatusArgs(args []string) (baseRef string, err error) {
	sawBase := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--base":
			sawBase = true
			if i+1 >= len(args) {
				return "", fmt.Errorf("--base requires a value")
			}
			baseRef = strings.TrimSpace(args[i+1])
			i++
		case strings.HasPrefix(arg, "--base="):
			sawBase = true
			baseRef = strings.TrimSpace(strings.TrimPrefix(arg, "--base="))
		default:
			return "", fmt.Errorf("unknown argument %q (usage: mono status [--base <ref>])", arg)
		}
	}
	if sawBase && strings.TrimSpace(baseRef) == "" {
		return "", fmt.Errorf("--base requires a non-empty value")
	}
	return baseRef, nil
}

func printStatusSection(printer output.Printer, title string, items []string) {
	printer.Summary(title + ":")
	if len(items) == 0 {
		printer.Summary("  (none)")
		return
	}
	for _, item := range items {
		printer.Summary("  - " + item)
	}
}

func printCheckTaskSection(printer output.Printer, rows []CheckTaskPreview) {
	printer.Summary("Planned check tasks:")
	if len(rows) == 0 {
		printer.Summary("  (none)")
		return
	}
	for _, row := range rows {
		skipped := make(map[string]bool, len(row.Skipped))
		for _, task := range row.Skipped {
			skipped[task] = true
		}
		runnable := []string{}
		for _, task := range row.Present {
			if !skipped[task] {
				runnable = append(runnable, task)
			}
		}
		skipNames := append(append([]string(nil), row.Skipped...), row.Missing...)
		present := strings.Join(runnable, ", ")
		if present == "" {
			present = "none"
		}
		missing := strings.Join(skipNames, ", ")
		if missing == "" {
			missing = "none"
		}
		printer.Summary(fmt.Sprintf("  - %s: run [%s], skip [%s]", row.Service, present, missing))
		for _, invocation := range row.Invocations {
			command := ""
			quoted := make([]string, len(invocation.Argv))
			for i, arg := range invocation.Argv {
				quoted[i] = fmt.Sprintf("%q", arg)
			}
			command = strings.Join(quoted, " ")
			if invocation.Error != "" {
				command = "error: " + invocation.Error
			}
			suffix := ""
			if invocation.SkipReason != "" {
				suffix = "; skipped: " + invocation.SkipReason
			}
			printer.Summary(fmt.Sprintf("      %s (%s): %s (cwd %s%s)", invocation.Task, invocation.Source, command, invocation.Cwd, suffix))
			if invocation.Override && invocation.Task == "format" {
				printer.Summary("      format override owns app-wide formatting; no file targets are appended")
			}
		}
	}
}
