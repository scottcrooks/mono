package workflow

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/scottcrooks/mono/internal/cli/core"
	"github.com/scottcrooks/mono/internal/cli/output"
)

// goToolEnv isolates Go commands from the real home, install directory, caches
// and network. It must not be used with t.Parallel, because it sets variables.
type goToolEnv struct {
	t          *testing.T
	root       string
	installDir string
	goDir      string
}

// goToolSpec is one tool declared by a consumer module.
type goToolSpec struct {
	module string // module path, which may end in /v2
	pkg    string // package path of the tool
	dir    string // directory of the module, replacing the real one
}

func newGoToolEnv(t *testing.T, cache string) *goToolEnv {
	t.Helper()
	goPath, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("go is not on PATH: %v", err)
	}
	root := t.TempDir()
	env := &goToolEnv{
		t:          t,
		root:       root,
		installDir: filepath.Join(root, "install"),
		goDir:      filepath.Dir(goPath),
	}
	mustMkdirAll(t, env.installDir)
	mustMkdirAll(t, filepath.Join(root, "home"))
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("GOPATH", filepath.Join(root, "gopath"))
	t.Setenv("GOBIN", env.installDir)
	t.Setenv("GOCACHE", cache)
	t.Setenv("GOMODCACHE", filepath.Join(root, "modcache"))
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOENV", "off")
	t.Setenv("GOTOOLCHAIN", "local")
	t.Setenv("GOFLAGS", "")
	t.Setenv("GOWORK", "off")
	env.setPath(env.installDir)
	return env
}

// setPath puts dirs, then the directory containing go, on PATH.
func (e *goToolEnv) setPath(dirs ...string) {
	e.t.Helper()
	e.t.Setenv("PATH", strings.Join(append(dirs, e.goDir), string(os.PathListSeparator)))
}

// tool writes a tool module whose binary prints label, with the tool package
// in pkgDir (relative to the module root, "" for the root).
func (e *goToolEnv) tool(name, module, pkgDir, label string) goToolSpec {
	e.t.Helper()
	dir := filepath.Join(e.root, "tools", name)
	mustMkdirAll(e.t, filepath.Join(dir, pkgDir))
	mustWrite(e.t, filepath.Join(dir, "go.mod"), "module "+module+"\n\ngo 1.25\n")
	mustWrite(e.t, filepath.Join(dir, pkgDir, "main.go"),
		"package main\n\nfunc main() { println(\""+label+"\") }\n")
	pkg := module
	if pkgDir != "" {
		pkg += "/" + filepath.ToSlash(pkgDir)
	}
	return goToolSpec{module: module, pkg: pkg, dir: dir}
}

// consumer writes a module that declares tools in block form, with each
// replaced by its local directory, and returns its directory.
func (e *goToolEnv) consumer(name string, tools ...goToolSpec) string {
	e.t.Helper()
	dir := filepath.Join(e.root, "consumers", name)
	mustMkdirAll(e.t, dir)
	var b strings.Builder
	b.WriteString("module example.com/consumer\n\ngo 1.25\n\ntool (\n")
	for _, tool := range tools {
		b.WriteString("\t" + tool.pkg + "\n")
	}
	b.WriteString(")\n\nrequire (\n")
	for _, tool := range tools {
		version := "v0.0.0"
		if strings.HasSuffix(tool.module, "/v2") {
			version = "v2.0.0"
		}
		b.WriteString("\t" + tool.module + " " + version + "\n")
	}
	b.WriteString(")\n\n")
	for _, tool := range tools {
		b.WriteString("replace " + tool.module + " => " + strconv.Quote(tool.dir) + "\n")
	}
	mustWrite(e.t, filepath.Join(dir, "go.mod"), b.String())
	return dir
}

// goRefusesToOverwriteScripts reports whether this toolchain's go install fails
// when a script occupies the target path. Go 1.26 does; Go 1.25.0 replaces it.
func (e *goToolEnv) goRefusesToOverwriteScripts() bool {
	e.t.Helper()
	probe := filepath.Join(e.root, "probe")
	bin := filepath.Join(probe, "bin")
	mustMkdirAll(e.t, bin)
	mustWrite(e.t, filepath.Join(probe, "go.mod"), "module example.com/probe\n\ngo 1.25\n")
	mustWrite(e.t, filepath.Join(probe, "main.go"), "package main\n\nfunc main() {}\n")
	if err := os.WriteFile(filepath.Join(bin, "probe"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		e.t.Fatalf("write probe script: %v", err)
	}
	cmd := core.CommandWithDefaultCI("go", "install", ".")
	cmd.Dir = probe
	cmd.Env = append(cmd.Env, "GOBIN="+bin)
	return cmd.Run() != nil
}

// run checks the consumer's tools and returns the outcome and what was printed.
func (e *goToolEnv) run(consumer string) (*goToolCheck, string) {
	e.t.Helper()
	e.t.Chdir(consumer)
	var printed, goStderr bytes.Buffer
	report := checkGoTools(output.NewPrinter(&printed, &printed), &goStderr)
	if goStderr.Len() > 0 {
		e.t.Logf("go stderr:\n%s", goStderr.String())
	}
	return report, printed.String()
}

func readOrEmpty(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func installedFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// runBare runs a command by its bare name, as a hook would, and returns what it printed.
func runBare(t *testing.T, dir, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func wantReport(t *testing.T, got *goToolCheck, ready, installed, failures int) {
	t.Helper()
	if got.ready != ready || got.installed != installed || len(got.failures) != failures {
		t.Fatalf("report = ready %d, installed %d, failures %q; want ready %d, installed %d, %d failure(s)",
			got.ready, got.installed, got.failures, ready, installed, failures)
	}
}

func TestDeclaredGoTools(t *testing.T) {
	cache := t.TempDir()
	const header = "module example.com/test\n\ngo 1.25\n\n"
	want := []string{
		"github.com/golangci/golangci-lint/v2/cmd/golangci-lint",
		"golang.org/x/vuln/cmd/govulncheck",
	}

	forms := map[string]string{
		"single-line": header +
			"tool github.com/golangci/golangci-lint/v2/cmd/golangci-lint\n" +
			"tool golang.org/x/vuln/cmd/govulncheck\n",
		"block": header + "tool (\n" +
			"\tgithub.com/golangci/golangci-lint/v2/cmd/golangci-lint\n" +
			"\tgolang.org/x/vuln/cmd/govulncheck\n)\n",
		"mixed": header +
			"tool github.com/golangci/golangci-lint/v2/cmd/golangci-lint\n\n" +
			"tool (\n\tgolang.org/x/vuln/cmd/govulncheck\n)\n",
		"comments": header + "tool (\n\t// a comment\n" +
			"\tgithub.com/golangci/golangci-lint/v2/cmd/golangci-lint // inline\n" +
			"\t// another comment\n\tgolang.org/x/vuln/cmd/govulncheck\n)\n",
		"duplicates": header + "tool (\n" +
			"\tgithub.com/golangci/golangci-lint/v2/cmd/golangci-lint\n" +
			"\tgolang.org/x/vuln/cmd/govulncheck\n" +
			"\tgithub.com/golangci/golangci-lint/v2/cmd/golangci-lint\n)\n",
	}
	for name, gomod := range forms {
		t.Run(name, func(t *testing.T) {
			env := newGoToolEnv(t, cache)
			mustWrite(t, filepath.Join(env.root, "go.mod"), gomod)
			t.Chdir(env.root)
			got, err := (&goToolCheck{stderr: &bytes.Buffer{}}).declared()
			if err != nil {
				t.Fatalf("declared returned error: %v", err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("declared = %q, want %q", got, want)
			}
		})
	}
}

func TestCheckGoTools(t *testing.T) {
	cache := t.TempDir()

	t.Run("first run installs under the binary name and it runs by bare name", func(t *testing.T) {
		env := newGoToolEnv(t, cache)
		consumer := env.consumer("c", env.tool("a", "example.com/fixturetool/v2", "", "fixture-a"))

		report, printed := env.run(consumer)
		wantReport(t, report, 1, 1, 0)
		if got := installedFiles(t, env.installDir); !reflect.DeepEqual(got, []string{"fixturetool"}) {
			t.Fatalf("installed files = %q, want only fixturetool", got)
		}
		if got := runBare(t, consumer, "fixturetool"); got != "fixture-a" {
			t.Fatalf("fixturetool printed %q", got)
		}
		if !strings.Contains(printed, "1 declared Go tool(s) ready (1 installed)") {
			t.Fatalf("missing ready line in %q", printed)
		}
	})

	t.Run("repeat run installs nothing and changes nothing", func(t *testing.T) {
		env := newGoToolEnv(t, cache)
		consumer := env.consumer("c", env.tool("a", "example.com/fixturetool/v2", "", "fixture-a"))
		env.run(consumer)

		binary := filepath.Join(env.installDir, "fixturetool")
		before, err := os.Stat(binary)
		if err != nil {
			t.Fatalf("stat binary: %v", err)
		}
		gomod := readOrEmpty(t, filepath.Join(consumer, "go.mod"))
		gosum := readOrEmpty(t, filepath.Join(consumer, "go.sum"))

		report, printed := env.run(consumer)
		wantReport(t, report, 1, 0, 0)
		if !strings.Contains(printed, "1 declared Go tool(s) ready (0 installed)") {
			t.Fatalf("missing ready line in %q", printed)
		}
		after, err := os.Stat(binary)
		if err != nil {
			t.Fatalf("stat binary: %v", err)
		}
		if !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
			t.Fatal("repeat run replaced the installed binary")
		}
		if got := readOrEmpty(t, filepath.Join(consumer, "go.mod")); got != gomod {
			t.Fatalf("go.mod changed:\n%s", got)
		}
		if got := readOrEmpty(t, filepath.Join(consumer, "go.sum")); got != gosum {
			t.Fatalf("go.sum changed:\n%s", got)
		}
	})

	t.Run("repeat run with an empty build cache installs nothing", func(t *testing.T) {
		env := newGoToolEnv(t, t.TempDir())
		consumer := env.consumer("c", env.tool("a", "example.com/fixturetool/v2", "", "fixture-a"))
		env.run(consumer)

		t.Setenv("GOCACHE", t.TempDir())
		report, _ := env.run(consumer)
		wantReport(t, report, 1, 0, 0)
	})

	t.Run("another consumer's pin replaces the binary and the first restores its own", func(t *testing.T) {
		env := newGoToolEnv(t, cache)
		consumerA := env.consumer("a", env.tool("a", "example.com/fixturetool/v2", "", "fixture-a"))
		consumerB := env.consumer("b", env.tool("b", "example.com/fixturetool/v2", "", "fixture-b"))

		for _, step := range []struct {
			consumer, want string
		}{{consumerA, "fixture-a"}, {consumerB, "fixture-b"}, {consumerA, "fixture-a"}} {
			report, _ := env.run(step.consumer)
			wantReport(t, report, 1, 1, 0)
			if got := runBare(t, step.consumer, "fixturetool"); got != step.want {
				t.Fatalf("bare fixturetool printed %q, want %q", got, step.want)
			}
		}
		for _, step := range []struct {
			consumer, want string
		}{{consumerA, "fixture-a"}, {consumerB, "fixture-b"}} {
			if got := runBare(t, step.consumer, "go", "tool", "fixturetool"); got != step.want {
				t.Fatalf("go tool fixturetool printed %q, want %q", got, step.want)
			}
		}
	})

	t.Run("without GOBIN it installs under GOPATH/bin", func(t *testing.T) {
		env := newGoToolEnv(t, cache)
		if err := os.Unsetenv("GOBIN"); err != nil {
			t.Fatalf("unset GOBIN: %v", err)
		}
		gopathBin := filepath.Join(env.root, "gopath", "bin")
		env.setPath(gopathBin)
		consumer := env.consumer("c", env.tool("a", "example.com/fixturetool/v2", "", "fixture-a"))

		report, _ := env.run(consumer)
		wantReport(t, report, 1, 1, 0)
		if got := installedFiles(t, gopathBin); !reflect.DeepEqual(got, []string{"fixturetool"}) {
			t.Fatalf("installed files = %q, want only fixturetool", got)
		}
		if got := installedFiles(t, env.installDir); len(got) != 0 {
			t.Fatalf("unexpected files in the old install directory: %q", got)
		}
	})

	t.Run("a tool that does not compile fails by name and installs nothing", func(t *testing.T) {
		env := newGoToolEnv(t, cache)
		broken := env.tool("broken", "example.com/brokentool", "", "x")
		mustWrite(t, filepath.Join(broken.dir, "main.go"), "package main\n\nfunc main() { undefined() }\n")
		consumer := env.consumer("c", broken)

		report, printed := env.run(consumer)
		wantReport(t, report, 0, 0, 1)
		if !strings.Contains(report.failures[0], "Go tool example.com/brokentool: could not be prepared") {
			t.Fatalf("unexpected failure %q", report.failures[0])
		}
		if !strings.Contains(printed, report.failures[0]) {
			t.Fatalf("failure was not printed: %q", printed)
		}
		if strings.Contains(printed, "declared Go tool(s) ready") {
			t.Fatalf("ready line printed despite failure: %q", printed)
		}
		if got := installedFiles(t, env.installDir); len(got) != 0 {
			t.Fatalf("installed files = %q, want none", got)
		}
	})

	t.Run("a module that is not available fails by name and installs nothing", func(t *testing.T) {
		env := newGoToolEnv(t, cache)
		consumer := filepath.Join(env.root, "consumer")
		mustMkdirAll(t, consumer)
		mustWrite(t, filepath.Join(consumer, "go.mod"),
			"module example.com/consumer\n\ngo 1.25\n\ntool example.com/missing/cmd/thing\n\nrequire example.com/missing v1.0.0\n")

		report, _ := env.run(consumer)
		wantReport(t, report, 0, 0, 1)
		if !strings.Contains(report.failures[0], "Go tool example.com/missing/cmd/thing: could not be prepared") {
			t.Fatalf("unexpected failure %q", report.failures[0])
		}
		if got := installedFiles(t, env.installDir); len(got) != 0 {
			t.Fatalf("installed files = %q, want none", got)
		}
	})

	t.Run("a broken tool does not stop a good one, and every broken tool is reported", func(t *testing.T) {
		env := newGoToolEnv(t, cache)
		brokenOne := env.tool("broken-one", "example.com/brokenone", "", "x")
		mustWrite(t, filepath.Join(brokenOne.dir, "main.go"), "package main\n\nfunc main() { undefined() }\n")
		brokenTwo := env.tool("broken-two", "example.com/brokentwo", "", "x")
		mustWrite(t, filepath.Join(brokenTwo.dir, "main.go"), "package main\n\nfunc main() { undefined() }\n")
		good := env.tool("good", "example.com/fixturetool/v2", "", "fixture-a")

		report, _ := env.run(env.consumer("mixed", brokenOne, good))
		wantReport(t, report, 1, 1, 1)
		if !strings.Contains(report.failures[0], "example.com/brokenone") {
			t.Fatalf("unexpected failure %q", report.failures[0])
		}
		if got := runBare(t, env.root, "fixturetool"); got != "fixture-a" {
			t.Fatalf("fixturetool printed %q", got)
		}

		report, _ = env.run(env.consumer("two-broken", brokenOne, brokenTwo))
		wantReport(t, report, 0, 0, 2)
		joined := strings.Join(report.failures, "\n")
		if !strings.Contains(joined, "example.com/brokenone") || !strings.Contains(joined, "example.com/brokentwo") {
			t.Fatalf("expected both tools named, got %q", joined)
		}
	})

	t.Run("an install directory that is not writable fails the install", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root can write to any directory")
		}
		env := newGoToolEnv(t, cache)
		consumer := env.consumer("c", env.tool("a", "example.com/fixturetool/v2", "", "fixture-a"))
		if err := os.Chmod(env.installDir, 0o555); err != nil {
			t.Fatalf("chmod: %v", err)
		}
		t.Cleanup(func() {
			if err := os.Chmod(env.installDir, 0o755); err != nil {
				t.Errorf("restore install directory mode: %v", err)
			}
		})

		report, _ := env.run(consumer)
		wantReport(t, report, 0, 0, 1)
		want := "Go tool example.com/fixturetool/v2: could not be installed at " +
			filepath.Join(env.installDir, "fixturetool")
		if !strings.Contains(report.failures[0], want) {
			t.Fatalf("failure %q does not contain %q", report.failures[0], want)
		}
	})

	t.Run("a script at the target path fails the install and is left alone", func(t *testing.T) {
		env := newGoToolEnv(t, cache)
		if !env.goRefusesToOverwriteScripts() {
			t.Skip("this Go toolchain's go install overwrites a script at the target path, so there is no refusal to report")
		}
		consumer := env.consumer("c", env.tool("a", "example.com/fixturetool/v2", "", "fixture-a"))
		script := filepath.Join(env.installDir, "fixturetool")
		const content = "#!/bin/sh\necho script\n"
		if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
			t.Fatalf("write script: %v", err)
		}

		report, _ := env.run(consumer)
		wantReport(t, report, 0, 0, 1)
		if !strings.Contains(report.failures[0], "could not be installed at "+script) {
			t.Fatalf("unexpected failure %q", report.failures[0])
		}
		if got := readOrEmpty(t, script); got != content {
			t.Fatalf("script was modified: %q", got)
		}
	})

	t.Run("an install directory that is not on PATH fails with the remedy", func(t *testing.T) {
		env := newGoToolEnv(t, cache)
		env.setPath()
		consumer := env.consumer("c", env.tool("a", "example.com/fixturetool/v2", "", "fixture-a"))

		report, printed := env.run(consumer)
		wantReport(t, report, 0, 1, 1)
		want := `Go tool example.com/fixturetool/v2: installed at ` +
			filepath.Join(env.installDir, "fixturetool") + `, but "fixturetool" is not on PATH`
		if report.failures[0] != want {
			t.Fatalf("failure = %q, want %q", report.failures[0], want)
		}
		for _, line := range []string{
			"Put Go's install directory first on PATH, then run mono doctor again:",
			`export PATH="` + env.installDir + `:$PATH"`,
			`Until then, "go tool fixturetool" runs the pinned version.`,
		} {
			if !strings.Contains(printed, line) {
				t.Fatalf("output is missing %q:\n%s", line, printed)
			}
		}
	})

	t.Run("another executable first on PATH fails with the remedy and is left alone", func(t *testing.T) {
		env := newGoToolEnv(t, cache)
		other := filepath.Join(env.root, "other")
		mustMkdirAll(t, other)
		fake := filepath.Join(other, "fixturetool")
		const content = "#!/bin/sh\necho fake\n"
		if err := os.WriteFile(fake, []byte(content), 0o755); err != nil {
			t.Fatalf("write fake: %v", err)
		}
		env.setPath(other, env.installDir)
		consumer := env.consumer("c", env.tool("a", "example.com/fixturetool/v2", "", "fixture-a"))

		report, printed := env.run(consumer)
		wantReport(t, report, 0, 1, 1)
		want := `Go tool example.com/fixturetool/v2: "fixturetool" on PATH is ` + fake +
			", not the pinned " + filepath.Join(env.installDir, "fixturetool")
		if report.failures[0] != want {
			t.Fatalf("failure = %q, want %q", report.failures[0], want)
		}
		if !strings.Contains(printed, `export PATH="`+env.installDir+`:$PATH"`) {
			t.Fatalf("output is missing the remedy:\n%s", printed)
		}
		if got := readOrEmpty(t, fake); got != content {
			t.Fatalf("other executable was modified: %q", got)
		}
	})

	t.Run("a symlink to the target first on PATH is ready", func(t *testing.T) {
		env := newGoToolEnv(t, cache)
		consumer := env.consumer("c", env.tool("a", "example.com/fixturetool/v2", "", "fixture-a"))
		env.run(consumer)

		links := filepath.Join(env.root, "links")
		mustMkdirAll(t, links)
		if err := os.Symlink(filepath.Join(env.installDir, "fixturetool"), filepath.Join(links, "fixturetool")); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		env.setPath(links)

		report, _ := env.run(consumer)
		wantReport(t, report, 1, 0, 0)
	})

	t.Run("two tools with the same binary name install neither", func(t *testing.T) {
		env := newGoToolEnv(t, cache)
		first := env.tool("first", "example.com/first/fixturetool", "", "first")
		second := env.tool("second", "example.com/second/fixturetool", "", "second")

		report, _ := env.run(env.consumer("c", first, second))
		wantReport(t, report, 0, 0, 1)
		want := "Go tools example.com/first/fixturetool, example.com/second/fixturetool: all install as " +
			filepath.Join(env.installDir, "fixturetool") + "; none was installed"
		if report.failures[0] != want {
			t.Fatalf("failure = %q, want %q", report.failures[0], want)
		}
		if got := installedFiles(t, env.installDir); len(got) != 0 {
			t.Fatalf("installed files = %q, want none", got)
		}
	})

	t.Run("mono declared as a tool is prepared but not installed", func(t *testing.T) {
		env := newGoToolEnv(t, cache)
		mono := env.tool("mono", "github.com/scottcrooks/mono", "cmd/mono", "fixture-mono")
		if mono.pkg != monoToolPackage {
			t.Fatalf("fixture package = %q, want %q", mono.pkg, monoToolPackage)
		}

		report, printed := env.run(env.consumer("c", mono))
		wantReport(t, report, 1, 0, 0)
		if got := installedFiles(t, env.installDir); len(got) != 0 {
			t.Fatalf("installed files = %q, want none", got)
		}
		if !strings.Contains(printed, `available through "go tool mono"; not installed on PATH`) {
			t.Fatalf("output is missing the Mono note:\n%s", printed)
		}
		if got := runBare(t, filepath.Join(env.root, "consumers", "c"), "go", "tool", "mono"); got != "fixture-mono" {
			t.Fatalf("go tool mono printed %q", got)
		}
	})

	t.Run("no declared tools", func(t *testing.T) {
		env := newGoToolEnv(t, cache)
		consumer := filepath.Join(env.root, "consumer")
		mustMkdirAll(t, consumer)
		mustWrite(t, filepath.Join(consumer, "go.mod"), "module example.com/consumer\n\ngo 1.25\n")

		report, printed := env.run(consumer)
		wantReport(t, report, 0, 0, 0)
		if !strings.Contains(printed, "No Go tools declared in go.mod") {
			t.Fatalf("unexpected output %q", printed)
		}
	})

	t.Run("a malformed go.mod is a failure", func(t *testing.T) {
		env := newGoToolEnv(t, cache)
		consumer := filepath.Join(env.root, "consumer")
		mustMkdirAll(t, consumer)
		mustWrite(t, filepath.Join(consumer, "go.mod"), "module example.com/consumer\n\ntool (\n")

		report, _ := env.run(consumer)
		wantReport(t, report, 0, 0, 1)
		if !strings.Contains(report.failures[0], "Go tool declarations could not be read from go.mod") {
			t.Fatalf("unexpected failure %q", report.failures[0])
		}
	})
}

func TestFinishDoctor(t *testing.T) {
	t.Run("a tool failure exits 1 and is not ready", func(t *testing.T) {
		var out, errOut bytes.Buffer
		p := output.NewPrinter(&out, &errOut)
		err := finishDoctor(p, []doctorFailure{{
			message:  "Go tool github.com/zricethezav/gitleaks/v8: could not be prepared (go tool -n: exit status 1)",
			exitCode: core.ExitCodeGeneric,
		}})
		codeErr, ok := core.AsExitCodeError(err)
		if !ok {
			t.Fatalf("expected an exit code error, got %v", err)
		}
		if codeErr.ExitCode() != core.ExitCodeGeneric || core.ExitCodeGeneric != 1 {
			t.Fatalf("exit code = %d, want 1", codeErr.ExitCode())
		}
		combined := out.String() + errOut.String()
		if !strings.Contains(combined, "github.com/zricethezav/gitleaks/v8: could not be prepared") {
			t.Fatalf("failure message missing from output:\n%s", combined)
		}
		if strings.Contains(combined, "Environment is ready.") {
			t.Fatalf("ready message printed despite failure:\n%s", combined)
		}
	})

	t.Run("no failures is ready", func(t *testing.T) {
		var out, errOut bytes.Buffer
		if err := finishDoctor(output.NewPrinter(&out, &errOut), nil); err != nil {
			t.Fatalf("finishDoctor returned error: %v", err)
		}
		if !strings.Contains(out.String(), "All checks passed! Environment is ready.") {
			t.Fatalf("ready message missing:\n%s", out.String())
		}
	})
}
