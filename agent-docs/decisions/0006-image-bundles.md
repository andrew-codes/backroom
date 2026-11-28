# 0006 - Image bundle format and local store

Status: accepted (captain intent for issue 14). Refines 0002.

- An image is a bundle: `manifest.json` (schema 1) plus flat files: optional kernel, initrd and base disk (`qcow2` or `raw`). Distributed as tar or tar.gz.
- A bundle can be a kernel plus initramfs only (the minimal image) or a bootable disk, so a real distro image fits the same format later.
- Digest = sha256 of the archive bytes as supplied. `config.ImageRef.Digest` is that value; a digest wins over a tag.
- Store layout under `<home>/images`: `blobs/<hex>/` (extracted), `refs/<escaped name>/<tag>` (digest text). Import stages in `tmp/`, verifies the digest and manifest, then renames, so a failed import leaves nothing.
- Verification happens at import, not on every resolve.
- Acquisition today is `backroom image import <file|url>`. `image pull` stays a stub until there is a registry. The minimal image is built by `images/minimal/build.sh`; this repo does not host images.
- `backroom.yaml` is unchanged: no image contents or build steps in the config.
