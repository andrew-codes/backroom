# Architecture and invariants

## Packages

- `internal/config` - pure; no I/O except `Load`. No dependency on other internal packages.
- `internal/backend` - depends on `internal/config` only. One driver per OS.
- `internal/cli` - the only package that prints. Depends on `config`, `backend`, `version`.
- `cmd/backroom` - calls `cli.Execute`. Contains no logic.

## Invariants

- `Config` has no image data. `ImageRef` is `name` plus `tag` and/or `digest`. Resolution to a path happens at run time via `backend.CreateSpec.ImagePath`.
- `Parse` rejects unknown YAML fields and reports all validation problems at once (`*config.ValidationError`).
- A driver is chosen only by the file-name suffix `_darwin.go`, `_windows.go`, `_linux.go`. `unsupported.go` covers every other GOOS. Each defines `Default() (Backend, error)`.
- Stub drivers embed `stub` and return errors wrapping `ErrNotImplemented`. Replace methods one at a time; keep `stub` for the rest.
- Guest input (`Input`, `Screenshot`) must never move the host cursor or take host focus. Reject any implementation that does.
- Errors: text mode prints `error: <msg>` to stderr; JSON mode prints `{"error":{"code","message","details"}}` to stderr. Exit codes: 0 ok, 1 error, 2 not implemented.
- stdout carries only the command result. Diagnostics go to stderr.

## Backend interface

`internal/backend/backend.go` is the contract: Create, Start, Stop, Delete, Exec, Copy, Snapshot, Clone (copy-on-write), Status, Screenshot, Input. Change it only with a decision record.
