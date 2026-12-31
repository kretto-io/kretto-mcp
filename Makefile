# kretto-mcp - Build Commands
# Usage: make <target>

BINARY ?= kretto-mcp
COVER_PROFILE ?= coverage.out
IMAGE ?= kretto-mcp:latest
CHART_PATH ?= ./charts/kretto-mcp

# Build tags: empty in the OSS tree; the enterprise build passes "enterprise" together with the
# overlay map
BUILD_TAGS ?=

# Colors (printf-compatible octal escapes, same as the kretto Makefile)
C := \033
CYAN := $(C)[0;36m
GREEN := $(C)[0;32m
YELLOW := $(C)[0;33m
RED := $(C)[0;31m
NC := $(C)[0m

# go test flags:
#   make test V=1                       → adds -v (verbose)
#   make test GO_TEST_FLAGS="-v -race"  → custom flags (take precedence over V)
V ?=
GO_TEST_FLAGS ?= $(if $(V),-v,)

# Version metadata: injected via -ldflags into the binary (see version/version.go). Without an
# explicit VERSION it falls back to git describe; a repository without tags/commits gives "unset".
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo unset)
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unset)
BUILD_TIME ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)

VERSION_LDFLAGS := -X kretto-mcp/version.Release=$(VERSION) \
	-X kretto-mcp/version.Commit=$(COMMIT) \
	-X kretto-mcp/version.BuildTime=$(BUILD_TIME)

# Packages counted in the coverage report: everything except the generated OpenAPI client (it is
# not our code; see api/openapi/README.md). Lazy (=), so `make help` does not run go list.
COVER_PKGS = $(shell go list ./... | grep -v internal/kretto/oapi | paste -sd,)

.PHONY: help build docker-build chart-check chart-unittest vet test cov gen gen-check fmt fmt-check tidy clean

help: ## Show this help
	@printf "\n"
	@printf "$(CYAN)kretto-mcp - Build Commands$(NC)\n"
	@printf "$(CYAN)============================$(NC)\n\n"
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | sort | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "  $(GREEN)%-12s$(NC) - %s\n", $$1, $$2}'
	@printf "\n$(CYAN)Options:$(NC)\n"
	@printf "  $(GREEN)VERSION/COMMIT/BUILD_TIME$(NC) - version metadata (defaults from git, VERSION falls back to unset)\n"
	@printf "  $(GREEN)V=1$(NC)                     - verbose go test (-v), e.g. make test V=1\n"
	@printf "  $(GREEN)GO_TEST_FLAGS=...$(NC)       - extra go test flags, e.g. make test GO_TEST_FLAGS=\"-v -race\"\n"
	@printf "  $(GREEN)BUILD_TAGS=...$(NC)          - go build tags (empty in OSS; the enterprise build only)\n"
	@printf "  $(GREEN)IMAGE=...$(NC)               - container image tag for make docker-build (default $(IMAGE))\n"
	@printf "  $(GREEN)CHART_PATH=...$(NC)          - Helm chart directory for the chart targets (default $(CHART_PATH))\n\n"

build: ## Build the binary with the version metadata (ldflags)
	@printf "\n$(CYAN)=== Building kretto-mcp ===$(NC)\n"
	go build -tags "$(BUILD_TAGS)" -ldflags "$(VERSION_LDFLAGS)" -o $(BINARY) .
	@printf "$(GREEN)✓ Built ./$(BINARY) ($(VERSION), commit $(COMMIT))$(NC)\n"

docker-build: ## Build the container image with version metadata passed as build args
	@printf "\n$(CYAN)=== Building container image ===$(NC)\n"
	docker build \
		--build-arg CI_COMMIT_TAG=$(VERSION) \
		--build-arg GIT_COMMIT=$(COMMIT) \
		--build-arg BUILD_TIME=$(BUILD_TIME) \
		--build-arg BUILD_TAGS=$(BUILD_TAGS) \
		-t $(IMAGE) .
	@printf "$(GREEN)✓ Image built: $(IMAGE)$(NC)\n"

chart-check: ## Validate the Helm chart (lint + render)
	@printf "\n$(CYAN)=== Validating the Helm chart ===$(NC)\n"
	@if ! command -v helm >/dev/null 2>&1; then \
		printf "$(RED)ERROR: helm not found. Install helm first.$(NC)\n"; \
		exit 1; \
	fi
	@printf "$(CYAN)Linting the chart...$(NC)\n"
	helm lint $(CHART_PATH)
	@printf "\n$(CYAN)Rendering the chart...$(NC)\n"
	@helm template kretto-mcp $(CHART_PATH) \
		--set kretto.tokenSecretName=kretto-mcp-auth \
		--set http.auth.secretName=kretto-mcp-auth >/dev/null && printf "$(GREEN)✓ kretto-mcp rendered$(NC)\n"
	@printf "\n$(GREEN)✓ Helm chart validation complete!$(NC)\n"

chart-unittest: ## Run Helm chart unit tests (requires the helm-unittest plugin)
	@printf "\n$(CYAN)=== Running Helm chart unit tests ===$(NC)\n"
	@if ! helm plugin list 2>/dev/null | grep -q '^unittest'; then \
		printf "$(RED)ERROR: helm-unittest plugin not found.$(NC)\n"; \
		printf "$(YELLOW)Install: helm plugin install https://github.com/helm-unittest/helm-unittest.git --version 1.3.0$(NC)\n"; \
		exit 1; \
	fi
	helm unittest --strict $(CHART_PATH)
	@printf "$(GREEN)✓ Helm chart unit tests passed$(NC)\n"

vet: ## Run go vet
	@printf "\n$(CYAN)=== Running go vet ===$(NC)\n"
	go vet -tags "$(BUILD_TAGS)" ./...
	@printf "$(GREEN)✓ go vet clean$(NC)\n"

test: ## Run Go tests (V=1 for -v, GO_TEST_FLAGS for extra flags)
	@printf "\n$(CYAN)=== Running Go tests ===$(NC)\n"
	go test -tags "$(BUILD_TAGS)" $(GO_TEST_FLAGS) ./... -count=1
	@printf "$(GREEN)✓ Tests passed$(NC)\n"

cov: ## Run tests with a cross-package coverage report (generated oapi client excluded)
	@printf "\n$(CYAN)=== Running tests with coverage ===$(NC)\n"
	go test -tags "$(BUILD_TAGS)" ./... -count=1 -coverpkg="$(COVER_PKGS)" -coverprofile=$(COVER_PROFILE)
	go tool cover -func=$(COVER_PROFILE) | tail -1
	@printf "$(GREEN)✓ Coverage report written to $(COVER_PROFILE) (removed by make clean)$(NC)\n"

gen: ## Regenerate internal/kretto/oapi from the vendored OpenAPI spec (go tool oapi-codegen)
	@printf "\n$(CYAN)=== Regenerating the OpenAPI client ===$(NC)\n"
	go tool oapi-codegen -config oapi-codegen.yaml api/openapi/openapi.yaml
	@printf "$(GREEN)✓ internal/kretto/oapi/kretto.gen.go regenerated$(NC)\n"

gen-check: ## Verify that the generated OpenAPI client matches the vendored spec
	@printf "\n$(CYAN)=== Checking the generated OpenAPI client ===$(NC)\n"
	@tmp=$$(mktemp) && trap 'rm -f "$$tmp"' EXIT && \
	cp internal/kretto/oapi/kretto.gen.go "$$tmp" && \
	go tool oapi-codegen -config oapi-codegen.yaml api/openapi/openapi.yaml && \
	if cmp -s "$$tmp" internal/kretto/oapi/kretto.gen.go; then \
		printf "$(GREEN)✓ Generated client is up to date$(NC)\n"; \
	else \
		printf "$(RED)✗ Generated client differs from internal/kretto/oapi/kretto.gen.go; run make gen$(NC)\n"; \
		diff -u "$$tmp" internal/kretto/oapi/kretto.gen.go | head -60; \
		cp "$$tmp" internal/kretto/oapi/kretto.gen.go; \
		exit 1; \
	fi

fmt: ## Format the Go sources (gofmt -w)
	gofmt -w .

fmt-check: ## Verify that the Go sources are gofmt-formatted
	@unformatted=$$(gofmt -l .); \
	if [ -n "$$unformatted" ]; then \
		printf "$(RED)✗ Not gofmt-formatted:$(NC)\n%s\n" "$$unformatted"; \
		exit 1; \
	fi
	@printf "$(GREEN)✓ gofmt clean$(NC)\n"

tidy: ## Tidy Go modules (go mod tidy)
	go mod tidy

clean: ## Remove the built binary and the coverage report
	rm -f $(BINARY) $(COVER_PROFILE)
