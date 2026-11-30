---
title: Releases
order: 2
---

# Releases

backroom uses semantic versioning and publishes from GitHub releases. The first release is `v0.1.0`. A merged pull request keeps a draft release up to date. A person publishing that draft builds the binaries and uploads them to it.

## How the pieces fit

1. **Label every pull request.** `.github/workflows/ensure-pr-release-label.yml` runs on each pull request, creates any missing release labels, applies a label from the branch name or title where it can, and fails the check `require a version-resolvable label` until the pull request has one. It never checks out or runs the pull request's code, so it is safe on forks.
2. **Merge to `main`.** `.github/workflows/draft-release.yml` runs release-drafter, which creates or updates one draft release with the next version, the tag and the notes. Nothing is built or published at this point.
3. **Publish the draft.** Edit the draft on the Releases page if you want to, then publish it. `.github/workflows/release.yml` runs on the published release.
4. **Build and upload.** The workflow takes the version from the release tag, builds the binaries, packages them and uploads the archives and `checksums.txt` to that release.

## Labels and version bumps

The label on the merged pull requests picks the bump. The highest one wins, and `patch` is the default.

| Bump | Labels |
| --- | --- |
| major | `major`, `breaking-change` |
| minor | `minor`, `new-feature`, `enhancement`, `performance` |
| patch | `patch`, `bugfix`, `chore`, `ci`, `dependencies`, `documentation`, `refactor` |

The autolabeler sets `major` for a title starting with `break` or a body containing `BREAKING CHANGE`, `minor` for a `feat` title or `feature/` branch, and `patch` for a `fix`, `chore` or `docs` title or branch. Change the label by hand when that is wrong.

The same lists live in three places that must stay in step: `version-resolver` in `.github/release-drafter.yml`, the label list in the `ensure-labels` job and the `labels:` input of the required-label check, both in `.github/workflows/ensure-pr-release-label.yml`. The mapping is the one the ps5-mqtt project uses.

While the major version is 0, `major` and `breaking-change` still bump the major version, so a pull request with either label takes the next release to `1.0.0`. Use `minor` for a breaking change you want to keep in `0.x`.

## The first release, v0.1.0

The first draft is not generated from every merged pull request. While no release has been published, `draft-release.yml` drafts with `.github/release-drafter-first.yml`, forces the version to `0.1.0` and uses `.github/release-notes-0.1.0.md` as the whole body. That file lists what has been verified on real hardware and, separately, what has not.

Edit `release-notes-0.1.0.md` through a pull request, or edit the draft on GitHub, to change the notes before you publish.

To retire it, delete `.github/release-notes-0.1.0.md` and `.github/release-drafter-first.yml` after `v0.1.0` is published. Even before then, `draft-release.yml` stops using them as soon as one published release exists. Later drafts come from `.github/release-drafter.yml`, which lists merged pull requests by label.

## What a release contains

For version `X.Y.Z`:

| Asset | Contents |
| --- | --- |
| `backroom_X.Y.Z_linux_amd64.tar.gz`, `backroom_X.Y.Z_linux_arm64.tar.gz` | `backroom`, `LICENSE`, `README.md` |
| `backroom_X.Y.Z_darwin_amd64.tar.gz` | `backroom`, `LICENSE`, `README.md` |
| `backroom_X.Y.Z_darwin_arm64.tar.gz` | `backroom`, `backroom-vzhost`, `backroom-agent`, `LICENSE`, `README.md` |
| `backroom_X.Y.Z_windows_amd64.zip`, `backroom_X.Y.Z_windows_arm64.zip` | `backroom.exe`, `LICENSE`, `README.md` |
| `checksums.txt` | SHA-256 of every archive. Check with `shasum -a 256 -c checksums.txt` or `sha256sum -c checksums.txt` |

Each archive also has a GitHub artifact attestation (keyless build provenance, no secrets). Check one with `gh attestation verify <archive> --repo andrew-codes/backroom`.

The six `backroom` binaries are the `make build-all` targets with the version injected into `internal/version`, so `backroom version` prints `X.Y.Z`.

### macOS helpers

The Apple Virtualization driver needs `backroom-vzhost` next to `backroom`. `backroom-vzhost` links Apple's framework, so the release builds it with `make build-vz` on a macOS runner and signs it ad hoc with the `com.apple.security.virtualization` entitlement from `packaging/vz.entitlements`. That is the same signing `make build` does locally, and it needs no secrets.

What is not included: the binaries are not signed with a Developer ID and not notarized. A file downloaded with a browser carries the quarantine attribute, and Gatekeeper may refuse to run it. Clear it with `xattr -d com.apple.quarantine <file>` on each binary (or `xattr -dr com.apple.quarantine <extracted folder>`). Downloads with `curl`, `gh` or Homebrew do not get the attribute. The helpers exist only for `darwin/arm64`. The `darwin/amd64` archive has no `backroom-vzhost`, so the `vz` backend is not available there.

### Windows binaries

The Windows binaries are unsigned, so SmartScreen warns on first run. Choose More info, then Run anyway.

### Later: Developer ID and Authenticode

Apple Developer ID signing with notarization, and Windows Authenticode signing, are not set up. Add them when more people install backroom; both need paid certificates and repository secrets.

## Check a pipeline change

The workflows cannot run in full before they are merged. After changing them:

1. Open a pull request without a release label. Check that the autolabeler applies one, or that the `require a version-resolvable label` check fails until you add one.
2. Merge it and check the draft release on the Releases page: version, tag and notes.
3. Publish the draft.
4. Check that the `Release` workflow succeeds and the release has the six archives and `checksums.txt`, and that `backroom version` from an archive prints the release version.

You can run the `Release` workflow by hand from the Actions tab. It builds and packages everything and attaches the archives to the run as an artifact, and it never touches a release. Locally, `make test-release-scripts` (also part of `make test` and run in CI) tests the version resolution, and `make build-all build-vz VERSION=0.0.0-test` followed by `sh scripts/package-release.sh 0.0.0-test bin dist` builds the same archives on an Apple silicon Mac.
