#!/usr/bin/env bash
# Runs in the container: boots the machine, sets the product up in it and runs
# the measurement there.
set -euo pipefail
product=$1
base=/cache/debian-13-generic-amd64.qcow2
url=https://cloud.debian.org/images/cloud/trixie/latest

say() { echo "== $(date -u +%H:%M:%S) $*"; }

if [ ! -f "$base" ]; then
  say "download the Debian 13 cloud image"
  curl -fsSL -o "$base.part" "$url/${base##*/}"
  want=$(curl -fsSL "$url/SHA512SUMS" | awk -v f="${base##*/}" '$2 == f {print $1}')
  echo "$want  $base.part" | sha512sum -c --quiet
  mv "$base.part" "$base"
fi

cd /work
ssh-keygen -q -t ed25519 -N '' -f key
cat >user-data <<CLOUD
#cloud-config
hostname: clockhost
manage_etc_hosts: false
disable_root: false
users:
  - name: root
    ssh_authorized_keys: ["$(cat key.pub)"]
CLOUD
printf 'instance-id: clockhost\nlocal-hostname: clockhost\n' >meta-data
genisoimage -quiet -output seed.iso -volid cidata -joliet -rock user-data meta-data
qemu-img create -q -f qcow2 -F qcow2 -b "$base" disk.qcow2 200G

# 5888 MiB leaves QEMU itself room under the container's 6 GiB.
qemu-system-x86_64 -daemonize -pidfile qemu.pid -display none -serial file:/work/console.log \
  -machine q35,accel=kvm -cpu host -smp 8 -m 5888 \
  -drive file=disk.qcow2,if=virtio,discard=unmap \
  -drive file=seed.iso,if=virtio,format=raw,readonly=on \
  -virtfs local,path=/image,mount_tag=image,security_model=none,readonly=on \
  -netdev user,id=n0,hostfwd=tcp:127.0.0.1:2222-:22 -device virtio-net-pci,netdev=n0

opts=(-i key -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ConnectTimeout=5 -o ServerAliveInterval=30)
vm() { ssh "${opts[@]}" -p 2222 root@127.0.0.1 "$@"; }

wait_ssh() {
  for _ in $(seq 120); do
    vm true 2>/dev/null && return
    sleep 5
  done
  echo "the machine did not answer over ssh; console:" >&2
  tail -40 console.log >&2
  exit 1
}
reboot_vm() {
  local before
  before=$(vm cat /proc/sys/kernel/random/boot_id)
  vm systemctl reboot || true
  for _ in $(seq 120); do
    sleep 5
    [ "$(vm cat /proc/sys/kernel/random/boot_id 2>/dev/null || echo "$before")" != "$before" ] && return
  done
  echo "the machine did not come back from its reboot; console:" >&2
  tail -40 console.log >&2
  exit 1
}

say "boot the machine"
wait_ssh
vm cloud-init status --wait >/dev/null || true
vm 'mkdir -p /opt/clock /mnt/image'
scp "${opts[@]}" -q -P 2222 backroom /scripts/guest/*.sh root@127.0.0.1:/opt/clock/
[ ! -f vmware.bundle ] || scp "${opts[@]}" -q -P 2222 vmware.bundle root@127.0.0.1:/opt/clock/

say "prepare $product"
vm "bash /opt/clock/$product.sh prepare"
reboot_vm
say "install $product"
vm "mount -t 9p -o trans=virtio,version=9p2000.L,ro,msize=1048576 image /mnt/image && bash /opt/clock/$product.sh install"
say "measure"
vm "ZONES='$ZONES' bash /opt/clock/measure.sh $product"
say "done"
