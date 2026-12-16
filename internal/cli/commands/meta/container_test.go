package meta

import (
	"bytes"
	"gopkg.in/yaml.v3"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func fixture(t *testing.T, y string) string {
	t.Helper()
	d := t.TempDir()
	old, _ := os.Getwd()
	if e := os.Chdir(d); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
	if e := os.WriteFile("services.yaml", []byte(y), 0600); e != nil {
		t.Fatal(e)
	}
	return d
}
func capture(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	old := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w
	e := fn()
	_ = w.Close()
	os.Stdout = old
	b, _ := io.ReadAll(r)
	_ = r.Close()
	return string(b), e
}

const valid = `services:
  - name: api
    path: apps/api
    kind: service
    archetype: go
    deploy:
      containerPort: 8080
      probes:
        readiness: {path: /ready, port: 8081}
        liveness: {path: /health, port: 8082}
      resources:
        requests: {cpu: 100m, memory: 32Mi}
        limits: {cpu: 1, memory: 64Mi}
`

func TestDockerfileLookupUsesConfiguredPath(t *testing.T) {
	d := fixture(t, strings.Replace(valid, "apps/api", "components/api", 1))
	if e := os.MkdirAll(filepath.Join(d, "components/api"), 0755); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(d, "components/api/Dockerfile"), []byte("FROM scratch"), 0600); e != nil {
		t.Fatal(e)
	}
	out, e := capture(t, func() error { return (&dockerfileCommand{}).Run([]string{"mono", "dockerfile", "api"}) })
	if e != nil || out != "components/api/Dockerfile\n" {
		t.Fatalf("out=%q err=%v", out, e)
	}
}
func TestDockerfileLookupFailureHasNoOutput(t *testing.T) {
	fixture(t, valid)
	out, e := capture(t, func() error { return (&dockerfileCommand{}).Run([]string{"mono", "dockerfile", "api"}) })
	if e == nil || out != "" {
		t.Fatalf("out=%q err=%v", out, e)
	}
}
func TestDeployValuesDeterministicAndPreservesFields(t *testing.T) {
	fixture(t, valid)
	run := func() string {
		out, e := capture(t, func() error {
			return (&deployValuesCommand{}).Run([]string{"mono", "deploy-values", "api", "--image", "example/api:v1"})
		})
		if e != nil {
			t.Fatal(e)
		}
		return out
	}
	a, b := run(), run()
	if a != b || !strings.Contains(a, "example/api:v1") || !strings.Contains(a, "/health") || !strings.Contains(a, "memory: 32Mi") {
		t.Fatalf("unexpected output:\n%s", a)
	}
}
func TestDeployValuesRejectsUnsupportedWithoutPartialOutput(t *testing.T) {
	fixture(t, strings.Replace(valid, "containerPort: 8080", "containerPort: 8080\n      env: {TOKEN: hidden}", 1))
	out, e := capture(t, func() error {
		return (&deployValuesCommand{}).Run([]string{"mono", "deploy-values", "api", "--image=example/api:v1"})
	})
	if e == nil || out != "" {
		t.Fatalf("out=%q err=%v", out, e)
	}
}
func TestDeployValuesRequiresImage(t *testing.T) {
	fixture(t, valid)
	out, e := capture(t, func() error { return (&deployValuesCommand{}).Run([]string{"mono", "deploy-values", "api"}) })
	if e == nil || out != "" {
		t.Fatalf("out=%q err=%v", out, e)
	}
}

func TestContainerDeployHelmWorkflow(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is required for chart rendering")
	}
	_, caller, _, _ := runtime.Caller(0)
	root, err := filepath.Abs(filepath.Join(filepath.Dir(caller), "../../../../"))
	if err != nil {
		t.Fatal(err)
	}
	chart := filepath.Join(root, "charts/mono-service")
	work := t.TempDir()
	manifest := `services:
  - name: api
    path: apps/api
    kind: service
    archetype: go
    deploy:
      containerPort: 8080
      probes:
        readiness: {path: /ready, port: 8081}
        liveness: {path: /health, port: 8082}
      resources:
        requests: {cpu: 100m, memory: 32Mi}
        limits: {cpu: 1, memory: 64Mi}
  - name: worker
    path: components/worker
    kind: service
    archetype: node
    deploy:
      containerPort: 3000
      probes:
        readiness: {path: /up, port: 3001}
        liveness: {path: /live, port: 3002}
      resources:
        requests: {cpu: 200m, memory: 64Mi}
        limits: {cpu: 2, memory: 128Mi}
`
	if err := os.WriteFile(filepath.Join(work, "services.yaml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	old, _ := os.Getwd()
	if err := os.Chdir(work); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	for _, tc := range []struct{ name, image string }{{"api", "example/api:v1"}, {"worker", "example/worker:v2"}} {
		out, err := capture(t, func() error {
			return (&deployValuesCommand{}).Run([]string{"mono", "deploy-values", tc.name, "--image", tc.image})
		})
		if err != nil {
			t.Fatal(err)
		}
		values := filepath.Join(work, tc.name+".yaml")
		if err := os.WriteFile(values, []byte(out), 0600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(helm, "template", "release-"+tc.name, chart, "-f", values)
		rendered, err := cmd.Output()
		if err != nil {
			t.Fatalf("helm template %s: %v", tc.name, err)
		}
		var docs []map[string]any
		dec := yaml.NewDecoder(bytes.NewReader(rendered))
		for {
			var doc map[string]any
			e := dec.Decode(&doc)
			if e == io.EOF {
				break
			}
			if e != nil {
				t.Fatal(e)
			}
			if doc != nil {
				docs = append(docs, doc)
			}
		}
		if len(docs) != 2 {
			t.Fatalf("%s rendered %d resources", tc.name, len(docs))
		}
		foundImage := false
		var deploymentName string
		var podLabels map[string]any
		var renderedService map[string]any
		for _, d := range docs {
			kind, _ := d["kind"].(string)
			if kind == "Deployment" {
				metadata := d["metadata"].(map[string]any)
				deploymentName = metadata["name"].(string)
				spec := d["spec"].(map[string]any)
				selector := spec["selector"].(map[string]any)["matchLabels"].(map[string]any)
				pod := spec["template"].(map[string]any)["spec"].(map[string]any)
				podMeta := spec["template"].(map[string]any)["metadata"].(map[string]any)
				podLabels = podMeta["labels"].(map[string]any)
				if !reflect.DeepEqual(selector, podLabels) || selector["app.kubernetes.io/name"] != tc.name || selector["app.kubernetes.io/instance"] != "release-"+tc.name {
					t.Fatalf("deployment selector does not match its own pods: %v %v", selector, podLabels)
				}
				container := pod["containers"].([]any)[0].(map[string]any)
				if container["image"] != tc.image {
					t.Fatalf("image=%v want %s", container["image"], tc.image)
				}
				foundImage = true
			} else if kind == "Service" {
				renderedService = d
			}
		}
		if !foundImage {
			t.Fatalf("%s deployment missing", tc.name)
		}
		meta := renderedService["metadata"].(map[string]any)
		spec := renderedService["spec"].(map[string]any)
		if meta["name"] != deploymentName || spec["type"] != "ClusterIP" || !reflect.DeepEqual(spec["selector"], podLabels) {
			t.Fatalf("service does not target its own deployment: %v", renderedService)
		}
	}
	for _, vals := range []string{"service:\n  name: api\nimage: \"\"\n", "service:\n  name: \"\"\nimage: example/api:v1\n"} {
		f := filepath.Join(work, "bad.yaml")
		_ = os.WriteFile(f, []byte(vals), 0600)
		if out, err := exec.Command(helm, "template", "release", chart, "-f", f).CombinedOutput(); err == nil {
			t.Fatalf("expected required values failure: %s", out)
		}
	}
}
