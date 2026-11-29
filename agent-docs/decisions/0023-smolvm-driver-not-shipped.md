# 0023 - smolvm driver: evaluated, not shipped

Status: accepted (captain decision on issue 12). Refines 0003; no code changed.

- Question: can the optional smolvm driver (headless Linux guests, behind a build tag) meet the `Backend` contract? Evaluated live on macOS 27.2.1 arm64 with the smol Go SDK `sdk/go` v1.37.3 (Apache-2.0, purego, no cgo, no daemon, about 50 MB runtime downloaded on first use).
- Works: create, start, stop, delete, list and state; reconnect by name from another process when `Detach` is set; buffered exec; `ExecStream` events; single-file `WriteFile` and `ReadFile`.
- Gaps against the contract:
  - Exec stdin is dropped in local mode. `ExecOptions.Stdin` is documented, but `cat`, `read x` and `wc -c` all see empty input and exit 0. A file plus shell redirect works only for finite input, never for streaming stdin.
  - No TTY and no resize.
  - No disk snapshot, restore or delete-snapshot. Only portable checkpoints (a `.smolcheckpoint` file; restore makes a new machine).
  - `Branch` needs a running machine started as branchable, and that cannot be turned on later. The contract `Clone` takes a stopped source and returns a stopped copy.
  - Images are OCI references. backroom images are local disk bundles (0006), so the driver would own images (`ImageOwner`) and bypass the store.
  - Release hygiene: the newest SDK tag, v1.37.4, has no runtime asset (HTTP 404 for `smol-go-runtime-1.37.4-darwin-arm64.tar.gz`); v1.37.3 does. A driver would have to pin an older tag.
  - Screenshot and input have no API. That alone would be an acceptable typed not-supported for a headless driver.
- Decision: do not ship a partial driver. Four contract capabilities (stdin, TTY, snapshot/restore, clone) would return errors, which makes a driver whose behavior differs from every other one. The default build is unchanged.
- Revisit when all hold:
  1. Local exec honors stdin, or the SDK offers streaming stdin, and a TTY with resize.
  2. A disk-level stopped-source clone and snapshot/restore exist, or the contract is changed by a new decision to allow branch-from-running semantics.
  3. The SDK tag with a runtime asset is the latest tag, and the asset is published for every host we build for.
  4. There is demand for headless Linux fan-out that qemu or vz do not meet.
- If revisited: build tag `smolvm`, driver name `smolvm`, add it to `optionalDrivers` on linux and darwin, run the contract tests with a fake behind an interface, and cover it in `doctor` and `doctor --config`.
