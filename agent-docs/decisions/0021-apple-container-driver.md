# 0021 - Apple container driver (Linux guests on macOS)

Status: accepted (captain intent for issue 20). Adds a driver; does not reopen 0009 or 0010.

## Evaluation (apple/container 1.7.1, Apple Containerization framework)

Question: can Apple's container stack meet the driver contract, and through what integration?

- What it is: the `container` CLI plus launchd services (`container system start`) over the Containerization Swift package. Each container is one lightweight VM with its own Linux kernel and a `vminitd`, started from an OCI image. macOS 26 and Apple silicon. Not installed on the machine this was written on (`command -v container` empty); it is a signed `.pkg` from the releases page.
- Contract coverage, read from the 1.7.1 command reference and source (`ContainerExec.swift`, `ContainerCopy.swift`, `ContainerSnapshot.swift`):
  - create, start, stop, kill, delete: `container create|start|stop|kill|delete`.
  - exec with streaming, stdin and TTY: `container exec -i -t -e --env-file -u -w`. Output streams, stdin is attached with `-i`, `-t` allocates a terminal and follows the window size of the terminal the tool runs on, and the command's exit code is the tool's exit code.
  - cp: `container copy` both ways, directories included, parents created; the container must be running.
  - clone and snapshot: `container commit` makes an image from a stopped or running container, and a container is created from any local image. That is snapshot, restore (delete and create again from the snapshot image) and branch.
  - status and ls: `container inspect` and `container list --all --format json` give `status` (`running`, `stopped`) and `networks[].ipv4Address`.
  - mounts, ports, resources, env: `--mount type=bind`, `--publish`, `--cpus`, `--memory`, `--env-file`.
  - screenshot and input: not available. A container VM has no GPU, framebuffer, keyboard or pointer device. This is by design of the product, not a missing feature to wait for.
  - network mode none: no documented way to start without a network.
  - disk size: no flag; the tool sizes the root filesystem.
- Verdict: the contract is met where the platform has anything to meet it with. Screenshot and input cannot exist, so they return the typed `backend.ErrNotSupported` (code `not_supported`, exit 1) and `docs/backends/container.md` lists them. That is allowed by the brief ("input where the platform allows", typed error listed in docs), so the driver ships.

## Decision

- Integration: drive the `container` CLI, not the Containerization package. A Swift helper like `backroom-vzhost` would re-implement what the CLI already does (image pull and unpack, networking, vminitd, ports, `commit`), need its own signing and entitlements and track a pre-1.0 Swift API. The CLI is Apple's supported interface, is versioned with the services it needs, and is what a user already has to install. The cost is a subprocess per operation and parsing JSON the tool prints; both are behind `containerCLI` and `containerView`, so a change is local.
- Name: `backend: container` (`config.BackendContainer`), offered on darwin only (`drivers_container_darwin.go`; other OSes get no factory, so the config is refused as "not available on this platform"). It is never the default.
- Pure Go, unit tested: `container.go`, `container_snapshot.go`, `container_spec.go` and `container_cli.go` build on every OS (like `vz.go`). The only thing that starts a process is `execContainerCLI`; `container_pty_unix.go` runs `exec -t` on a pseudo-terminal because the tool puts its own terminal in raw mode.
- Images: `OwnsImages` is always true. `image.name[:tag|@digest]` is an OCI reference the tool pulls itself, so the bundle store (0006) is bypassed and the config still only names the image (0002). `image pull`, which is forwarded to the default driver, is not part of this backend.
- Idle process: containers start `--init --entrypoint tail -f /dev/null`. A base image's own command is not run, because a shell would exit and stop the VM. Services go in `provision` or `exec`.
- State: containers are labelled `backroom.vm=<name>` and named like the VM. What the tool does not hold lives at `<home>/container/<name>/spec.json` (`containerSpec`): create flags (so restore and clone rebuild the same container), exec defaults, provision, copy mounts, `Started`, `Copied`, `Provisioned`, snapshots and the images this VM owns. `Status` and `List` only report names with a record, and `Status` answers `ErrNotFound` for an unknown name without running the tool. Reason: `Router.owner` probes every driver, so a Mac with no `container` tool must not turn every `backroom exec` into an error. A name that exists in the tool but not here is refused at create (`ErrExists`).
- Exec: the exec defaults and secrets (0011) are applied in the driver. Env travels in a 0600 temporary `--env-file`, never on argv. The tool's exit code is the guest command's exit code; a tool-level failure (container not running) is therefore indistinguishable from guest exit 1, so `execIn` checks the state first and refuses a stopped VM itself. Cancel sends SIGINT to the tool (`WaitDelay` 10s, then kill).
- Setup (copy mounts, provision) runs in `Start` after the container is up, once each, recorded in the record, repeated after a failure and stops the container on failure, like 0014. A copy mount puts each top-level entry of the source into `<target>/` with `container copy`, so an existing target is merged. `owner` is `chown -R`.
- Snapshot, restore, clone (0017 contract): all need a stopped VM (`ErrRunning`). Snapshot is `commit` to `backroom.local/<vm>:snap-<name>`. Restore deletes the container and creates it again from the snapshot image with the stored flags (and puts back one from the previous image if that create fails), and resets `Started`, `Copied` and `Provisioned` to what the snapshot recorded. Clone commits the source to `backroom.local/<new>:base` and creates the new VM from it with the source's flags and provision state. Delete removes every image the VM owns.
- Stop: `container stop --time N` (SIGTERM to the init, which forwards it, then SIGKILL). `Stop` waits one second; `StopGraceful` implements `stop_timeout` and rounds up to whole seconds.
- Doctor: `checkContainer` (Apple silicon, macOS 26 or newer, `container` on PATH or `$BACKROOM_CONTAINER`, `container system status`). `RunConfig` for this backend replaces the bundle check with an OCI reference note and fails `network.mode: none`.
- `BACKROOM_CONTAINER` names the tool when it is not on PATH; the CLI tests and the manual end-to-end runs point it at a stand-in.

## Not done, and why

- `screenshot`, `input`: no display (typed `not_supported`).
- `network.mode: none`: undocumented in the tool (typed `not_supported` at create, a failed `doctor --config` check). Revisit if a `--network none` form is documented.
- `resources.disk`: no flag; ignored.
- Amd64 guests and Rosetta (`--rosetta`), `--virtualization`, custom kernels and init images, `ssh` agent forwarding: not needed for the contract.
- Live verification: the tool was not installed where this was written. Everything above was run against a stateful stand-in for the CLI (`BACKROOM_CONTAINER`), and the argument shapes were checked against the 1.7.1 reference and source. The live checklist is in `docs/backends/container.md`. Facts to confirm on a real host: the `inspect` and `list` JSON field names (`status`, `configuration.id`, `networks[].ipv4Address`, with `address` accepted as the legacy name), `container copy` into an existing directory with a trailing slash, and `--env-file` quoting.
