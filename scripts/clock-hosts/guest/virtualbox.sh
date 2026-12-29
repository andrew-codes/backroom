#!/usr/bin/env bash
# Sets VirtualBox up inside the machine and imports the Windows image.
set -euo pipefail
export DEBIAN_FRONTEND=noninteractive
case $1 in
  prepare)
    # VirtualBox cannot start a VM while KVM holds the CPU's virtualization.
    printf 'blacklist %s\n' kvm kvm_amd kvm_intel >/etc/modprobe.d/no-kvm.conf
    apt-get update -q
    apt-get full-upgrade -yq
    ;;
  install)
    apt-get update -q
    apt-get install -yq "linux-headers-$(uname -r)" curl gnupg qemu-utils
    curl -fsSL https://www.virtualbox.org/download/oracle_vbox_2016.asc | gpg --dearmor -o /usr/share/keyrings/oracle-vbox.gpg
    echo "deb [signed-by=/usr/share/keyrings/oracle-vbox.gpg] https://download.virtualbox.org/virtualbox/debian trixie contrib" >/etc/apt/sources.list.d/virtualbox.list
    apt-get update -q
    apt-get install -yq virtualbox-7.2
    test -e /dev/vboxdrv
    VBoxManage --version
    # shellcheck source=common.sh
    . /opt/clock/common.sh
    import_image vdi
    ;;
esac
