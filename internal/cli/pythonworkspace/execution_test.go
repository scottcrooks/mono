package pythonworkspace

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestPythonProbeRequiresPreparedEnvironment(t *testing.T) {
	root := t.TempDir()
	ws := &Workspace{RootDir: root, EnvironmentDir: filepath.Join(root, ".venv")}
	if _, err := Probe(context.Background(), ws); err == nil || !strings.Contains(err.Error(), "not prepared") {
		t.Fatalf("Probe error = %v, want missing prepared environment", err)
	}
}
