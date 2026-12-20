# backroom - agent instructions

Go CLI that defines and controls ephemeral local VMs. Module `github.com/andrew-codes/backroom`. The Linux QEMU, Windows Hyper-V and macOS Apple Virtualization drivers are the defaults; the other drivers are listed in [docs/backends/index.md](docs/backends/index.md).

## Commands

- `make lint` - golangci-lint (needs `golangci-lint` v2 on PATH)
- `make fmt-changed` - rewrite only the changed Go files with gofmt and goimports
- `make vet` - go vet
- `make vuln` - govulncheck
- `make test` - tests with `-race`
- `make cover` - tests with coverage, writes `coverage.out`
- `make build` - `bin/backroom`; `make build-all` cross-compiles six targets
- `make docs-lint` - markdownlint on `*.md`, `docs/`, `agent-docs/`, `installable_skills/` and `runners/`
- `make tidy-check` - go.mod and go.sum are tidy
- `make codeql` - local CodeQL, same suite as CI; run it when Go changed (`agent-docs/local-checks.md`)

Run `make lint vet test docs-lint tidy-check` before declaring work done, and `make codeql` before opening a PR that changes Go. CI runs the same targets.

## Layout

- `cmd/backroom/` - entrypoint only
- `internal/cli/` - cobra commands, output formatting, exit codes
- `internal/config/` - `backroom.yaml` types, parsing, validation
- `internal/backend/` - `Backend` interface and per-OS drivers (Linux qemu, Windows hyperv and macOS vz are the defaults)
- `internal/version/` - ldflags-injected build info
- `docs/` - human docs (static-site ready). Do not put agent material here.
- `agent-docs/` - agent-only docs. Do not link these from `docs/`.
- `examples/` - sample `backroom.yaml`, validated by a test

## Conventions

- Every command supports `--output text|toon|json`; TOON is for agents, JSON is the stable interface for programs.
- Unimplemented behavior returns an error wrapping `backend.ErrNotImplemented` (exit code 2).
- Config and image stay separate. Never add image contents or build steps to the config.
- Plain dash `-` in prose, never the em dash.

## More

Read `agent-docs/index.md` for invariants, how-tos and decision records.
Contributor setup, checks and pull request rules are in `CONTRIBUTING.md`.
