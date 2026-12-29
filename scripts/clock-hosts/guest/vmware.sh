#!/usr/bin/env bash
# Sets VMware Workstation up inside the machine and imports the Windows image.
# Running it accepts VMware's licence (--eulas-agreed).
set -euo pipefail
export DEBIAN_FRONTEND=noninteractive
case $1 in
  prepare)
    printf 'blacklist %s\n' kvm kvm_amd kvm_intel >/etc/modprobe.d/no-kvm.conf
    apt-get update -q
    apt-get full-upgrade -yq
    ;;
  install)
    apt-get update -q
    apt-get install -yq "linux-headers-$(uname -r)" build-essential qemu-utils libaio1t64 libx11-6 libxext6 libxi6 libxinerama1 libxcursor1 libxtst6
    sh /opt/clock/vmware.bundle --console --required --eulas-agreed
    vmware-modconfig --console --install-all
    vmrun -T ws list
    # shellcheck source=common.sh
    . /opt/clock/common.sh
    import_image vmdk
    # backroom turns serial0.tryNoRxLoss on, under which VMware keeps the unread
    # bytes of an early connection, never sees that client leave and refuses
    # every later one. measure.sh runs vmrun through this, which turns it off
    # before the machine starts.
    cat >/opt/clock/vmrun <<'SHIM'
#!/bin/sh
for a; do
  case $a in *.vmx) sed -i 's/^serial0.tryNoRxLoss = "TRUE"/serial0.tryNoRxLoss = "FALSE"/' "$a" ;; esac
done
exec /usr/bin/vmrun "$@"
SHIM
    chmod +x /opt/clock/vmrun
    ;;
esac
