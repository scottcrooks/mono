package core

import (
	"reflect"
	"testing"
)

func TestOverrideInputSeeds(t *testing.T) {
	cfg := &Config{Services: []Service{
		{Name: "lib", Path: "packages/lib/deep", Overrides: TaskOverrides{"lint": {Command: []string{"bash", "check.sh"}, Inputs: []string{"../../../policy/lint.toml", "../../../shared/**/*.sh"}}}},
		{Name: "api", Path: "apps/api", Depends: []string{"lib"}},
		{Name: "web", Path: "apps/web", Overrides: TaskOverrides{"lint": {Command: []string{"just", "lint"}}}},
		{Name: "nested", Path: "apps/team/worker", Overrides: TaskOverrides{"lint": {Command: []string{"just", "--justfile", "recipes/Justfile", "lint"}}}},
	}}
	got, err := OverrideInputSeeds(".", cfg, []string{"policy/lint.toml", "shared/rules/one.sh", "apps/web/Justfile", "apps/team/worker/recipes/Justfile"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"lib", "nested", "web"}) {
		t.Fatalf("seeds = %v", got)
	}
	got, err = OverrideInputSeeds(".", cfg, []string{"services.yaml"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"api", "lib", "nested", "web"}) {
		t.Fatalf("config seeds = %v", got)
	}
}

func TestOverrideInputSeedsRejectInvalidPatterns(t *testing.T) {
	for _, pattern := range []string{"/tmp/file", "../../../outside", "!ignored", "[bad"} {
		cfg := &Config{Services: []Service{{Name: "app", Path: "apps/app", Overrides: TaskOverrides{"lint": {Command: []string{"echo", "ok"}, Inputs: []string{pattern}}}}}}
		if _, err := OverrideInputSeeds(".", cfg, nil); err == nil {
			t.Errorf("pattern %q was accepted", pattern)
		}
	}
}

func TestAutomaticInputsIncludesExplicitManagedFilesAndIgnoresExternalScripts(t *testing.T) {
	if got := automaticInputs([]string{"make", "--file", "recipes/local.mk", "lint"}); !reflect.DeepEqual(got, []string{"GNUmakefile", "makefile", "Makefile", "recipes/local.mk"}) {
		t.Fatalf("explicit make inputs = %v", got)
	}
	if got := automaticInputs([]string{"just", "-f", "recipes/Justfile", "lint"}); !reflect.DeepEqual(got, []string{"Justfile", "justfile", ".justfile", "recipes/Justfile"}) {
		t.Fatalf("explicit just inputs = %v", got)
	}
	if got := automaticInputs([]string{"./make", "lint"}); !reflect.DeepEqual(got, []string{"./make", "GNUmakefile", "makefile", "Makefile"}) {
		t.Fatalf("path runner inputs = %v", got)
	}
	if got := automaticInputs([]string{"python3", "/opt/scripts/lint.py"}); len(got) != 0 {
		t.Fatalf("external interpreter input = %v", got)
	}
	if got := automaticInputs([]string{"python3", "../../../outside/lint.py"}); len(got) != 0 {
		t.Fatalf("non-app-local interpreter input = %v", got)
	}
}
