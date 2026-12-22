---
title: Remote libvirt host
order: 6
---

# Remote libvirt host

The `libvirt` backend runs guests on a libvirt host (QEMU/KVM) that you reach over the network, so CI and agents can share lab capacity. One `backroom.yaml` selects it with `backend: libvirt`. Everything else about the definition is the same.

## Requirements

- `virsh` on the machine that runs backroom (`brew install libvirt` on macOS, `libvirt-clients` on Debian and Ubuntu, `libvirt-client` on Fedora). backroom shells out to it, so `qemu+ssh` and `qemu+tls` work as they do for `virsh`.
- A libvirt URI you can reach without a prompt: an ssh key for `qemu+ssh://user@host/system`, or client certificates for `qemu+tls://host/system?pkipath=/path`. A URI with a password in it is refused.
- On the host: a running `libvirtd` with the QEMU driver, a storage pool (default `default`, a directory pool is fine) with room for the image and the guests, and a network (default `default`).
- A bootable disk image bundle (`disk_format` qcow2 or raw): amd64 Linux whose guest runs the backroom agent on its first serial port (`ttyS0`; `make linux-amd64-disk-image` builds one, see [Bootable amd64 Linux disk image](../images/linux-amd64-disk.md)), [Windows 11 amd64](#windows-guests), or [arm64 Linux](#arm64-guests). A kernel-only bundle such as `minimal` (a kernel and initramfs, no disk) runs too, see [Kernel-only images](#kernel-only-images).
- A Linux or macOS backroom host. The guest agent channel runs through a helper process and a unix socket, which Windows does not provide. On Windows `doctor --config` reports the backend as not ready, and `up` fails when it dials the guest agent; from Windows use `backend: proxmox` (see [Proxmox VE](proxmox.md)).
- For Windows guests, `swtpm` and `swtpm-tools` and UEFI firmware (`edk2-ovmf`) on the libvirt host; for arm64 guests, `qemu-system-aarch64` and `edk2-aarch64` (Debian: `qemu-efi-aarch64`).

## Settings

All settings come from the environment, or from the `libvirt:` section of a YAML credentials file named by `BACKROOM_REMOTE_CREDENTIALS` (mode 0600; backroom refuses a file other users can read). They are never written to `backroom.yaml`, the local record or an error message. Without `BACKROOM_LIBVIRT_URI` the backend is not offered at all.

| Variable | File key | Meaning |
| --- | --- | --- |
| `BACKROOM_LIBVIRT_URI` | `uri` | libvirt connection URI, required |
| `BACKROOM_LIBVIRT_POOL` | `pool` | storage pool for the image and disks, default `default` |
| `BACKROOM_LIBVIRT_NETWORK` | `network` | libvirt network for guests, default `default`; `user` gives user-mode networking, which a `qemu:///session` connection needs |
| `BACKROOM_LIBVIRT_DOMAIN_TYPE` | `domain_type` | `kvm` (default), `hvf` or `qemu` (software emulation, slow); a guest of another architecture than the host always uses `qemu` |
| `BACKROOM_LIBVIRT_WINDOWS_DISK` | `windows_disk` | boot disk bus of a Windows guest: `sata` (default, needs no driver) or `virtio` (needs the virtio-win driver in the image) |
| `BACKROOM_LIBVIRT_WINDOWS_NIC` | `windows_nic` | network card of a Windows guest: `e1000e` (default, needs no driver) or `virtio` (needs NetKVM) |
| `BACKROOM_REMOTE_TTL` | | lifetime of a guest before `reap` may delete it, default `8h`, `0` for never |
| `BACKROOM_REMOTE_OWNER` | | owner label, default the user name; create, list and per-guest commands need it when no user name is set, as in most CI containers; reap and doctor do not |

```yaml
# $BACKROOM_REMOTE_CREDENTIALS (chmod 600)
libvirt:
  uri: qemu+ssh://backroom@kvm.example.com/system
  pool: backroom
```

## How it works

- `up` uploads the image's base disk into the pool once (a volume named after its digest, so the next `up` from the same image uploads nothing; parallel `up` runs on one image take a `<volume>.lock` marker volume in the pool, wait up to 15 minutes for it, and if a killed run left it behind, the error names the `virsh vol-delete` that clears it), creates a qcow2 volume for the guest backed by it, sized `resources.disk`, and defines a domain `backroom-<name>` (shorter for a [Windows guest](#windows-guests) with a long name) with virtio disk and network, a serial port, a VGA display with VNC on the host's loopback, and a USB keyboard and tablet.
- The guest agent protocol runs on the guest's first serial port (`ttyS0`, COM1 on Windows, `ttyAMA0` on arm64), carried by `virsh console`. That is a UART, so `exec` streams, takes stdin and a terminal, and `cp` works, with a UART's throughput: on an Ubuntu KVM host the runbook measured about 10 KB/s into an amd64 Linux guest and 17 KB/s out, so a 2 MB file takes about 3.5 minutes in and 2 minutes out. The rate depends on the host, because every byte costs at least one exit from the guest to QEMU. Each request runs one `virsh` process. A whole `cp` into a Windows guest runs one, and every command shares one while the guest has [forwarded ports](#forwarding-ports).
- Each guest carries a label in its description with the owner, expiry and guest OS. `ls`, `status`, `exec` and the other commands see only the guests of your owner. See [reaping leaked guests](#reaping-leaked-guests).
- The guest disk is never smaller than the image's disk. If you leave `resources.disk` out, the guest gets 20 GiB or the size of the image's disk, whichever is bigger, so a Windows image with a 64 GiB disk needs no `resources.disk`. `up` and `doctor --config` refuse a `resources.disk` smaller than the image's disk, because libvirt would cut the end of the image's disk without a warning. A VM that an earlier version made keeps its disk; run `down` and then `up` to make it again.
- `snapshot`, `restore` and `branch` use libvirt internal qcow2 snapshots and `vol-clone`. The guest must be stopped. A branch is a full copy of the disk, not copy-on-write.
- A guest that boots UEFI (Windows and arm64) has a UEFI variable file, which libvirt keeps on the host beside the domain. A branch gets a file of its own, filled from the firmware's template when it first starts, so it does not inherit the source's firmware settings, such as boot entries. backroom images boot without them. `down` of a branch never deletes its source's file, also for a branch an older backroom made, which shared its source's file. `down` of the source of such a branch still deletes the shared file, and libvirt gives the branch a new one from the template at its next start.
- `screenshot` uses `virsh screenshot` and `input` sends QMP `input-send-event` through `virsh qemu-monitor-command`, so nothing touches the host's screen, focus or pointer.
- `down` powers the guest off and deletes it and its volume; with `stop_timeout` set it asks the guest to shut down first.
- `mounts` with `mode: copy` and `provision` work, over the agent. `network.mode: none` removes the network device.

## Kernel-only images

A bundle with a kernel and initramfs and no disk, such as `images/minimal`, boots here. The hypervisor cannot see a file on your machine, so `up` uploads the kernel and the initramfs into the storage pool as volumes (`backroom-<digest>.kernel` and `.initrd`, once per content, like the disk) and defines the guest with `<kernel>`, `<initrd>` and `<cmdline>` pointing at them. The command line is the manifest's. The guest also gets an empty qcow2 disk of `resources.disk`, as it does on the local `qemu` driver, so `snapshot`, `restore` and `branch` work; a guest that never uses the disk (as `minimal` does not) keeps nothing across them. Deleting a guest leaves the shared kernel and initramfs volumes for the next one.

The kernel command line must keep the console off the first serial port, which carries the agent protocol: use `console=tty0`. `up` and `doctor --config` refuse `console=ttyS0`. A bundle that has both a kernel and a disk boots its disk and ignores the kernel on libvirt, as on Proxmox.

The [Proxmox backend](proxmox.md#kernel-only-images) cannot do this, and says why.

## What is not supported

`mounts` with `mode: share` returns a `not_supported` error at `up` (exit code 1): a remote guest has no shared directory with your machine. Use `mode: copy`. `display.width` and `display.height`, and `display.scale: 2`, return the same error: backroom sets no screen size, so the guest's firmware and display driver pick it. `ports` returns it on a Windows backroom host only; see [forwarding ports](#forwarding-ports).

## Windows guests

A bundle with `"os": "windows"` and `"arch": "amd64"` boots as a Windows 11 guest. See [Windows 11 amd64](../images/windows-amd64.md) for the image. The domain `up` defines has:

- UEFI through libvirt's firmware autoselection (`<os firmware='efi'>`, Secure Boot off), a `q35` machine, and a virtual TPM 2.0 emulated by `swtpm` (`<tpm model='tpm-crb'>`).
- A SATA boot disk and an e1000e network card by default, or virtio with `BACKROOM_LIBVIRT_WINDOWS_DISK=virtio` and `BACKROOM_LIBVIRT_WINDOWS_NIC=virtio`. A UTC clock (`offset='utc'`, see [Guest clock](../images/windows-amd64.md#guest-clock)) and, under KVM, the Hyper-V enlightenments. A guest that an earlier version of backroom defined keeps the host's local time as its clock, which puts it off by the host's UTC offset; `down` and `up` define it again.
- The first serial port, which Windows sees as COM1. The agent listens there and backroom reaches it with `virsh console`, as for a Linux guest's `ttyS0`.

Known limit: `cp` is slow (see [Known limits](#known-limits)). The by-hand Windows check is in the [verification runbook](../images/verification-runbook.md#libvirt-commands).

- A name longer than 18 characters gets a shorter domain name: the first 7 characters of the name, a dot and a 10-character hash, such as `backroom-bkv-211.a611633757` for `bkv-2114955-1797285075`. The TPM's certificate has room for no more. backroom commands take the full name as always. Only `virsh` and other libvirt tools show the short one, and `virsh desc <domain>` prints the full name after `bk-name-`.
- `down` also deletes the guest's TPM state (`virsh undefine --tpm`; on a libvirt too old to know that flag, backroom retries without it and the TPM state is left to libvirt). A `branch` is a new domain with a new, empty TPM and its own UEFI variable file: it does not inherit the source's TPM keys or firmware settings, which backroom guests do not rely on.
- `up` waits 10 minutes by default for a Windows guest to boot; change it with `BACKROOM_BOOT_TIMEOUT`.
- `snapshot` of a Windows guest uses libvirt internal snapshots. Whether libvirt accepts one for a domain with a TPM depends on its version; if it refuses, the error is shown as libvirt printed it.
- `backroom doctor --config backroom.yaml` asks `virsh domcapabilities` whether the host has the UEFI firmware and the TPM emulator and says what to install.

## arm64 guests

A bundle with `"arch": "arm64"` boots on the `virt` machine with UEFI (`edk2-aarch64`), virtio disk, network, GPU and input, and a PL011 serial port. The agent runs on that serial port (`/dev/ttyAMA0`), carried by `virsh console`, as on amd64. The host picks the speed:

- On an arm64 host, with `kvm` (Linux) or `hvf` (Apple silicon) as the domain type, the guest runs natively.
- On any other host, backroom uses software emulation (`qemu`), which works but is slow: expect minutes to boot and a UART's throughput for `cp`.

The disk-backed Debian image (`make linux-arm64-disk-image`, see [Disk-backed arm64 Linux](../images/linux-arm64-disk.md)) starts its agent on the serial port when the host offers no virtio port or socket, so the same bundle runs on `vz`, `qemu` and `libvirt`. The initramfs-only `linux-arm64` image does not answer here: its agent does not serve on the serial port, so `up` times out. A `windows` arm64 image is refused on libvirt with `not_supported`: the arm64 `virt` machine has no SATA controller for the Windows boot disk, and the agent's virtio-serial port is not reachable through `virsh console`. Issue 114 tracks it.

## Forwarding ports

A `ports` entry works on this backend. A remote guest has no address on this machine's loopback, so backroom carries each connection through the same serial channel as `exec`: `up` starts a small helper process (`backroom __remotechan`, hidden) that binds the host side on `127.0.0.1`, and every connection to it is a tunnel that the guest agent ends at `127.0.0.1:<guest port>` inside the guest. TCP and UDP both work, and `host: 8000-8010` ranges expand as everywhere else.

- The service in the guest must listen on the guest's loopback or on all addresses. One that listens only on the guest's NIC address is not reached.
- The helper owns the guest's console while forwards are in use and shares it with every other command, so `exec`, `cp` and a forwarded connection work at the same time. It lets go of the console 20 seconds after the last request ends, ends when the guest stops or is deleted (`down`, `reap` or a poweroff inside the guest), and `up` on a running guest starts it again if the host rebooted or it was killed.
- The guest image's agent must be recent enough to carry tunnels. An older image fails `up` with a message to rebuild it, and the guest is stopped.
- The host port must be free: a port another process holds fails `up` and names it. A `branch` of the guest gets no forwards, as on the other drivers.
- It needs a Linux or macOS backroom host (a helper process and a unix socket). On a Windows host the whole backend is refused (see Requirements). The socket lives in the guest's record directory, or, when that path is too long for a unix socket, in a private per-user directory (`bkc-<uid>`, mode 0700) under the temp directory. backroom refuses a fallback directory that another user owns or that is open to others.

Throughput is that of one UART, and every connection and command shares it. Under KVM a forwarded connection ran about as fast as `cp`. On a busy Ubuntu host that is itself a VM, that was 4 KB/s into the guest and 10 KB/s out. Under software emulation on a Mac, where a byte costs no exit from the guest, it was about 150 KB/s in each direction. A forward suits a debugger, a database client or an HTTP service with small responses, not bulk transfer. Opening a connection costs one round trip through the guest agent over the helper's console, a fraction of a second at most. Bytes are carried as JSON frames, so they cost about a third more on the wire than they carry. Each connection may have at most 256 KiB unacknowledged in each direction, so a slow reader slows its own tunnel and does not stall the others, and a UDP datagram is at most 32 KiB. A Windows guest takes much less at a time, see below.

### Forwarding ports to a Windows guest

A Windows guest's COM1 drops what it has no room for, without telling either side. So backroom sends a connection's data to it in 2 KB pieces, waits for the guest to confirm each one, and keeps everything that shares the console under the size of the port's buffer. What a client sends arrives complete and unchanged, or the connection fails:

- A connection that cannot be completed ends with a reset, never with an orderly end. The client gets an error such as `connection reset by peer`, and so does the service in the guest, so neither takes part of a transfer for all of it.
- When the guest or its agent restarts, connections that wait for it fail within 30 seconds. An idle one fails when it is used next.
- A UDP datagram to a Windows guest is at most about 2.7 KB. A larger one is dropped.
- The guest's half of these checks is in its agent. With an image whose agent was built before them, bytes still arrive complete, but a service in the guest can see an orderly end when its client broke off, and a connection that was open while the agent restarted can hang. Rebuild the image to get them.

## Reaping leaked guests

A killed job can leave a guest on shared hardware. Every guest has a TTL; `backroom reap --dry-run` lists the expired ones of every owner and `backroom reap` deletes them. See [reap](../cli/index.md#reap). `backroom doctor` warns when expired guests exist.

## Verify on your host

```sh
export BACKROOM_LIBVIRT_URI=qemu+ssh://backroom@kvm.example.com/system
make build
bin/backroom doctor --config backroom.yaml          # for a definition that names the image
scripts/verify-remote-guest.sh -k libvirt -i win11-amd64:1 -g windows   # a Windows 11 amd64 image
scripts/verify-remote-guest.sh -k libvirt -i debian-arm64:1 -g linux      # an arm64 Linux image
```

On a Mac with libvirt (`brew install libvirt`) and a user session, add `BACKROOM_LIBVIRT_URI=qemu:///session BACKROOM_LIBVIRT_NETWORK=user BACKROOM_LIBVIRT_DOMAIN_TYPE=hvf` to run an arm64 guest natively on Apple silicon.

## Try it

```sh
export BACKROOM_LIBVIRT_URI=qemu+ssh://backroom@kvm.example.com/system
backroom doctor --config backroom.yaml
backroom up && backroom exec web -- uname -a && backroom down
```

### Verify the images on a libvirt host

With the settings above exported, from a checkout of this repository, the kernel-only `minimal` image and then the disk image:

```sh
make build linux-amd64-disk-image
sh images/minimal/build.sh minimal.tar.gz        # Ubuntu amd64 host; on Debian set KERNEL and KMODULES, see docs/images
sh images/linux-amd64-disk/verify-remote.sh libvirt minimal.tar.gz kernel
sh images/linux-amd64-disk/verify-remote.sh libvirt bin/linux-amd64-disk-image.tar.gz
```

Each run imports the bundle into a throwaway `BACKROOM_HOME`, runs `doctor`, uploads to the pool, boots a guest and checks `exec`, stdin and `cp`; the disk image run also checks the root device, the console, the root growth, and snapshot, restore and branch. Everything it creates is deleted again. On a laptop with `qemu:///session`, add `BACKROOM_LIBVIRT_NETWORK=user BACKROOM_LIBVIRT_DOMAIN_TYPE=qemu` (software emulation, so the disk image takes minutes to boot).

To check the control plane and the serial relay without an image, run the live test, which boots a 512-byte boot sector that echoes the serial port:

```sh
BACKROOM_E2E_REMOTE=libvirt go test -run TestLiveHost -v ./internal/remote/
```

## Known limits

- `cp` and forwarded ports are slow under KVM: `cp` runs at about 10 KB/s into an amd64 Linux guest and 17 KB/s out, so a few MB take minutes.
- A Windows guest's COM1 loses a request over about 4 KB. backroom sends files to it in 2 KB pieces and waits for the guest to confirm each one, so `cp` and `mode: copy` mounts deliver files of any size, slowly: 0.4 to 1.8 KB/s, measured on a busy KVM host, so 1 MB took 13 minutes. Put large data in the image, or fetch it from inside the guest.
- `exec` on a Windows guest refuses a request over about 3.8 KB (the command, its arguments and its environment together) with an error that names the limit. Put a long script in a file and `cp` it in.
- A forwarded port is slow with a Windows guest too: 0.5 to 3 KB/s, measured on a busy KVM host, so 60,000 bytes took 20 seconds to 2 minutes. See [forwarding ports to a Windows guest](#forwarding-ports-to-a-windows-guest).
