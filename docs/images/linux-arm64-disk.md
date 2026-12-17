---
title: Disk-backed arm64 Linux with a desktop
order: 4
---

# Disk-backed arm64 Linux with a desktop

`make linux-arm64-disk-image` builds an arm64 Debian guest that boots from a raw disk through UEFI and runs systemd, the backroom guest agent and a small X11 display stack. Unlike the [minimal initramfs image](../backends/linux-on-macos.md#build-and-import-a-minimal-image), its root filesystem is a real disk, so what a guest writes survives `snapshot`, `restore` and `branch`, and a graphical program renders and shows up in `backroom screenshot`.

It runs on `vz` (the default on an Apple silicon Mac), `qemu` (`backend: qemu`, with `hvf` on a Mac or `kvm` on an arm64 Linux host) and `libvirt`.

## Build and import

You need Go and Docker running `linux/arm64` containers (Docker Desktop on Apple silicon, or Docker on an arm64 Linux host). The disk is assembled inside a Debian container, so the host needs no root, loop devices or e2fsprogs.

```sh
make linux-arm64-disk-image                                        # writes bin/linux-arm64-disk-image.tar.gz
bin/backroom image import bin/linux-arm64-disk-image.tar.gz linuxdisk:arm64
```

The build takes a few minutes and prints the archive's `sha256:` digest. Packages come from a pinned `snapshot.debian.org` date, so a rebuild installs the same package versions. The archive is about 300 MB and expands to a 3 GiB sparse disk; it stays out of git. Override the build with environment variables: `DEBIAN_MIRROR`, `DEBIAN_SUITE`, `DISK_SIZE`, `AGENT` and `BASE_IMAGE` (see the header of `images/linux-arm64-disk/build.sh`).

## What is in it

- A GPT disk: a 64 MiB EFI system partition with a standalone GRUB at the removable-media path, and an ext4 root labelled `root`. No UEFI variables are needed, so the bundle sets no `uefi_vars`.
- Debian with the current arm64 kernel, systemd, DHCP through `systemd-networkd`, `curl`, `sudo` and an unprivileged `builder` account (uid 1000, passwordless `sudo`). `root` has no password and nothing logs in on the console.
- The guest agent. A launcher picks the channel the driver gives it: the virtio-serial port `org.backroom.agent.0` under `qemu`, else virtio socket port 1024 under `vz`, else the PL011 serial port `/dev/ttyAMA0` under `libvirt` (reached with `virsh console`; the image masks the login prompt on it). The root file system is grown to a larger `resources.disk` on first boot and flushed to disk at once, because the file system has no journal.
- Xorg on the virtual GPU as display `:0`, started at boot with a `builder` session: a flat blue background and an `xterm`. `x11-apps` (`xcalc`, `xclock`, `xeyes`) and `xdotool` are installed. Any local user may connect to the display, and it does not listen on TCP.
- On first boot the guest grows its root partition and filesystem to the VM's disk, so `resources.disk` larger than 3 GiB gives you the space.

## Use it

```yaml
version: 1
name: dk1
image: {name: linuxdisk, tag: arm64}
resources: {cpus: 2, memory: 2GiB, disk: 6GiB}
```

```sh
backroom up --wait
backroom exec dk1 -- sh -c 'runuser -u builder -- env DISPLAY=:0 nohup xcalc >/tmp/app.log 2>&1 &'
backroom screenshot dk1 --file shot.png     # the xcalc window on the blue desktop
backroom exec dk1 -- sh -c 'echo before > /root/state.txt; sync'
backroom snapshot create --stop ready dk1
backroom branch --stop dk1-b dk1
backroom up dk1-b
backroom exec dk1-b -- cat /root/state.txt  # before
```

Use `backroom input move` before `backroom input click` when you drive a program on the display: a click that also has to move the pointer can land before the program has seen the pointer enter its window, so the program ignores it.

## Limits

- arm64 only. The amd64 disk image (linux-amd64-disk.md) has no desktop.
- The display is 1280 by 800 under `vz` by default; `display.width` and `display.height` set another size. There is no window manager, so windows have no title bars and cannot be moved with the pointer.
- `snapshot create --stop` powers the guest off without a clean shutdown, like pulling the plug. `sync` first when what you wrote must reach the disk.
- The root account has an empty password and `builder` can `sudo` without one. The image is for throwaway guests on your own machine, not for a network.
