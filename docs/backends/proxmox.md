---
title: Proxmox VE
order: 7
---

# Proxmox VE

The `proxmox` backend runs guests on a Proxmox VE host or cluster node through its REST API, so CI and agents can share lab capacity. One `backroom.yaml` selects it with `backend: proxmox`.

## Requirements

- Proxmox VE 8.3 or newer (it creates disks with `import-from` an OVA, which 8.3 introduced), reachable over https from the machine that runs backroom.
- An API token whose effective permissions cover what backroom calls. With privilege separation on (the default), a token gets the intersection of its own permissions and its user's, so grant both. On `/` (or on `/nodes/<node>`, `/vms` and each storage) that is `Sys.Audit`, `VM.Audit`, `VM.Allocate`, `VM.Clone`, `VM.Config.Disk`, `VM.Config.CPU`, `VM.Config.Memory`, `VM.Config.Network`, `VM.Config.Options`, `VM.Config.HWType`, `VM.PowerMgmt`, `VM.Console`, `VM.Snapshot`, `VM.Snapshot.Rollback`, `Datastore.Audit`, `Datastore.AllocateSpace` and `Datastore.AllocateTemplate`, and `SDN.Use` on the bridge's zone (`/sdn/zones/localnetwork/<bridge>`, or `/sdn/zones/localnetwork`), which Proxmox VE 8.0 and newer need to give a guest a network card. The built-in roles `PVEVMAdmin`, `PVEDatastoreAdmin`, `PVEAuditor` (for `Sys.Audit`) and `PVESDNUser` (for `SDN.Use`) together cover all of them. Create the token in the web UI under Datacenter, Permissions, API Tokens, then add the permissions under Permissions for both the user and the token.
- A file storage with the `import` content type (default `local`: Datacenter, Storage, edit, Content) for the uploaded base disk, and a storage for the guest disks (for example `local-lvm`).
- The same file storage, or another one named by `BACKROOM_PROXMOX_IMPORT_WORKING_STORAGE`, must also allow the `Disk image` content type: Proxmox unpacks the disk there before it copies it to the guest storage. `local` does not allow it by default; enable it under Datacenter, Storage, edit, Content. See [how the disk reaches Proxmox](#how-the-disk-reaches-proxmox).
- A node whose `termproxy` accepts an API token. backroom reaches the guest agent through the serial console (`termproxy`), and `termproxy` checks the login it is sent with a call to `/access/ticket`, which on older nodes accepts a user but not a token id: the node task log then ends in `authentication request failed` and `up` never gets an answer from the guest. Only a node whose `pve-xtermjs` has the `/access/vncticket` endpoint accepts a token. Proxmox VE 9 got the endpoint in November 2025 (termproxy 2.0.3), and Proxmox VE 8 in April 2026 (termproxy 1.1.1). A node not updated since then lacks it, and so does any release before 8, so an older node needs its packages updated. `up` asks the node for that endpoint for every guest and refuses before uploading the disk when it is missing. `backroom doctor --config` runs the same check for every guest, so it reports a node that refuses tokens before `up` does. There is no other route to the serial port through the API, and backroom never takes a password, so the fix is to update the node's `pve-xtermjs` and `pve-manager` packages.
- A bootable amd64 disk image bundle (`disk_format` qcow2 or raw). A Linux guest runs the backroom agent on its first serial port (`ttyS0`) and boots with SeaBIOS, or UEFI when `BACKROOM_PROXMOX_BIOS=ovmf`; `make linux-amd64-disk-image` builds one, see [Bootable amd64 Linux disk image](../images/linux-amd64-disk.md). A Windows 11 guest runs it on COM1, see [Windows guests](#windows-guests). A kernel-only bundle such as `minimal` cannot run here, see [Kernel-only images](#kernel-only-images).

## Settings

All settings come from the environment, or from the `proxmox:` section of a YAML credentials file named by `BACKROOM_REMOTE_CREDENTIALS` (mode 0600; backroom refuses a file other users can read). `BACKROOM_PROXMOX_TOKEN_SECRET_FILE` names a file holding the secret, for orchestrators that mount secrets. They are never written to `backroom.yaml`, the local record or an error message. Without `BACKROOM_PROXMOX_URL` and the other required ones the backend is not offered, and `doctor --config` names what is missing.

| Variable | File key | Meaning |
| --- | --- | --- |
| `BACKROOM_PROXMOX_URL` | `url` | `https://pve.example.com:8006`, required |
| `BACKROOM_PROXMOX_TOKEN_ID` | `token_id` | `user@realm!tokenname`, required |
| `BACKROOM_PROXMOX_TOKEN_SECRET` | `token_secret` | the token's secret, required (or `..._SECRET_FILE`) |
| `BACKROOM_PROXMOX_NODE` | `node` | node that runs the guests, required |
| `BACKROOM_PROXMOX_STORAGE` | `storage` | storage for guest disks, required |
| `BACKROOM_PROXMOX_IMPORT_STORAGE` | `import_storage` | file storage with `import` content, default `local` |
| `BACKROOM_PROXMOX_IMPORT_WORKING_STORAGE` | `import_working_storage` | file storage with `Disk image` content that Proxmox unpacks the disk into, default the import storage |
| `BACKROOM_PROXMOX_BRIDGE` | `bridge` | bridge for the guest NIC, default `vmbr0` |
| `BACKROOM_PROXMOX_BIOS` | `bios` | `seabios` (default) or `ovmf`, for Linux guests; a Windows guest always uses `ovmf` |
| `BACKROOM_PROXMOX_WINDOWS_DISK` | `windows_disk` | boot disk bus of a Windows guest: `sata` (default, needs no driver), `scsi` or `virtio` (need the virtio-win driver in the image) |
| `BACKROOM_PROXMOX_WINDOWS_NIC` | `windows_nic` | network card of a Windows guest: `e1000e` (default, needs no driver) or `virtio` (needs NetKVM) |
| `BACKROOM_PROXMOX_CA_FILE` | `ca_file` | PEM CA that signed the server certificate |
| `BACKROOM_PROXMOX_FINGERPRINT` | `fingerprint` | SHA-256 fingerprint to pin the server certificate to |
| `BACKROOM_PROXMOX_INSECURE` | `insecure` | `1` turns certificate verification off |
| `BACKROOM_REMOTE_TTL` | | lifetime of a guest before `reap` may delete it, default `8h`, `0` for never |
| `BACKROOM_REMOTE_OWNER` | | owner label, default the user name; create, list and per-guest commands need it when no user name is set, as in most CI containers; reap and doctor do not |

## How the disk reaches Proxmox

The first Proxmox VE 8.3 packages accepted exactly one file type for an import upload: `.ova`. That is the rule in its source (`UPLOAD_IMPORT_EXT_RE_1` in `pve-storage`), and it applies to both the upload API and `download-url`. On those packages a bare `.qcow2` or `.raw` is refused with `HTTP 400 invalid filename or wrong extension`, whatever the token's privileges. libpve-storage-perl 8.3.6 (April 2025) and later also accept them, but backroom keeps the OVA because it works on every 8.3 and later node. So backroom wraps the guest disk in an OVA: a tar archive with a small `.ovf` descriptor and the disk, streamed straight from the image with no temporary copy, and uploaded with an API token alone. Nothing needs SSH, a root password, or a route from the node back to your machine.

The guest is then created with `import-from=<storage>:import/backroom-<digest>.ova/backroom-<digest>.qcow2`. For a disk inside an OVA, Proxmox first extracts it into the import working storage (a regular file there, so that storage must be file based and allow `Disk image` content), then converts it onto the guest storage and deletes the extracted file. Plan for room for one extra copy of the disk, for the length of `up`. `backroom doctor` checks both storages.

The request waits for the node's `100 Continue` before it sends the disk, so a refusal (a wrong name, a missing privilege, a storage without `Import` content) shows Proxmox's own message, for example `filename: invalid filename or wrong extension`, instead of `write: broken pipe`. If you still see a connection closed while the disk was being sent, read `/var/log/pveproxy/access.log` on the node.

To see the rules on your own node: `grep -n 'UPLOAD_IMPORT_EXT_RE_1\|OVA_CONTENT_RE_1' /usr/share/perl5/PVE/Storage.pm`.

## TLS

The server certificate is verified against the system roots by default. A fresh Proxmox has a self-signed certificate, so pick one of:

- `BACKROOM_PROXMOX_CA_FILE=/path/ca.pem` to trust your own CA.
- `BACKROOM_PROXMOX_FINGERPRINT=AA:BB:...` to pin the certificate (the SHA-256 fingerprint shown under the node: select the node, then System, Certificates). The connection fails if the server presents any other.
- `BACKROOM_PROXMOX_INSECURE=1` to skip verification. Anyone on the path can then read the API token, `doctor` warns, and plain `http` is refused unless this is set.

## How it works

- `up` uploads the image's base disk to the import storage once, wrapped in an OVA (named after the disk's digest, so the next `up` from the same image uploads nothing), creates a VM with a `scsi0` disk imported from it and grown to `resources.disk`, a virtio NIC on the bridge (none with `network.mode: none`) and `serial0` as a socket. VM ids come from the cluster's next free id.
- The guest agent protocol runs on the guest's first serial port. backroom opens it through the API: a `termproxy` ticket for `serial0` and a websocket to `vncwebsocket`. That is a UART, so `exec` streams, takes stdin and a terminal, and `cp` works, with a UART's throughput: on an Ubuntu KVM host with `libvirt`, `cp` measured about 10 KB/s into an amd64 Linux guest and 17 KB/s out, so a 2 MB file takes about 3.5 minutes in and 2 minutes out. The rate depends on the host, because every byte costs at least one exit from the guest to QEMU. Each request opens one connection. A whole `cp` into a Windows guest opens one, and every command shares one while the guest has [forwarded ports](#forwarding-ports).
- Each guest carries tags with its owner, expiry and guest OS (`backroom`, `bk-owner-...`, `bk-expires-...`, `bk-os-...`). `ls`, `status`, `exec` and the other commands see only the guests of your owner. See [reaping leaked guests](#reaping-leaked-guests).
- Proxmox publishes a new VM's name and status to the cluster resource list only when the node's statistics daemon next runs (about ten seconds), while its tags are there at once; backroom reads the name from the VM's own config until then, so a guest it just made is found by name immediately.
- Proxmox allows two guests with one name, which two simultaneous creates of the same name can produce. backroom then refuses to act on that name rather than guess, with one exception: `backroom reap` lists each of the guests by vmid and deletes the expired ones by vmid, so a same-named pair that outlived its TTL is cleaned up. A pair that has not expired is left for `--owner <name> --all` or for you to remove.
- `snapshot` and `restore` use Proxmox snapshots without RAM state; `branch` is a full clone (copy-on-write only when the storage does that). The guest must be stopped.
- `down` powers the guest off and destroys it with its disks; with `stop_timeout` set it asks the guest to shut down first.
- `mounts` with `mode: copy` and `provision` work, over the agent.
- `screenshot` and `input` read and drive the guest's display over the VNC websocket (`vncproxy` with `websocket=1`, then `vncwebsocket`), the same path the web console uses. backroom speaks RFB itself, in-process: no browser, no `vncviewer`, no window on your machine, so your focus and pointer are never touched. Each command opens its own one-shot console session. The guest must be running and have the default VGA display (backroom creates guests with `vga: std`) and, for pointer input, the default USB tablet (the VM option `tablet`, on by default). Pointer coordinates are guest display pixels. The API token needs `VM.Console` on the guest.

## Kernel-only images

A bundle with a kernel and initramfs but no disk, such as `images/minimal`, is refused at `up` with a `not_supported` error, and `backroom doctor` says the same on every Proxmox host (the `kernel-boot` check) and `doctor --config` on a definition that names one. Proxmox can boot a bare kernel only through the VM option `args` (`-kernel`, `-initrd`, `-append`), and Proxmox lets only a `root@pam` login set `args`. An API token cannot, whatever privileges its role has, and backroom never takes a root password, so there is no setting that turns this on. The kernel file would also be on your machine, not the hypervisor's.

The supported route is a disk image: build the [amd64 Linux disk image](../images/linux-amd64-disk.md), which carries its own kernel and boots from `scsi0`. To run another kernel-only image here, put the same kernel, initramfs and agent into a disk image of your own with a bootloader and import that. The [libvirt backend](libvirt.md#kernel-only-images) does boot kernel-only images.

## What is not supported

These return a `not_supported` error (exit code 1); nothing is silently ignored. `screenshot` and `input` are supported (see above), except that a guest whose display was changed to `serial0` has none and fails with the Proxmox error:

- `mounts` with `mode: share`: a remote guest has no shared directory with your machine. Use `mode: copy`.
- `display.width` and `display.height`, and `display.scale: 2`: backroom sets no screen size, so the guest's firmware and display driver pick it.
- `ports` on a Windows backroom host only; everywhere else it works, see [forwarding ports](#forwarding-ports).

- arm64 guests: Proxmox VE runs amd64 guests. An arm64 image is refused at `up` with `not_supported`; use the [libvirt backend](libvirt.md) on an arm64 host (or with emulation).

## Windows guests

A bundle with `"os": "windows"` and `"arch": "amd64"` boots as a Windows 11 guest. See [Windows 11 amd64](../images/windows-amd64.md) for the image: how to build it, what it must contain and how the disk reaches the node. `up` creates the VM with:

| Setting | Value | Why |
| --- | --- | --- |
| `ostype`, `machine` | `win11`, `q35` | the type Windows 11 expects |
| `localtime` | `0` | the hardware clock is on UTC, see [Guest clock](../images/windows-amd64.md#guest-clock) |
| `bios`, `efidisk0` | `ovmf`, a 4m EFI disk with the Microsoft keys pre-enrolled, on `BACKROOM_PROXMOX_STORAGE` | UEFI and Secure Boot capable |
| `tpmstate0` | a TPM 2.0 state disk on `BACKROOM_PROXMOX_STORAGE` | Windows 11 requires a TPM |
| `cpu` | `x86-64-v2-AES` | the CPU level Windows 11 requires, independent of the node's CPU |
| boot disk | `sata0` (default), `scsi0` or `virtio0`, imported from the base disk and grown to `resources.disk` | `BACKROOM_PROXMOX_WINDOWS_DISK` |
| `net0` | `e1000e` (default) or `virtio`, on the bridge | `BACKROOM_PROXMOX_WINDOWS_NIC` |
| `serial0` | `socket` | Windows sees it as COM1; the agent listens there and backroom reaches it through the API like a Linux guest's `ttyS0` |

- `exec`, `cp`, `copy` mounts and `provision` (`powershell`, the default, or `cmd`) work as on a Linux guest. `up` waits 10 minutes by default for a Windows guest to boot and start the agent; change it with `BACKROOM_BOOT_TIMEOUT`. COM1 is slow and takes short requests only: see [Known limits](#known-limits).
- `snapshot`, `restore` and `branch` carry the EFI and TPM disks with the VM. A snapshot of a VM with a TPM needs a storage that can snapshot it (LVM-thin, ZFS, Ceph, or a directory storage with qcow2); if Proxmox refuses, the error says which storage.
- `screenshot` and `input` work as for Linux guests.
- `backroom doctor --config backroom.yaml` asks the node whether it offers the `q35` machine type and whether its console accepts an API token, and tells you if the image or the settings cannot work.

## Forwarding ports

A `ports` entry works on this backend. A remote guest has no address on this machine's loopback, so backroom carries each connection through the same serial channel as `exec`: `up` starts a small helper process (`backroom __remotechan`, hidden) that binds the host side on `127.0.0.1`, and every connection to it is a tunnel that the guest agent ends at `127.0.0.1:<guest port>` inside the guest. TCP and UDP both work, and `host: 8000-8010` ranges expand as everywhere else.

- The service in the guest must listen on the guest's loopback or on all addresses. One that listens only on the guest's NIC address is not reached.
- The helper owns the guest's console while forwards are in use and shares it with every other command, so `exec`, `cp` and a forwarded connection work at the same time. It lets go of the console 20 seconds after the last request ends, ends when the guest stops or is deleted (`down`, `reap` or a poweroff inside the guest), and `up` on a running guest starts it again if the host rebooted or it was killed.
- The guest image's agent must be recent enough to carry tunnels. An older image fails `up` with a message to rebuild it, and the guest is stopped.
- The host port must be free: a port another process holds fails `up` and names it. A `branch` of the guest gets no forwards, as on the other drivers.
- It needs a Linux or macOS backroom host (a helper process and a unix socket). On a Windows host a `ports` entry returns `not_supported`, and `doctor --config` says so before `up`. The socket lives in the guest's record directory, or, when that path is too long for a unix socket, in a private per-user directory (`bkc-<uid>`, mode 0700) under the temp directory. backroom refuses a fallback directory that another user owns or that is open to others.

Throughput is that of one UART, and every connection and command shares it. Under KVM a forwarded connection ran about as fast as `cp` on a libvirt guest, which has the same serial port. On a busy Ubuntu host that is itself a VM, that was 4 KB/s into the guest and 10 KB/s out. Under software emulation on a Mac, where a byte costs no exit from the guest, it was about 150 KB/s in each direction. Proxmox itself is not measured. A forward suits a debugger, a database client or an HTTP service with small responses, not bulk transfer. Opening a connection costs one round trip through the guest agent over the helper's console, a fraction of a second at most. Bytes are carried as JSON frames, so they cost about a third more on the wire than they carry. Each connection may have at most 256 KiB unacknowledged in each direction, so a slow reader slows its own tunnel and does not stall the others, and a UDP datagram is at most 32 KiB. A Windows guest takes much less at a time, see below.

### Forwarding ports to a Windows guest

A Windows guest's COM1 drops what it has no room for, without telling either side. So backroom sends a connection's data to it in 2 KB pieces, waits for the guest to confirm each one, and keeps everything that shares the console under the size of the port's buffer. What a client sends arrives complete and unchanged, or the connection fails:

- A connection that cannot be completed ends with a reset, never with an orderly end. The client gets an error such as `connection reset by peer`, and so does the service in the guest, so neither takes part of a transfer for all of it.
- When the guest or its agent restarts, connections that wait for it fail within 30 seconds. An idle one fails when it is used next.
- A UDP datagram to a Windows guest is at most about 2.7 KB. A larger one is dropped.
- The guest's half of these checks is in its agent. With an image whose agent was built before them, bytes still arrive complete, but a service in the guest can see an orderly end when its client broke off, and a connection that was open while the agent restarted can hang. Rebuild the image to get them.

## Reaping leaked guests

A killed job can leave a guest on shared hardware. Every guest has a TTL; `backroom reap --dry-run` lists the expired ones of every owner and `backroom reap` deletes them. See [reap](../cli/index.md#reap). `backroom doctor` warns when expired guests exist.

## Verify on your cluster

These run a real guest on a real node. They create a VM named `bkv-<pid>-<time>`, tagged with your owner, and remove it at the end, or on failure. Run them from a machine with this repository and a built `bin/backroom` (`make build`).

```sh
export BACKROOM_PROXMOX_URL=https://pve.example.com:8006
export BACKROOM_PROXMOX_TOKEN_ID='backroom@pve!ci'
export BACKROOM_PROXMOX_TOKEN_SECRET_FILE=$HOME/.config/backroom/pve-token
export BACKROOM_PROXMOX_NODE=pve1 BACKROOM_PROXMOX_STORAGE=local-lvm
export BACKROOM_PROXMOX_FINGERPRINT=AA:BB:CC:...
# add these two when the image has the virtio-win drivers:
# export BACKROOM_PROXMOX_WINDOWS_DISK=scsi BACKROOM_PROXMOX_WINDOWS_NIC=virtio

# windows.qcow2 is the disk from `make windows-amd64-disk`, or one you prepared, see docs/images/windows-amd64.md
make agent-windows-amd64 build
sh images/windows-amd64/make-bundle.sh windows.qcow2 win11-amd64.tar.gz       # prints sha256:<digest>
bin/backroom image import win11-amd64.tar.gz win11-amd64:1 --digest sha256:<digest>
scripts/verify-remote-guest.sh -k proxmox -i win11-amd64:1 -g windows
```

The script runs `doctor --config`, `up`, `exec` (`ver`, PowerShell, exit code, stdin), `cp` both ways, `snapshot`, `restore`, `branch` and `down`, and prints PASS or FAIL for each. If your storage cannot snapshot a TPM disk, add `-s`. Read a failed `up` as follows: a timeout means Windows did not start the agent on COM1 (open the VM console in the Proxmox UI and check that the `BackroomAgent` scheduled task exists); `INACCESSIBLE_BOOT_DEVICE` on the console means the image has no driver for the disk bus, set `BACKROOM_PROXMOX_WINDOWS_DISK=sata`.

## Try it

```sh
export BACKROOM_PROXMOX_URL=https://pve.example.com:8006
export BACKROOM_PROXMOX_TOKEN_ID='backroom@pve!ci'
export BACKROOM_PROXMOX_TOKEN_SECRET_FILE=$HOME/.config/backroom/pve-token
export BACKROOM_PROXMOX_NODE=pve1 BACKROOM_PROXMOX_STORAGE=local-lvm
export BACKROOM_PROXMOX_FINGERPRINT=AA:BB:CC:...
backroom doctor --config backroom.yaml
backroom up && backroom exec web -- uname -a && backroom down
```

Screenshot and input, and the proof that they leave your machine alone (run it on your Mac or any desktop; it needs the guest to be up):

```sh
backroom screenshot web --file web.png
backroom input key web ctrl+alt+delete
backroom input type web 'hello'
backroom input move web 100 100 && backroom input click web 100 100
scripts/verify-no-host-focus.sh web   # PASS: host focus and pointer unchanged
```

### Verify the whole backend with one script

`scripts/verify-proxmox.sh` runs the real CLI against your node and prints PASS or FAIL for each step: `doctor`, `up`, `ls`, `exec` (output, exit code, stdin), `cp` both ways, `snapshot create` and `ls`, `branch` and `up` of the branch, `restore`, `pause`, `pause --save` and `resume`, and `down`. Pause and resume are not supported on a remote host, so those three steps pass when they are refused with `not_supported` and the guest keeps answering. A failed step prints the command's own output, which carries the raw Proxmox error. It uses a throwaway `BACKROOM_HOME` and the owner label `ver-<pid>`, never prints the token, and deletes every guest it made, also on failure or Ctrl-C.

With the settings of [Try it](#try-it) exported, from a checkout of this repository:

```sh
make build linux-amd64-disk-image
scripts/verify-proxmox.sh -b bin/backroom -B bin/linux-amd64-disk-image.tar.gz
```

Pass `-i name:tag` instead of `-B` for an image you already imported, and `-S` to skip snapshot, branch and restore when your storage cannot snapshot. If it is killed, `bin/backroom reap --dry-run --owner ver-<pid> --all` lists what is left, and the same command without `--dry-run` removes it.

### Verify the amd64 disk image on your cluster

With the settings above exported, from a checkout of this repository:

```sh
make build linux-amd64-disk-image
sh images/linux-amd64-disk/verify-remote.sh proxmox bin/linux-amd64-disk-image.tar.gz
```

The script imports the bundle into a throwaway `BACKROOM_HOME`, runs `doctor`, uploads the disk to the import storage (about 4 GiB the first time), boots a guest, checks `exec`, stdin, `cp`, the root device, that the kernel console is off `ttyS0`, that the root grew to the VM's disk, and snapshot, restore and branch, and deletes everything it made. It prints `PASS` per step and `all checks passed`, or `FAILED` with the owner label to search for leaks: `backroom reap --dry-run --owner <owner> --all`. A guest that boots but never answers means the agent did not reach `ttyS0`; open the VM's console in the web UI to read what the guest printed.

When `up` waits out the boot timeout without the agent answering, the error carries what Proxmox knows: the VM's config as `qm config` shows it (secret-looking options left out), its state, the last 20 lines of the log of the latest console relay task, and the path of a PNG screenshot of the guest's display, saved in `BACKROOM_DIAG_DIR` (default the guest's record directory). The screenshot shows whether the guest booted at all, stopped in the firmware or the bootloader, or sits at a login prompt. Set `BACKROOM_KEEP_FAILED=1` to leave such a guest running instead of stopping it. `scripts/verify-proxmox.sh -k` does that for you, keeps its logs and screenshots in `-l <dir>`, and prints the guest's name and the command that removes it, `backroom reap --owner <owner> --all`.

To check the API calls, the serial relay and the display without an image, run the live test, which boots a 512-byte boot sector that echoes the serial port and checks a screenshot and input:

```sh
BACKROOM_E2E_REMOTE=proxmox go test -run TestLiveHost -v ./internal/remote/
```

The test removes its guests by vmid when it ends, and fails if one stays. If a run was killed, remove what it left on the node (the test names its guests `bk-live-<number>` and `bk-live-<number>-c`):

```sh
qm list | grep bk-live
qm stop <vmid> --skiplock 1; qm destroy <vmid> --purge 1 --destroy-unreferenced-disks 1
```

or from your machine, which deletes by vmid whatever has passed its TTL (the test's guests live for an hour): `backroom reap --dry-run --owner live-test`, then `backroom reap --owner live-test --all` to remove them before then.

### The serial relay does not answer

Run the same test, or any command that reaches the guest, with `BACKROOM_REMOTE_DEBUG=1` and paste the lines that start with `backroom remote debug:`. They show each step of the relay and the first few frames each way, and never the ticket or the token secret:

```text
backroom remote debug: termproxy of "web" (vmid 101): user="root@pam!backroom" port=5900 ticket=<hidden, 74 bytes> upid=UPID:pve:...
backroom remote debug: websocket upgrade of /nodes/pve/qemu/101/vncwebsocket?port=5900&vncticket=<hidden>: HTTP 101, subprotocol "binary"
backroom remote debug: sending login line <user>:<ticket>\n with user="root@pam!backroom" ticket=<hidden, 74 bytes> (93 bytes in all)
backroom remote debug: relay answered the login with 2 bytes "OK"
backroom remote debug: dropped the console banner "starting serial terminal on interface serial0"
```

- Nothing after the login line, or `read ended: ... EOF`: the node's `termproxy` refused the ticket or `qm terminal` could not start. The error then carries the last lines of the node's task log of that termproxy (also in the task list, as "VM/CT `<vmid>` - Console"). The VM must be running, `serial0` must be `socket`, and the token needs `VM.Console` on `/vms/<vmid>`.
- A `101` in `/var/log/pveproxy/access.log` only says pveproxy accepted the websocket; it answers before termproxy has read anything.
- The relay opens one connection at a time to the serial socket. A second client (the web console's xterm.js, another `backroom` command, `qm terminal`) holds the first back until it leaves.
- If the login and the banner are fine and the guest still does not answer, the guest is not listening on its first serial port: boot it and read what it prints on the VM's console in the web UI.

## Known limits

- `cp` and forwarded ports are slow under KVM: on a libvirt host, `cp` ran at about 10 KB/s into an amd64 Linux guest and 17 KB/s out, so a few MB take minutes.
- A Windows guest's COM1 loses a request over about 4 KB. backroom sends files to it in 2 KB pieces and waits for the guest to confirm each one, so `cp` and `mode: copy` mounts deliver files of any size, slowly: 0.4 to 1.8 KB/s, measured on libvirt and not on Proxmox. Put large data in the image, or fetch it from inside the guest.
- `exec` on a Windows guest refuses a request over about 3.8 KB (the command, its arguments and its environment together) with an error that names the limit. Put a long script in a file and `cp` it in.
- A forwarded port is slow with a Windows guest too: 0.5 to 3 KB/s, measured on libvirt and not on Proxmox. See [forwarding ports to a Windows guest](#forwarding-ports-to-a-windows-guest).
