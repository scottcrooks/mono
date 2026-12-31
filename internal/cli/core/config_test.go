package core

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadConfigTelemetryDefaultsAndBoolean(t *testing.T) {
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
	for _, tc := range []struct {
		yaml string
		want bool
	}{
		{"services: []\n", false},
		{"telemetry: false\nservices: []\n", false},
		{"telemetry: true\nservices: []\n", true},
	} {
		if err := os.WriteFile(filepath.Join(dir, "services.yaml"), []byte(tc.yaml), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Telemetry != tc.want {
			t.Fatalf("LoadConfig(%q).Telemetry = %v, want %v", tc.yaml, cfg.Telemetry, tc.want)
		}
	}
}

func TestLoadConfigTaskOverrideSchema(t *testing.T) {
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
	for _, tc := range []struct {
		name, body string
		wantErr    bool
	}{
		{"valid", "overrides:\n      lint:\n        command: [just, lint]\n        inputs: [policy.toml]", false},
		{"scalar", "overrides:\n      lint: just lint", true},
		{"unknown field", "overrides:\n      lint:\n        command: [just, lint]\n        cwd: .", true},
		{"empty argv", "overrides:\n      lint:\n        command: []", true},
		{"blank executable", "overrides:\n      lint:\n        command: ['  ']", true},
		{"unknown task", "overrides:\n      frobnicate:\n        command: [echo, ok]", true},
		{"null overrides", "overrides: null", true},
		{"null command", "overrides:\n      lint:\n        command: null", true},
		{"null inputs", "overrides:\n      lint:\n        command: [echo, ok]\n        inputs: null", true},
		{"numeric argv", "overrides:\n      lint:\n        command: [echo, 7]", true},
		{"boolean argv", "overrides:\n      lint:\n        command: [echo, true]", true},
		{"deploy key", "overrides:\n      deploy:\n        command: [./deploy.sh]", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			yaml := "services:\n  - name: app\n    path: app\n    " + tc.body + "\n"
			if err := os.WriteFile(filepath.Join(dir, "services.yaml"), []byte(yaml), 0600); err != nil {
				t.Fatal(err)
			}
			_, err := LoadConfig()
			if (err != nil) != tc.wantErr {
				t.Fatalf("LoadConfig error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestLoadConfigIntegrationFocusPolicyDefaultsAndParses(t *testing.T) {
	dir := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
	for _, tc := range []struct {
		yaml    string
		want    bool
		present bool
	}{{"services: []\n", false, false}, {"integration:\n  requireFocus: false\nservices: []\n", false, true}, {"integration:\n  requireFocus: true\nservices: []\n", true, true}} {
		if err := os.WriteFile(filepath.Join(dir, "services.yaml"), []byte(tc.yaml), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if got := cfg.Integration != nil; got != tc.present {
			t.Fatalf("policy present=%v, want %v", got, tc.present)
		}
		if cfg.Integration != nil && cfg.Integration.RequireFocus != tc.want {
			t.Fatalf("RequireFocus=%v, want %v", cfg.Integration.RequireFocus, tc.want)
		}
	}
}

func TestLoadConfigIntegrationPreflight(t *testing.T) {
	dir := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
	data := []byte("services:\n  - name: api\n    path: api\n    archetype: go\n    integrationPreflight: node scripts/check-integration-env.js\n")
	if err := os.WriteFile(filepath.Join(dir, "services.yaml"), data, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Services) != 1 || cfg.Services[0].IntegrationPreflight != "node scripts/check-integration-env.js" {
		t.Fatalf("unexpected integration preflight config: %+v", cfg.Services)
	}
}
