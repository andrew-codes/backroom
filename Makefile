# Targets here are the single source of truth: CI calls the same ones.
GOVULNCHECK_VERSION := v1.10.0
COVERPROFILE        := coverage.out
BIN_DIR             := bin
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
DATE    ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
PKG     := github.com/andrew-codes/backroom/internal/version
LDFLAGS := -s -w -X $(PKG).Version=$(VERSION) -X $(PKG).Commit=$(COMMIT) -X $(PKG).Date=$(DATE)

# Cross-compile matrix: GOOS/GOARCH pairs.
TARGETS := darwin/amd64 darwin/arm64 linux/amd64 linux/arm64 windows/amd64 windows/arm64

.PHONY: help lint vet vuln test cover build build-all docs-lint tidy-check runners-policy

help: ## List targets
	@grep -E '^[a-z-]+:.*##' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "%-12s %s\n", $$1, $$2}'

lint: ## Run golangci-lint (includes staticcheck, gofmt, goimports)
	golangci-lint run ./...

vet: ## Run go vet
	go vet ./...

vuln: ## Scan dependencies and stdlib for known vulnerabilities
	go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

test: ## Run tests with the race detector
	go test -race ./...

cover: ## Run tests with race detector and write coverage.out
	go test -race -covermode=atomic -coverprofile=$(COVERPROFILE) ./...
	go tool cover -func=$(COVERPROFILE) | tail -n 1

build: ## Build bin/backroom for the host platform
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/backroom ./cmd/backroom

build-all: ## Cross-compile all six targets into bin/
	@set -e; for t in $(TARGETS); do \
		os=$${t%/*}; arch=$${t#*/}; ext=; [ "$$os" = windows ] && ext=.exe; \
		echo "build $$os/$$arch"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags "$(LDFLAGS)" \
			-o $(BIN_DIR)/backroom-$$os-$$arch$$ext ./cmd/backroom; \
	done

docs-lint: ## Lint Markdown (README, docs, agent docs)
	npx --yes markdownlint-cli2@0.24.2

tidy-check: ## Fail if go.mod or go.sum need tidying
	go mod tidy -diff

runners-policy: ## Fail if a self-hosted job is reachable from fork PRs (needs python3 and pyyaml)
	python3 -m unittest discover -s runners/tools
	python3 runners/tools/check_self_hosted_workflows.py .
