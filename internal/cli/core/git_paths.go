package core

import (
	"path/filepath"
	"strings"
)

// ParseGitPaths decodes paths from Git commands invoked with -z. Git uses NUL
// as the only unambiguous delimiter; every other byte, including whitespace,
// quotes, and newlines, belongs to the path.
func ParseGitPaths(raw string) []string {
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, "\x00")
	paths := make([]string, 0, len(parts))
	for _, path := range parts {
		if path != "" {
			paths = append(paths, filepath.ToSlash(path))
		}
	}
	return paths
}
