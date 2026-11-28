---
title: Contributing
order: 6
---

# Contributing

## Set up

Install the Go version from `go.mod`, [golangci-lint](https://golangci-lint.run/) v2 and Node.js (for Markdown lint).

## Check your work

```sh
make lint vet test docs-lint tidy-check
```

`make e2e` builds the minimal guest image and boots a real VM through the CLI. It needs Linux with QEMU, `apt-get` and `cpio` (see [Images](../images/index.md)), and uses KVM when `/dev/kvm` is usable. Plain `make test` skips that test when the image or QEMU is missing.

`make cover` runs the tests with the race detector and writes `coverage.out`. `make vuln` runs govulncheck. `make build-all` proves the binary cross-compiles. Run `make help` for the list.

## Pull requests

Open pull requests against `main`. CI runs lint, static analysis, tests on Linux, macOS and Windows, the Linux end-to-end VM test, Markdown lint and cross-compilation. CodeQL for Go runs as its own workflow on pull requests, pushes to `main` and weekly. Coverage is reported to Codecov.

## Docs

Human docs live in this `docs/` tree. See the [docs layout note](../README.md) for the front matter and linking rules.

## Maintainers: one-time setup

- Add a `CODECOV_TOKEN` repository secret and enable the repository in Codecov. Until then the coverage upload is skipped without failing CI.
- Recommended required status checks on `main`: `lint`, `static analysis`, `test (ubuntu-latest)`, `test (macos-latest)`, `test (windows-latest)`, `markdown lint`, `cross-compile` and `analyze (go)`.

## License

Contributions are licensed under the [MIT license](../../LICENSE).
