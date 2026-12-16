GO ?= go
BINARY ?= mono
GOBIN ?= $(CURDIR)/bin
GO_ENV_STAMP = .cache/.go-env.stamp
# Use workspace-local Go state for sandbox-friendly builds/toolchain downloads.
export GOCACHE := $(CURDIR)/.cache/go-build
export GOPATH := $(CURDIR)/.cache/go
export GOMODCACHE := $(GOPATH)/pkg/mod
export GOTOOLCHAIN ?= auto
GOFILES := $(shell find . -type f -name '*.go' -not -path './vendor/*' -not -path './.cache/*')
MONO_SRCS := $(shell find cmd/mono internal -type f -name '*.go')
MONO_EXTRA_DEPS := $(wildcard services.yaml internal/cli/commands/runtime/telemetry_assets/*)
VERSION ?= $(shell \
	semver_tag=$$(git tag --points-at HEAD --list 'v*' | sort -V | tail -n1); \
	if [ -n "$$semver_tag" ]; then \
		echo $$semver_tag; \
	else \
		git describe --tags --exact-match 2>/dev/null || \
		git describe --tags --always --dirty 2>/dev/null || \
		echo dev; \
	fi)
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -X github.com/scottcrooks/mono/internal/version.Version=$(VERSION) -X github.com/scottcrooks/mono/internal/version.Commit=$(COMMIT) -X github.com/scottcrooks/mono/internal/version.Date=$(DATE)

.PHONY: build test lint fix fmt fmt-check install-local smoke check test-telemetry-integration

build: bin/$(BINARY)

.cache/.go-env.stamp:
	mkdir -p .cache $(GOCACHE) $(GOMODCACHE) $(GOPATH)/bin
	touch $@

# Auto-rebuild mono when source or config changes
bin/$(BINARY): $(GO_ENV_STAMP) $(MONO_SRCS) go.mod Makefile $(MONO_EXTRA_DEPS)
	mkdir -p bin
	$(GO) build -ldflags "$(LDFLAGS)" -o bin/$(BINARY) ./cmd/mono

test:
	$(GO) test ./...

lint:
	$(GO) vet ./...

fix:
	$(GO) fix ./...

fmt:
	@if [ -n "$(GOFILES)" ]; then gofmt -w $(GOFILES); fi

fmt-check:
	@if [ -n "$(GOFILES)" ]; then test -z "$$(gofmt -l $(GOFILES))"; fi

install-local:
	mkdir -p bin
	GOBIN=$(GOBIN) $(GO) install -ldflags "$(LDFLAGS)" ./cmd/mono

smoke: build
	./bin/$(BINARY) --help >/dev/null
	./bin/$(BINARY) --version >/dev/null
	./bin/$(BINARY) metadata >/dev/null

check: fmt-check lint test build

# This test owns a disposable kind cluster and private kubeconfig/config directories.
test-telemetry-integration: build
	MONO_TELEMETRY_E2E=1 MONO_TELEMETRY_BINARY=$(CURDIR)/bin/$(BINARY) $(GO) test ./internal/cli/commands/runtime -run '^TestTelemetryE2E$$' -count=1 -v -timeout=20m

.PHONY: test-container-deploy
test-container-deploy:
	@command -v helm >/dev/null || (echo "helm is required for container deployment chart tests" >&2; exit 1)
	$(GO) test ./internal/cli/commands/meta ./internal/cli/validation ./internal/cli -run 'Test(Dockerfile|DeployValues|RunDockerfile|RunDeployValues|ContainerDeployHelmWorkflow)' -count=1 -v
