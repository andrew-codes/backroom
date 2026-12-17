# Local checks and no-mistakes

## Before you open a PR

1. `make lint vet test docs-lint tidy-check`.
2. `make codeql` when you changed Go code or `go.mod`. It must print `no alerts` and exit 0. Fix the alert, do not dismiss it. CI runs the same query suite and fails the PR on a new alert.

## Lint per OS

- golangci-lint checks only the files the host's `GOOS` builds. A helper whose callers all sit behind another OS's build tags is `unused` there.
- CI's `lint` job runs `make lint` as linux, then with `GOOS=darwin` and `GOOS=windows`. Run `GOOS=<os> make lint` to check another OS from your host.
- Fix such a finding by putting the helper behind the same build constraint as its callers: a `_darwin.go` file name, a `//go:build` line, or the callers' own test file.

## make codeql

- Runs `scripts/codeql.sh`: `codeql database create --language=go` (autobuild, no custom command), then `codeql database analyze` with `codeql/go-queries@<version>:codeql-suites/go-code-scanning.qls`. This is what `.github/workflows/codeql.yml` does with `languages: go`, `build-mode: autobuild` and the default suite. Do not change one without the other.
- `.github/codeql/codeql-config.yml` is shared by the workflow and the script; it excludes `go/weak-cryptographic-algorithm` because VNC authentication in `internal/rfb` is DES by protocol (decision 0034). GitHub ignores inline suppression comments, so do not add them.
- Writes the database and `results.sarif` to `.codeql/` (git-ignored). Prints each alert as `file:line: level: [rule] message`. Exits non-zero on any alert.
- Needs the `codeql` CLI: `brew install --cask codeql`. Without it the script prints that hint and exits 127.
- The cask has no query packs; the script downloads `codeql/go-queries` on first run (needs network, cached under `~/.codeql`).
- The pack version is the one released with the installed CLI. The script reads it from `go/ql/src/qlpack.yml` at the `codeql-cli/v<version>` tag of `github/codeql` and keeps it in `.codeql/`, so each checkout needs network once per CLI version. Never drop the version from the pack name: an older CLI cannot read newer packs, and the failed download leaves an empty folder in the cache that breaks lookups without a version. `make test-codeql-script` covers this.
- Apple silicon: the cask's build tracer is x86_64. Install Rosetta once: `softwareupdate --install-rosetta --agree-to-license`.
- Differences from CI: CI runs on Linux with the action's pinned bundle. A local run analyzes the host OS, so files behind other platforms' build tags (`_windows.go`, `_linux.go` on macOS) are not covered, and the local pack follows your CLI version, so it can report alerts CI does not, or miss alerts CI reports. CI stays the gate.

## Changed-files checks

`scripts/changed.sh` lists what the branch changed since its merge base with `origin/main` (commits, staged and unstaged edits, untracked files). Override the base with `CHANGED_BASE=<rev>`. With no base it treats everything as changed.

| Target | Runs on |
| --- | --- |
| `make fmt-changed` | `golangci-lint fmt` on the changed Go files: rewrites them with gofmt and goimports, never touches unchanged files |
| `make fmt-check-changed` | the same, but prints the diff and fails instead of rewriting |
| `make lint-changed` | `golangci-lint run` on the changed packages |
| `make vet-changed` | `go vet` on the changed packages |
| `make test-changed` | `go test -race` on the changed packages and every package that imports them |
| `make codeql-changed` | the full CodeQL analysis, but only alerts in changed files fail |

- All of them do nothing and exit 0 when no `.go`, `go.mod`, `go.sum` or `.golangci.yml` file changed, so docs-only changes skip them.
- A change to `go.mod`, `go.sum` or `.golangci.yml` widens lint, vet and test to `./...`.
- CodeQL cannot analyze single files. It builds the whole module every time; the filter is on the results.
- These are for fast local feedback. CI and the full targets above stay authoritative.

## no-mistakes

`.no-mistakes.yaml` wires the changed-files targets into the pipeline: `commands.format` is `make fmt-changed`, `commands.lint` is `make lint-changed`, `commands.test` is `make test-changed`, and two gates after lint run `make vet-changed` (static analysis) and `make codeql-changed`.

- no-mistakes reads `commands` and `gates` from the default branch, not from the pushed branch. A change to `.no-mistakes.yaml` takes effect after it merges.
- The checks need `golangci-lint` and, for the CodeQL gate, `codeql` on the PATH of the daemon host.
- Format of the file: `no-mistakes ci-workflow --help` and the repo-config reference in the no-mistakes docs.
