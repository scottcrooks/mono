package workflow

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/scottcrooks/mono/internal/cli/core"
	"github.com/scottcrooks/mono/internal/cli/output"
)

// monoToolPackage is Mono itself. Repositories may pin it as a Go tool, but
// installing that pin on PATH could replace a newer mono, so doctor only
// prepares it for "go tool mono".
const monoToolPackage = "github.com/scottcrooks/mono/cmd/mono"

// goToolCheck checks every declared Go tool and collects the outcome.
type goToolCheck struct {
	p         output.Printer
	stderr    io.Writer // receives the go commands' stderr
	ready     int
	installed int
	failures  []string // one message per failure
}

// goToolTarget is a prepared tool and the file "go install" writes it to.
type goToolTarget struct {
	pkg   string
	path  string
	stale bool // the file differs from what this repository would build
}

// checkGoTools makes every Go tool declared in the current directory's go.mod
// usable through "go tool" and, except for Mono itself, installs it at the pinned
// version and verifies that its bare name on PATH runs that binary. It records
// every failure rather than stopping at the first.
func checkGoTools(p output.Printer, stderr io.Writer) *goToolCheck {
	c := &goToolCheck{p: p, stderr: stderr}
	tools, err := c.declared()
	if err != nil {
		c.fail("Go tool declarations could not be read from go.mod: %v", err)
		return c
	}
	if len(tools) == 0 {
		c.p.Summary("  No Go tools declared in go.mod")
		return c
	}

	for _, tool := range c.withoutCollisions(c.prepare(tools)) {
		c.installOnPath(tool)
	}
	if len(c.failures) == 0 {
		c.p.StepOK("doctor", fmt.Sprintf("%d declared Go tool(s) ready (%d installed)", c.ready, c.installed))
	}
	return c
}

func (c *goToolCheck) fail(format string, args ...any) {
	message := fmt.Sprintf(format, args...)
	c.failures = append(c.failures, message)
	c.p.StepErr("doctor", message)
}

// declared lists the declared tool packages in order and without duplicates.
func (c *goToolCheck) declared() ([]string, error) {
	out, err := c.runGo("mod", "edit", "-json")
	if err != nil {
		return nil, err
	}
	var mod struct {
		Tool []struct {
			Path string
		}
	}
	if err := json.Unmarshal([]byte(out), &mod); err != nil {
		return nil, err
	}
	var tools []string
	for _, tool := range mod.Tool {
		if !slices.Contains(tools, tool.Path) {
			tools = append(tools, tool.Path)
		}
	}
	return tools, nil
}

// prepare builds each tool for "go tool" and locates where "go install" would
// put it. Preparing first refills the build cache, which Stale depends on.
func (c *goToolCheck) prepare(tools []string) []goToolTarget {
	var targets []goToolTarget
	for _, pkg := range tools {
		if _, err := c.runGo("tool", "-n", pkg); err != nil {
			c.fail("Go tool %s: could not be prepared (go tool -n: %v)", pkg, err)
			continue
		}
		if pkg == monoToolPackage {
			c.ready++
			c.p.Summary(fmt.Sprintf("  Go tool %s: available through \"go tool mono\"; not installed on PATH", pkg))
			continue
		}
		target, err := c.locate(pkg)
		if err != nil {
			c.fail("Go tool %s: could not find its install location (go list: %v)", pkg, err)
			continue
		}
		targets = append(targets, target)
	}
	return targets
}

// locate asks Go for the tool's install target and whether it is stale.
func (c *goToolCheck) locate(pkg string) (goToolTarget, error) {
	out, err := c.runGo("list", "-f", `{{.Target}}{{"\n"}}{{.Stale}}`, pkg)
	if err != nil {
		return goToolTarget{}, err
	}
	path, stale, _ := strings.Cut(strings.TrimSpace(out), "\n")
	if !filepath.IsAbs(path) {
		return goToolTarget{}, fmt.Errorf("package has no absolute install target (got %q)", path)
	}
	return goToolTarget{pkg: pkg, path: path, stale: stale == "true"}, nil
}

// withoutCollisions drops tools that would overwrite each other, and records
// one failure for each group of them.
func (c *goToolCheck) withoutCollisions(targets []goToolTarget) []goToolTarget {
	byPath := make(map[string][]string, len(targets))
	for _, tool := range targets {
		byPath[tool.path] = append(byPath[tool.path], tool.pkg)
	}
	var kept []goToolTarget
	for _, tool := range targets {
		pkgs := byPath[tool.path]
		if len(pkgs) == 1 {
			kept = append(kept, tool)
		} else if tool.pkg == pkgs[0] {
			c.fail("Go tools %s: all install as %s; none was installed", strings.Join(pkgs, ", "), tool.path)
		}
	}
	return kept
}

// installOnPath installs a stale tool at the repository's pin and checks that
// its bare name resolves to the installed file.
func (c *goToolCheck) installOnPath(tool goToolTarget) {
	if tool.stale {
		// No @version: it would ignore the repository's pins and replace directives.
		if _, err := c.runGo("install", tool.pkg); err != nil {
			c.fail("Go tool %s: could not be installed at %s (go install: %v)", tool.pkg, tool.path, err)
			return
		}
		c.installed++
	}

	name := filepath.Base(tool.path)
	found, err := exec.LookPath(name)
	switch {
	case err != nil && !errors.Is(err, exec.ErrDot):
		c.fail("Go tool %s: installed at %s, but %q is not on PATH", tool.pkg, tool.path, name)
	case err != nil || !sameFile(found, tool.path):
		c.fail("Go tool %s: %q on PATH is %s, not the pinned %s", tool.pkg, name, found, tool.path)
	default:
		c.ready++
		return
	}
	c.p.Summary("  Put Go's install directory first on PATH, then run mono doctor again:")
	c.p.Summary(fmt.Sprintf("    export PATH=\"%s:$PATH\"", filepath.Dir(tool.path)))
	c.p.Summary(fmt.Sprintf("  Until then, \"go tool %s\" runs the pinned version.", name))
}

func sameFile(a, b string) bool {
	infoA, errA := os.Stat(a)
	infoB, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(infoA, infoB)
}

// runGo runs a go command in the current directory and returns its standard output.
func (c *goToolCheck) runGo(args ...string) (string, error) {
	cmd := core.CommandWithDefaultCI("go", args...)
	cmd.Stderr = c.stderr
	out, err := cmd.Output()
	return string(out), err
}
