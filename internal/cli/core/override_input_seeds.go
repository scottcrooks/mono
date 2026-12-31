package core

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
)

// OverrideInputSeeds returns services whose declared or automatically tracked
// override inputs match changed repository-relative paths.
func OverrideInputSeeds(repo string, cfg *Config, changed []string) ([]string, error) {
	if cfg == nil {
		return nil, nil
	}
	changedSet := make(map[string]struct{}, len(changed))
	for _, path := range changed {
		changedSet[filepath.ToSlash(filepath.Clean(filepath.FromSlash(path)))] = struct{}{}
	}
	if _, ok := changedSet["services.yaml"]; ok {
		return ServiceNames(cfg), nil
	}
	seeds := map[string]struct{}{}
	repoAbs, err := filepath.Abs(repo)
	if err != nil {
		return nil, err
	}
	for _, svc := range cfg.Services {
		member := filepath.Clean(filepath.FromSlash(svc.Path))
		if filepath.IsAbs(member) || member == ".." || strings.HasPrefix(member, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("service %q path escapes repository", svc.Name)
		}
		patterns := []string{}
		for _, override := range svc.Overrides {
			patterns = append(patterns, override.Inputs...)
			for _, local := range automaticInputs(override.Command) {
				patterns = append(patterns, local)
			}
		}
		for _, raw := range patterns {
			if filepath.IsAbs(raw) || strings.HasPrefix(raw, "~") {
				return nil, fmt.Errorf("service %q override input %q must be relative", svc.Name, raw)
			}
			if strings.HasPrefix(raw, "!") || !doublestar.ValidatePattern(filepath.ToSlash(raw)) {
				return nil, fmt.Errorf("service %q override input %q is not a valid glob", svc.Name, raw)
			}
			joined := filepath.Clean(filepath.Join(member, filepath.FromSlash(raw)))
			if joined == ".." || strings.HasPrefix(joined, ".."+string(filepath.Separator)) {
				return nil, fmt.Errorf("service %q override input %q escapes repository", svc.Name, raw)
			}
			abs := filepath.Join(repoAbs, joined)
			rel, relErr := filepath.Rel(repoAbs, abs)
			if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return nil, fmt.Errorf("service %q override input %q escapes repository", svc.Name, raw)
			}
			for path := range changedSet {
				matched, matchErr := doublestar.Match(filepath.ToSlash(joined), path)
				if matchErr != nil {
					return nil, fmt.Errorf("service %q override input %q: %w", svc.Name, raw, matchErr)
				}
				if matched {
					seeds[svc.Name] = struct{}{}
					break
				}
			}
		}
	}
	return SortedStringSet(seeds), nil
}

func automaticInputs(argv []string) []string {
	if len(argv) == 0 {
		return nil
	}
	base := filepath.Base(argv[0])
	inputs := []string{}
	if strings.Contains(argv[0], "/") && localRelativeInput(argv[0]) {
		inputs = append(inputs, argv[0])
	}
	if runner, selector, _, managed, err := ParseManagedTaskCommand(argv); managed && err == nil {
		if runner == "just" {
			inputs = append(inputs, "Justfile", "justfile", ".justfile")
		} else {
			inputs = append(inputs, "GNUmakefile", "makefile", "Makefile")
		}
		if selector != "" && localRelativeInput(selector) {
			inputs = append(inputs, selector)
		}
		return uniquePaths(inputs)
	}
	if (base == "sh" || base == "bash" || base == "python" || base == "python3" || base == "node") && len(argv) > 1 && !strings.HasPrefix(argv[1], "-") && localRelativeInput(argv[1]) {
		inputs = append(inputs, argv[1])
	}
	return uniquePaths(inputs)
}

func localRelativeInput(path string) bool {
	if path == "" || filepath.IsAbs(path) || path == "~" || strings.HasPrefix(path, "~/") {
		return false
	}
	clean := filepath.Clean(filepath.FromSlash(path))
	return clean != ".." && !strings.HasPrefix(clean, ".."+string(filepath.Separator))
}

func uniquePaths(paths []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, path := range paths {
		if !seen[path] {
			seen[path] = true
			out = append(out, path)
		}
	}
	return out
}

func ServiceNames(cfg *Config) []string {
	out := make([]string, 0, len(cfg.Services))
	for _, svc := range cfg.Services {
		out = append(out, svc.Name)
	}
	sort.Strings(out)
	return out
}

func SortedStringSet(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for value := range set {
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}
