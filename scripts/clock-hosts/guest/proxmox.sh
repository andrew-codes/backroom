#!/usr/bin/env bash
# Makes the machine a one-node Proxmox VE host, as
# https://pve.proxmox.com/wiki/Install_Proxmox_VE_on_Debian_13_Trixie does, and
# imports the Windows image.
set -euo pipefail
export DEBIAN_FRONTEND=noninteractive
keyring=/usr/share/keyrings/proxmox-archive-keyring.gpg
case $1 in
  prepare)
    # Proxmox needs the node's name to resolve to its own address.
    ip=$(ip -4 -o addr show scope global | awk '{sub("/.*", "", $4); print $4; exit}')
    sed -i '/clockhost/d' /etc/hosts
    echo "$ip clockhost.lan clockhost" >>/etc/hosts
    apt-get update -q
    apt-get install -yq curl
    curl -fsSL -o $keyring https://enterprise.proxmox.com/debian/proxmox-archive-keyring-trixie.gpg
    echo "136673be77aba35dcce385b28737689ad64fd785a797e57897589aed08db6e45  $keyring" | sha256sum -c --quiet
    cat >/etc/apt/sources.list.d/pve.sources <<SOURCES
Types: deb
URIs: http://download.proxmox.com/debian/pve
Suites: trixie
Components: pve-no-subscription
Signed-By: $keyring
SOURCES
    apt-get update -q
    # The cloud image names no disk for GRUB, so upgrading it fails.
    echo 'grub-pc grub-pc/install_devices multiselect /dev/vda' | debconf-set-selections
    apt-get full-upgrade -yq
    apt-get install -yq proxmox-default-kernel
    ;;
  install)
    [[ $(uname -r) == *pve* ]]
    apt-get update -q
    apt-get install -yq proxmox-ve postfix open-iscsi chrony
    # 6 GiB holds a 4 GiB guest and the node only with somewhere to page to.
    fallocate -l 4G /swapfile && chmod 600 /swapfile && mkswap -q /swapfile && swapon /swapfile
    pvesm set local --content import,images,iso,vztmpl,rootdir,backup,snippets
    pveversion
    # shellcheck source=common.sh
    . /opt/clock/common.sh
    import_image qcow2
    ;;
esac
