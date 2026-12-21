#!/bin/sh
# Runs inside the Debian amd64 container started by build.sh. Builds the root
# filesystem with debootstrap, packs it into an ext4 image with mke2fs -d and a
# FAT EFI system partition with mtools, assembles a GPT disk that boots through
# BIOS and UEFI, and writes the bundle to /out/bundle.tar.gz. Inputs: /in (agent
# binary, files/), env DEBIAN_MIRROR, DEBIAN_SUITE and DISK_SIZE.
set -eu
export LC_ALL=C DEBIAN_FRONTEND=noninteractive

mirror=$DEBIAN_MIRROR
suite=$DEBIAN_SUITE
# A fixed clock and fixed identifiers keep the disk layout stable between builds.
export SOURCE_DATE_EPOCH=1767225600 E2FSPROGS_FAKE_TIME=1767225600
root_uuid=6c1f6f3a-8a3b-4b0e-9d52-5f2f0a1b7c02
disk_guid=0d2b1c9e-4f6a-4b8a-9c11-2e6d5b7a3f11
bios_guid=5e1d2c3b-7a49-4d0e-b6f1-3c9a8e2d4b01
esp_guid=3b6f1a42-91c7-4c2e-8d0f-7a5b2c9e1d22
root_part_guid=9a4e7c13-2b58-4f3d-a6e0-1c8d4b5f7e33

apt-get update -qq
apt-get install -y -qq --no-install-recommends ca-certificates debootstrap e2fsprogs dosfstools mtools gdisk \
	grub-pc-bin grub-efi-amd64-bin grub-common xz-utils tar gzip >/dev/null

rootfs=/rootfs
# The package set: a kernel and initramfs, systemd, DHCP and DNS, and the tools
# the guides use. hyperv-daemons reports the guest's address to Hyper-V, which
# ports and share mounts need; a udev rule starts its units only when a Hyper-V
# VMBus device appears, so they stay off on other hypervisors. cifs-utils adds
# mount.cifs and the other SMB client tools, and depends on python3; the agent
# mounts a share through the kernel's CIFS driver and does not need it.
# Recommends are not installed. No display stack: remote guests use the kernel
# console rather than a graphical desktop.
pkgs="linux-image-amd64,initramfs-tools,systemd-sysv,systemd-resolved,udev,dbus,kmod,iproute2,iputils-ping,ca-certificates,procps,util-linux,e2fsprogs,gdisk,mount,tar,gzip,less,nano,curl,sudo,login,passwd,hyperv-daemons,cifs-utils"
echo "debootstrap $suite from $mirror" >&2
debootstrap --variant=minbase --arch=amd64 --include="$pkgs" "$suite" "$rootfs" "$mirror" >/dev/null

echo backroom >"$rootfs/etc/hostname"
printf '127.0.0.1 localhost\n127.0.1.1 backroom\n' >"$rootfs/etc/hosts"
printf 'LABEL=root / ext4 defaults,errors=remount-ro 0 1\nLABEL=ESP /boot/efi vfat umask=0077,nofail 0 2\n' >"$rootfs/etc/fstab"
mkdir -p "$rootfs/boot/efi"
ln -sf /run/systemd/resolve/stub-resolv.conf "$rootfs/etc/resolv.conf"

# Users: root has no password (the agent runs as root; there is no login on the
# console), builder is the unprivileged account the guides and provision use.
chroot "$rootfs" sh -c 'useradd -m -u 1000 -s /bin/bash builder && passwd -d root >/dev/null && passwd -l builder >/dev/null'
printf 'builder ALL=(ALL) NOPASSWD:ALL\n' >"$rootfs/etc/sudoers.d/builder"
chmod 0440 "$rootfs/etc/sudoers.d/builder"

cp -R /in/files/. "$rootfs/"
install -m 0755 /in/backroom-agent "$rootfs/usr/local/bin/backroom-agent"
# The ACPI power button is how Proxmox and libvirt ask the guest to shut down.
mkdir -p "$rootfs/etc/modules-load.d"
printf 'button\n9pnet_virtio\n9p\n' >"$rootfs/etc/modules-load.d/backroom.conf"
chroot "$rootfs" systemctl enable backroom-agent.service backroom-growroot.service systemd-networkd.service systemd-resolved.service
chroot "$rootfs" systemctl set-default multi-user.target
# No login prompt on the agent's serial port.
chroot "$rootfs" systemctl mask serial-getty@ttyS0.service
# The initramfs must find a virtio or SCSI disk on any host.
mkdir -p "$rootfs/etc/initramfs-tools/conf.d"
echo "MODULES=most" >"$rootfs/etc/initramfs-tools/conf.d/backroom"
mount -t proc proc "$rootfs/proc"; mount -t sysfs sys "$rootfs/sys"; mount --bind /dev "$rootfs/dev"
chroot "$rootfs" update-initramfs -u -k all >/dev/null
umount "$rootfs/dev" "$rootfs/sys" "$rootfs/proc"
[ -e "$rootfs/vmlinuz" ] && [ -e "$rootfs/initrd.img" ] || { echo "kernel symlinks are missing in the root filesystem" >&2; exit 1; }

# Trim what a guest does not need, and make the tree independent of build time.
chroot "$rootfs" apt-get clean
rm -rf "$rootfs"/var/lib/apt/lists/* "$rootfs"/var/cache/apt/* "$rootfs"/usr/share/doc/* "$rootfs"/usr/share/man/* "$rootfs"/usr/share/info/* "$rootfs"/tmp/* "$rootfs"/var/log/*
: >"$rootfs/etc/machine-id"
find "$rootfs" -xdev -newermt "@$SOURCE_DATE_EPOCH" -exec touch -h -d "@$SOURCE_DATE_EPOCH" {} + 2>/dev/null || true

# The bootloader. One embedded config serves both firmware paths: it finds the
# root by label and boots the kernel Debian symlinks. The kernel console is the
# display only (console=tty0): ttyS0 carries the agent protocol and must stay
# quiet.
cat >/tmp/grub.cfg <<'GRUB'
set timeout=0
search --no-floppy --label root --set=root
linux /vmlinuz root=LABEL=root rw console=tty0 panic=-1 loglevel=4 quiet
initrd /initrd.img
boot
GRUB
mods="part_gpt part_msdos ext2 fat search search_label normal linux configfile"
# UEFI (OVMF): a standalone binary at the removable-media path, so no NVRAM entry is needed.
mkdir -p /esp/EFI/BOOT
grub-mkstandalone -O x86_64-efi -o /esp/EFI/BOOT/BOOTX64.EFI --modules="$mods" "boot/grub/grub.cfg=/tmp/grub.cfg" >/dev/null 2>&1
# BIOS (SeaBIOS): boot.img in the MBR, core.img in the bios_grub partition.
mkdir -p /biosdir
grub-mkimage -O i386-pc -o /biosdir/core.img -c /tmp/grub.cfg -p /boot/grub biosdisk $mods >/dev/null 2>&1
cp /usr/lib/grub/i386-pc/boot.img /biosdir/boot.img

# Disk layout: 1 MiB gap, 1 MiB BIOS boot partition, 64 MiB ESP, the rest root.
# Partitions are built as separate images and written into a sparse disk at
# their offsets. The root is the last partition: backroom-growroot assumes it.
size=$(numfmt --from=iec "$DISK_SIZE")
size=$((size / 1048576 * 1048576))
bios_start=2048
bios_sectors=2048
esp_start=$((bios_start + bios_sectors))
esp_sectors=$((64 * 2048))
root_start=$((esp_start + esp_sectors))
total=$((size / 512))
root_sectors=$((total - root_start - 33))
truncate -s "$size" /disk.img
sgdisk -U "$disk_guid" \
	-n "1:$bios_start:+$((bios_sectors - 1))" -t 1:EF02 -c 1:bios -u "1:$bios_guid" \
	-n "2:$esp_start:+$((esp_sectors - 1))" -t 2:EF00 -c 2:ESP -u "2:$esp_guid" \
	-n "3:$root_start:+$((root_sectors - 1))" -t 3:8300 -c 3:root -u "3:$root_part_guid" /disk.img >/dev/null

truncate -s "$((esp_sectors * 512))" /esp.img
mkfs.vfat -F 32 -n ESP -i 1A2B3C4D /esp.img >/dev/null
mcopy -s -i /esp.img /esp/EFI ::EFI
truncate -s "$((root_sectors * 512))" /root.img
mke2fs -q -t ext4 -L root -U "$root_uuid" -E root_owner=0:0,hash_seed="$root_uuid" -O ^has_journal -d "$rootfs" /root.img
dd if=/esp.img of=/disk.img bs=512 seek="$esp_start" conv=notrunc,sparse status=none
dd if=/root.img of=/disk.img bs=512 seek="$root_start" conv=notrunc,sparse status=none
# Install the BIOS boot code last: it records where core.img landed in the
# bios_grub partition. grub-bios-setup refuses a GRUB directory that is not on a
# block device (it cannot resolve an overlay or tmpfs mount), so the two files
# go on a small loop-mounted ext2 image first; the container is privileged.
echo "(hd0) /disk.img" >/tmp/device.map
truncate -s 4M /biosdir.img
mke2fs -q -t ext2 /biosdir.img
mkdir -p /mnt/biosdir
mount -o loop /biosdir.img /mnt/biosdir
cp /biosdir/core.img /biosdir/boot.img /mnt/biosdir/
/usr/lib/grub/i386-pc/grub-bios-setup -d /mnt/biosdir -m /tmp/device.map /disk.img
umount /mnt/biosdir

mkdir -p /bundle
mv /disk.img /bundle/root.img
cat >/bundle/manifest.json <<'JSON'
{
  "schema": 1,
  "arch": "amd64",
  "os": "linux",
  "disk": "root.img",
  "disk_format": "raw"
}
JSON
tar -C /bundle -cf - manifest.json root.img | gzip -9n >/out/bundle.tar.gz
