package meta

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/scottcrooks/mono/internal/cli/core"
	"github.com/scottcrooks/mono/internal/cli/validation"
	"gopkg.in/yaml.v3"
)

type dockerfileCommand struct{}
type deployValuesCommand struct{}

func init() {
	registerCommand("dockerfile", &dockerfileCommand{})
	registerCommand("deploy-values", &deployValuesCommand{})
}
func selected(name string) (*core.Config, *core.Service, error) {
	if strings.TrimSpace(name) == "" {
		return nil, nil, fmt.Errorf("service name is required")
	}
	c, e := core.LoadConfig()
	if e != nil {
		return nil, nil, e
	}
	var found *core.Service
	for i := range c.Services {
		if c.Services[i].Name == name {
			if found != nil {
				return nil, nil, fmt.Errorf("service %q is configured more than once", name)
			}
			found = &c.Services[i]
		}
	}
	if found == nil {
		return nil, nil, fmt.Errorf("unknown service %q", name)
	}
	kind := strings.TrimSpace(found.Kind)
	if kind == "" {
		kind = strings.TrimSpace(found.Type)
	}
	if kind != "service" {
		return nil, nil, fmt.Errorf("%q is a package, expected a service", name)
	}
	return c, found, nil
}
func safeServiceDir(path string) (string, string, error) {
	if strings.TrimSpace(path) == "" || filepath.IsAbs(path) {
		return "", "", fmt.Errorf("service path %q must be repository-relative", path)
	}
	root, e := filepath.Abs(".")
	if e != nil {
		return "", "", e
	}
	rootReal, e := filepath.EvalSymlinks(root)
	if e != nil {
		return "", "", e
	}
	rel := filepath.Clean(filepath.FromSlash(path))
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("service path %q escapes repository root", path)
	}
	d := filepath.Join(root, rel)
	real, e := filepath.EvalSymlinks(d)
	if e != nil {
		return "", "", fmt.Errorf("service directory %q: %w", path, e)
	}
	if !within(rootReal, real) {
		return "", "", fmt.Errorf("service directory %q resolves outside repository", path)
	}
	st, e := os.Stat(real)
	if e != nil || !st.IsDir() {
		return "", "", fmt.Errorf("service path %q is not a directory", path)
	}
	return root, real, nil
}
func within(root, p string) bool {
	r, e := filepath.Rel(root, p)
	return e == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator))
}
func (c *dockerfileCommand) Run(args []string) error {
	if len(args) != 3 {
		return fmt.Errorf("usage: mono dockerfile <service>")
	}
	_, s, e := selected(args[2])
	if e != nil {
		return e
	}
	root, dir, e := safeServiceDir(s.Path)
	if e != nil {
		return e
	}
	f := filepath.Join(dir, "Dockerfile")
	real, e := filepath.EvalSymlinks(f)
	if e != nil {
		return fmt.Errorf("Dockerfile for %q is missing or invalid: %w", s.Name, e)
	}
	st, e := os.Stat(real)
	if e != nil || !st.Mode().IsRegular() || !within(dir, real) {
		return fmt.Errorf("Dockerfile for %q must be a regular file inside its service directory", s.Name)
	}
	rel, e := filepath.Rel(root, filepath.Join(root, filepath.Clean(filepath.FromSlash(s.Path)), "Dockerfile"))
	if e != nil {
		return e
	}
	fmt.Println(filepath.ToSlash(rel))
	return nil
}
func (c *deployValuesCommand) Run(args []string) error {
	if len(args) < 3 {
		return fmt.Errorf("usage: mono deploy-values <service> --image <reference>")
	}
	image := ""
	for i := 3; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "--image=") {
			if image != "" {
				return fmt.Errorf("--image may be supplied once")
			}
			image = strings.TrimPrefix(a, "--image=")
		} else if a == "--image" {
			if image != "" || i+1 >= len(args) {
				return fmt.Errorf("--image requires exactly one value")
			}
			i++
			image = args[i]
		} else {
			return fmt.Errorf("unexpected argument %q", a)
		}
	}
	if image == "" || strings.TrimSpace(image) != image || strings.ContainsAny(image, " \t\r\n") {
		return fmt.Errorf("a nonempty image reference without whitespace is required")
	}
	_, s, e := selected(args[2])
	if e != nil {
		return e
	}
	if len(s.Name) > 63 || !dnsName(s.Name) {
		return fmt.Errorf("service name %q must be a DNS label of at most 63 characters", s.Name)
	}
	if s.Deploy == nil {
		return fmt.Errorf("service %q requires a deploy block", s.Name)
	}
	if s.Deploy.ContainerPort < 1 || s.Deploy.ContainerPort > 65535 {
		return fmt.Errorf("service %q deploy.containerPort must be between 1 and 65535", s.Name)
	}
	if s.Deploy.Probes == nil || !validProbe(s.Deploy.Probes.Readiness) || !validProbe(s.Deploy.Probes.Liveness) {
		return fmt.Errorf("service %q requires HTTP readiness and liveness probes with absolute paths and valid ports", s.Name)
	}
	if s.Deploy.Resources == nil || len(s.Deploy.Resources.Requests) == 0 || len(s.Deploy.Resources.Limits) == 0 {
		return fmt.Errorf("service %q requires nonempty resource requests and limits", s.Name)
	}
	for k, v := range s.Deploy.Resources.Requests {
		if strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" {
			return fmt.Errorf("service %q has empty resource request", s.Name)
		}
	}
	for k, v := range s.Deploy.Resources.Limits {
		if strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" {
			return fmt.Errorf("service %q has empty resource limit", s.Name)
		}
	}
	if s.Deploy.Ingress != nil && s.Deploy.Ingress.Enabled {
		return fmt.Errorf("service %q enables ingress, which mono-service cannot represent", s.Name)
	}
	if len(s.Deploy.Env) > 0 {
		return fmt.Errorf("service %q has deploy.env, which mono-service cannot represent", s.Name)
	}
	if len(s.Deploy.Extra) > 0 {
		return fmt.Errorf("service %q has unsupported deploy fields", s.Name)
	}
	report, e := validation.ValidateSelectedDeploy("services.yaml", s.Name)
	if e != nil {
		return e
	}
	if report.HasErrors() {
		return fmt.Errorf("service %q has invalid deploy configuration: %s", s.Name, report.Diagnostics[0].Message)
	}
	values := map[string]any{"service": map[string]string{"name": s.Name}, "image": image, "containerPort": s.Deploy.ContainerPort, "probes": map[string]any{"readiness": s.Deploy.Probes.Readiness, "liveness": s.Deploy.Probes.Liveness}, "resources": s.Deploy.Resources}
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if e = enc.Encode(values); e != nil {
		return e
	}
	if e = enc.Close(); e != nil {
		return e
	}
	_, e = os.Stdout.Write(b.Bytes())
	return e
}
func validProbe(p *core.ProbeSpec) bool {
	return p != nil && strings.HasPrefix(strings.TrimSpace(p.Path), "/") && strings.TrimSpace(p.Path) == p.Path && p.Port > 0 && p.Port <= 65535
}
func dnsName(s string) bool {
	for i, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' && i > 0 && i < len(s)-1) {
			return false
		}
	}
	return s != "" && s[0] != '-' && s[len(s)-1] != '-'
}
