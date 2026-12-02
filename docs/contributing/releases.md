---
title: Releases
order: 2
---

# Releases

backroom uses semantic versioning and publishes from GitHub releases. The first release is `v0.1.0`. A merged pull request keeps a draft release up to date and attaches the latest build to it. A person publishing that draft builds the final binaries and uploads them to the release.

## How the pieces fit

1. **Label every pull request.** `.github/workflows/ensure-pr-release-label.yml` runs on each pull request, creates any missing release labels, applies a label from the branch name or title where it can, and fails the check `require a version-resolvable label` until the pull request has one. It never checks out or runs the pull request's code, so it is safe on forks.
2. **Merge to `main`.** `.github/workflows/draft-release.yml` runs release-drafter, which creates or updates one draft release with the next version, the tag and the notes. It then builds the binaries and replaces the assets on that draft (see [Draft builds](#draft-builds)). Nothing is published at this point.
3. **Publish the draft.** Edit the draft on the Releases page if you want to, then publish it. `.github/workflows/release.yml` runs on the published release.
4. **Build and upload.** The workflow takes the version from the release tag, builds the binaries, packages them and uploads the archives and `checksums.txt` to that release, overwriting the draft's assets. It never reads them, so publishing does not depend on the draft build.
5. **Update the Homebrew tap.** After the upload, the `homebrew` job regenerates `Formula/backroom.rb` in `andrew-codes/homebrew-tap` from the release's `checksums.txt` and pushes it to the tap's default branch. It is skipped when the secret below is not set.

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

A published release is unaffected: `release.yml` rebuilds everything and uploads with `--clobber`, so the final assets replace the draft ones.

## Labels and version bumps

The label on the merged pull requests picks the bump. The highest one wins, and `patch` is the default.

| Bump | Labels |
| --- | --- |
| major | `major`, `breaking-change` |
| minor | `minor`, `new-feature`, `enhancement`, `performance` |
| patch | `patch`, `bugfix`, `chore`, `ci`, `dependencies`, `documentation`, `refactor` |

The autolabeler gives each pull request a type label from a conventional-commit style title (for example `fix: ...` or `docs(cli): ...`) or a branch name (for example `fix/...`). Titles are matched case-insensitively, with or without a scope, so `feat:`, `feat(cli):`, `feat!:` and `Fix(cli)!:` all count. Titles starting with `break`, titles with `!` before the colon (for example `feat!:` or `fix(cli)!:`) and a body containing `BREAKING CHANGE` get `major` and `breaking-change`. The type label is applied as well, so `feat!:` is both a new feature and a breaking change. Branch prefixes only matter when they are a type (`feat/`, `fix/`); worker branches such as `fm/...` are not, so those pull requests are labeled from their title. Other prefixes map like this:

| Title or branch prefix | Label |
| --- | --- |
| `feat`, `feature` | `new-feature` |
| `fix`, `bugfix` | `bugfix` |
| `docs`, `doc` | `documentation` |
| `perf` | `performance` |
| `refactor` | `refactor` |
| `ci` | `ci` |
| `deps`, `bump`, `dependabot/` branches | `dependencies` |
| `chore`, `test`, `build`, `style` | `chore` |

The type label also resolves the version bump, so no separate `minor` or `patch` label is needed. Change the label by hand when the autolabeler gets it wrong.

The version lists live in three places that must stay in step: `version-resolver` in `.github/release-drafter.yml`, the label list in the `ensure-labels` job and the `labels:` input of the required-label check, both in `.github/workflows/ensure-pr-release-label.yml`. The mapping is the one the ps5-mqtt project uses.

While the major version is 0, `major` and `breaking-change` still bump the major version, so a pull request with either label takes the next release to `1.0.0`. Use `minor` for a breaking change you want to keep in `0.x`.

## Release notes sections

The draft release lists merged pull requests under a heading for their type, in this order: Breaking changes (`breaking-change`), New features (`new-feature`, `enhancement`, `performance`), Bug fixes (`bugfix`), Documentation (`documentation`), Maintenance (`refactor`, `chore`, `ci`), Dependency updates (`dependencies`) and Other. Breaking changes come first, so a breaking change is the very first thing in the notes, and they also bump the major version. A pull request that is both a breaking change and a new feature is listed under both headings. Other collects pull requests that carry none of those labels, for example one labeled only `minor`, `patch` or `major`. Empty headings are left out. The sections are the `categories` in `.github/release-drafter.yml`. They only change the notes, not the version.

### When labels change after a merge

The autolabeler only runs on pull request events, so it never labels a pull request that was merged before a rule existed. The draft is rebuilt only by `draft-release.yml`, which runs on a push to `main`. Changing a label on a merged pull request does not rebuild it. After relabeling, either merge any pull request to `main` or re-run the latest `Draft release` run from the Actions tab (`gh run rerun <run-id>`). Release-drafter then reads the labels again and rewrites the notes. The re-run also rebuilds the draft assets, which is harmless. Relabel first and merge after, and the merge itself refreshes the draft.

To fix pull requests merged with a `minor` or `patch` label but no type label (they sit under Other), add the type label by hand: `gh pr edit <number> --add-label new-feature` (or `bugfix`, `documentation`).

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

Without the secret the job logs a notice and succeeds, so releases still ship. Add the secret and re-run the `Release` workflow from the release (or edit `Formula/backroom.rb` by hand in the tap) to catch up.

### Reusing it for another tool

Another repository calls the same workflow with its own name, description, homepage, license and binaries, and passes its own `HOMEBREW_TAP_TOKEN`. The header of `homebrew-tap.yml` has a worked example. The only requirements are release archives named `<name>_<version>_<os>_<arch>.tar.gz` with one top-level folder and a `checksums.txt` next to them.

Before the first release the tap holds a placeholder formula that is disabled. The first published release replaces it with a working one, so no URL or checksum is ever written by hand.

## Check a pipeline change

The workflows cannot run in full before they are merged. After changing them:

1. Open a pull request without a release label. Check that the autolabeler applies one, or that the `require a version-resolvable label` check fails until you add one.
2. Merge it and check the draft release on the Releases page: version, tag and notes.
3. Check that the `Draft release` workflow's `build draft assets` job succeeded and that the draft carries exactly the six archives and `checksums.txt` for the draft's version.
4. Publish the draft.
5. Check that the `Release` workflow succeeds and the release has the six archives and `checksums.txt`, and that `backroom version` from an archive prints the release version.
6. Check that the tap has a new commit for the release and that `brew update && brew upgrade backroom` installs it.

You can run the `Release` workflow by hand from the Actions tab. It builds and packages everything and attaches the archives to the run as an artifact, and it never touches a release. Locally, `make test-release-scripts` (also part of `make test` and run in CI) tests the version resolution, and `make build-all build-vz VERSION=0.0.0-test` followed by `sh scripts/package-release.sh 0.0.0-test bin dist` builds the same archives on an Apple silicon Mac.
