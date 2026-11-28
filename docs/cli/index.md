---
title: CLI reference
order: 3
---

# CLI reference

```text
backroom [--output text|json] [--config backroom.yaml] <command>
```

## Global flags

| Flag | Default | Meaning |
| --- | --- | --- |
| `-o`, `--output` | `text` | `text` for people, `json` for agents |
| `-c`, `--config` | `backroom.yaml` | VM definition file |

## Exit codes

| Code | Meaning |
| --- | --- |
| 0 | Success |
| 1 | Error, including invalid config and bad usage |
| 2 | Command is planned but not implemented yet |

`exec` is the exception: it exits with the exit code of the command it ran in the guest, whatever that is. A guest command that exits with 1 or 2 is then ambiguous with a backroom error, so agents should use `--output json` and read `exit_code` from the result.

## Errors

Errors go to stderr. With `--output json` they look like this:

```json
{"error": {"code": "invalid_config", "message": "invalid config: name: ...", "details": ["name: ..."]}}
```

`code` is one of `error`, `invalid_config`, `not_implemented`, `not_found` (unknown VM or image) or `exists`.

## Commands

| Command | Status | Purpose |
| --- | --- | --- |
| `version` | works | Print version, commit, build date and platform |
| `config validate [file]` | works | Validate a VM definition |
| `image ls` | works | List images in the local image store |
| `image import <file\|url> <name>[:tag]` | works | Verify and add an image bundle to the local store |
| `image pull <name>[:tag]` | macOS only | Install macOS from Apple's restore image into a base image (`--source`, `--sha256`); registries are not implemented, use `image import` elsewhere. See [macOS guests](../backends/macos.md) |
| `up` | works on Linux and macOS | Create (if needed), start and wait for the VM from the definition |
| `down [name]` | works on Linux and macOS | Stop and delete a VM |
| `status [name]` | works on Linux and macOS | Show the state of a VM |
| `ls`, `list` | works on Linux and macOS | List VMs |
| `exec <name> -- <cmd...>` | works on Linux and macOS | Run a command in a VM |
| `screenshot <name>` | works on Linux and macOS | Capture the guest display as a PNG |
| `cp <src> <dst>` | stub | Copy files between host and VM |

Commands marked stub validate their arguments and then return exit code 2.

`name` defaults to the `name` in the definition file for `down` and `status`. VM states are `created`, `running` and `stopped`.

### up

Resolves the image named in the definition from the local store (it fails with `not_found` if it was never imported), creates the VM if it does not exist, starts it and waits until the guest agent answers. It is safe to repeat. A config with `mounts` or `provision` steps returns "not implemented" on Linux for now; on macOS, `mounts` work and `provision` and `ports` do not.

### exec

```sh
backroom exec [--env KEY=VALUE]... [--dir /path] <name> -- <command> [args...]
```

Runs the command in the guest and waits. Stdout and stderr are passed through. With `--output json`, stdout is `{"exit_code": 0, "stdout": "...", "stderr": "..."}`. There is no stdin and no TTY.

### screenshot

```sh
backroom screenshot <name> --file shot.png
```

Without `--file`, the PNG bytes go to stdout. With `--output json`, `--file` is required and the result is `{"file": "shot.png", "bytes": 4428}`.

### image import

```sh
backroom image import ./minimal.tar.gz minimal:1.0 --digest sha256:<hex>
backroom image import https://example.com/minimal.tar.gz minimal:1.0
```

The tag defaults to `latest`. `--digest` makes the import fail if the archive's sha256 differs. See [Images](../images/index.md).

## Examples

```sh
backroom version
backroom --output json config validate examples/backroom.yaml

backroom image import minimal.tar.gz minimal:1.0
backroom up
backroom exec web-tests -- uname -a
backroom --output json status
backroom screenshot web-tests --file shot.png
backroom down
```
