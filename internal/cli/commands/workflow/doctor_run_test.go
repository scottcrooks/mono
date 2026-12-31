package workflow

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func doctorRunFixture(t *testing.T) (string, string, string) {
	t.Helper()
	repo, bin := t.TempDir(), t.TempDir()
	log := filepath.Join(t.TempDir(), "commands.log")
	for name, body := range map[string]string{
		"go":      "#!/bin/sh\nprintf 'go|%s|%s\\n' \"$PWD\" \"$*\" >> \"$DOCTOR_LOG\"\n[ \"$DOCTOR_FAIL\" = go-version ] && [ \"$1\" = version ] && exit 9\n[ \"$DOCTOR_FAIL\" = go-download ] && [ \"$1 $2\" = 'mod download' ] && exit 9\n[ \"$1 $2 $3\" = 'mod edit -json' ] && echo '{\"Tool\":[]}'\n[ \"$1\" = version ] && echo 'go version go1.25.7 darwin/arm64'\nexit 0\n",
		"node":    "#!/bin/sh\nprintf 'node|%s|%s\\n' \"$PWD\" \"$*\" >> \"$DOCTOR_LOG\"\n[ \"$DOCTOR_FAIL\" = node-version ] && exit 9\necho v22.16.0\n",
		"pnpm":    "#!/bin/sh\nprintf 'pnpm|%s|%s\\n' \"$PWD\" \"$*\" >> \"$DOCTOR_LOG\"\n[ \"$DOCTOR_FAIL\" = pnpm-version ] && [ \"$1\" = --version ] && exit 9\n[ \"$DOCTOR_FAIL\" = root-pnpm ] && [ \"$2\" = --frozen-lockfile ] && exit 9\n[ \"$DOCTOR_FAIL\" = service-pnpm ] && [ \"$1\" = install ] && [ \"$2\" != --frozen-lockfile ] && exit 9\necho 10.0.0\n",
		"npm":     "#!/bin/sh\nprintf 'npm|%s|%s\\n' \"$PWD\" \"$*\" >> \"$DOCTOR_LOG\"\n[ \"$DOCTOR_FAIL\" = npm ] || [ \"$DOCTOR_FAIL\" = pnpm-version ] && exit 9\nexit 0\n",
		"uv":      "#!/bin/sh\nprintf 'uv|%s|%s\\n' \"$PWD\" \"$*\" >> \"$DOCTOR_LOG\"\n[ \"$DOCTOR_FAIL\" = uv-version ] && [ \"$1\" = --version ] && exit 9\n[ \"$DOCTOR_FAIL\" = uv-sync ] && [ \"$1\" = sync ] && exit 9\n[ \"$1\" = --version ] && echo 'uv 0.14.0'\ncase \"$*\" in *'python -c'*) printf '{\"python_version\":\"3.13.1\",\"implementation\":\"cpython\",\"cache_tag\":\"cpython-313\",\"executable\":\"%s/.venv/bin/python\",\"platform\":\"Darwin\",\"machine\":\"arm64\"}\\n' \"$PWD\" ;; esac\nexit 0\n",
		"kubectl": "#!/bin/sh\nprintf 'kubectl|%s|%s\\n' \"$PWD\" \"$*\" >> \"$DOCTOR_LOG\"\necho kubectl-stub\n",
		"git":     "#!/bin/sh\nprintf 'git|%s|%s\\n' \"$PWD\" \"$*\" >> \"$DOCTOR_LOG\"\nexit 0\n",
	} {
		path := filepath.Join(bin, name)
		mustWrite(t, path, body)
		if err := os.Chmod(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	t.Setenv("DOCTOR_LOG", log)
	withDoctorWorkingDir(t, repo)
	return repo, bin, log
}

func doctorRunManifest(t *testing.T, repo string, archetype, kind string) {
	t.Helper()
	servicePath := "apps/member"
	if kind == "package" {
		servicePath = "packages/member"
	}
	mustMkdirAll(t, filepath.Join(repo, servicePath))
	switch archetype {
	case "go", "go-tui":
		mustWrite(t, filepath.Join(repo, "go.mod"), "module example/root\n")
		mustWrite(t, filepath.Join(repo, "package.json"), "invalid unused Node metadata\n")
		mustWrite(t, filepath.Join(repo, "pyproject.toml"), "invalid unused Python metadata\n")
	case "react", "ts-node", "ts-lib", "ts-ink":
		mustWrite(t, filepath.Join(repo, "go.mod"), "invalid unused Go metadata\n")
		mustWrite(t, filepath.Join(repo, "pyproject.toml"), "invalid unused Python metadata\n")
		mustWrite(t, filepath.Join(repo, "package.json"), "{}\n")
	case "python":
		mustWrite(t, filepath.Join(repo, "go.mod"), "invalid unused Go metadata\n")
		mustWrite(t, filepath.Join(repo, "package.json"), "invalid unused Node metadata\n")
	}
	switch archetype {
	case "go", "go-tui":
		mustWrite(t, filepath.Join(repo, servicePath, "go.mod"), "module example/member\n\ngo 1.25\n")
	case "react", "ts-node", "ts-lib", "ts-ink":
		mustWrite(t, filepath.Join(repo, servicePath, "package.json"), "{\"name\":\"member\",\"scripts\":{\"format\":\"prettier --write .\"},\"devDependencies\":{\"prettier\":\"^3.6.0\"}}\n")
	case "python":
		mustWrite(t, filepath.Join(repo, "pyproject.toml"), "[tool.uv.workspace]\nmembers = [\"apps/member\", \"packages/member\"]\n")
		mustWrite(t, filepath.Join(repo, servicePath, "pyproject.toml"), "[project]\nname=\"member\"\nversion=\"0.1.0\"\n")
		mustWrite(t, filepath.Join(repo, "uv.lock"), "version=1\n")
	}
	mustWrite(t, filepath.Join(repo, "services.yaml"), "services:\n  - name: member\n    path: "+servicePath+"\n    kind: "+kind+"\n    archetype: "+archetype+"\n    owner: team\n")
}

func TestDoctorRunDeclaredToolchains(t *testing.T) {
	for _, archetype := range []string{"go", "go-tui", "react", "ts-node", "ts-lib", "ts-ink", "python"} {
		t.Run(archetype, func(t *testing.T) {
			repo, _, log := doctorRunFixture(t)
			doctorRunManifest(t, repo, archetype, "package")
			if err := (&doctorCommand{}).Run(nil); err != nil {
				t.Fatalf("Doctor: %v", err)
			}
			calls, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			text := string(calls)
			want := map[string]string{"go": "go|", "go-tui": "go|", "react": "node|", "ts-node": "node|", "ts-lib": "node|", "ts-ink": "node|", "python": "uv|"}[archetype]
			if !strings.Contains(text, want) {
				t.Errorf("missing required %s calls in:\n%s", want, text)
			}
			memberDir := filepath.Join(repo, "packages", "member")
			switch archetype {
			case "go", "go-tui":
				if !strings.Contains(text, repo+"|mod edit -json") {
					t.Errorf("root Go setup missing or ran outside repository:\n%s", text)
				}
				if !strings.Contains(text, memberDir+"|mod download") {
					t.Errorf("Go dependency setup missing or ran in wrong cwd:\n%s", text)
				}
			case "react", "ts-node", "ts-lib", "ts-ink":
				if !strings.Contains(text, repo+"|install --frozen-lockfile") {
					t.Errorf("root pnpm install missing or ran in wrong cwd:\n%s", text)
				}
				if !strings.Contains(text, memberDir+"|install") {
					t.Errorf("pnpm service install missing or ran in wrong cwd:\n%s", text)
				}
			case "python":
				if !strings.Contains(text, repo+"|sync --project . --locked --all-packages") || strings.Count(text, "--package member") != 4 {
					t.Errorf("Python shared setup/member probes missing:\n%s", text)
				}
			}
			for family, token := range map[string]string{"go": "go|", "node": "node|", "uv": "uv|"} {
				if family != map[string]string{"go": "go", "go-tui": "go", "react": "node", "ts-node": "node", "ts-lib": "node", "ts-ink": "node", "python": "uv"}[archetype] && strings.Contains(text, token) {
					t.Errorf("undeclared %s ran:\n%s", family, text)
				}
			}
			if !usesPNPMInstallArchetype(archetype) && strings.Contains(text, "pnpm|") {
				t.Errorf("undeclared pnpm work ran:\n%s", text)
			}
			if !strings.Contains(text, "kubectl|") || !strings.Contains(text, "git|") {
				t.Errorf("independent checks missing:\n%s", text)
			}
		})
	}
}

func TestDoctorRunEmptyManifestSkipsLanguageFiles(t *testing.T) {
	repo, _, log := doctorRunFixture(t)
	mustWrite(t, filepath.Join(repo, "services.yaml"), "services: []\n")
	mustWrite(t, filepath.Join(repo, "go.mod"), "bad root go metadata\n")
	mustWrite(t, filepath.Join(repo, "package.json"), "{}\n")
	mustWrite(t, filepath.Join(repo, "pnpm-workspace.yaml"), "packages: []\n")
	mustWrite(t, filepath.Join(repo, "pyproject.toml"), "invalid python metadata\n")
	mustWrite(t, filepath.Join(repo, "uv.lock"), "bad lock\n")
	if err := (&doctorCommand{}).Run(nil); err != nil {
		t.Fatalf("Doctor: %v", err)
	}
	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{"go|", "node|", "pnpm|", "npm|", "uv|"} {
		if strings.Contains(string(calls), token) {
			t.Errorf("unexpected %q in %s", token, calls)
		}
	}
	if !strings.Contains(string(calls), "kubectl|") || !strings.Contains(string(calls), "git|") {
		t.Fatalf("independent checks missing: %s", calls)
	}
}

func TestDoctorRunMixedFamilyFailureContinues(t *testing.T) {
	repo, _, log := doctorRunFixture(t)
	t.Setenv("DOCTOR_FAIL", "go-version")
	mustMkdirAll(t, filepath.Join(repo, "apps", "go"))
	mustMkdirAll(t, filepath.Join(repo, "apps", "web"))
	mustMkdirAll(t, filepath.Join(repo, "apps", "api"))
	mustWrite(t, filepath.Join(repo, "apps", "go", "go.mod"), "module example/go\n")
	mustWrite(t, filepath.Join(repo, "apps", "web", "package.json"), "{\"name\":\"web\",\"scripts\":{\"format\":\"prettier --write .\"},\"devDependencies\":{\"prettier\":\"^3.6.0\"}}\n")
	mustWrite(t, filepath.Join(repo, "apps", "api", "pyproject.toml"), "[project]\nname=\"api\"\nversion=\"0.1.0\"\n")
	mustWrite(t, filepath.Join(repo, "pyproject.toml"), "[tool.uv.workspace]\nmembers = [\"apps/api\"]\n")
	mustWrite(t, filepath.Join(repo, "uv.lock"), "version=1\n")
	mustWrite(t, filepath.Join(repo, "services.yaml"), "services:\n  - name: go\n    path: apps/go\n    kind: service\n    archetype: go\n    owner: team\n  - name: web\n    path: apps/web\n    kind: service\n    archetype: ts-ink\n    owner: team\n  - name: api\n    path: apps/api\n    kind: service\n    archetype: python\n    owner: team\n")
	reader, writer, pipeErr := os.Pipe()
	if pipeErr != nil {
		t.Fatal(pipeErr)
	}
	previousStdout := os.Stdout
	os.Stdout = writer
	err := (&doctorCommand{}).Run(nil)
	if closeErr := writer.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	os.Stdout = previousStdout
	output, readErr := io.ReadAll(reader)
	_ = reader.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if err == nil || !strings.Contains(err.Error(), "doctor completed") {
		t.Fatalf("expected aggregated failure, got %v", err)
	}
	if !strings.Contains(string(output), "Go is not installed") {
		t.Errorf("missing actionable Go failure diagnostic:\n%s", output)
	}
	calls, readErr := os.ReadFile(log)
	if readErr != nil {
		t.Fatal(readErr)
	}
	text := string(calls)
	for _, required := range []string{"go|", "node|", "pnpm|", "uv|", "sync --project . --locked --all-packages", "kubectl|", "git|"} {
		if !strings.Contains(text, required) {
			t.Errorf("missing continued command %q:\n%s", required, text)
		}
	}
	if !strings.Contains(text, "apps/web|install") {
		t.Errorf("Node service dependency install did not continue:\n%s", text)
	}
}

func TestDoctorRunMixedFamilySetupCases(t *testing.T) {
	tests := []struct {
		name, failure string
		wantCalls     []string
		wantError     string
	}{
		{"mixed-success", "", []string{"|mod download", "|install", "sync --project . --locked --all-packages", "kubectl|", "git|"}, ""},
		{"node-missing", "node-version", []string{"go|", "kubectl|", "git|"}, "Node.js is not installed"},
		{"pnpm-bootstrap-failure", "pnpm-version", []string{"node|", "npm|", "go|", "kubectl|", "git|"}, "pnpm installation failed"},
		{"root-pnpm-failure", "root-pnpm", []string{"|install --frozen-lockfile", "|install\n", "go|", "kubectl|", "git|"}, "pnpm dependency installation failed"},
		{"go-download-failure-before-node-target", "go-download", []string{"apps/z-go|mod download", "|install", "kubectl|", "git|"}, "go service dependency installation failed"},
		{"node-service-failure", "service-pnpm", []string{"|install", "apps/z-go|mod download", "kubectl|", "git|"}, "node service dependency installation failed"},
		{"node-defaults-failure", "defaults", []string{"|install", "apps/z-go|mod download", "kubectl|", "git|"}, "service task defaults failed"},
		{"node-discovery-failure", "discovery", []string{"|install --frozen-lockfile", "apps/z-go|mod download", "kubectl|", "git|"}, "node service dependency installation failed"},
		{"uv-missing", "uv-version", []string{"node|", "pnpm|", "|install\n", "go|", "kubectl|", "git|"}, "uv is not installed or usable"},
		{"uv-sync-failure", "uv-sync", []string{"node|", "|install\n", "go|", "sync --project . --locked --all-packages", "kubectl|", "git|"}, "Python workspace setup failed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo, _, log := doctorRunFixture(t)
			if tc.failure != "" && tc.failure != "defaults" && tc.failure != "discovery" {
				t.Setenv("DOCTOR_FAIL", tc.failure)
			}
			writeDoctorMixedServices(t, repo, tc.name == "mixed-success" || tc.name == "uv-missing" || tc.name == "uv-sync-failure")
			if tc.failure == "defaults" {
				mustWrite(t, filepath.Join(repo, "apps", "a-web", "package.json"), "invalid json\n")
				manifest, err := os.ReadFile(filepath.Join(repo, "services.yaml"))
				if err != nil {
					t.Fatal(err)
				}
				mustWrite(t, filepath.Join(repo, "services.yaml"), strings.Replace(string(manifest), "archetype: ts-ink", "archetype: react", 1))
			}
			if tc.failure == "discovery" {
				mustWrite(t, filepath.Join(repo, "pnpm-workspace.yaml"), "packages: [\n")
			}
			output, err := runDoctorCapturingOutput(t)
			if (tc.wantError == "") != (err == nil) {
				t.Fatalf("Doctor error=%v, output=%s", err, output)
			}
			if tc.wantError != "" && !strings.Contains(output, tc.wantError) {
				t.Errorf("missing actionable %q in output:\n%s", tc.wantError, output)
			}
			calls, readErr := os.ReadFile(log)
			if readErr != nil {
				t.Fatal(readErr)
			}
			text := string(calls)
			for _, expected := range tc.wantCalls {
				if !strings.Contains(text, expected) {
					t.Errorf("missing call %q:\n%s", expected, text)
				}
			}
			if tc.failure == "node-version" && strings.Contains(text, "pnpm|") {
				t.Errorf("dependent pnpm work ran without Node:\n%s", text)
			}
			if tc.failure == "pnpm-version" && (strings.Contains(text, "|install --frozen-lockfile") || strings.Contains(text, "|install\n")) {
				t.Errorf("dependent install ran after failed bootstrap:\n%s", text)
			}
			if tc.failure == "go-download" && strings.Index(text, "apps/z-go|mod download") > strings.Index(text, "|install\n") {
				t.Errorf("Node target was suppressed by the lexically earlier Go failure:\n%s", text)
			}
			if tc.failure == "uv-sync-failure" && strings.Contains(text, "--package api") {
				t.Errorf("Python probes ran after failed sync:\n%s", text)
			}
		})
	}
}

func TestDoctorRunWarningOnlyManifestStillRunsDeclaredSetup(t *testing.T) {
	repo, _, log := doctorRunFixture(t)
	serviceDir := filepath.Join(repo, "packages", "warning")
	mustMkdirAll(t, serviceDir)
	mustWrite(t, filepath.Join(repo, "services.yaml"), "services:\n  - name: warning\n    path: packages/warning\n    kind: package\n    archetype: go\n    owner: team\n")
	output, err := runDoctorCapturingOutput(t)
	if err != nil {
		t.Fatalf("warning-only manifest blocked Doctor: %v\n%s", err, output)
	}
	if !strings.Contains(output, "Summary: 0 error(s), 1 warning(s)") {
		t.Errorf("expected existing warning policy:\n%s", output)
	}
	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(calls), "go|") {
		t.Fatalf("warning-only manifest suppressed declared setup: %s", calls)
	}
}

func writeDoctorMixedServices(t *testing.T, repo string, includePython bool) {
	t.Helper()
	mustMkdirAll(t, filepath.Join(repo, "apps", "z-go"))
	mustMkdirAll(t, filepath.Join(repo, "apps", "a-web"))
	mustMkdirAll(t, filepath.Join(repo, "apps", "api"))
	mustWrite(t, filepath.Join(repo, "apps", "z-go", "go.mod"), "module example/go\n")
	mustWrite(t, filepath.Join(repo, "apps", "a-web", "package.json"), "{\"name\":\"web\",\"scripts\":{\"format\":\"prettier --write .\"},\"devDependencies\":{\"prettier\":\"^3.6.0\"}}\n")
	services := "services:\n  - name: go\n    path: apps/z-go\n    kind: service\n    archetype: go\n    owner: team\n  - name: web\n    path: apps/a-web\n    kind: service\n    archetype: ts-ink\n    owner: team\n"
	if includePython {
		mustWrite(t, filepath.Join(repo, "apps", "api", "pyproject.toml"), "[project]\nname=\"api\"\nversion=\"0.1.0\"\n")
		mustWrite(t, filepath.Join(repo, "pyproject.toml"), "[tool.uv.workspace]\nmembers = [\"apps/api\"]\n")
		mustWrite(t, filepath.Join(repo, "uv.lock"), "version=1\n")
		services += "  - name: api\n    path: apps/api\n    kind: service\n    archetype: python\n    owner: team\n"
	} else {
		mustWrite(t, filepath.Join(repo, "pyproject.toml"), "invalid undeclared Python metadata\n")
	}
	// These root files do not activate their families when another family is declared.
	mustWrite(t, filepath.Join(repo, "package.json"), "{}\n")
	mustWrite(t, filepath.Join(repo, "pnpm-workspace.yaml"), "packages: [apps/*]\n")
	mustWrite(t, filepath.Join(repo, "services.yaml"), services)
}

func runDoctorCapturingOutput(t *testing.T) (string, error) {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	previousStdout := os.Stdout
	os.Stdout = writer
	runErr := (&doctorCommand{}).Run(nil)
	if closeErr := writer.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	os.Stdout = previousStdout
	output, readErr := io.ReadAll(reader)
	_ = reader.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	return string(output), runErr
}

func TestDoctorRunRejectsPresentInvalidManifestAndContinuesIndependentChecks(t *testing.T) {
	for name, body := range map[string]string{"yaml": "services: [\n", "policy": "services:\n  - name: bad\n    path: missing\n    kind: service\n    archetype: go\n", "wrong-type": "services: nope\n"} {
		t.Run(name, func(t *testing.T) {
			repo, _, log := doctorRunFixture(t)
			mustWrite(t, filepath.Join(repo, "services.yaml"), body)
			if err := (&doctorCommand{}).Run(nil); err == nil {
				t.Fatal("expected manifest failure")
			}
			calls, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(calls), "go|") || strings.Contains(string(calls), "uv|") {
				t.Errorf("language work ran for invalid manifest: %s", calls)
			}
			if !strings.Contains(string(calls), "kubectl|") || !strings.Contains(string(calls), "git|") {
				t.Errorf("independent checks missing: %s", calls)
			}
		})
	}
	t.Run("directory", func(t *testing.T) {
		repo, _, log := doctorRunFixture(t)
		if err := os.Mkdir(filepath.Join(repo, "services.yaml"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := (&doctorCommand{}).Run(nil); err == nil {
			t.Fatalf("Doctor error=%v", err)
		}
		calls, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(calls), "kubectl|") || !strings.Contains(string(calls), "git|") {
			t.Errorf("independent checks missing: %s", calls)
		}
	})
}

func TestDoctorRunMissingOwnerStillChecksDeclaredPython(t *testing.T) {
	for name, owner := range map[string]string{"missing": "", "mapping": "    owner: {team: platform}\n", "sequence": "    owner:\n      - platform\n"} {
		t.Run(name, func(t *testing.T) {
			repo, _, log := doctorRunFixture(t)
			for _, member := range []struct{ name, path string }{{"core", "packages/core"}, {"tools", "packages/tools"}} {
				memberDir := filepath.Join(repo, member.path)
				mustMkdirAll(t, memberDir)
				mustWrite(t, filepath.Join(memberDir, "pyproject.toml"), "[project]\nname=\"seongju-"+member.name+"\"\nversion=\"0.1.0\"\n")
			}
			mustWrite(t, filepath.Join(repo, "pyproject.toml"), "[tool.uv.workspace]\nmembers = [\"packages/*\"]\n")
			mustWrite(t, filepath.Join(repo, "uv.lock"), "version=1\n")
			manifest := "services:\n  - name: seongju-core\n    kind: package\n    archetype: python\n    path: packages/core\n" + owner + "  - name: seongju-tools\n    kind: package\n    archetype: python\n    path: packages/tools\n" + owner
			mustWrite(t, filepath.Join(repo, "services.yaml"), manifest)
			text, err := runDoctorCapturingOutput(t)
			if err != nil {
				t.Fatalf("Doctor should ignore owner metadata and complete Python readiness: %v\n%s", err, text)
			}
			if !strings.Contains(text, "Summary: 0 error(s), 0 warning(s)") || strings.Contains(text, "owner") {
				t.Errorf("Doctor validated owner metadata:\n%s", text)
			}
			calls, readErr := os.ReadFile(log)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if got := strings.Count(string(calls), "uv|"); got != 11 {
				t.Errorf("declared Python checks did not continue through shared setup and both members (got %d uv calls):\n%s", got, calls)
			}
			if !strings.Contains(string(calls), "kubectl|") || !strings.Contains(string(calls), "git|") {
				t.Errorf("independent Doctor checks missing:\n%s", calls)
			}
		})
	}
}
