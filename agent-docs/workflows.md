# Workflows

## Add a CLI command

1. Add `newXCmd` in `internal/cli/commands.go`; register it in `newRoot` (`internal/cli/root.go`).
2. Respect `opts.output`; emit structured output (toon and json) via `writeOut(d.Out, opts.output, v)` when `opts.structured()`.
3. Return errors, never print them. `Execute` renders them.
4. Add a case in `internal/cli/cli_test.go` for text, toon and JSON modes.
5. Update `docs/cli/index.md`.

## Add a config field

1. Edit `internal/config/config.go` with `yaml` and `json` tags.
2. Default in `applyDefaults` (`load.go`); validate in `validate.go`.
3. Add table cases to `TestParseErrors`; extend `examples/backroom.yaml` if useful.
4. Update `docs/concepts/config-versus-image.md` and `docs/cli/index.md` if shown.

## Implement a backend method

1. Edit the portable driver file (`vz.go`, `hyperv.go`, `qemu.go`), and use an OS file only for code that cannot build elsewhere (`hyperv_windows.go`, `qemu_linux.go`). Put non-trivial code in a sibling file.
2. Remove the method from the stub path; keep the rest stubbed.
3. Test on the target OS. Tests that need a hypervisor must skip when it is unavailable, not fail.
4. Update the Commands column in `docs/backends/index.md`. When a host, guest or backend combination changes, or a run on a real host is recorded, update `docs/status/index.md` and the table in `README.md`.

## Run the Linux end-to-end test

1. Needs `qemu-system-x86_64`, `qemu-img`, `cpio`, and `zstd` plus an Ubuntu amd64 host for the default image build. On Debian or elsewhere set `KERNEL`, `KMODULES`, `BUSYBOX` and optionally `AGENT` (see `images/minimal/build.sh`).
2. `make e2e` builds `bin/e2e-image.tar.gz` and runs `TestE2EGuestLifecycle` (`internal/cli/e2e_linux_test.go`).
3. The test skips without `BACKROOM_E2E_IMAGE` or QEMU. CI sets `BACKROOM_E2E_REQUIRE=1` so a missing prerequisite fails instead of skipping.
4. No KVM needed: without `/dev/kvm` it runs under TCG. To test from macOS, cross-compile the test with `CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go test -c ./internal/cli` and run it in a Linux container with QEMU; an x86 guest runs under TCG there.
5. Test failures leave nothing behind: the test sets `BACKROOM_HOME` to a temp dir and runs `down` in cleanup.

## Run the Hyper-V end-to-end test

1. Needs a Windows host with Hyper-V, an elevated shell (or Hyper-V Administrators), and a bundle with a `vhdx` disk and the agent on COM1 (see `docs/backends/index.md`).
2. `$env:BACKROOM_E2E_HYPERV_IMAGE="<bundle.tar.gz>"; go test -count=1 -tags hyperv_integration -run E2EHyperV -v ./internal/cli`. Set `BACKROOM_E2E_HYPERV_GUEST=windows` for a Windows guest.
3. The build tag keeps it out of every other run, and it skips without the image. `BACKROOM_E2E_REQUIRE=1` turns skips into failures. `TestE2EHyperVLinuxMountsProvisionPorts` also skips outside an elevated session (Hyper-V Administrators is not enough) and needs an image with `hv_kvp_daemon`. On a Linux guest `TestE2EHyperVGuestLifecycle` signs in as root at the text console with `input`, so the image's root must have no password, as `make linux-amd64-hyperv-image` builds it.
4. The tests keep VM files under `%TEMP%`, and Hyper-V's service runs as SYSTEM. Point `TEMP` and `TMP` at a folder that grants SYSTEM access, or `up` fails with `Access is denied`.
5. CI runs the guest lifecycle and replacement disk boot tests from `.github/workflows/hyperv.yml`. A Linux job builds the test image with `make linux-amd64-hyperv-image` and uploads it as an artifact. A `windows-2025` job downloads it and runs the tests with `BACKROOM_E2E_REQUIRE=1`. The replacement disk test restricts its state folder to SYSTEM, Administrators and the current user. It boots the same VM after snapshot, restore and branch. The workflow runs on pull requests that touch Hyper-V code, on push to main and by hand. Only a Linux test image may become an artifact; Windows guests stay off CI (decision 0048).
6. Off Windows, check compilation with `GOOS=windows go vet -tags hyperv_integration ./...`.

## Run the Windows-on-Mac end-to-end test

1. Needs an Apple silicon Mac, `brew install qemu`, and a Windows 11 ARM64 bundle you built (`images/windows-arm64/`, `docs/images/windows-arm64.md`). Never commit or download one.
2. `BACKROOM_E2E_WINDOWS_IMAGE=/path/bundle.tar.gz go test ./internal/cli -run TestE2EWindowsGuestOnMac -v` (`internal/cli/e2e_windows_darwin_test.go`, `darwin && arm64` only).
3. Skips without the variable; `BACKROOM_E2E_REQUIRE=1` turns a skip into a failure. There is no hosted CI job for it: hosted runners cannot run it and a self-hosted job must not be reachable from fork PRs (`agent-docs/runners.md`).

## Change the guest protocol

1. Edit `internal/agent/protocol.go`, then `server.go` (guest) and `client.go` (host) together.
2. The image bundles the agent binary, so old images keep the old agent. Add fields, do not change meanings.
3. Rebuild the image with `images/minimal/build.sh` and rerun `make e2e`.

## Work on the WSL 2 driver

1. Logic goes in `internal/wsl` (arguments and parsing, behind `Runner`) and `internal/backend/wsl2*.go` (behind `wslControl` and `wslPorts`). No Windows needed for the unit tests: they use `fakeWSL` and `fakePorts`.
2. `BACKROOM_E2E_WSL2_DOCKER=1 go test -count=1 -run WSL2Docker -v ./internal/backend` runs the driver against a Debian container through a `docker`-backed `wsl.Runner`. It needs Docker and pulls `debian:stable-slim`. Run it after any change to a guest-side shell command (cp, terminal, mounts, graceful stop). It cannot test `wsl.exe` itself.
3. `GOOS=windows go vet -tags wsl2_integration ./internal/cli` compiles the real-WSL test. It runs on a Windows host: `docs/backends/wsl2.md#verify-on-a-windows-host`.
4. `images/wsl2/build.sh <out.tar.gz>` builds the rootfs bundle (needs Docker).
5. Anything new that depends on how `wsl.exe` behaves (quoting, exit codes, output encoding) is an assumption until run on Windows: say so in the PR and add it to the verify list in the docs.

## Change a getting-started guide

1. The host guides under `docs/getting-started/` share one shape: an At a glance table, numbered steps that each say how often they run, then Clean up and Troubleshooting.
2. A guest's build commands do not live in the guide. They live under a `Build on ...` heading on the guest's page, listed in the aside of step 3, and end with a link back to step 4.

## Pin a GitHub Action

Use the full commit SHA with a trailing `# vX.Y.Z` comment. Look it up with `gh api repos/<owner>/<repo>/commits/<tag> --jq .sha`. Dependabot keeps them current.

## Work on the macOS driver

1. Logic goes in `internal/vz*`, `internal/ipsw` or `internal/backend/vz*.go` behind an interface, with a fake in the test. Do not add logic to `cmd/backroom-vzhost`.
2. `make build` builds and signs the helpers. An unsigned `backroom-vzhost` fails with a missing entitlement error.
3. `make test-vz-integration` boots real guests; it needs the base image from `docs/backends/macos.md` and skips otherwise. Its save and resume test also skips when the locked screen stops the save. Never run it in a job reachable from a fork PR.
4. Screenshot or input changes: take a screenshot of a booted guest and look at it, with the VM started from the desktop session and over SSH. Then send input and take one more: the second picture shows whether the display still follows the guest. A black PNG means that the guest's screen is black. No frame at all is an error (decision 0078).
5. Linux guests on vz: `make linux-arm64-image` builds the minimal image (`images/linux-arm64/build.sh`) and `make test-vz-linux-integration` boots three guests, execs, takes a screenshot, types into the console and mounts a virtio-fs share, then runs a guest with a port forward beside its branch, in a private `BACKROOM_HOME`. `scripts/vz/verify-linux.sh` is the same flow for a person. `internal/vzhost/linux.go` and `internal/backend/vz_linuxguest.go` hold the logic; `cmd/backroom-vzhost/linux_darwin.go` only calls the framework.
   The disk-backed image (`images/linux-arm64-disk/`, decision 0031) is built with `make linux-arm64-disk-image` (needs Docker running linux/arm64 containers). `make test-vz-linux-disk-integration` boots it on vz and checks the X session in a screenshot and that files survive snapshot, restore and branch; `make e2e-arm64-disk` runs the same state check through the CLI on qemu. Both skip without their image variable.
6. A black Linux screenshot after the guest booted is not "still booting": check that the guest has `virtio_gpu` and a framebuffer console, and that the frame came through `bk_attach`.
7. CI cannot run the Apple Virtualization tests: GitHub's macOS runners cannot start virtual Macs. A change to the Apple Virtualization backend (`internal/backend/vz*`, `internal/vzhost`, `cmd/backroom-vzhost`) is tested on an Apple silicon Mac with `make test-vz-integration` and `make test-vz-linux-integration`, and its pull request says what each run showed and on which macOS version.

## Change `backroom doctor`

1. Checks live in `internal/doctor/doctor.go`, one `check*` function per backend; they only talk to the machine through the `Host` interface (`host.go`). Add a method there instead of calling `os` or `exec` in a check, and extend `fakeHost` in the test.
2. A required check that fails makes its backend not ready; build optional ones with `optional(check, "what it is for")`.
3. Every failing check carries the exact install or enable command in `Hint`. Hints that name a package manager are chosen by `h.OS()`.
4. Hyper-V is probed through `hyperv.RunPreflight`; keep PowerShell text in `internal/hyperv`.
5. When a driver gains a new host requirement, add the check here in the same change.
6. `doctor --config <file>` is `doctor.RunConfig` (`internal/doctor/config.go`). It reports one backend: the definition's `backend` or the host default. The CLI finds the image the way `up` does (`lookupImage` in `internal/cli/doctor.go`: the macOS store through `Host.MacOSImage`, the bundle store, then the registry's manifest) and passes it as `ImageInfo`; the doctor package never reads the stores. The `--config` flag is the existing persistent root flag, so config mode is `cmd.Flags().Changed("config")`. A part the image needs is a required check there, not an optional one; when a driver starts refusing an image, mirror its refusal in `bundleProblem`.
7. The `resources`, `network-mode`, `display`, `mounts`, `ports` and `provision` checks of `doctor --config` come from `backend.CheckDefinition` (`internal/backend/definition.go`, rules per driver in `definition_rules.go`), which each driver's `Create` also calls through `FirstDefinitionError`. To make a driver refuse something new in a definition, change its rules there; doctor follows with no edit. Do not add a refusal in a driver's `Create` that `CheckDefinition` does not see (decisions 0022 and 0055).
8. What another program or VM on the host can stand in the way of (a name, a port) goes in the driver's `PreflightStart` (`internal/backend/preflight.go`): `up` calls it before create and `Host.PreflightStart` calls it for the `up-preflight` check. It must change nothing, and `Create` must not rely on it. `TestEveryDriverPreflightsPortsAndNames` runs it on every driver.

## Work on pause to disk

1. The contract is decision 0038 and `backend.StateSaver`; a driver that cannot save simply lacks it. A driver that can must (a) write the state, then record a manifest with `savedstate.Write` last, from a quiet disk, (b) call `savedstate.Manifest.Verify` before it restores and return `staleErr` on a mismatch, (c) remove the manifest after the state is loaded and before the guest runs, (d) discard the saved state in `Stop`, (e) answer `snapshot`, `restore` and `clone` with `savedErr` and (f) report `StateSaved` from `Status`. Put the files the memory depends on in the fingerprint, and anything that changes the machine in the digest.
2. Live check on any host: `make build`, then `scripts/verify-save-state.sh -b bin/backroom -c <definition>` for each driver (`-g windows` for a Windows guest, otherwise it asks the guest). It needs an image whose guest has a shell or PowerShell; `make linux-arm64-image` is enough on a Mac (`vz` and `qemu`).
3. `qemu` on macOS must keep `OBJC_DISABLE_INITIALIZE_FORK_SAFETY=YES` in the process environment (`qemuEnv` in `qemu_darwin.go`), or a migration aborts the daemonized qemu. `vz` Linux guests must keep the same `machine-id` across boots (`genericMachineID` in `linux_darwin.go`), or the framework refuses the restore with "invalid argument". A `vz` save and restore also need the screen unlocked: on a locked Mac the framework answers "permission denied" (Secure Enclave error -25308, in the system log only), which `vzSaveHint` and `vzRestoreHint` in `vz_save.go` turn into advice. Check the lock before a live run: `CGSSessionScreenIsLocked` in `ioreg -n Root -d1 -a`. It is also `true` after the screen saver locks the screen, where a save and a restore still worked, so `true` does not mean that the run will fail. To see whether `resume` right after `pause --save` waits for the lock on `aux.img` (decision 0081), use a macOS guest that keeps several GiB in use: without the wait more than half of the resumes fail, and an idle guest hides it.
4. Unit tests: `vz_save_test.go` (fake host process), `qemu_save_test.go` (fake QMP server and stand-in qemu), `hyperv_save_test.go` (fake control), `internal/savedstate`, `internal/vzhost` (`OpSave`, `--restore`).

## Change input

1. Input changes on any backend: boot a guest, run `scripts/verify-no-host-focus.sh <name>` and expect PASS (exit 0). Exit 2 means the host probe could not run, which is not a pass. On Windows, run it in a connected, unlocked session; a locked or disconnected one gives exit 2. Also type into the guest and read the result back with `exec`; a QEMU guest needs a moment before the typed command has run.

## Work on the firecracker driver

1. Logic that does not need a process goes in `internal/firecracker`, tested against a fake API server; driver logic is `internal/backend/firecracker*.go` and is tested against the fake firecracker of `firecracker_fake_test.go` (this test binary, re-run with `BACKROOM_FAKE_FIRECRACKER`). Both run on a Mac. A change to the API calls or their order must also pass `BACKROOM_REAL_FIRECRACKER=<binary> go test -run Real ./internal/firecracker`, which sends them to a real firecracker (it fails only at the start action without KVM).
2. Run the Linux-only files on Linux without KVM: `docker run --rm -v "$PWD":/src -w /src golang:1.26 go test ./internal/firecracker ./internal/backend ./internal/doctor ./internal/portfwd ./internal/cli`.
3. `make firecracker-image` builds the minimal bundle. `make e2e-firecracker` and `scripts/firecracker-boot-bench.sh` need Linux, `/dev/kvm`, `firecracker` and root or passwordless sudo; they are for a person on a KVM host (see `docs/backends/firecracker.md`).
4. Never call `ip`, `iptables` or `sysctl` outside `firecracker.Runner`, and never let a test touch the host network.

## Change the release pipeline

1. Files: `.github/release-drafter.yml` (notes and version-resolver), and the workflows `ensure-pr-release-label.yml`, `draft-release.yml`, `release.yml` and the reusable `build-release.yml`. Human description: `docs/contributing/releases.md`.
2. The label lists in `version-resolver`, the `ensure-labels` job and the required-label check must match. Change all three together.
3. `ensure-pr-release-label.yml` runs on `pull_request_target`. Never add a checkout or any step that runs pull request code.
4. `build-release.yml` holds the build and is called by `release.yml` (published release, never reads draft assets, also runs the Homebrew job) and by `draft-release.yml` (every merge to main, replaces the draft's assets through `scripts/replace-draft-assets.sh`, no Homebrew). It takes the version from the release or draft tag through `scripts/release-version.sh` (test: `make test-release-scripts`, run by `make test` and CI) and packages with `scripts/package-release.sh`. The macOS helpers are built by `make build-vz` on a macOS runner, ad hoc signed. `scripts/release-notice.py` reads the build info of each program in an archive and appends the Go toolchain and module notices to that archive's `NOTICE`. It takes Go's license from GOROOT, or from the folder above a GOROOT named `libexec` (Homebrew moves it there), and fails when neither has one. The macOS CI test builds the helpers with CGO and checks their notices without signing them.
5. Pin third-party actions by commit SHA with the tag in a comment, as `ci.yml` does.
6. Check locally with `go run github.com/rhysd/actionlint/cmd/actionlint@latest .github/workflows/<file>`. Workflows declare no self-hosted runner labels.
7. Published archives never change (decision 0056). `scripts/package-release.sh` is reproducible: every file takes `SOURCE_DATE_EPOCH` (default: the commit time), names are sorted, zips use `zip -X -D`, tars go through `gzip -n`, and `build-release.yml` passes `DATE` from the commit time to the build. When `release.yml` publishes assets, `scripts/compare-published-archives.sh` reads the release with `gh release view` (a gh error fails the step) and skips the attest and upload steps when `checksums.txt` was uploaded after the release was published; one from before is the draft build's leftover and is replaced. A re-run of the whole workflow also re-sends to both stores (winget only when no request is open), so a store catch-up is a manual store run. Tests: `scripts/package-release.test.sh` and `scripts/compare-published-archives.test.sh` (both in `make test-release-scripts`; the packaging test needs Python 3 and `zip`, skips without `zip` on a developer PC and fails without it when `CI` is set).
8. Store packages. After the build, `release.yml` runs `winget-package.yml` and `chocolatey-package.yml`, one job per store, on a published release or by hand (`tag` and `store` inputs, no rebuild; the `plan` job turns the build off for a store run). Both read `checksums.txt` through `scripts/new-store-packages.ps1` and the files in `packaging/`. Each job runs in a GitHub environment (`winget`, `chocolatey`) that are limited to `main` and `v*` (create them that way before using a new repository), and, when its key is missing, still generates and validates its package and skips only the send with a notice. The Chocolatey key goes to `choco push` as an argument on the single-use runner (masked in logs); the winget token stays in its environment variable. The winget job sends only when `scripts/find-open-winget-request.sh` finds no open request for `andrew-codes.backroom` in winget-pkgs (decision 0082; test: `make test-release-scripts`); it runs in Git Bash on Windows, so `.gitattributes` keeps `*.sh` at LF. Describe the stores in `docs/contributing/releases.md`.
9. Windows proof. `windows-packages.yml` runs on packaging changes on GitHub-hosted x64 and ARM64 Windows and installs, runs, updates and removes the Chocolatey package from two released versions. `scripts/test-windows-packages.ps1` does the same for either store on a person's PC from local files; it needs an administrator terminal and restores what it changed. Windows PowerShell 5.1 and PowerShell 7 both run it, so keep the scripts compatible with 5.1.
