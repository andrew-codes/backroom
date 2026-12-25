# Contributing

## Set up

Install the Go version from `go.mod`, [golangci-lint](https://golangci-lint.run/) v2, Node.js (for Markdown lint) and Python 3 (`make test` runs a script with it).

## Check your work

```sh
make lint vet test docs-lint tidy-check
```

`make lint` checks the files your OS builds. CI also lints as macOS and Windows; to check another OS's files from your machine, run `GOOS=windows make lint` (or `darwin`, `linux`).

If you changed Go code, also run `make codeql` to see CodeQL results before CI does. It needs the CodeQL CLI (`brew install --cask codeql` on macOS; on Apple silicon also `softwareupdate --install-rosetta --agree-to-license`), downloads the Go query pack released with your CLI version on first use, writes SARIF to `.codeql/results.sarif` and exits non-zero on any alert. It uses the same query suite as the CodeQL workflow but analyzes your host OS, so CI stays the gate.

`make fmt-changed` rewrites only the Go files your branch changed with the configured formatters (gofmt and goimports); `make fmt-check-changed` prints the diff and fails instead. `make lint-changed`, `make vet-changed`, `make test-changed` and `make codeql-changed` run the same checks on only the packages and files your branch changed, and skip when no Go changed. The repo's `.no-mistakes.yaml` uses them for the [no-mistakes](https://github.com/kunchenguid/no-mistakes) pipeline.

`make e2e` builds the minimal guest image and boots a real VM through the CLI. It needs Linux with QEMU, `apt-get`, `cpio` and `zstd` (see [Images](docs/images/index.md)), and uses KVM when `/dev/kvm` is usable. Plain `make test` skips that test when the image or QEMU is missing.

A change to the Apple Virtualization backend is also tested on an Apple silicon Mac with `make test-vz-integration` and `make test-vz-linux-integration`, because CI cannot run them. Your pull request says what each one showed. See [agent-docs/workflows.md](agent-docs/workflows.md) for the details.

`make cover` runs the tests with the race detector and writes `coverage.out`. `make vuln` runs govulncheck. `make build-all` proves the binary cross-compiles. Run `make help` for the list.

## Pull requests

Open pull requests against `main`. The ruleset on `main` requires signed commits and resolved review threads, so sign your commits and resolve every thread before you ask for a merge. CI runs lint as Linux, macOS and Windows, static analysis, tests on Linux, macOS and Windows, the Linux end-to-end VM test, Markdown lint and cross-compilation. CodeQL for Go runs as its own workflow on pull requests, pushes to `main` and weekly. Coverage is reported to Codecov, which posts its checks and comment once all four uploads (the three test jobs and the end-to-end test) have arrived. If one of those jobs fails before its upload, the Codecov checks stay missing until you re-run the job and it passes. Two more workflows run only when matching paths change: `hyperv` boots a real Hyper-V guest, and `runners` checks the self-hosted runner policy. Commits must be signed and review threads resolved before merge.

## Releases

Every pull request needs a release label, which sets the version bump. See [Releases](docs/contributing/releases.md) for the labels, the draft release and how to publish.

## Docs

Human docs live in this `docs/` tree. See the [docs layout note](docs/README.md) for the front matter and linking rules.

## Maintainers: one-time setup

- Add a `CODECOV_TOKEN` repository secret and enable the repository in Codecov. Until then the coverage upload step still runs and does not fail CI (`fail_ci_if_error` is false in `ci.yml`).
- Recommended required status checks on `main`: `lint`, `static analysis`, `test (ubuntu-latest)`, `test (macos-latest)`, `test (windows-latest)`, `markdown lint`, `cross-compile` and `analyze (go)` and `e2e (linux qemu)`. The list is a recommendation: until these checks are added to the ruleset on `main`, it does not enforce them. The ruleset itself requires signed commits and resolved review threads.

## License

Contributions are licensed under the [MIT license](LICENSE).
