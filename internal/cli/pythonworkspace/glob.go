package pythonworkspace

import (
	"fmt"
	"path"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
)

// MatchWorkspacePattern applies the subset of Rust glob semantics used by uv
// workspace member patterns. Patterns are repository-relative and use '/'.
func validateWorkspacePattern(pattern string) error {
	pattern = strings.TrimPrefix(path.Clean(pattern), "./")
	if pattern == "." || pattern == "" || strings.HasPrefix(pattern, "/") {
		return fmt.Errorf("invalid uv workspace glob %q", pattern)
	}
	for _, component := range strings.Split(strings.ReplaceAll(pattern, "\\", "\\\\"), "/") {
		if component == ".." {
			return fmt.Errorf("uv workspace glob %q escapes its root", pattern)
		}
		if strings.Contains(component, "**") && component != "**" {
			return fmt.Errorf("uv workspace glob %q has ** embedded in a path component", pattern)
		}
	}
	return nil
}

func MatchWorkspacePattern(pattern, candidate string) (bool, error) {
	if err := validateWorkspacePattern(pattern); err != nil {
		return false, err
	}
	pattern = strings.TrimPrefix(path.Clean(pattern), "./")
	candidate = strings.TrimPrefix(path.Clean(candidate), "./")
	if strings.HasSuffix(pattern, "/**") && candidate == strings.TrimSuffix(pattern, "/**") {
		return false, nil
	}
	// Rust glob treats braces and backslashes literally; quote braces for
	// doublestar rather than enabling its brace expansion extension.
	pattern = strings.ReplaceAll(pattern, "\\", "\\\\")
	pattern = strings.ReplaceAll(strings.ReplaceAll(pattern, "{", "\\{"), "}", "\\}")
	if !doublestar.ValidatePattern(pattern) {
		return false, fmt.Errorf("invalid uv workspace glob %q", pattern)
	}
	return doublestar.MatchUnvalidated(pattern, candidate), nil
}
