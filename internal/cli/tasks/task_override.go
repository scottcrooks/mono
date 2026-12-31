package tasks

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/scottcrooks/mono/internal/cli/core"
)

// resolveTaskOverride binds managed just/make invocations to one app-local recipe.
func resolveTaskOverride(app string, argv []string) ([]string, error) {
	if len(argv) == 0 {
		return nil, fmt.Errorf("override command is empty")
	}
	app, err := filepath.Abs(app)
	if err != nil {
		return nil, err
	}
	if resolvedApp, resolveErr := filepath.EvalSymlinks(app); resolveErr == nil {
		app = resolvedApp
	}
	base, selector, args, managed, parseErr := core.ParseManagedTaskCommand(argv)
	if !managed {
		return argv, nil
	}
	if parseErr != nil {
		return nil, parseErr
	}
	just := base == "just"
	explicit := selector != ""
	var recipe string
	if explicit {
		recipe = selector
		if !filepath.IsAbs(recipe) {
			recipe = filepath.Join(app, recipe)
		}
	} else {
		candidates := []string{"GNUmakefile", "makefile", "Makefile"}
		if just {
			candidates = []string{"Justfile", "justfile", ".justfile"}
		}
		for _, name := range candidates {
			candidate := filepath.Join(app, name)
			if info, statErr := os.Stat(candidate); statErr == nil && info.Mode().IsRegular() {
				recipe = candidate
				break
			}
		}
		if recipe == "" {
			return nil, fmt.Errorf("no app-local %s entry point in %s (expected %s)", base, app, strings.Join(candidates, ", "))
		}
	}
	resolved, err := filepath.EvalSymlinks(recipe)
	if err != nil {
		return nil, fmt.Errorf("cannot resolve %s entry point %s: %w", base, recipe, err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return nil, fmt.Errorf("cannot read %s entry point %s: %w", base, resolved, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s entry point %s is not a regular file", base, resolved)
	}
	rel, err := filepath.Rel(app, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("%s entry point %s escapes app directory %s", base, recipe, app)
	}
	out := []string{argv[0]}
	if just {
		out = append(out, "--justfile", resolved, "--working-directory", app)
	} else {
		out = append(out, "--file", resolved)
	}
	out = append(out, args...)
	return out, nil
}
