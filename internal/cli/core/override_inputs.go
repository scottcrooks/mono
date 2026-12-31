package core

import (
	"fmt"
	"path/filepath"
	"strings"
)

// ParseManagedTaskCommand recognizes the narrow just/make command surface.
func ParseManagedTaskCommand(argv []string) (runner, selector string, recipeArgs []string, managed bool, err error) {
	if len(argv) == 0 {
		return "", "", nil, false, nil
	}
	runner = filepath.Base(argv[0])
	if runner != "just" && runner != "make" {
		return runner, "", nil, false, nil
	}
	managed = true
	just := runner == "just"
	args := append([]string(nil), argv[1:]...)
	hasSelector := false
	if len(args) > 0 {
		if args[0] == "-f" || (just && args[0] == "--justfile") || (!just && args[0] == "--file") {
			if len(args) < 2 {
				return runner, "", nil, true, fmt.Errorf("%s file selector requires a path", runner)
			}
			selector, args, hasSelector = args[1], args[2:], true
		} else if strings.HasPrefix(args[0], "--justfile=") && just {
			selector, args, hasSelector = strings.TrimPrefix(args[0], "--justfile="), args[1:], true
		} else if strings.HasPrefix(args[0], "--file=") && !just {
			selector, args, hasSelector = strings.TrimPrefix(args[0], "--file="), args[1:], true
		}
	}
	if hasSelector && selector == "" {
		return runner, selector, nil, true, fmt.Errorf("%s file selector path is empty", runner)
	}
	if selector != "" && filepath.IsAbs(selector) {
		return runner, selector, nil, true, fmt.Errorf("managed %s entry point must be relative to the app directory", runner)
	}
	if len(args) == 0 {
		return runner, selector, nil, true, fmt.Errorf("managed %s override requires a recipe or target; use an app-local script for advanced options", runner)
	}
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") || (!just && strings.Contains(arg, "=")) {
			return runner, selector, nil, true, fmt.Errorf("unsupported managed %s argument %q; use an app-local script for advanced options", runner, arg)
		}
	}
	return runner, selector, args, true, nil
}
