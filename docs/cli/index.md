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

## Errors

Errors go to stderr. With `--output json` they look like this:

```json
{"error": {"code": "invalid_config", "message": "invalid config: name: ...", "details": ["name: ..."]}}
```

`code` is one of `error`, `invalid_config` or `not_implemented`.

## Commands

| Command | Status | Purpose |
| --- | --- | --- |
| `version` | works | Print version, commit, build date and platform |
| `config validate [file]` | works | Validate a VM definition |
| `image ls` | stub | List images in the local image store |
| `image pull <name>[:tag\|@digest]` | stub | Fetch an image into the local store |
| `up` | stub | Create and start the VM from the definition |
| `down [name]` | stub | Stop and delete a VM |
| `ls` | stub | List VMs |
| `exec <name> -- <cmd...>` | stub | Run a command in a VM |
| `cp <src> <dst>` | stub | Copy files between host and VM |
| `screenshot <name>` | stub | Capture the guest display as a PNG |

Stubs validate their arguments, then return exit code 2. They exist so the CLI surface can be reviewed before the backends land.

## Examples

```sh
backroom version
backroom --output json config validate examples/backroom.yaml
```
