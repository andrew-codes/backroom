# Targets here are the single source of truth: CI calls the same ones.
GOVULNCHECK_VERSION := v1.10.0
COVERPROFILE        := coverage.out
BIN_DIR             := bin
E2E_IMAGE           := $(BIN_DIR)/e2e-image.tar.gz
LINUX_ARM64_IMAGE   := $(BIN_DIR)/linux-arm64-image.tar.gz
FIRECRACKER_IMAGE   := $(BIN_DIR)/firecracker-image.tar.gz
LINUX_ARM64_DISK_IMAGE := $(BIN_DIR)/linux-arm64-disk-image.tar.gz
LINUX_AMD64_DISK_IMAGE := $(BIN_DIR)/linux-amd64-disk-image.tar.gz
LINUX_AMD64_HYPERV_IMAGE := $(BIN_DIR)/linux-amd64-hyperv-image.tar.gz
WINDOWS_AMD64_DISK := images/windows-amd64/packer/output/windows-amd64/windows-amd64.qcow2
WINDOWS_AMD64_IMAGE := $(BIN_DIR)/windows-amd64-image.tar.gz
WINDOWS_AMD64_HYPERV_IMAGE := $(BIN_DIR)/windows-amd64-hyperv-image.tar.gz
E2E_COVER           := e2e-coverage.out
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
DATE    ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
PKG     := github.com/andrew-codes/backroom/internal/version
LDFLAGS := -s -w -X $(PKG).Version=$(VERSION) -X $(PKG).Commit=$(COMMIT) -X $(PKG).Date=$(DATE)
# The guest agent logs its version and commit when it starts. No date, so the same source builds the same agent.
AGENT_LDFLAGS := -s -w -X $(PKG).Version=$(VERSION) -X $(PKG).Commit=$(COMMIT)

# Cross-compile matrix: GOOS/GOARCH pairs.
TARGETS := darwin/amd64 darwin/arm64 linux/amd64 linux/arm64 windows/amd64 windows/arm64

.PHONY: help test-release-scripts test-codeql-script agent-windows-arm64 agent-windows-amd64 lint vet vuln test cover build build-all docs-lint tidy-check runners-policy e2e-image e2e build-vz test-vz-integration linux-arm64-image e2e-arm64 firecracker-image e2e-firecracker test-vz-linux-integration linux-arm64-disk-image e2e-arm64-disk test-vz-linux-disk-integration codeql codeql-changed vet-changed lint-changed test-changed fmt-changed fmt-check-changed

help: ## List targets
	@grep -E '^[a-z0-9-]+:.*##' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "%-12s %s\n", $$1, $$2}'

lint: ## Run golangci-lint (includes staticcheck, gofmt, goimports)
	golangci-lint run ./...

vet: ## Run go vet
	go vet ./...

vuln: ## Scan dependencies and stdlib for known vulnerabilities
	go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

test: test-release-scripts test-codeql-script ## Run tests with the race detector
	go test -race ./...

test-release-scripts: ## Test the release scripts: version, reproducible archives, published-archive check, open winget request
	sh scripts/release-version.test.sh
	sh scripts/compare-published-archives.test.sh
	sh scripts/find-open-winget-request.test.sh
	sh scripts/package-release.test.sh

test-codeql-script: ## Test how scripts/codeql.sh picks its query pack (needs python3)
	sh scripts/codeql.test.sh

cover: ## Run tests with race detector and write coverage.out
	go test -race -covermode=atomic -coverprofile=$(COVERPROFILE) ./...
	go tool cover -func=$(COVERPROFILE) | tail -n 1

HOST_OS_ARCH := $(shell go env GOOS)/$(shell go env GOARCH)

build: ## Build bin/backroom for the host platform (plus the vz helpers on darwin/arm64)
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/backroom ./cmd/backroom
	@if [ "$(HOST_OS_ARCH)" = darwin/arm64 ]; then $(MAKE) --no-print-directory build-vz; fi

build-vz: ## Build and sign bin/backroom-vzhost and bin/backroom-agent (darwin/arm64, needs Xcode tools)
	CGO_ENABLED=1 go build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/backroom-vzhost ./cmd/backroom-vzhost
	codesign --force --entitlements packaging/vz.entitlements -s - $(BIN_DIR)/backroom-vzhost
	CGO_ENABLED=1 go build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/backroom-agent ./cmd/backroom-agent
	codesign --force -s - $(BIN_DIR)/backroom-agent

build-all: ## Cross-compile all six targets into bin/
	@set -e; for t in $(TARGETS); do \
		os=$${t%/*}; arch=$${t#*/}; ext=; [ "$$os" = windows ] && ext=.exe; \
		echo "build $$os/$$arch"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags "$(LDFLAGS)" \
			-o $(BIN_DIR)/backroom-$$os-$$arch$$ext ./cmd/backroom; \
	done

agent-windows-arm64: ## Build the guest agent for Windows 11 ARM64 images into bin/
	CGO_ENABLED=0 GOOS=windows GOARCH=arm64 go build -trimpath -ldflags "$(AGENT_LDFLAGS)" -o $(BIN_DIR)/backroom-agent.exe ./cmd/backroom-agent

agent-windows-amd64: ## Build the guest agent for Windows 11 amd64 images (proxmox, libvirt, hyperv) into bin/
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "$(AGENT_LDFLAGS)" -o $(BIN_DIR)/backroom-agent-amd64.exe ./cmd/backroom-agent

docs-lint: ## Lint Markdown (README, docs, agent docs)
	npx --yes markdownlint-cli2@0.24.2

tidy-check: ## Fail if go.mod or go.sum need tidying
	go mod tidy -diff

runners-policy: ## Fail if a self-hosted job is reachable from fork PRs (needs python3 and pyyaml)
	python3 -m unittest discover -s runners/tools
	python3 runners/tools/check_self_hosted_workflows.py .

e2e-image: ## Build the minimal Linux guest image for the e2e test (Ubuntu amd64 host; on Debian set KERNEL and KMODULES)
	@mkdir -p $(BIN_DIR)
	sh images/minimal/build.sh $(E2E_IMAGE)

e2e: e2e-image ## Boot a real guest and drive it through the CLI (needs QEMU; uses KVM if present)
	BACKROOM_E2E_IMAGE="$(abspath $(E2E_IMAGE))" go test -count=1 -run E2E -v -covermode=atomic -coverpkg=./internal/... -coverprofile=$(E2E_COVER) ./internal/cli

test-vz-integration: build ## Boot a real macOS guest (darwin/arm64 only; see docs/backends/macos.md)
	BACKROOM_VZ_INTEGRATION=1 BACKROOM_VZHOST="$(CURDIR)/$(BIN_DIR)/backroom-vzhost" go test -count=1 -timeout 30m -run TestVZIntegration -v ./internal/backend

linux-arm64-image: ## Build the minimal arm64 Linux guest image for the vz driver (needs curl, ar, xz, cpio, Go)
	@mkdir -p $(BIN_DIR)
	sh images/linux-arm64/build.sh $(LINUX_ARM64_IMAGE)

firecracker-image: ## Build the minimal Linux guest image for the firecracker driver (needs curl, ar, xz, cpio, Go)
	@mkdir -p $(BIN_DIR)
	sh images/firecracker/build.sh $(FIRECRACKER_IMAGE)

e2e-firecracker: build firecracker-image ## Boot a real Firecracker microVM and drive it through the CLI (Linux with /dev/kvm and firecracker on PATH)
	BACKROOM_E2E_FIRECRACKER_IMAGE="$(abspath $(FIRECRACKER_IMAGE))" go test -count=1 -timeout 10m -run E2EFirecracker -v ./internal/cli

e2e-arm64: linux-arm64-image ## Boot an arm64 Linux guest on qemu and drive it through the CLI: mounts, provision, ports, cp (needs qemu-system-aarch64; hvf on Apple silicon)
	BACKROOM_E2E_ARM64_IMAGE="$(abspath $(LINUX_ARM64_IMAGE))" go test -count=1 -timeout 20m -run E2EArm64 -v ./internal/cli

test-vz-linux-integration: build linux-arm64-image ## Boot real arm64 Linux guests on vz (darwin/arm64 only; see docs/backends/linux-on-macos.md)
	BACKROOM_VZ_LINUX_IMAGE="$(abspath $(LINUX_ARM64_IMAGE))" BACKROOM_VZHOST="$(CURDIR)/$(BIN_DIR)/backroom-vzhost" go test -count=1 -timeout 20m -run TestVZLinuxIntegration -v ./internal/backend

linux-arm64-disk-image: ## Build the disk-backed arm64 Linux guest image with a display stack (needs Docker running linux/arm64 containers, Go)
	@mkdir -p $(BIN_DIR)
	sh images/linux-arm64-disk/build.sh $(LINUX_ARM64_DISK_IMAGE)

e2e-arm64-disk: linux-arm64-disk-image ## Boot the disk-backed arm64 Linux image on qemu and check snapshot, restore and branch keep guest files (needs qemu-system-aarch64)
	BACKROOM_E2E_ARM64_DISK_IMAGE="$(abspath $(LINUX_ARM64_DISK_IMAGE))" go test -count=1 -timeout 20m -run E2EArm64Disk -v ./internal/cli

.PHONY: linux-amd64-disk-image e2e-amd64-disk linux-amd64-hyperv-image windows-amd64-disk windows-amd64-image windows-amd64-hyperv-image

linux-amd64-disk-image: ## Build the bootable amd64 Linux disk image for the remote drivers (needs Docker running linux/amd64 containers, Go)
	@mkdir -p $(BIN_DIR)
	sh images/linux-amd64-disk/build.sh $(LINUX_AMD64_DISK_IMAGE)

e2e-amd64-disk: linux-amd64-disk-image ## Boot the amd64 Linux disk image on the local qemu driver (software emulation on a Mac) and drive it through the CLI (needs qemu-system-x86_64)
	BACKROOM_E2E_AMD64_DISK_IMAGE="$(abspath $(LINUX_AMD64_DISK_IMAGE))" go test -count=1 -timeout 30m -run E2EAmd64Disk -v ./internal/cli

linux-amd64-hyperv-image: linux-amd64-disk-image ## Convert the amd64 Linux disk image into a VHDX bundle for the hyperv backend (needs qemu-img)
	sh images/linux-amd64-disk/make-hyperv-bundle.sh $(LINUX_AMD64_DISK_IMAGE) $(LINUX_AMD64_HYPERV_IMAGE)

windows-amd64-disk: agent-windows-amd64 ## Install Windows 11 amd64 from your ISO into a qcow2 (needs Packer and QEMU, PKR_VAR_* inputs, hours under emulation; see docs/images/windows-amd64.md)
	sh images/windows-amd64/build.sh

windows-amd64-image: ## Wrap the built Windows 11 amd64 disk as a bundle for Proxmox and libvirt (run windows-amd64-disk first)
	@mkdir -p $(BIN_DIR)
	sh images/windows-amd64/make-bundle.sh $(WINDOWS_AMD64_DISK) $(WINDOWS_AMD64_IMAGE)

windows-amd64-hyperv-image: ## Wrap the built Windows 11 amd64 disk as a VHDX bundle for the hyperv backend (run windows-amd64-disk first)
	@mkdir -p $(BIN_DIR)
	sh images/windows-amd64/make-hyperv-bundle.sh $(WINDOWS_AMD64_DISK) $(WINDOWS_AMD64_HYPERV_IMAGE)

test-vz-linux-disk-integration: build linux-arm64-disk-image ## Boot the disk-backed arm64 Linux image on vz: state across snapshot, restore and branch, and a screenshot of the X display (darwin/arm64 only)
	BACKROOM_VZ_LINUX_DISK_IMAGE="$(abspath $(LINUX_ARM64_DISK_IMAGE))" BACKROOM_VZHOST="$(CURDIR)/$(BIN_DIR)/backroom-vzhost" go test -count=1 -timeout 20m -run TestVZLinuxDiskIntegration -v ./internal/backend

codeql: ## Run CodeQL on the whole repo like the CodeQL workflow (needs the codeql CLI; fails on any alert)
	sh scripts/codeql.sh

# The *-changed targets run on what the branch changed since the default branch
# (scripts/changed.sh). They do nothing when no Go input changed, so docs-only
# changes skip them. no-mistakes runs them from .no-mistakes.yaml.
codeql-changed: ## Run CodeQL, but only fail on alerts in changed files (skips unless Go changed)
	@if scripts/changed.sh go >/dev/null; then sh scripts/codeql.sh --changed; else echo "codeql-changed: no Go changes, skipping"; fi

fmt-changed: ## Rewrite changed Go files with the configured formatters, gofmt and goimports (skips unless Go changed)
	@files=$$(scripts/changed.sh gofiles); if [ -n "$$files" ]; then echo "golangci-lint fmt $$files"; printf '%s\n' "$$files" | xargs golangci-lint fmt; else echo "fmt-changed: no Go changes, skipping"; fi

fmt-check-changed: ## Fail with a diff if a changed Go file is not formatted, without rewriting (skips unless Go changed)
	@files=$$(scripts/changed.sh gofiles); if [ -n "$$files" ]; then echo "golangci-lint fmt --diff $$files"; d=$$(printf '%s\n' "$$files" | xargs golangci-lint fmt --diff); if [ -n "$$d" ]; then printf '%s\n' "$$d"; exit 1; fi; else echo "fmt-check-changed: no Go changes, skipping"; fi

vet-changed: ## go vet on changed packages (skips unless Go changed)
	@pkgs=$$(scripts/changed.sh pkgs); if [ -n "$$pkgs" ]; then echo "go vet $$pkgs"; go vet $$pkgs; else echo "vet-changed: no Go changes, skipping"; fi

lint-changed: ## golangci-lint on changed packages (skips unless Go changed)
	@pkgs=$$(scripts/changed.sh pkgs); if [ -n "$$pkgs" ]; then echo "golangci-lint run $$pkgs"; golangci-lint run $$pkgs; else echo "lint-changed: no Go changes, skipping"; fi

test-changed: ## Tests with -race for changed packages and the packages that import them (skips unless Go changed)
	@pkgs=$$(scripts/changed.sh affected); if [ -n "$$pkgs" ]; then echo "go test -race $$pkgs"; go test -race $$pkgs; else echo "test-changed: no Go changes, skipping"; fi
