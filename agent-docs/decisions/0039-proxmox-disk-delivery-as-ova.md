# 0039 - Proxmox disk delivery: an OVA upload

Status: accepted (captain intent, found on a Proxmox VE 8.3.4 cluster). Supersedes the upload step of 0033. The rest of 0033 stands.

## Problem

0033 uploaded the base disk as `backroom-<sha16>.qcow2` with `content=import` and created the guest with `import-from=<storage>:import/<file>`. A real PVE 8.3.4 node answers `HTTP 400 {"errors":{"filename":"invalid filename or wrong extension"}}`. The driver was built against a fake that accepted the upload. The client also hid the answer: the node closes the connection before reading the body, so the write failed with `broken pipe`.

## What Proxmox accepts (pve-storage `stable-8`, commit 22ac96a "bump version to 8.3.4", and qemu-server 8.3.4)

- `PVE/Storage.pm`: `IMPORT_EXT_RE_1 = ova|ovf|qcow2|raw|vmdk` is for listing and resolving volumes in an import storage. `UPLOAD_IMPORT_EXT_RE_1 = \.(ova)`, only `ova`, is for putting files there. `OVA_CONTENT_RE_1` is `<safe name>.(qcow2|raw|vmdk)`, the disk name allowed inside an OVA.
- `PVE/API2/Storage/Status.pm`: `upload` (`POST /nodes/{node}/storage/{storage}/upload`) and `download-url` (`POST .../download-url`) both match the file name against `UPLOAD_IMPORT_EXT_RE_1` and raise `invalid filename or wrong extension`. Both then run `assert_ova_contents`, which runs `tar -t -f` and requires a member ending in `.ovf`. So `download-url` is not a way around the rule, and it would also need the node to reach the host. Only `.ova` reaches an import storage through the API.
- `PVE/Storage/Plugin.pm` `parse_volname`: `import/<name>.ova/<disk>` is a valid volume, `ova+<fmt>`.
- `qemu-server` `PVE/API2/Qemu.pm`: `import-from` with `ova+` format needs extraction: `PVE::GuestImport::extract_disk_from_import_file` runs `tar -x` of the single member into `images/<vmid>/tmp_...` of the working storage, checks it is a regular file and a valid image, and imports from it. The working storage is `import-working-storage`, default the source (import) storage, and must be file based with `images` content (`does not support 'images' content type or is not file based`). The extracted copy is deleted after the import. An image with a backing file is refused.
- Git history: OVA handling in the dir plugin is commit d482cc1 (2024-11-18), so PVE 8.3 is the first release that can do this. Direct qcow2 upload to an import storage appears on later branches only.

## Decision

- Wrap the disk in an OVA and upload that: a tar (`archive/tar`, ustar) with `backroom-<sha16>.ovf` and `backroom-<sha16>.<qcow2|raw>`, named `backroom-<sha16>.ova`, streamed from the image with no temporary file. The multipart body has an exact `Content-Length` (header, tar size and trailer are computed, tested equal to the bytes sent), so no chunked encoding.
- Create the guest with `import-from=<import storage>:import/<name>.ova/<disk>`. Pass `import-working-storage` only when `BACKROOM_PROXMOX_IMPORT_WORKING_STORAGE` is set.
- Reuse is by the listed volume `<storage>:import/<name>.ova`, as before, keyed by content.
- The `.ovf` is a valid single-disk OVF 1.0 envelope but PVE only checks that the member exists; do not add fields for guest config, which stays in the VM create call.
- Early rejection: the upload sends `Expect: 100-continue` with `ExpectContinueTimeout` 3s, so a node that refuses on the headers answers before the body is streamed and the real message shows. `apiMessage` also reports the `errors` map, because PVE puts the reason there and `message` is only `Parameter verification failed.`. When a node ignores Expect and cuts the connection mid-body, the error says so and points at `/var/log/pveproxy/access.log` and the storage and privilege checks.
- `Check` (and so `doctor`) requires the working storage (named, or the import storage) to allow `images` and to be file based (`type` dir, nfs, cifs, glusterfs, cephfs). `local` has no `images` content by default; the error says to enable it or name another storage.
- Not chosen: `download-url` (same extension rule, plus reverse connectivity from the node to the host, which a Tailscale subnet route may not give); SSH or `scp` into the import directory and `qm importdisk` (need root credentials, ruled out); a bare `.qcow2` upload (refused by 8.3).
- Cost: PVE writes the OVA, extracts a second copy into the working storage, converts to the guest storage and deletes the extracted file, so `up` needs room for about two copies of the disk on top of the guest's own. The upload happens once per image digest.

## Tests

`fakePVE` in `internal/remote/proxmox_test.go` mirrors the rules above, not the driver: an import upload not named `*.ova` is refused with the real error body before the body is read, an archive without an `.ovf` fails the task, `import-from` must name a member of an uploaded OVA, and the working storage must be a file storage with `images` content. A qcow2 import upload can no longer pass the fake.

## Not verified here

No PVE host was reachable. Everything above is from source plus the captain's observation of lines 117 and 119 of `Storage.pm` on 8.3.4. Unverified on a real node: the `Expect: 100-continue` behavior of `pveproxy`, the extraction on a node whose `local` has `images` enabled, the time and space of the extra copy, and the real OVF acceptance. The PR lists the commands to run.
