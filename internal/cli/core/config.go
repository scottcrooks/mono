package core

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
	"gopkg.in/yaml.v3"
)

// Config represents the services.yaml structure.
type Config struct {
	Services    []Service        `yaml:"services"`
	Local       *InfraSpec       `yaml:"local"`
	Telemetry   bool             `yaml:"telemetry"`
	Integration *IntegrationSpec `yaml:"integration"`
}

// IntegrationSpec contains optional repository-wide integration-test policy.
type IntegrationSpec struct {
	RequireFocus bool `yaml:"requireFocus"`
}

// Service represents a single service configuration.
type Service struct {
	Name                 string            `yaml:"name"`
	Path                 string            `yaml:"path"`
	Description          string            `yaml:"description"`
	Kind                 string            `yaml:"kind"`
	Type                 string            `yaml:"type"`
	Archetype            string            `yaml:"archetype"`
	Runtime              string            `yaml:"runtime"`
	Owner                string            `yaml:"owner"`
	Depends              []string          `yaml:"depends"`
	DevDepends           []string          `yaml:"devDepends"`
	Dev                  string            `yaml:"dev"`
	Commands             map[string]string `yaml:"commands"`
	Overrides            TaskOverrides     `yaml:"overrides"`
	IntegrationPreflight string            `yaml:"integrationPreflight"`
	Deploy               *DeploySpec       `yaml:"deploy"`
}

// TaskOverride is an explicit shell-free invocation for a normal task.
type TaskOverride struct {
	Command []string `yaml:"command"`
	Inputs  []string `yaml:"inputs,omitempty"`
}

type TaskOverrides map[string]TaskOverride

func (overrides *TaskOverrides) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode || len(node.Content) == 0 {
		return fmt.Errorf("overrides must be a nonempty mapping")
	}
	var parsed map[string]TaskOverride
	if err := node.Decode(&parsed); err != nil {
		return err
	}
	*overrides = parsed
	return nil
}

func (o *TaskOverride) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode || len(node.Content) == 0 {
		return fmt.Errorf("override must be a nonempty mapping")
	}
	seen := map[string]bool{}
	for i := 0; i < len(node.Content); i += 2 {
		key := node.Content[i].Value
		if key != "command" && key != "inputs" {
			return fmt.Errorf("unknown override field %q (allowed: command, inputs)", key)
		}
		if seen[key] {
			return fmt.Errorf("duplicate override field %q", key)
		}
		seen[key] = true
		if key == "inputs" && (node.Content[i+1].Kind != yaml.SequenceNode) {
			return fmt.Errorf("inputs must be an array of strings")
		}
	}
	if !seen["command"] {
		return fmt.Errorf("override requires command")
	}
	var raw struct {
		Command []string `yaml:"command"`
		Inputs  []string `yaml:"inputs"`
	}
	if err := node.Decode(&raw); err != nil {
		return err
	}
	if len(raw.Command) == 0 || strings.TrimSpace(raw.Command[0]) == "" {
		return fmt.Errorf("command must be a nonempty argv array with a nonblank executable")
	}
	for _, arg := range raw.Command {
		if strings.IndexByte(arg, 0) >= 0 {
			return fmt.Errorf("command arguments must not contain NUL")
		}
	}
	for _, input := range raw.Inputs {
		if strings.TrimSpace(input) == "" {
			return fmt.Errorf("inputs must not contain empty paths")
		}
	}
	*o = TaskOverride{Command: raw.Command, Inputs: raw.Inputs}
	return nil
}

// DeploySpec defines minimal deploy contract settings for a service.
type DeploySpec struct {
	ContainerPort int             `yaml:"containerPort"`
	Probes        *ProbeGroupSpec `yaml:"probes"`
	Resources     *ResourcesSpec  `yaml:"resources"`
	Ingress       *IngressSpec    `yaml:"ingress"`
	Env           map[string]any  `yaml:"env"`
	Extra         map[string]any  `yaml:",inline"`
}

// ProbeGroupSpec groups readiness and liveness probes.
type ProbeGroupSpec struct {
	Readiness *ProbeSpec `yaml:"readiness"`
	Liveness  *ProbeSpec `yaml:"liveness"`
}

// ProbeSpec defines a simple HTTP probe contract.
type ProbeSpec struct {
	Path string `yaml:"path"`
	Port int    `yaml:"port"`
}

// ResourcesSpec defines request/limit presence for deploy policy validation.
type ResourcesSpec struct {
	Requests map[string]string `yaml:"requests"`
	Limits   map[string]string `yaml:"limits"`
}

// IngressSpec defines minimal ingress configuration.
type IngressSpec struct {
	Enabled bool   `yaml:"enabled"`
	Host    string `yaml:"host"`
}

// InfraSpec contains the infrastructure configuration.
type InfraSpec struct {
	Namespace string          `yaml:"namespace"`
	Resources []InfraResource `yaml:"resources"`
}

// InfraResource represents a single infrastructure resource.
type InfraResource struct {
	Name        string           `yaml:"name"`
	Description string           `yaml:"description"`
	Manifest    string           `yaml:"manifest"`
	ReadyCheck  ReadyCheckSpec   `yaml:"readyCheck"`
	PortForward *PortForwardSpec `yaml:"portForward"`
}

// ReadyCheckSpec defines how to check if a resource is ready.
type ReadyCheckSpec struct {
	Selector string `yaml:"selector"`
}

// PortForwardSpec defines port forwarding configuration.
type PortForwardSpec struct {
	LocalPort  int    `yaml:"localPort"`
	TargetPort int    `yaml:"targetPort"`
	Target     string `yaml:"target"`
}

// LoadConfig reads and parses services.yaml from the repo root.
func LoadConfig() (*Config, error) {
	configPath := "services.yaml"

	data, err := os.ReadFile(configPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read %s: %w", configPath, err)
	}

	var config Config
	var yamlRoot yaml.Node
	if err := yaml.Unmarshal(data, &yamlRoot); err != nil {
		return nil, fmt.Errorf("failed to parse %s: %w", configPath, err)
	}
	if err := validateOverrideYAML(&yamlRoot); err != nil {
		return nil, fmt.Errorf("failed to parse %s: %w", configPath, err)
	}
	if err := yamlRoot.Decode(&config); err != nil {
		return nil, fmt.Errorf("failed to parse %s: %w", configPath, err)
	}
	if err := validateTaskOverrides(&config); err != nil {
		return nil, fmt.Errorf("failed to parse %s: %w", configPath, err)
	}

	return &config, nil
}

func validateTaskOverrides(config *Config) error {
	allowed := map[string]bool{"build": true, "fix": true, "format": true, "lint": true, "typecheck": true, "test": true, "audit": true, "package": true, "deploy": true}
	for _, svc := range config.Services {
		for task, override := range svc.Overrides {
			if !allowed[task] {
				return fmt.Errorf("service %q override task %q is not a resolvable normal task", svc.Name, task)
			}
			if len(override.Command) == 0 {
				return fmt.Errorf("service %q override %q requires a nonempty command", svc.Name, task)
			}
			for _, input := range override.Inputs {
				if filepath.IsAbs(input) || strings.HasPrefix(input, "~") || strings.HasPrefix(input, "!") || !doublestar.ValidatePattern(filepath.ToSlash(input)) {
					return fmt.Errorf("service %q override %q has invalid input pattern %q", svc.Name, task, input)
				}
				member := filepath.Clean(filepath.FromSlash(svc.Path))
				joined := filepath.Clean(filepath.Join(member, filepath.FromSlash(input)))
				if joined == ".." || strings.HasPrefix(joined, ".."+string(filepath.Separator)) {
					return fmt.Errorf("service %q override %q input %q escapes repository", svc.Name, task, input)
				}
			}
		}
	}
	return nil
}

func validateOverrideYAML(root *yaml.Node) error {
	if root.Kind != yaml.DocumentNode || len(root.Content) != 1 {
		return nil
	}
	services := mappingValue(root.Content[0], "services")
	if services == nil || services.Kind != yaml.SequenceNode {
		return nil
	}
	allowed := map[string]bool{"build": true, "fix": true, "format": true, "lint": true, "typecheck": true, "test": true, "audit": true, "package": true, "deploy": true}
	for _, service := range services.Content {
		overrides := mappingValue(service, "overrides")
		if overrides == nil {
			continue
		}
		if overrides.Kind != yaml.MappingNode || len(overrides.Content) == 0 {
			return fmt.Errorf("overrides must be a nonempty mapping")
		}
		seenTasks := map[string]bool{}
		for i := 0; i < len(overrides.Content); i += 2 {
			task, entry := overrides.Content[i].Value, overrides.Content[i+1]
			if seenTasks[task] {
				return fmt.Errorf("duplicate override task %q", task)
			}
			seenTasks[task] = true
			if !allowed[task] {
				return fmt.Errorf("override task %q is not a resolvable normal task", task)
			}
			if entry.Kind != yaml.MappingNode || len(entry.Content) == 0 {
				return fmt.Errorf("override %q must be a nonempty mapping", task)
			}
			seen := map[string]bool{}
			for j := 0; j < len(entry.Content); j += 2 {
				field, value := entry.Content[j].Value, entry.Content[j+1]
				if field != "command" && field != "inputs" {
					return fmt.Errorf("unknown override field %q", field)
				}
				if seen[field] {
					return fmt.Errorf("duplicate override field %q", field)
				}
				seen[field] = true
				if value.Kind != yaml.SequenceNode {
					return fmt.Errorf("override %q field %q must be an array of strings", task, field)
				}
				if field == "command" && len(value.Content) == 0 {
					return fmt.Errorf("override %q command must be a nonempty argv array", task)
				}
				for _, item := range value.Content {
					if item.Kind != yaml.ScalarNode || item.Tag != "!!str" {
						return fmt.Errorf("override %q field %q must contain only strings", task, field)
					}
					if strings.IndexByte(item.Value, 0) >= 0 || (field == "inputs" && strings.TrimSpace(item.Value) == "") {
						return fmt.Errorf("override %q field %q contains an invalid string", task, field)
					}
				}
				if field == "command" && strings.TrimSpace(value.Content[0].Value) == "" {
					return fmt.Errorf("override %q command requires a nonblank executable", task)
				}
			}
			if !seen["command"] {
				return fmt.Errorf("override %q requires command", task)
			}
		}
	}
	return nil
}

func mappingValue(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

// FindService searches for a service by name.
func FindService(config *Config, name string) *Service {
	for _, svc := range config.Services {
		if svc.Name == name {
			return &svc
		}
	}
	return nil
}
