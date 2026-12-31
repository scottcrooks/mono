package quality

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestCheckPythonRealUV(t *testing.T) {
	if os.Getenv("MONO_PYTHON_UV_E2E") != "1" {
		t.Skip("set MONO_PYTHON_UV_E2E=1 to run real uv Python check validation")
	}
	uv := os.Getenv("MONO_PYTHON_UV_BINARY")
	if !filepath.IsAbs(uv) {
		t.Fatalf("MONO_PYTHON_UV_BINARY must be an absolute path, got %q", uv)
	}
	version, err := exec.Command(uv, "--version").CombinedOutput()
	if err != nil || !strings.Contains(string(version), "uv 0.14.0") {
		t.Fatalf("R2 requires uv 0.14.0; got %q, error %v", strings.TrimSpace(string(version)), err)
	}
	root := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("pyproject.toml", "[tool.uv.workspace]\nmembers=['apps/*', 'libs/*']\n\n[dependency-groups]\ndev=['ruff==0.14.14']\n\n[tool.ruff]\nunsafe-fixes=true\n\n[tool.ruff.lint]\nextend-unsafe-fixes=['F841']\n")
	write("apps/agent/pyproject.toml", "[project]\nname='acme-agent'\nversion='0.1.0'\nrequires-python='>=3.9'\ndependencies=['acme-common']\n\n[tool.uv.sources]\nacme-common={workspace=true}\n\n[dependency-groups]\ndev=['ty==0.0.14', 'pytest==8.4.2']\n")
	write("apps/agent/main.py", "from acme_common import VALUE\n\ndef answer():\n    return VALUE\n")
	write("apps/agent/sibling.py", "value=1\n")
	write("apps/agent/test_main.py", "from main import answer\nfrom acme_common import VALUE\n\ndef test_answer():\n    assert answer() == VALUE\n")
	write("libs/common/pyproject.toml", "[project]\nname='acme-common'\nversion='0.1.0'\nrequires-python='>=3.9'\n")
	write("libs/common/src/acme_common/__init__.py", "VALUE = 1\n")
	write("apps/broken/pyproject.toml", "[project]\nname='broken-sibling'\nversion='0.1.0'\nrequires-python='>=3.9'\n")
	write("apps/broken/broken.py", "this is not valid python !!!\n")
	write("apps/broken/test_broken.py", "def test_broken():\n    assert False\n")
	write("services.yaml", "services:\n  - name: agent-api\n    kind: service\n    archetype: python\n    path: apps/agent\n")
	cmd := exec.Command(uv, "lock", "--project", root)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "UV_CACHE_DIR="+filepath.Join(t.TempDir(), "uv-cache"), "UV_PYTHON_DOWNLOADS=never")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fixture uv lock failed: %v: %s", err, output)
	}
	lockBefore, err := os.ReadFile(filepath.Join(root, "uv.lock"))
	if err != nil {
		t.Fatal(err)
	}

	// The integration gate needs a committed base so check can build a normal
	// changed-file map while --all selects every configured service.
	git := exec.Command("git", "init", "-q")
	git.Dir = root
	if out, err := git.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	for _, args := range [][]string{{"config", "user.email", "test@example.invalid"}, {"config", "user.name", "Test"}, {"add", "."}, {"commit", "-qm", "fixture"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	write("apps/agent/main.py", "import math\nfrom acme_common import VALUE\n\ndef answer():\n  unused = 1\n  return VALUE\n")

	toolRoot, err := os.MkdirTemp("", "mono-python-r2-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(toolRoot)
	mono := filepath.Join(toolRoot, "mono")
	_, source, _, _ := runtime.Caller(0)
	repoRoot := filepath.Clean(filepath.Join(filepath.Dir(source), "..", "..", "..", ".."))
	goBin := filepath.Join(runtime.GOROOT(), "bin", "go")
	build := exec.Command(goBin, "build", "-o", mono, "./cmd/mono")
	build.Dir = repoRoot
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build mono: %v: %s", err, out)
	}
	log := filepath.Join(toolRoot, "uv-forward.log")
	shimDir := filepath.Join(toolRoot, "bin")
	if err := os.MkdirAll(shimDir, 0o755); err != nil {
		t.Fatal(err)
	}
	shim := "#!/bin/sh\nprintf '%s|%s\\n' \"$PWD\" \"$*\" >> \"$MONO_R2_UV_LOG\"\nexec \"$MONO_R2_REAL_UV\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(shimDir, "uv"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	baseEnv := []string{"PATH=" + shimDir + string(os.PathListSeparator) + os.Getenv("PATH"), "MONO_R2_UV_LOG=" + log, "MONO_R2_REAL_UV=" + uv, "UV_CACHE_DIR=" + filepath.Join(toolRoot, "uv-cache"), "UV_PYTHON_DOWNLOADS=never"}
	checkAll := true
	expectedFailure := false
	invoke := func() []byte {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		args := []string{"check", "--base", "HEAD", "--no-buffer"}
		if checkAll {
			args = []string{"check", "--all", "--no-buffer"}
		}
		cmd := exec.CommandContext(ctx, mono, args...)
		cmd.Dir, cmd.Env = root, append(os.Environ(), baseEnv...)
		out, err := cmd.CombinedOutput()
		if expectedFailure && err == nil {
			t.Fatalf("expected lint failure, got success:\n%s", out)
		}
		if !expectedFailure && err != nil {
			t.Fatalf("mono check failed: %v\n%s", err, out)
		}
		return out
	}
	readLogSegment := func(offset int64) []byte {
		t.Helper()
		contents, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		if offset < 0 || offset > int64(len(contents)) {
			t.Fatalf("invalid log segment offset %d for %d bytes", offset, len(contents))
		}
		return contents[offset:]
	}
	logSize := func() int64 {
		t.Helper()
		info, err := os.Stat(log)
		if os.IsNotExist(err) {
			return 0
		}
		if err != nil {
			t.Fatal(err)
		}
		return info.Size()
	}

	// Dedicated expected-failure scenario: F841 is reported by Ruff, and the
	// product's --no-unsafe-fixes launch leaves the variable in place.
	expectedFailure = true
	firstOffset := logSize()
	first := invoke()
	if !bytes.Contains(first, []byte("F841")) {
		t.Fatalf("expected F841 diagnostic from lint phase: %s", first)
	}
	logFirst := readLogSegment(firstOffset)
	firstSource, err := os.ReadFile(filepath.Join(root, "apps/agent/main.py"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(firstSource, []byte("unused = 1")) || bytes.Contains(firstSource, []byte("import math")) {
		t.Fatalf("safe-fix behavior mismatch: F401 should be removed and unsafe F841 should remain: %q", firstSource)
	}
	for _, required := range []string{"sync --project . --locked --all-packages", "--package acme-agent", "ruff check --fix --no-unsafe-fixes .", "ruff check .", "ty check .", "pytest ."} {
		if !strings.Contains(string(logFirst), required) {
			t.Fatalf("uv launch log lacks %q: %s", required, logFirst)
		}
	}
	if !strings.Contains(string(logFirst), "ruff format -- main.py") {
		t.Fatalf("named-file format did not receive the changed member-relative file: %s", logFirst)
	}
	sibling, err := os.ReadFile(filepath.Join(root, "apps/agent/sibling.py"))
	if err != nil {
		t.Fatal(err)
	}
	if string(sibling) != "value=1\n" {
		t.Fatalf("format scope mismatch: sibling=%q", sibling)
	}
	if strings.Count(string(logFirst), "sync --project . --locked --all-packages") != 1 {
		t.Fatalf("check did not perform exactly one locked workspace sync: %s", logFirst)
	}
	if strings.Index(string(logFirst), "sync --project . --locked --all-packages") > strings.Index(string(logFirst), "--package acme-agent") {
		t.Fatalf("Python phase launched before locked workspace setup: %s", logFirst)
	}
	unsafeControl := filepath.Join(root, "apps/agent/unsafe_control.py")
	write("apps/agent/unsafe_control.py", "def unused_value():\n    unused = 1\n    return None\n")
	control := exec.Command(uv, "run", "--project", ".", "--no-sync", "--package", "acme-agent", "python", "-m", "ruff", "check", "--fix", "--unsafe-fixes", "--select", "F841", "unsafe_control.py")
	control.Dir = filepath.Join(root, "apps/agent")
	control.Env = append(os.Environ(), "UV_PROJECT_ENVIRONMENT="+filepath.Join(root, ".venv"), "UV_CACHE_DIR="+filepath.Join(toolRoot, "uv-cache"), "UV_PYTHON_DOWNLOADS=never")
	if out, err := control.CombinedOutput(); err != nil {
		t.Fatalf("unsafe Ruff control failed: %v: %s", err, out)
	}
	controlBytes, err := os.ReadFile(unsafeControl)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(controlBytes, []byte("unused = 1")) {
		t.Fatalf("unsafe Ruff control did not remove F841 variable: %q", controlBytes)
	}
	if err := os.Remove(unsafeControl); err != nil {
		t.Fatal(err)
	}

	// Return the fixture to a valid preimage for cache and editable-import runs.
	expectedFailure = false
	write("apps/agent/main.py", "from acme_common import VALUE\n\ndef answer():\n  return VALUE\n")
	validOffset := logSize()
	second := invoke()
	if !bytes.Contains(second, []byte("Check complete")) {
		t.Fatalf("warm check did not complete: %s", second)
	}
	logSecond := readLogSegment(validOffset)
	if strings.Count(string(logSecond), "--package acme-agent") != 5 || !strings.Contains(string(logSecond), "ruff format -- main.py") {
		t.Fatalf("valid source rerun did not execute all five phases with named-file format: %s", logSecond)
	}
	// The first format pass mutates source, so it must not cache that preimage.
	// One replay should run fix and format, after which the no-op result can hit.
	settleOffset := logSize()
	third := invoke()
	if !bytes.Contains(third, []byte("Check complete")) {
		t.Fatalf("post-mutation check did not complete: %s", third)
	}
	logSettle := readLogSegment(settleOffset)
	if strings.Count(string(logSettle), "--package acme-agent") != 2 || !strings.Contains(string(logSettle), "ruff check --fix --no-unsafe-fixes .") || !strings.Contains(string(logSettle), "ruff format -- main.py") {
		t.Fatalf("post-mutation rerun did not replay fix and format: %s", logSettle)
	}
	stableOffset := logSize()
	if out := invoke(); !bytes.Contains(out, []byte("Check complete")) {
		t.Fatalf("stable check did not complete: %s", out)
	}
	logThird := readLogSegment(stableOffset)
	if strings.Contains(string(logThird), "--package acme-agent") || strings.Contains(string(logThird), "ruff format") {
		t.Fatalf("stable rerun launched cached Python phases: %s", logThird)
	}
	lockAfter, err := os.ReadFile(filepath.Join(root, "uv.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(lockBefore, lockAfter) {
		t.Fatal("check modified uv.lock")
	}
	if strings.Contains(string(logThird), "--package broken-sibling") {
		t.Fatalf("unchanged broken sibling was checked: %s", logThird)
	}

	// Keep only the app configured for later passes. Its cache fingerprint must
	// still include the editable, unconfigured workspace library source.
	checkAll = true
	write("services.yaml", "services:\n  - name: agent-api\n    kind: service\n    archetype: python\n    path: apps/agent\n")
	write("libs/common/src/acme_common/__init__.py", "VALUE = 2\n")
	lockAfterBaseline, err := os.ReadFile(filepath.Join(root, "uv.lock"))
	if err != nil {
		t.Fatal(err)
	}
	libraryOffset := logSize()
	if out := invoke(); !bytes.Contains(out, []byte("Check complete")) {
		t.Fatalf("check after editable library change did not complete: %s", out)
	}
	logAfterLibrary := readLogSegment(libraryOffset)
	if strings.Count(string(logAfterLibrary), "--package acme-agent") != 5 {
		t.Fatalf("editable library change did not invalidate all app phases: %s", logAfterLibrary)
	}
	lockAfterLibrary, err := os.ReadFile(filepath.Join(root, "uv.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(lockAfterBaseline, lockAfterLibrary) {
		t.Fatal("editable library source change modified uv.lock")
	}

	// Restore the exact mutating preimage; format must run again instead of
	// reusing the key for the already formatted source.
	expectedFailure = true
	write("apps/agent/main.py", "import math\nfrom acme_common import VALUE\n\ndef answer():\n  unused = 1\n  return VALUE\n")
	replayOffset := logSize()
	if out := invoke(); !bytes.Contains(out, []byte("F841")) {
		t.Fatalf("restored preimage did not report F841: %s", out)
	}
	logAfterReplay := readLogSegment(replayOffset)
	if strings.Count(string(logAfterReplay), "--package acme-agent") != 5 || !strings.Contains(string(logAfterReplay), "ruff check --fix --no-unsafe-fixes .") || !strings.Contains(string(logAfterReplay), "ruff format -- main.py") {
		t.Fatalf("restored mutating preimage did not replay fix and format in this rerun: %s", logAfterReplay)
	}
	replayed, err := os.ReadFile(filepath.Join(root, "apps/agent/main.py"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(replayed, []byte("import math")) || !bytes.Contains(replayed, []byte("    unused = 1")) || !bytes.Contains(replayed, []byte("    return VALUE")) {
		t.Fatalf("restored preimage was not actually replayed into formatted safe-fix output: %q", replayed)
	}
	lockAfterReplay, err := os.ReadFile(filepath.Join(root, "uv.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(lockAfterBaseline, lockAfterReplay) {
		t.Fatal("restored-preimage rerun modified uv.lock")
	}
}
