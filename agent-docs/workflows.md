# Workflows

## Add a CLI command

1. Add `newXCmd` in `internal/cli/commands.go`; register it in `newRoot` (`internal/cli/root.go`).
2. Respect `opts.output`; emit JSON via `writeJSON`.
3. Return errors, never print them. `Execute` renders them.
4. Add a case in `internal/cli/cli_test.go` for text and JSON modes.
5. Update `docs/cli/index.md`.

## Add a config field

1. Edit `internal/config/config.go` with `yaml` and `json` tags.
2. Default in `applyDefaults` (`load.go`); validate in `validate.go`.
3. Add table cases to `TestParseErrors`; extend `examples/backroom.yaml` if useful.
4. Update `docs/concepts/config-versus-image.md` and `docs/cli/index.md` if shown.

## Implement a backend method

1. Edit the driver file for the target OS (`vz_darwin.go`, `hyperv_windows.go`, `qemu_linux.go`). Put non-trivial code in a sibling file with the same suffix.
2. Remove the method from the stub path; keep the rest stubbed.
3. Test on the target OS. Tests that need a hypervisor must skip when it is unavailable, not fail.
4. Update `docs/backends/index.md` status table.

## Pin a GitHub Action

Use the full commit SHA with a trailing `# vX.Y.Z` comment. Look it up with `gh api repos/<owner>/<repo>/commits/<tag> --jq .sha`. Dependabot keeps them current.
