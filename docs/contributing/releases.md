---
title: Releases
order: 2
---

# Releases

backroom uses semantic versioning and publishes from GitHub releases. A merged pull request keeps a draft release up to date and attaches the latest build to it. A person publishing that draft builds the final binaries and uploads them to the release.

## How the pieces fit

1. **Label every pull request.** `.github/workflows/ensure-pr-release-label.yml` runs on each pull request, creates any missing release labels, applies a label from the branch name or title where it can, and fails the check `require a version-resolvable label` until the pull request has one. It never checks out or runs the pull request's code, so it is safe on forks.
2. **Merge to `main`.** `.github/workflows/draft-release.yml` runs release-drafter, which creates or updates one draft release with the next version, the tag and the notes. It then builds the binaries and replaces the assets on that draft (see [Draft builds](#draft-builds)). Nothing is published at this point.
3. **Publish the draft.** Edit the draft on the Releases page if you want to, then publish it. `.github/workflows/release.yml` runs on the published release.
4. **Build and upload.** The workflow takes the version from the release tag, builds the binaries, packages them and uploads the archives and `checksums.txt` to that release, overwriting the draft's assets. It never reads them, so publishing does not depend on the draft build. This happens once: a re-run of the same published release keeps the archives uploaded after publication (see [Published archives never change](#published-archives-never-change)).
5. **Update the Homebrew tap.** After the upload, the `homebrew` job regenerates `Formula/backroom.rb` in `andrew-codes/homebrew-tap` from the release's `checksums.txt` and pushes it to the tap's default branch. It is skipped when the secret below is not set.
6. **Send the Windows packages.** Two more jobs, `winget` and `chocolatey`, write each store's package from the same `checksums.txt` and send it (see [Windows stores](#windows-stores-winget-and-chocolatey)). Each is skipped with a notice when its key is not set. The `winget` job also skips the send while an earlier request is open (see [One open winget request at a time](#one-open-winget-request-at-a-time)).

## Draft builds

After each merge to `main`, `draft-release.yml` calls the reusable `.github/workflows/build-release.yml` once release-drafter has finished. `release.yml` calls the same workflow, so a draft build and a final build use identical build, packaging, smoke-test and checksum steps. The draft build:

- names the archives after the draft's version, for example `backroom_0.1.1_linux_amd64.tar.gz`, and the binaries report that version. It is an unreleased build of the merged commit, not a release;
- deletes every asset already on the draft before uploading, so only the latest build remains, even when a merge changes the version and with it every archive name;
- leaves the release alone if it was published while the build ran, so it can never overwrite final assets (`scripts/replace-draft-assets.sh`);
- attests the archives like a final release does. That needs no secrets, so it works the same;
- never updates the Homebrew tap.

Only people with write access to the repository can see or download the assets of a draft release. Anyone else cannot reach them. Ways to share a build more widely, none of which are set up:

- the macOS build job could also upload the archives as a workflow run artifact. Downloading one needs a GitHub login, but not write access, and artifacts expire;
- a rolling pre-release (for example a `nightly` tag moved on each merge) is public and downloadable without a login, at the cost of a second, public release stream next to the drafts.

A published release is unaffected: its first `release.yml` run rebuilds everything and uploads with `--clobber`, so the final assets replace the draft ones.

## Labels and version bumps

The label on the merged pull requests picks the bump. The highest one wins, and `patch` is the default.

| Bump | Labels |
| --- | --- |
| major | `major`, `breaking-change` |
| minor | `minor`, `new-feature`, `enhancement`, `performance` |
| patch | `patch`, `bugfix`, `chore`, `ci`, `dependencies`, `documentation`, `refactor` |

The autolabeler gives each pull request a type label from a conventional-commit style title (for example `fix: ...` or `docs(cli): ...`) or a branch name (for example `fix/...`). Titles are matched case-insensitively, with or without a scope, so `feat:`, `feat(cli):`, `feat!:` and `Fix(cli)!:` all count. Titles starting with `break:` or `breaking:`, titles with `!` before the colon (for example `feat!:` or `fix(cli)!:`) and a body containing `BREAKING CHANGE` get `major` and `breaking-change`. The type label is applied as well, so `feat!:` is both a new feature and a breaking change. Branch prefixes only matter when they are a type (`feat/`, `fix/`); worker branches such as `fm/...` are not, so those pull requests are labeled from their title. Other prefixes map like this:

| Title or branch prefix | Label |
| --- | --- |
| `feat`, `feature` | `new-feature` |
| `fix`, `bugfix` | `bugfix` |
| `docs`, `doc` | `documentation` |
| `perf` | `performance` |
| `refactor` | `refactor` |
| `ci` | `ci` |
| Titles starting with `deps` or `bump`, and branches starting `deps/` or `dependabot/` | `dependencies` |
| `chore`, `test`, `build`, `style` | `chore` |

The type label also resolves the version bump, so no separate `minor` or `patch` label is needed. Change the label by hand when the autolabeler gets it wrong.

The version lists live in three places that must stay in step: `version-resolver` in `.github/release-drafter.yml`, the label list in the `ensure-labels` job and the `labels:` input of the required-label check, both in `.github/workflows/ensure-pr-release-label.yml`.

## Release notes sections

The draft release lists merged pull requests under a heading for their type, in this order: Breaking changes (`breaking-change`), New features (`new-feature`, `enhancement`, `performance`), Bug fixes (`bugfix`), Documentation (`documentation`), Maintenance (`refactor`, `chore`, `ci`), Dependency updates (`dependencies`) and Other. Breaking changes come first, so a breaking change is the very first thing in the notes, and they also bump the major version. A pull request that is both a breaking change and a new feature is listed under both headings. Other collects pull requests that carry none of those labels, for example one labeled only `minor`, `patch` or `major`. Empty headings are left out. The sections are the `categories` in `.github/release-drafter.yml`. They only change the notes, not the version.

### When labels change after a merge

The autolabeler only runs on pull request events, so it never labels a pull request that was merged before a rule existed. The draft is rebuilt only by `draft-release.yml`, which runs on a push to `main`. Changing a label on a merged pull request does not rebuild it. After relabeling, either merge any pull request to `main` or re-run the latest `Draft release` run from the Actions tab (`gh run rerun <run-id>`). Release-drafter then reads the labels again and rewrites the notes. The re-run also rebuilds the draft assets, which is harmless. Relabel first and merge after, and the merge itself refreshes the draft.

To fix pull requests merged with a `minor` or `patch` label but no type label (they sit under Other), add the type label by hand: `gh pr edit <number> --add-label new-feature` (or `bugfix`, `documentation`).

## What a release contains

For version `X.Y.Z`:

| Asset | Contents |
| --- | --- |
| `backroom_X.Y.Z_linux_amd64.tar.gz`, `backroom_X.Y.Z_linux_arm64.tar.gz` | `backroom`, `LICENSE`, `NOTICE`, `README.md` |
| `backroom_X.Y.Z_darwin_amd64.tar.gz` | `backroom`, `LICENSE`, `NOTICE`, `README.md` |
| `backroom_X.Y.Z_darwin_arm64.tar.gz` | `backroom`, `backroom-vzhost`, `backroom-agent`, `LICENSE`, `NOTICE`, `README.md` |
| `backroom_X.Y.Z_windows_amd64.zip`, `backroom_X.Y.Z_windows_arm64.zip` | `backroom.exe`, `LICENSE`, `NOTICE`, `README.md` |
| `checksums.txt` | SHA-256 of every archive. Check with `shasum -a 256 -c checksums.txt` or `sha256sum -c checksums.txt` |

`NOTICE` holds the license texts and copyright notices for that archive. It includes the repository's `NOTICE`, Go's own notices and the upstream notices for the Go modules linked into the archived programs. The packaging script uses the module versions that Go records in each binary when it builds from `go.mod`, including the two macOS helpers. When you add a file from another project to this repository, add its source, copyright lines and license to the repository's `NOTICE`.

Each archive also has a GitHub artifact attestation (keyless build provenance, no secrets). Check one with `gh attestation verify <archive> --repo andrew-codes/backroom`.

The six `backroom` binaries are the `make build-all` targets with the version injected into `internal/version`, so `backroom version` prints `X.Y.Z`.

### macOS helpers

The Apple Virtualization driver needs `backroom-vzhost` next to `backroom`. `backroom-vzhost` links Apple's framework, so the release builds it with `make build-vz` on a macOS runner and signs it ad hoc with the `com.apple.security.virtualization` entitlement from `packaging/vz.entitlements`. That is the same signing `make build` does locally, and it needs no secrets.

What is not included: the binaries are not signed with a Developer ID and not notarized. A file downloaded with a browser carries the quarantine attribute, and Gatekeeper may refuse to run it. Clear it with `xattr -d com.apple.quarantine <file>` on each binary (or `xattr -dr com.apple.quarantine <extracted folder>`). Downloads with `curl`, `gh` or Homebrew do not get the attribute. The helpers exist only for `darwin/arm64`. The `darwin/amd64` archive has no `backroom-vzhost`, so the `vz` backend is not available there.

### Windows binaries

The Windows binaries are unsigned, so SmartScreen can warn on first run of a file downloaded with a browser. Choose More info, then Run anyway. Installing through winget or Chocolatey needs no such step: both tools download and verify the zip themselves, and the install test (see [Windows stores](#windows-stores-winget-and-chocolatey)) saw no SmartScreen or Defender message and no Defender detection for the unsigned `backroom.exe`. That is a result on one PC, not a promise: a PC with Smart App Control on blocks unsigned programs however they arrive.

### Later: Developer ID and Authenticode

Apple Developer ID signing with notarization, and Windows Authenticode signing, are not set up. Add them when more people install backroom; both need paid certificates and repository secrets.

## Published archives never change

winget and Chocolatey pin each Windows zip by its SHA-256, and Homebrew pins each tarball. Once a version is published, its archives must stay byte for byte the same, or every store's package for that version breaks.

- **Reproducible build.** The build date in `backroom version` is the commit's own time, not the clock. `scripts/package-release.sh` stores every file with the commit time, in sorted order, with no extra zip fields, and gzip with no name or time. The same commit and version give the same checksums on every run. `scripts/package-release.test.sh` packages twice, at different times and in different time zones, and compares.
- **A re-run never replaces assets.** Any run of `Release` for a published release rebuilds, then runs `scripts/compare-published-archives.sh`. It reads the release with `gh release view` and keeps the published archives when `checksums.txt` was uploaded after the release was published. Then nothing is uploaded or attested, and a warning names any archive whose rebuilt hash differs. A `checksums.txt` from before publication is the draft build's leftover, not the published set, so the build replaces it as for a first publish. The same goes for a release with no `checksums.txt`, for example because the assets were deleted on purpose. A failed `gh` call fails the run; it never counts as "nothing published".
- **A re-run is not a catch-up.** Re-running the whole `Release` workflow keeps the archives, but it also runs the store jobs again: it opens another winget-pkgs pull request when none is open, and Chocolatey refuses a version it already has. Re-running only the failed jobs does nothing for a store that skipped for a missing key, because that job succeeded. To catch up a store, add its key and run `Release` by hand with `tag` and `store`. To catch up the tap, re-run only the Homebrew job. To replace a bad archive, never overwrite it: publish a new version.

## Windows stores: winget and Chocolatey

Each published release makes a winget manifest set and a Chocolatey package by itself, from the release's `checksums.txt`. Nothing is typed per release.

| | winget | Chocolatey |
| --- | --- | --- |
| Name | `andrew-codes.backroom` | `backroom` |
| Install | `winget install andrew-codes.backroom` | `choco install backroom` |
| Files | `packaging/winget/*.tmpl` | `packaging/chocolatey/` |
| What it installs | the two existing zips as a portable app, x64 and ARM64, with the `backroom` command | both zips inside the package; the install script unpacks the one for the PC's real processor |
| Workflow | `.github/workflows/winget-package.yml` | `.github/workflows/chocolatey-package.yml` |
| Key | secret `WINGET_CREATE_GITHUB_TOKEN` of the `winget` environment | secret `CHOCOLATEY_API_KEY` of the `chocolatey` environment |
| What it sends | a pull request to `microsoft/winget-pkgs`, opened with `wingetcreate` | a package to the Chocolatey community repository |

`scripts/new-store-packages.ps1` writes both from `checksums.txt` (`-Store winget` or `-Store chocolatey`). It refuses a zip whose hash is not in `checksums.txt`. Chocolatey's install script reads the processor type from the registry, because Chocolatey can run as an emulated program on an ARM64 PC.

`release.yml` runs one job per store after the build, for a published release. To send one release to one store with no rebuild, run `Release` by hand from the Actions tab with `tag` (for example `v1.3.0`) and `store` (`winget` or `chocolatey`). The release must already hold its archives.

### Keys

Keys live in two GitHub environments, `winget` and `chocolatey`, never in the repository's own secrets. Both environments exist and allow only the branch `main` and tags `v*`. Keep it that way when adding a key, because a job that names a missing environment creates it open to every branch. The Chocolatey job runs `choco push` with the key as an argument on a single-use hosted runner, where Actions masks it in logs; `wingetcreate` reads its token from `WINGET_CREATE_GITHUB_TOKEN`. Without its key a job still writes and checks its package, skips only the send with a notice, and succeeds, so a release still ships.

- winget: the token belongs to a GitHub account used only for this, because it must be a classic personal access token with the `repo` and `workflow` scopes. `workflow` is needed because the fork sync that wingetcreate relies on copies Microsoft's workflow files into the account's fork of `microsoft/winget-pkgs`, and GitHub refuses that push without it. A token with only `public_repo` could not complete that sync. GitHub forces `repo` together with `workflow`, so the token can read and write every repository the account can access, private ones included. Keep the account to this one job. A renewed token needs both scopes too. GitHub's narrower tokens cannot open a pull request in a project the owner does not belong to. The account must accept Microsoft's contributor agreement.
- Chocolatey: the key comes from a free account at the Chocolatey community repository. Chocolatey refuses a second version of a package until the first is approved, so a push can fail while a version waits for review.

### One open winget request at a time

People review every request in `microsoft/winget-pkgs` by hand, and a review can take weeks. Before the `winget` job sends a version, `scripts/find-open-winget-request.sh` searches for an open request with `andrew-codes.backroom` in its title. If it finds one, the job sends nothing and succeeds. A notice on the run links each open request and names the version that was not sent.

A skipped version is not sent later by itself. The next release goes out when no request is open. To send a skipped version sooner, wait until the open request is merged or closed, then run `Release` by hand with its `tag` and `store` set to `winget`.

If the search fails, the job fails and sends nothing. Re-run the failed job.

### Tests

- `windows-packages.yml` runs when packaging changes. On GitHub's hosted x64 and ARM64 Windows machines it builds the Chocolatey package for v1.2.0 and v1.2.1 from their real checksums, then installs, runs, updates and removes it with the real Chocolatey. It checks that the command is found and that removal leaves no command, PATH entry or app entry. It also runs both store workflows with no key: they write, validate and pack v1.2.1 and send nothing. The winget one also looks for open requests, so its run shows the notice while one is open.
- `scripts/test-windows-packages.ps1` is the same test for a person, for Chocolatey or winget, from local files: `-Tool chocolatey -InstallChocolatey` or `-Tool winget -EnableLocalManifests`, in an administrator terminal. It puts back what it changed: Chocolatey if it added it, winget's `LocalManifestFiles` setting, and the PATH entries winget leaves.
- Chocolatey needs an administrator terminal and stops to ask a question in a normal one. winget installs in either. Where the terminal cannot make symbolic links (any terminal without administrator rights and with Developer Mode off), winget adds the package folder to the user PATH and does not remove it on uninstall. That is winget's own behavior for portable zips, not something the manifest controls. Each update leaves one more dead entry, because each zip holds a versioned folder.

## Homebrew

backroom is installed through the shared tap `andrew-codes/homebrew-tap` as the formula `backroom`, on macOS and Linux:

```sh
brew tap andrew-codes/tap
brew trust andrew-codes/tap
brew install backroom
brew upgrade backroom
```

The one-time `brew trust` step is explained in the install section of the README.

`.github/workflows/homebrew-tap.yml` is a reusable workflow (`workflow_call`) that writes the formula. `release.yml` calls it after the build job, only for a published release, never for a manual run. It downloads `checksums.txt` from the release, writes one `url` and `sha256` per darwin and linux archive (amd64 and arm64), clones the tap, commits `Formula/backroom.rb` and pushes. The formula installs `backroom`, plus `backroom-vzhost` and `backroom-agent` where the archive has them, which today is only `darwin_arm64`. Windows archives are not part of the formula.

### The tap token

The push needs a token that can write to the tap, which the default `GITHUB_TOKEN` cannot do for another repository. Create a fine-grained personal access token and store it as the repository secret **`HOMEBREW_TAP_TOKEN`** in `andrew-codes/backroom`:

- Resource owner: `andrew-codes`.
- Repository access: only `andrew-codes/homebrew-tap`.
- Repository permission: **Contents: Read and write**. Nothing else is needed.

Without the secret the job logs a notice and succeeds, so releases still ship. Add the secret and re-run only the Homebrew job of the `Release` run from the release (or edit `Formula/backroom.rb` by hand in the tap) to catch up. Re-running the whole workflow would also run the store jobs again (see [Published archives never change](#published-archives-never-change)).

### Reusing it for another tool

Another repository calls the same workflow with its own name, description, homepage, license and binaries, and passes its own `HOMEBREW_TAP_TOKEN`. The header of `homebrew-tap.yml` has a worked example. The only requirements are release archives named `<name>_<version>_<os>_<arch>.tar.gz` with one top-level folder and a `checksums.txt` next to them.

Each release rewrites the formula, so no URL or checksum is ever written by hand.

## Check a pipeline change

The workflows cannot run in full before they are merged. After changing them:

1. Open a pull request without a release label. Check that the autolabeler applies one, or that the `require a version-resolvable label` check fails until you add one.
2. Merge it and check the draft release on the Releases page: version, tag and notes.
3. Check that the `Draft release` workflow's `build draft assets` job succeeded and that the draft carries exactly the six archives and `checksums.txt` for the draft's version.
4. Publish the draft.
5. Check that the `Release` workflow succeeds and the release has the six archives and `checksums.txt`, and that `backroom version` from an archive prints the release version.
6. Check that the tap has a new commit for the release and that `brew update && brew upgrade backroom` installs it.

You can run the `Release` workflow by hand from the Actions tab. It builds and packages everything and attaches the archives to the run as an artifact, and it never touches a release. Locally, `make test-release-scripts` (also part of `make test` and run in CI) checks version resolution, archive reproducibility, notices and the search for an open winget request. On an Apple silicon Mac, run `make build-all build-vz VERSION=0.0.0-test`, then `sh scripts/package-release.sh 0.0.0-test bin dist` to build the same archives. Packaging needs Python 3 and the same Go toolchain that built the binaries.
